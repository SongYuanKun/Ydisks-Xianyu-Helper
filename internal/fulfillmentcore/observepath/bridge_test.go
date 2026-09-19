package observepath_test

import (
	"context"
	"log/slog"
	"testing"

	"xianyu-go/internal/automation"
	"xianyu-go/internal/fulfillmentcore/channelinbox"
	"xianyu-go/internal/fulfillmentcore/observepath"
	"xianyu-go/internal/fulfillmentcore/writegate"
)

// TestBridgeObservesAndDedupes 验证系统事件观察入库与重复观测计数，且外部写不可执行。
func TestBridgeObservesAndDedupes(t *testing.T) {
	store := channelinbox.NewMemoryStore()
	inbox, err := channelinbox.NewService(store)
	if err != nil {
		t.Fatal(err)
	}
	bridge, err := observepath.NewBridge(observepath.Config{
		Inbox: inbox, Store: store, Gate: writegate.New(), SkipAutomation: true, Logger: slog.Default(),
	})
	if err != nil {
		t.Fatal(err)
	}
	task := automation.Task{
		Source: "ws", AccountID: "acc-1", TriggerType: automation.TriggerOrderPaid,
		OrderID: "order-1", ItemID: "item-1", BuyerID: "buyer-1", Quantity: "2", Amount: "9.90",
	}
	if observeErr := bridge.ObserveSystemEvent(context.Background(), task); observeErr != nil {
		t.Fatal(observeErr)
	}
	if observeErr := bridge.ObserveSystemEvent(context.Background(), task); observeErr != nil {
		t.Fatal(observeErr)
	}
	status, statusErr := bridge.Status(context.Background())
	if statusErr != nil {
		t.Fatal(statusErr)
	}
	if !status.ObserveOnly || !status.SkipAutomation || status.InboxEventCount != 1 || status.ExternalWriteExecutable != 0 {
		t.Fatalf("unexpected status: %+v", status)
	}
	record, getErr := bridge.GetEvent(context.Background(), "order_paid:order-1", channelinbox.SourceWebSocket)
	if getErr != nil {
		t.Fatal(getErr)
	}
	if record.ObserveCount != 2 || record.Event.XianyuOrderID != "order-1" || record.Event.Quantity != 2 {
		t.Fatalf("unexpected record: %+v", record)
	}
}
