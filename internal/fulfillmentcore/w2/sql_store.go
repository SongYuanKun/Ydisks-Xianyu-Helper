package w2

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// SQLStore 使用履约核心库持久化 W2 实体。
type SQLStore struct {
	db *sql.DB
}

// NewSQLStore 构造 W2 SQL 仓储；调用方须已完成 coredb 迁移。
func NewSQLStore(db *sql.DB) (*SQLStore, error) {
	if db == nil {
		return nil, errors.New("W2 数据库连接不能为空")
	}
	return &SQLStore{db: db}, nil
}

// SavePaymentEvidence 按闲鱼订单 upsert 付款证据。
func (s *SQLStore) SavePaymentEvidence(ctx context.Context, evidence PaymentEvidence) error {
	// _, err 是执行结果。
	_, err := s.db.ExecContext(ctx, `
INSERT INTO payment_evidence (
  evidence_id, xianyu_order_id, source, amount, status, trusted, observed_at
) VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(xianyu_order_id) DO UPDATE SET
  evidence_id = excluded.evidence_id,
  source = excluded.source,
  amount = excluded.amount,
  status = excluded.status,
  trusted = excluded.trusted,
  observed_at = excluded.observed_at
`, evidence.EvidenceID, evidence.XianyuOrderID, evidence.Source, evidence.Amount, evidence.Status, boolToInt(evidence.Trusted), evidence.ObservedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("保存付款证据失败: %w", err)
	}
	return nil
}

// GetTrustedPayment 读取可信付款。
func (s *SQLStore) GetTrustedPayment(ctx context.Context, xianyuOrderID string) (PaymentEvidence, error) {
	// evidence 是扫描目标。
	var evidence PaymentEvidence
	// trusted、observed 是原始列。
	var trusted int
	var observed string
	// err 是查询错误。
	err := s.db.QueryRowContext(ctx, `
SELECT evidence_id, xianyu_order_id, source, amount, status, trusted, observed_at
FROM payment_evidence WHERE xianyu_order_id = ? AND trusted = 1`, xianyuOrderID).Scan(
		&evidence.EvidenceID, &evidence.XianyuOrderID, &evidence.Source, &evidence.Amount, &evidence.Status, &trusted, &observed,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return PaymentEvidence{}, ErrPaymentNotFound
	}
	if err != nil {
		return PaymentEvidence{}, fmt.Errorf("读取付款证据失败: %w", err)
	}
	evidence.Trusted = trusted == 1
	evidence.ObservedAt = parseTime(observed)
	return evidence, nil
}

// InsertBusinessOrder 插入业务订单。
func (s *SQLStore) InsertBusinessOrder(ctx context.Context, order BusinessOrder) error {
	// _, err 是执行结果。
	_, err := s.db.ExecContext(ctx, `
INSERT INTO business_order (order_id, xianyu_order_id, unit_id, amount, created_at)
VALUES (?, ?, ?, ?, ?)`, order.OrderID, order.XianyuOrderID, order.UnitID, order.Amount, order.CreatedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("写入业务订单失败: %w", err)
	}
	return nil
}

// GetBusinessOrderByXianyu 按闲鱼订单读取。
func (s *SQLStore) GetBusinessOrderByXianyu(ctx context.Context, xianyuOrderID string) (BusinessOrder, error) {
	return s.scanBusinessOrder(ctx, `SELECT order_id, xianyu_order_id, unit_id, amount, created_at FROM business_order WHERE xianyu_order_id = ?`, xianyuOrderID)
}

// GetBusinessOrderByUnit 按单元读取。
func (s *SQLStore) GetBusinessOrderByUnit(ctx context.Context, unitID string) (BusinessOrder, error) {
	return s.scanBusinessOrder(ctx, `SELECT order_id, xianyu_order_id, unit_id, amount, created_at FROM business_order WHERE unit_id = ?`, unitID)
}

// scanBusinessOrder 共用业务订单扫描。
func (s *SQLStore) scanBusinessOrder(ctx context.Context, query string, arg string) (BusinessOrder, error) {
	// order、created 是扫描目标。
	var order BusinessOrder
	var created string
	// err 是查询错误。
	err := s.db.QueryRowContext(ctx, query, arg).Scan(&order.OrderID, &order.XianyuOrderID, &order.UnitID, &order.Amount, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return BusinessOrder{}, ErrOrderNotFound
	}
	if err != nil {
		return BusinessOrder{}, fmt.Errorf("读取业务订单失败: %w", err)
	}
	order.CreatedAt = parseTime(created)
	return order, nil
}

