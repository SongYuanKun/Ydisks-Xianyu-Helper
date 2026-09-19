package channelinbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// MemoryStore 是并发安全的内存收件箱，供单测与无外部依赖的 S0 骨架使用。
type MemoryStore struct {
	// mu 保护 records。
	mu sync.Mutex
	// records 以 event_id + "\x00" + source 为键。
	records map[string]Record
}

// NewMemoryStore 构造空的内存收件箱。
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{records: map[string]Record{}}
}

// UpsertObserve 实现 Store：首次插入，重复则累加观测次数并刷新 LastSeenAt。
func (s *MemoryStore) UpsertObserve(_ context.Context, event Event) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// key 是去重复合键。
	key := dedupeKey(event.EventID, event.Source)
	// existing、found 分别是已有记录及其是否存在。
	existing, found := s.records[key]
	if !found {
		// created 是首次观测记录。
		created := Record{
			Event:        event,
			Inserted:     true,
			FirstSeenAt:  event.ObservedAt,
			LastSeenAt:   event.ObservedAt,
			ObserveCount: 1,
		}
		s.records[key] = created
		return created, nil
	}
	existing.Inserted = false
	existing.LastSeenAt = event.ObservedAt
	existing.ObserveCount++
	// 保留首次事件快照，避免后到的冲突字段静默覆盖业务事实。
	s.records[key] = existing
	return existing, nil
}

// Get 实现 Store 读取。
func (s *MemoryStore) Get(_ context.Context, eventID string, source Source) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// record、found 是查询结果。
	record, found := s.records[dedupeKey(eventID, source)]
	if !found {
		return Record{}, ErrNotFound
	}
	return record, nil
}

// ListRecent 按 LastSeenAt 倒序返回内存记录。
func (s *MemoryStore) ListRecent(_ context.Context, limit int) ([]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 50
	}
	// out 收集全部记录后截断。
	out := make([]Record, 0, len(s.records))
	for _, record := range s.records {
		out = append(out, record)
	}
	sortRecordsByLastSeenDesc(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Count 返回内存收件箱条数。
func (s *MemoryStore) Count(_ context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int64(len(s.records)), nil
}

// sortRecordsByLastSeenDesc 按最近观测时间倒序排序。
func sortRecordsByLastSeenDesc(records []Record) {
	for i := 0; i < len(records); i++ {
		for j := i + 1; j < len(records); j++ {
			if records[j].LastSeenAt.After(records[i].LastSeenAt) {
				records[i], records[j] = records[j], records[i]
			}
		}
	}
}

// dedupeKey 组合来源稳定去重键。
func dedupeKey(eventID string, source Source) string {
	return eventID + "\x00" + string(source)
}

// SQLiteStore 用独立 SQLite 文件持久化 observe-only 收件箱，不进入 Ydisks 三方言迁移。
type SQLiteStore struct {
	// db 是本收件箱独占的数据库连接。
	db *sql.DB
}

// OpenSQLiteStore 打开或创建履约核心收件箱库并确保表结构存在。
func OpenSQLiteStore(ctx context.Context, path string) (*SQLiteStore, error) {
	if path == "" {
		return nil, errors.New("履约收件箱 SQLite 路径不能为空")
	}
	// db、err 是打开连接的结果。
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("打开履约收件箱失败: %w", err)
	}
	db.SetMaxOpenConns(1)
	// pingErr 表示收件箱连通性探测失败。
	if pingErr := db.PingContext(ctx); pingErr != nil {
		_ = db.Close()
		return nil, fmt.Errorf("连接履约收件箱失败: %w", pingErr)
	}
	// err 是当前操作返回的错误。
	if err := EnsureSchema(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &SQLiteStore{db: db}, nil
}

// NewSQLStore 使用已打开且具备 schema 的数据库连接构造收件箱。
func NewSQLStore(db *sql.DB) (*SQLiteStore, error) {
	if db == nil {
		return nil, errors.New("收件箱数据库连接不能为空")
	}
	return &SQLiteStore{db: db}, nil
}

// EnsureSchema 创建 observe-only 收件箱表；可被履约核心统一迁移复用。
func EnsureSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return errors.New("数据库连接不能为空")
	}
	// schemaSQL 创建唯一约束表，仅服务 observe-only 收件。
	const schemaSQL = `
CREATE TABLE IF NOT EXISTS channel_event_inbox (
  event_id TEXT NOT NULL,
  source TEXT NOT NULL,
  account_id TEXT NOT NULL DEFAULT '',
  xianyu_order_id TEXT NOT NULL DEFAULT '',
  item_id TEXT NOT NULL DEFAULT '',
  buyer_id TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT '',
  quantity INTEGER NOT NULL DEFAULT 0,
  amount TEXT NOT NULL DEFAULT '',
  occurred_at TEXT NOT NULL DEFAULT '',
  observed_at TEXT NOT NULL,
  raw_ref TEXT NOT NULL DEFAULT '',
  first_seen_at TEXT NOT NULL,
  last_seen_at TEXT NOT NULL,
  observe_count INTEGER NOT NULL DEFAULT 1,
  PRIMARY KEY (event_id, source)
);`
	// err 表示创建收件箱表结构失败。
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("初始化履约收件箱表失败: %w", err)
	}
	return nil
}

