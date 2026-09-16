// Package role 定义私人履约改造的进程运行角色与能力边界。
package role

import (
	"fmt"
	"strings"
)

// Role 表示同一二进制按 -mode 启动时承担的运行角色。
type Role string

const (
	// Monolith 保持上游 Ydisks 单体行为，兼容既有部署。
	Monolith Role = "monolith"
	// Claim 只提供领取入口与健康检查，不得持有供应商或闲鱼密钥。
	Claim Role = "claim"
	// Callback 只收件供应商回调并持久化为不可信事件，不得采购。
	Callback Role = "callback"
	// Control 提供私有运营控制面骨架，默认不直接发起不可逆外部写。
	Control Role = "control"
	// Channel 负责渠道观察与规范化事件入口，S0 默认不发送站内消息。
	Channel Role = "channel"
	// Fulfillment 消费履约任务骨架，S0 默认禁止采购与退款。
	Fulfillment Role = "fulfillment"
)

// Parse 将命令行或环境变量中的角色名解析为受支持 Role；空值默认为 Monolith。
func Parse(raw string) (Role, error) {
	// normalized 去掉空白并统一小写，避免大小写分叉。
	normalized := strings.ToLower(strings.TrimSpace(raw))
	if normalized == "" {
		return Monolith, nil
	}
	// candidate 是待校验的角色常量。
	candidate := Role(normalized)
	switch candidate {
	case Monolith, Claim, Callback, Control, Channel, Fulfillment:
		return candidate, nil
	default:
		return "", fmt.Errorf("不支持的运行角色 %q，可选：monolith|claim|callback|control|channel|fulfillment", raw)
	}
}

// Capabilities 描述某角色在 S0～S2 阶段允许暴露的能力开关。
type Capabilities struct {
	// ServeHTTP 表示该角色需要监听 HTTP。
	ServeHTTP bool
	// ObserveEvents 表示该角色可写入规范化渠道事件收件箱。
	ObserveEvents bool
	// AcceptSupplierCallback 表示该角色可接收供应商回调原文。
	AcceptSupplierCallback bool
	// ExposeClaimStub 表示该角色暴露领取 stub（S0 仍受写门禁拒绝真实揭示）。
	ExposeClaimStub bool
	// ManageContracts 表示该角色可管理经营策略、订单身份与履约计划（W1）。
	ManageContracts bool
	// ManagePurchases 表示该角色可执行付款核验、预留、执行权与采购控制（W2）。
	ManagePurchases bool
}

// CapabilitiesOf 返回角色在当前安全基线下的能力矩阵。
func CapabilitiesOf(role Role) Capabilities {
	switch role {
	case Claim:
		return Capabilities{ServeHTTP: true, ExposeClaimStub: true}
	case Callback:
		return Capabilities{ServeHTTP: true, ObserveEvents: true, AcceptSupplierCallback: true}
	case Control:
		return Capabilities{ServeHTTP: true, ObserveEvents: true, ManageContracts: true, ManagePurchases: true}
	case Channel:
		return Capabilities{ServeHTTP: true, ObserveEvents: true}
	case Fulfillment:
		return Capabilities{ServeHTTP: true, ObserveEvents: true, ManageContracts: true, ManagePurchases: true}
	case Monolith:
		return Capabilities{ServeHTTP: true, ObserveEvents: true, AcceptSupplierCallback: true, ExposeClaimStub: true, ManageContracts: true, ManagePurchases: true}
	default:
		return Capabilities{}
	}
}