// SaveReservation upsert 预留。
func (s *SQLStore) SaveReservation(ctx context.Context, reservation Reservation) error {
	// _, err 是执行结果。
	_, err := s.db.ExecContext(ctx, `
INSERT INTO reservation (reservation_id, unit_id, amount, state, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(reservation_id) DO UPDATE SET
  amount = excluded.amount,
  state = excluded.state,
  updated_at = excluded.updated_at
`, reservation.ReservationID, reservation.UnitID, reservation.Amount, string(reservation.State), reservation.CreatedAt.UTC().Format(time.RFC3339Nano), reservation.UpdatedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("保存预留失败: %w", err)
	}
	return nil
}

// GetActiveReservation 读取 held 预留。
func (s *SQLStore) GetActiveReservation(ctx context.Context, unitID string) (Reservation, error) {
	// reservation 是扫描目标。
	var reservation Reservation
	// state、created、updated 是原始列。
	var state, created, updated string
	// err 是查询错误。
	err := s.db.QueryRowContext(ctx, `
SELECT reservation_id, unit_id, amount, state, created_at, updated_at
FROM reservation WHERE unit_id = ? AND state = ? LIMIT 1`, unitID, string(ReservationHeld)).Scan(
		&reservation.ReservationID, &reservation.UnitID, &reservation.Amount, &state, &created, &updated,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Reservation{}, ErrReservationNotFound
	}
	if err != nil {
		return Reservation{}, fmt.Errorf("读取预留失败: %w", err)
	}
	reservation.State = ReservationState(state)
	reservation.CreatedAt = parseTime(created)
	reservation.UpdatedAt = parseTime(updated)
	return reservation, nil
}

// GetActiveLease 读取活动执行权。
func (s *SQLStore) GetActiveLease(ctx context.Context, unitID string) (ActionLease, error) {
	// lease 是扫描目标。
	var lease ActionLease
	// state、claimed 是原始列。
	var state, claimed string
	// err 是查询错误。
	err := s.db.QueryRowContext(ctx, `
SELECT lease_id, unit_id, generation, holder, state, claimed_at
FROM action_lease WHERE unit_id = ? AND state = ? LIMIT 1`, unitID, string(LeaseActive)).Scan(
		&lease.LeaseID, &lease.UnitID, &lease.Generation, &lease.Holder, &state, &claimed,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ActionLease{}, ErrLeaseNotFound
	}
	if err != nil {
		return ActionLease{}, fmt.Errorf("读取执行权失败: %w", err)
	}
	lease.State = LeaseState(state)
	lease.ClaimedAt = parseTime(claimed)
	return lease, nil
}

// SaveLease upsert 执行权。
func (s *SQLStore) SaveLease(ctx context.Context, lease ActionLease) error {
	// _, err 是执行结果。
	_, err := s.db.ExecContext(ctx, `
INSERT INTO action_lease (lease_id, unit_id, generation, holder, state, claimed_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(lease_id) DO UPDATE SET
  generation = excluded.generation,
  holder = excluded.holder,
  state = excluded.state,
  claimed_at = excluded.claimed_at
`, lease.LeaseID, lease.UnitID, lease.Generation, lease.Holder, string(lease.State), lease.ClaimedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("保存执行权失败: %w", err)
	}
	return nil
}

// SaveAttempt upsert 采购尝试。
func (s *SQLStore) SaveAttempt(ctx context.Context, attempt PurchaseAttempt) error {
	// _, err 是执行结果。
	_, err := s.db.ExecContext(ctx, `
INSERT INTO purchase_attempt (
  attempt_id, unit_id, lease_id, generation, state, remote_ref, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(attempt_id) DO UPDATE SET
  state = excluded.state,
  remote_ref = excluded.remote_ref,
  updated_at = excluded.updated_at
`, attempt.AttemptID, attempt.UnitID, attempt.LeaseID, attempt.Generation, string(attempt.State), attempt.RemoteRef, attempt.CreatedAt.UTC().Format(time.RFC3339Nano), attempt.UpdatedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("保存采购尝试失败: %w", err)
	}
	return nil
}

// GetAttempt 按 ID 读取采购尝试。
func (s *SQLStore) GetAttempt(ctx context.Context, attemptID string) (PurchaseAttempt, error) {
	return s.scanAttempt(ctx, `SELECT attempt_id, unit_id, lease_id, generation, state, remote_ref, created_at, updated_at FROM purchase_attempt WHERE attempt_id = ?`, attemptID)
}

