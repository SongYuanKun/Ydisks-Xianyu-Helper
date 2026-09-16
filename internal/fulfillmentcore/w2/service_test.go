package w2_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"xianyu-go/internal/fulfillmentcore/coredb"
	"xianyu-go/internal/fulfillmentcore/w2"
	"xianyu-go/internal/fulfillmentcore/writegate"
)

// newService 构造带默认写门禁的内存 W2 服务。
func newService(t *testing.T) *w2.Service {
	t.Helper()
	// service、err 是构造结果。
	service, err := w2.NewService(w2.NewMemoryStore(), writegate.New())
	if err != nil {
		t.Fatal(err)
	}
	return service
}

// seedReadyUnit 完成付款核验、预留与执行权认领，返回订单与租约。
func seedReadyUnit(t *testing.T, service *w2.Service) (w2.BusinessOrder, w2.ActionLease) {
	t.Helper()
	// _, order、err 是付款核验结果。
	_, order, err := service.VerifyOrderFact(context.Background(), "xy-1", "order_sync", "9.90", "paid", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	// _, err 是预留结果。
	if _, err := service.ReserveResource(context.Background(), order.UnitID, order.Amount); err != nil {
		t.Fatal(err)
	}
	// lease、leaseErr 是执行权。
	lease, leaseErr := service.ClaimActionLease(context.Background(), order.UnitID, "worker-a")
	if leaseErr != nil {
		t.Fatal(leaseErr)
	}
	return order, lease
}

// TestVerifyOrderFactRejectsChatPayment 验证聊天来源不能构造付款事实。
func TestVerifyOrderFactRejectsChatPayment(t *testing.T) {
	// service 是 W2 服务。
	service := newService(t)
	// _, _, err 是核验结果。
	_, _, err := service.VerifyOrderFact(context.Background(), "xy-chat", "manual", "1.00", "paid", time.Time{})
	if !errors.Is(err, w2.ErrPaymentUntrusted) {
		t.Fatalf("期望 ErrPaymentUntrusted，实际 %v", err)
	}
}

// TestVerifyOrderFactCreatesSingleBusinessOrder 验证同一闲鱼订单只生成一个业务订单。
func TestVerifyOrderFactCreatesSingleBusinessOrder(t *testing.T) {
	// service 是 W2 服务。
	service := newService(t)
	// _, first、err 是首次核验。
	_, first, err := service.VerifyOrderFact(context.Background(), "xy-dup", "websocket", "3.00", "paid", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	// _, second、err2 是重复核验。
	_, second, err2 := service.VerifyOrderFact(context.Background(), "xy-dup", "order_sync", "3.00", "paid", time.Time{})
	if err2 != nil {
		t.Fatal(err2)
	}
	if first.OrderID != second.OrderID || first.UnitID != second.UnitID {
		t.Fatalf("重复核验应复用业务订单: %+v vs %+v", first, second)
	}
}

// TestClaimActionLeaseRejectsSecondHolder 验证单元级单执行权。
func TestClaimActionLeaseRejectsSecondHolder(t *testing.T) {
	// service 是 W2 服务。
	service := newService(t)
	// order、_ 是已就绪单元；此处只要付款即可认领。
	_, order, err := service.VerifyOrderFact(context.Background(), "xy-lease", "rpa", "2.00", "paid", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ClaimActionLease(context.Background(), order.UnitID, "worker-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ClaimActionLease(context.Background(), order.UnitID, "worker-b"); !errors.Is(err, w2.ErrLeaseHeld) {
		t.Fatalf("期望 ErrLeaseHeld，实际 %v", err)
	}
}

// TestExecutePurchaseBlockedByWriteGate 验证门禁关闭时不外呼且尝试保持 not_sent。
func TestExecutePurchaseBlockedByWriteGate(t *testing.T) {
	// service 是 W2 服务。
	service := newService(t)
	// order、lease 是就绪单元与执行权。
	order, lease := seedReadyUnit(t, service)
	// attempt、err 是采购尝试。
	attempt, err := service.ExecutePurchase(context.Background(), order.UnitID, lease.LeaseID, lease.Generation)
	if !errors.Is(err, w2.ErrExternalWriteDisabled) {
		t.Fatalf("期望 ErrExternalWriteDisabled，实际 %v", err)
	}
	if attempt.State != w2.AttemptNotSent {
		t.Fatalf("门禁拒绝后状态应为 not_sent，实际 %s", attempt.State)
	}
}

// TestUnknownAttemptForbidsRebuy 验证未知结果禁止再次外呼，只能查原单。
func TestUnknownAttemptForbidsRebuy(t *testing.T) {
	// store 是可注入门禁旁路前状态的内存仓储。
	store := w2.NewMemoryStore()
	// gate 是写门禁。
	gate := writegate.New()
	// service、err 是服务。
	service, err := w2.NewService(store, gate)
	if err != nil {
		t.Fatal(err)
	}
	// order、lease 是就绪单元。
	order, lease := seedReadyUnit(t, service)
	// 直接写入 maybe_sent 尝试以模拟崩溃窗口后的未知态。
	// now 是时间戳。
	now := time.Now().UTC()
	// attempt 是可能已发的尝试。
	attempt := w2.PurchaseAttempt{
		AttemptID:  "att-open",
		UnitID:     order.UnitID,
		LeaseID:    lease.LeaseID,
		Generation: lease.Generation,
		State:      w2.AttemptMaybeSent,
		RemoteRef:  "remote-1",
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := store.SaveAttempt(context.Background(), attempt); err != nil {
		t.Fatal(err)
	}
	if _, err := service.MarkAttemptUnknown(context.Background(), attempt.AttemptID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ExecutePurchase(context.Background(), order.UnitID, lease.LeaseID, lease.Generation); !errors.Is(err, w2.ErrUnknownMustVerify) {
		t.Fatalf("期望 ErrUnknownMustVerify，实际 %v", err)
	}
	// verified、verifyErr 是查原单结果。
	verified, verifyErr := service.VerifyOriginalPurchase(context.Background(), attempt.AttemptID, "accepted")
	if verifyErr != nil {
		t.Fatal(verifyErr)
	}
	if verified.State != w2.AttemptAccepted {
		t.Fatalf("查原单应变为 accepted，实际 %s", verified.State)
	}
}

// TestSupplierEventInboxDedupes 验证供应商 inbox 去重累加。
func TestSupplierEventInboxDedupes(t *testing.T) {
	// service 是 W2 服务。
	service := newService(t)
	// first、err 是首次收件。
	first, err := service.IngestSupplierEvent(context.Background(), "xiaoxiao", "cb-1", "bytes=12")
	if err != nil || first.SeenCount != 1 {
		t.Fatalf("首次收件异常: %+v err=%v", first, err)
	}
	// second、err2 是重复收件。
	second, err2 := service.IngestSupplierEvent(context.Background(), "xiaoxiao", "cb-1", "bytes=12")
	if err2 != nil || second.SeenCount != 2 {
		t.Fatalf("去重异常: %+v err=%v", second, err2)
	}
}

// TestReserveRequiresTrustedPayment 验证无可信付款时不能预留。
func TestReserveRequiresTrustedPayment(t *testing.T) {
	// service 是 W2 服务。
	service := newService(t)
	if _, err := service.ReserveResource(context.Background(), "missing-unit", "1.00"); !errors.Is(err, w2.ErrOrderNotFound) {
		t.Fatalf("期望 ErrOrderNotFound，实际 %v", err)
	}
}

// TestExecuteRequiresActiveLease 验证缺少执行权时不能进入采购尝试。
func TestExecuteRequiresActiveLease(t *testing.T) {
	// service 是 W2 服务。
	service := newService(t)
	// _, order、err 是付款核验结果。
	_, order, err := service.VerifyOrderFact(context.Background(), "xy-nolease", "order_sync", "1.00", "paid", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ReserveResource(context.Background(), order.UnitID, "1.00"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ExecutePurchase(context.Background(), order.UnitID, "lease-missing", 1); !errors.Is(err, w2.ErrLeaseNotFound) {
		t.Fatalf("期望 ErrLeaseNotFound，实际 %v", err)
	}
}

// TestSQLStoreRoundTrip 验证 W2 SQL 仓储与核心库迁移联调。
func TestSQLStoreRoundTrip(t *testing.T) {
	// path 是临时核心库。
	path := filepath.Join(t.TempDir(), "core.db")
	// core、err 是核心库。
	core, err := coredb.OpenSQLite(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = core.Close() })
	// store、storeErr 是 SQL 仓储。
	store, storeErr := w2.NewSQLStore(core.SQL)
	if storeErr != nil {
		t.Fatal(storeErr)
	}
	// service、svcErr 是服务。
	service, svcErr := w2.NewService(store, writegate.New())
	if svcErr != nil {
		t.Fatal(svcErr)
	}
	// _, order、verifyErr 是付款核验。
	_, order, verifyErr := service.VerifyOrderFact(context.Background(), "xy-sql", "order_sync", "8.00", "paid", time.Time{})
	if verifyErr != nil {
		t.Fatal(verifyErr)
	}
	if _, err := service.ReserveResource(context.Background(), order.UnitID, "8.00"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.IngestSupplierEvent(context.Background(), "xiaoxiao", "sql-cb", "ref"); err != nil {
		t.Fatal(err)
	}
}