// Close 关闭底层数据库连接。
func (s *SQLiteStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// UpsertObserve 以主键冲突累加观测次数，首次写入完整规范化字段。
func (s *SQLiteStore) UpsertObserve(ctx context.Context, event Event) (Record, error) {
	// occurred 是可选发生时间的 RFC3339 文本。
	occurred := ""
	if !event.OccurredAt.IsZero() {
		occurred = event.OccurredAt.UTC().Format(time.RFC3339Nano)
	}
	// observed 是观测时间文本。
	observed := event.ObservedAt.UTC().Format(time.RFC3339Nano)
	// result、execErr 是首次插入尝试结果。
	result, execErr := s.db.ExecContext(ctx, `
INSERT INTO channel_event_inbox (
  event_id, source, account_id, xianyu_order_id, item_id, buyer_id, status, quantity, amount,
  occurred_at, observed_at, raw_ref, first_seen_at, last_seen_at, observe_count
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1)
ON CONFLICT(event_id, source) DO UPDATE SET
  last_seen_at = excluded.observed_at,
  observe_count = channel_event_inbox.observe_count + 1
`, event.EventID, string(event.Source), event.AccountID, event.XianyuOrderID, event.ItemID, event.BuyerID, event.Status, event.Quantity, event.Amount, occurred, observed, event.RawRef, observed, observed)
	if execErr != nil {
		return Record{}, fmt.Errorf("写入渠道事件失败: %w", execErr)
	}
	// rows、rowsErr 用于判断是否新建行。
	rows, rowsErr := result.RowsAffected()
	if rowsErr != nil {
		return Record{}, fmt.Errorf("读取渠道事件写入行数失败: %w", rowsErr)
	}
	// record、getErr 读取去重后的权威记录。
	record, getErr := s.Get(ctx, event.EventID, event.Source)
	if getErr != nil {
		return Record{}, getErr
	}
	// SQLite upsert 在冲突更新时 RowsAffected 通常为 1，因此用 observe_count 判定首写。
	record.Inserted = record.ObserveCount == 1 && rows >= 1
	if record.ObserveCount > 1 {
		record.Inserted = false
	}
	return record, nil
}

// Get 按主键读取收件记录。
func (s *SQLiteStore) Get(ctx context.Context, eventID string, source Source) (Record, error) {
	// row 保存查询结果扫描目标。
	var (
		accountID, orderID, itemID, buyerID, status, amount, occurred, observed, rawRef, firstSeen, lastSeen string
		quantity                                                                                             int
		observeCount                                                                                         int64
		storedSource                                                                                         string
	)
	// err 是查询错误。
	err := s.db.QueryRowContext(ctx, `
SELECT event_id, source, account_id, xianyu_order_id, item_id, buyer_id, status, quantity, amount,
       occurred_at, observed_at, raw_ref, first_seen_at, last_seen_at, observe_count
FROM channel_event_inbox WHERE event_id = ? AND source = ?`, eventID, string(source)).Scan(
		&eventID, &storedSource, &accountID, &orderID, &itemID, &buyerID, &status, &quantity, &amount,
		&occurred, &observed, &rawRef, &firstSeen, &lastSeen, &observeCount,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("读取渠道事件失败: %w", err)
	}
	return Record{
		Event: Event{
			EventID:       eventID,
			Source:        Source(storedSource),
			AccountID:     accountID,
			XianyuOrderID: orderID,
			ItemID:        itemID,
			BuyerID:       buyerID,
			Status:        status,
			Quantity:      quantity,
			Amount:        amount,
			OccurredAt:    parseOptionalTime(occurred),
			ObservedAt:    parseRequiredTime(observed),
			RawRef:        rawRef,
		},
		Inserted:     false,
		FirstSeenAt:  parseRequiredTime(firstSeen),
		LastSeenAt:   parseRequiredTime(lastSeen),
		ObserveCount: observeCount,
	}, nil
}

// ListRecent 按 last_seen_at 倒序返回最近观察事件。
func (s *SQLiteStore) ListRecent(ctx context.Context, limit int) ([]Record, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	// rows、queryErr 是查询结果。
	rows, queryErr := s.db.QueryContext(ctx, `
SELECT event_id, source, account_id, xianyu_order_id, item_id, buyer_id, status, quantity, amount,
       occurred_at, observed_at, raw_ref, first_seen_at, last_seen_at, observe_count
FROM channel_event_inbox
ORDER BY last_seen_at DESC
LIMIT ?`, limit)
	if queryErr != nil {
		return nil, fmt.Errorf("列出渠道事件失败: %w", queryErr)
	}
	defer rows.Close()
	// out 收集扫描结果。
	out := make([]Record, 0, limit)
	for rows.Next() {
		// eventID 等字段保存一行扫描目标。
		var (
			eventID, storedSource, accountID, orderID, itemID, buyerID, status, amount, occurred, observed, rawRef, firstSeen, lastSeen string
			quantity                                                                                                                    int
			observeCount                                                                                                                int64
		)
		if scanErr := rows.Scan(&eventID, &storedSource, &accountID, &orderID, &itemID, &buyerID, &status, &quantity, &amount, &occurred, &observed, &rawRef, &firstSeen, &lastSeen, &observeCount); scanErr != nil {
			return nil, fmt.Errorf("扫描渠道事件失败: %w", scanErr)
		}
		out = append(out, Record{
			Event: Event{
				EventID: eventID, Source: Source(storedSource), AccountID: accountID, XianyuOrderID: orderID,
				ItemID: itemID, BuyerID: buyerID, Status: status, Quantity: quantity, Amount: amount,
				OccurredAt: parseOptionalTime(occurred), ObservedAt: parseRequiredTime(observed), RawRef: rawRef,
			},
			FirstSeenAt: parseRequiredTime(firstSeen), LastSeenAt: parseRequiredTime(lastSeen), ObserveCount: observeCount,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历渠道事件失败: %w", err)
	}
	return out, nil
}

// Count 返回 SQLite 收件箱事件总数。
func (s *SQLiteStore) Count(ctx context.Context) (int64, error) {
	// total 是计数结果。
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_event_inbox`).Scan(&total); err != nil {
		return 0, fmt.Errorf("统计渠道事件失败: %w", err)
	}
	return total, nil
}

// parseOptionalTime 解析可空时间；空串返回零值。
func parseOptionalTime(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	return parseRequiredTime(raw)
}

// parseRequiredTime 解析 RFC3339/Nano 时间；失败时退回零值避免阻断读取。
func parseRequiredTime(raw string) time.Time {
	// parsed、err 是解析结果。
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		parsed, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return time.Time{}
		}
	}
	return parsed.UTC()
}
