package writegate_test

import (
	"errors"
	"testing"

	"xianyu-go/internal/fulfillmentcore/writegate"
)

// TestAllowRejectsEvenWhenRuntimeEnabled 验证编译默认关闭时运行时打开仍不可执行。
func TestAllowRejectsEvenWhenRuntimeEnabled(t *testing.T) {
	// gate 是双重门禁。
	gate := writegate.New()
	gate.SetRuntime(writegate.ActionPurchase, true)
	// err 是采购动作门禁拒绝错误。
	if err := gate.Allow(writegate.ActionPurchase); !errors.Is(err, writegate.ErrDisabled) {
		t.Fatalf("采购应被拒绝，实际 %v", err)
	}
	// status 是采购动作快照。
	status := gate.Snapshot()[writegate.ActionPurchase]
	if status.RuntimeEnabled != true || status.CompileDefault != false || status.Executable != false {
		t.Fatalf("门禁快照不符合双重关闭: %+v", status)
	}
}

// TestAllIrreversibleActionsDisabled 验证 S0 登记的外部写默认均不可执行。
func TestAllIrreversibleActionsDisabled(t *testing.T) {
	// gate 是默认门禁。
	gate := writegate.New()
	// action 遍历全部快照动作。
	for action, status := range gate.Snapshot() {
		if status.Executable {
			t.Fatalf("%s 不应可执行", action)
		}
		// err 是当前动作的门禁拒绝错误。
		if err := gate.Allow(action); !errors.Is(err, writegate.ErrDisabled) {
			t.Fatalf("%s Allow 应返回 ErrDisabled，实际 %v", action, err)
		}
	}
}
