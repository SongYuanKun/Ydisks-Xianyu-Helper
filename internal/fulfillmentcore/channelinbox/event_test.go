package channelinbox_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"xianyu-go/internal/fulfillmentcore/channelinbox"
)

// TestMemoryIngestDedupesByEventIDAndSource 验证内存收件箱按来源去重并累加观测次数。
func TestMemoryIngestDedupesByEventIDAndSource(t *testing.T) {
	// service、err 是收件服务。
	service, err := channelinbox.NewService(channelinbox.NewMemoryStore())
	if err != nil {
		t.Fatalf("构造服务失败: %v", err)
	}
	// base 是同一去重键的基础事件。
	base := channelinbox.Event{
		EventID:       "evt-1",
		Source:        channelinbox.SourceWebSocket,
		XianyuOrderID: "order-1",
		Status:        "paid",
		ObservedAt:    time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC),
	}
	// first、firstErr 是首次收件结果。
	first, firstErr := service.Ingest(context.Background(), base)
	if firstErr != nil || !first.Inserted || first.ObserveCount != 1 {
		t.Fatalf("首次收件异常: %+v err=%v", first, firstErr)
	}
	base.Status = "pending_ship"
	base.ObservedAt = base.ObservedAt.Add(time.Minute)
	// second、secondErr 是重复收件结果。
	second, secondErr := service.Ingest(context.Background(), base)
	if secondErr != nil || second.Inserted || second.ObserveCount != 2 {
		t.Fatalf("去重收件异常: %+v err=%v", second, secondErr)
	}
	if second.Event.Status != "paid" {
		t.Fatalf("重复事件不得覆盖首次状态，实际 %q", second.Event.Status)
	}
}

// TestIngestRejectsInvalidEvent 验证缺少 event_id 时失败。
func TestIngestRejectsInvalidEvent(t *testing.T) {
	// service、err 是收件服务。
	service, err := channelinbox.NewService(channelinbox.NewMemoryStore())
	if err != nil {
		t.Fatal(err)
	}
	// ingestErr 是缺少 event_id 时的校验错误。
	if _, ingestErr := service.Ingest(context.Background(), channelinbox.Event{Source: channelinbox.SourceManual}); !errors.Is(ingestErr, channelinbox.ErrInvalidEvent) {
		t.Fatalf("期望 ErrInvalidEvent，实际 %v", ingestErr)
	}
}

// TestSQLiteStorePersistsAndDedupes 验证独立 SQLite 收件箱持久化与去重。
func TestSQLiteStorePersistsAndDedupes(t *testing.T) {
	// path 是临时数据库文件。
	path := filepath.Join(t.TempDir(), "inbox.db")
	// store、openErr 是 SQLite 收件箱。
	store, openErr := channelinbox.OpenSQLiteStore(context.Background(), path)
	if openErr != nil {
		t.Fatalf("打开 SQLite 失败: %v", openErr)
	}
	t.Cleanup(func() { _ = store.Close() })
	// service、err 是收件服务。
	service, err := channelinbox.NewService(store)
	if err != nil {
		t.Fatal(err)
	}
	// event 是待写入事件。
	event := channelinbox.Event{
		EventID:    "sqlite-1",
		Source:     channelinbox.SourceOrderSync,
		ObservedAt: time.Date(2026, 9, 11, 13, 0, 0, 0, time.UTC),
		RawRef:     "ref-1",
	}
	// err 表示首次写入收件箱失败。
	if _, err := service.Ingest(context.Background(), event); err != nil {
		t.Fatalf("首次写入失败: %v", err)
	}
	// err 表示重复写入收件箱失败。
	if _, err := service.Ingest(context.Background(), event); err != nil {
		t.Fatalf("重复写入失败: %v", err)
	}
	// record、getErr 是读取结果。
	record, getErr := store.Get(context.Background(), "sqlite-1", channelinbox.SourceOrderSync)
	if getErr != nil {
		t.Fatalf("读取失败: %v", getErr)
	}
	if record.ObserveCount != 2 || record.Event.RawRef != "ref-1" {
		t.Fatalf("持久化结果异常: %+v", record)
	}
}
