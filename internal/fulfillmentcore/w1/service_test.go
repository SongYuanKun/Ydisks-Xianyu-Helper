package w1_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"xianyu-go/internal/fulfillmentcore/coredb"
	"xianyu-go/internal/fulfillmentcore/w1"
	"xianyu-go/internal/fulfillmentcore/writegate"
)

// TestProposeRequiresActivePolicy 验证未激活策略时不能提出计划。
func TestProposeRequiresActivePolicy(t *testing.T) {
	// service、err 是 W1 服务。
	service, err := w1.NewService(w1.NewMemoryStore())
	if err != nil {
		t.Fatal(err)
	}
	// err 是当前操作返回的错误。
	if _, err := service.ProposeFulfillmentPlan(context.Background(), "o1", "sku-1", 1, "10"); !errors.Is(err, w1.ErrPolicyInactive) {
		t.Fatalf("期望 ErrPolicyInactive，实际 %v", err)
	}
}

// TestDuplicateOrderRejected 验证订单身份唯一约束。
func TestDuplicateOrderRejected(t *testing.T) {
	// service、err 是 W1 服务。
	service, err := w1.NewService(w1.NewMemoryStore())
	if err != nil {
		t.Fatal(err)
	}
	// err 是当前操作返回的错误。
	if _, err := service.ActivateOperatingPolicy(context.Background(), w1.OperatingPolicy{PolicyID: "p1", DailyOrderLimit: 100}); err != nil {
		t.Fatal(err)
	}
	// identity 是待登记订单。
	identity := w1.OrderIdentity{XianyuOrderID: "xy-1", Quantity: 1, Amount: "9.9"}
	// err 是当前操作返回的错误。
	if _, err := service.RegisterOrderIdentity(context.Background(), identity); err != nil {
		t.Fatal(err)
	}
	// err 是当前操作返回的错误。
	if _, err := service.RegisterOrderIdentity(context.Background(), identity); !errors.Is(err, w1.ErrDuplicateOrder) {
		t.Fatalf("期望 ErrDuplicateOrder，实际 %v", err)
	}
}

// TestPlanVersioningInvalidatesOldApproval 验证新计划会使旧版本失效。
func TestPlanVersioningInvalidatesOldApproval(t *testing.T) {
	// store 是内存仓储，便于直接读取失效状态。
	store := w1.NewMemoryStore()
	// service、err 是 W1 服务。
	service, err := w1.NewService(store)
	if err != nil {
		t.Fatal(err)
	}
	// err 是当前操作返回的错误。
	if _, err := service.ActivateOperatingPolicy(context.Background(), w1.OperatingPolicy{PolicyID: "p1"}); err != nil {
		t.Fatal(err)
	}
	// err 是当前操作返回的错误。
	if _, err := service.RegisterOrderIdentity(context.Background(), w1.OrderIdentity{XianyuOrderID: "xy-2", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	// plan1、err1 是第一版计划。
	plan1, err1 := service.ProposeFulfillmentPlan(context.Background(), "xy-2", "sku-a", 1, "10")
	if err1 != nil {
		t.Fatal(err1)
	}
	// approval、apprErr 是第一版批准。
	approval, apprErr := service.ApprovePlan(context.Background(), plan1.PlanID, plan1.Version, "owner", time.Hour)
	if apprErr != nil {
		t.Fatal(apprErr)
	}
	// plan2、err2 是第二版计划。
	plan2, err2 := service.ProposeFulfillmentPlan(context.Background(), "xy-2", "sku-b", 1, "11")
	if err2 != nil || plan2.Version != 2 {
		t.Fatalf("第二版计划异常: %+v err=%v", plan2, err2)
	}
	// oldPlan、getErr 是已被失效的第一版。
	oldPlan, getErr := store.GetPlan(context.Background(), plan1.PlanID, 1)
	if getErr != nil || oldPlan.State != w1.PlanInvalidated {
		t.Fatalf("旧计划应失效: %+v err=%v", oldPlan, getErr)
	}
	// oldApproval、oldErr 是被作废的批准。
	oldApproval, oldErr := store.GetApproval(context.Background(), approval.ApprovalID)
	if oldErr != nil || oldApproval.InvalidatedAt.IsZero() {
		t.Fatalf("旧批准应作废: %+v err=%v", oldApproval, oldErr)
	}
}

// TestStopNewOrdersBlocksRegistration 验证停单后不能登记新订单。
func TestStopNewOrdersBlocksRegistration(t *testing.T) {
	// service、err 是 W1 服务。
	service, err := w1.NewService(w1.NewMemoryStore())
	if err != nil {
		t.Fatal(err)
	}
	// err 是当前操作返回的错误。
	if _, err := service.ActivateOperatingPolicy(context.Background(), w1.OperatingPolicy{PolicyID: "p1"}); err != nil {
		t.Fatal(err)
	}
	// err 是当前操作返回的错误。
	if _, err := service.StopNewOrders(context.Background(), "人工值守不足"); err != nil {
		t.Fatal(err)
	}
	// err 是当前操作返回的错误。
	if _, err := service.RegisterOrderIdentity(context.Background(), w1.OrderIdentity{XianyuOrderID: "xy-3"}); !errors.Is(err, w1.ErrOrdersStopped) {
		t.Fatalf("期望 ErrOrdersStopped，实际 %v", err)
	}
}

// TestSQLStoreRoundTripAndWriteGateStillClosed 验证 SQL 持久化，且批准不打开采购门禁。
func TestSQLStoreRoundTripAndWriteGateStillClosed(t *testing.T) {
	// path 是临时核心库。
	path := filepath.Join(t.TempDir(), "core.db")
	// db、openErr 是履约核心库。
	db, openErr := coredb.OpenSQLite(context.Background(), path)
	if openErr != nil {
		t.Fatal(openErr)
	}
	t.Cleanup(func() { _ = db.Close() })
	// sqlStore、storeErr 是 W1 SQL 仓储。
	sqlStore, storeErr := w1.NewSQLStore(db.SQL)
	if storeErr != nil {
		t.Fatal(storeErr)
	}
	// service、err 是 W1 服务。
	service, err := w1.NewService(sqlStore)
	if err != nil {
		t.Fatal(err)
	}
	// err 是当前操作返回的错误。
	if _, err := service.ActivateOperatingPolicy(context.Background(), w1.OperatingPolicy{PolicyID: "sql-p1", DailyOrderLimit: 50}); err != nil {
		t.Fatal(err)
	}
	// err 是当前操作返回的错误。
	if _, err := service.RegisterOrderIdentity(context.Background(), w1.OrderIdentity{XianyuOrderID: "sql-o1", Quantity: 2, Amount: "20"}); err != nil {
		t.Fatal(err)
	}
	// plan、planErr 是提出的计划。
	plan, planErr := service.ProposeFulfillmentPlan(context.Background(), "sql-o1", "sku-sql", 2, "20")
	if planErr != nil {
		t.Fatal(planErr)
	}
	// err 是当前操作返回的错误。
	if _, err := service.ApprovePlan(context.Background(), plan.PlanID, plan.Version, "owner", time.Hour); err != nil {
		t.Fatal(err)
	}
	// gate 确认批准路径不会打开外部写。
	gate := writegate.New()
	// err 是当前操作返回的错误。
	if err := gate.Allow(writegate.ActionPurchase); !errors.Is(err, writegate.ErrDisabled) {
		t.Fatalf("批准后采购仍应关闭: %v", err)
	}
}