// GetOpenAttemptForUnit 读取未终态采购尝试。
func (s *SQLStore) GetOpenAttemptForUnit(ctx context.Context, unitID string) (PurchaseAttempt, error) {
	return s.scanAttempt(ctx, `
SELECT attempt_id, unit_id, lease_id, generation, state, remote_ref, created_at, updated_at
FROM purchase_attempt
WHERE unit_id = ? AND state IN ('not_sent','maybe_sent','unknown')
ORDER BY created_at DESC LIMIT 1`, unitID)
}

// scanAttempt 共用采购尝试扫描。
func (s *SQLStore) scanAttempt(ctx context.Context, query string, arg string) (PurchaseAttempt, error) {
	// attempt 是扫描目标。
	var attempt PurchaseAttempt
	// state、created、updated 是原始列。
	var state, created, updated string
	// err 是查询错误。
	err := s.db.QueryRowContext(ctx, query, arg).Scan(
		&attempt.AttemptID, &attempt.UnitID, &attempt.LeaseID, &attempt.Generation, &state, &attempt.RemoteRef, &created, &updated,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return PurchaseAttempt{}, ErrAttemptNotFound
	}
	if err != nil {
		return PurchaseAttempt{}, fmt.Errorf("读取采购尝试失败: %w", err)
	}
	attempt.State = AttemptState(state)
	attempt.CreatedAt = parseTime(created)
	attempt.UpdatedAt = parseTime(updated)
	return attempt, nil
}

// SaveSupplierEvent 写入或累加供应商 inbox。
func (s *SQLStore) SaveSupplierEvent(ctx context.Context, event SupplierEvent) (SupplierEvent, error) {
	// _, err 是执行结果。
	_, err := s.db.ExecContext(ctx, `
INSERT INTO supplier_event_inbox (event_id, supplier, raw_ref, created_at, seen_count)
VALUES (?, ?, ?, ?, 1)
ON CONFLICT(event_id, supplier) DO UPDATE SET
  seen_count = supplier_event_inbox.seen_count + 1
`, event.EventID, event.Supplier, event.RawRef, event.CreatedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return SupplierEvent{}, fmt.Errorf("写入供应商事件失败: %w", err)
	}
	// stored 是读取后的权威记录。
	var stored SupplierEvent
	var created string
	// err 是查询错误。
	err = s.db.QueryRowContext(ctx, `
SELECT event_id, supplier, raw_ref, created_at, seen_count
FROM supplier_event_inbox WHERE event_id = ? AND supplier = ?`, event.EventID, event.Supplier).Scan(
		&stored.EventID, &stored.Supplier, &stored.RawRef, &created, &stored.SeenCount,
	)
	if err != nil {
		return SupplierEvent{}, fmt.Errorf("读取供应商事件失败: %w", err)
	}
	stored.CreatedAt = parseTime(created)
	return stored, nil
}

// SavePurchaseFact upsert 采购事实。
func (s *SQLStore) SavePurchaseFact(ctx context.Context, fact PurchaseFact) error {
	// _, err 是执行结果。
	_, err := s.db.ExecContext(ctx, `
INSERT INTO purchase_fact (unit_id, attempt_id, state, handling_mode, updated_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(unit_id) DO UPDATE SET
  attempt_id = excluded.attempt_id,
  state = excluded.state,
  handling_mode = excluded.handling_mode,
  updated_at = excluded.updated_at
`, fact.UnitID, fact.AttemptID, string(fact.State), fact.HandlingMode, fact.UpdatedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("保存采购事实失败: %w", err)
	}
	return nil
}

// GetPurchaseFact 读取采购事实。
func (s *SQLStore) GetPurchaseFact(ctx context.Context, unitID string) (PurchaseFact, error) {
	// fact 是扫描目标。
	var fact PurchaseFact
	// state、updated 是原始列。
	var state, updated string
	// err 是查询错误。
	err := s.db.QueryRowContext(ctx, `
SELECT unit_id, attempt_id, state, handling_mode, updated_at FROM purchase_fact WHERE unit_id = ?`, unitID).Scan(
		&fact.UnitID, &fact.AttemptID, &state, &fact.HandlingMode, &updated,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return PurchaseFact{}, ErrAttemptNotFound
	}
	if err != nil {
		return PurchaseFact{}, fmt.Errorf("读取采购事实失败: %w", err)
	}
	fact.State = AttemptState(state)
	fact.UpdatedAt = parseTime(updated)
	return fact, nil
}

// boolToInt 将布尔转为 SQLite 整型。
func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// parseTime 解析 RFC3339/Nano；失败返回零值。
func parseTime(raw string) time.Time {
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
