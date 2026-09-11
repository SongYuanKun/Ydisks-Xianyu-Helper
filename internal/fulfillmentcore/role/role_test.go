package role_test

import (
	"testing"

	"xianyu-go/internal/fulfillmentcore/role"
)

// TestParseDefaultsToMonolith 验证空角色名回落到单体模式。
func TestParseDefaultsToMonolith(t *testing.T) {
	// parsed、err 是解析结果。
	parsed, err := role.Parse("")
	if err != nil {
		t.Fatalf("空角色应成功: %v", err)
	}
	if parsed != role.Monolith {
		t.Fatalf("期望 monolith，实际 %s", parsed)
	}
}

// TestParseRejectsUnknown 验证未知角色被拒绝。
func TestParseRejectsUnknown(t *testing.T) {
	// err 是未知角色名的解析错误。
	if _, err := role.Parse("worker"); err == nil {
		t.Fatal("未知角色应失败")
	}
}

// TestCapabilitiesChannelObservesOnly 验证 channel 角色具备观察收件能力。
func TestCapabilitiesChannelObservesOnly(t *testing.T) {
	// caps 是 channel 角色能力。
	caps := role.CapabilitiesOf(role.Channel)
	if !caps.ServeHTTP || !caps.ObserveEvents || caps.ExposeClaimStub {
		t.Fatalf("channel 能力不符合 S0 预期: %+v", caps)
	}
}
