// Package writegate 提供不可逆外部写的编译期默认关闭与运行时双重门禁。
package writegate

import (
	"errors"
	"sync"
)

// Action 标识一类不可逆或高风险外部写动作。
type Action string

const (
	// ActionPurchase 表示向上游供应商下单或支付。
	ActionPurchase Action = "purchase"
	// ActionRefund 表示发起退款或售后资金回退。
	ActionRefund Action = "refund"
	// ActionMessageSend 表示向闲鱼等渠道发送站内消息。
	ActionMessageSend Action = "message_send"
	// ActionClaimReveal 表示向买家揭示完整卡密或敏感交付内容。
	ActionClaimReveal Action = "claim_reveal"
	// ActionSupplierSideEffect 表示其它会改变供应商侧状态的写操作。
	ActionSupplierSideEffect Action = "supplier_side_effect"
)

// ErrDisabled 表示动作被编译默认或运行时门禁拒绝，调用方必须停止执行。
var ErrDisabled = errors.New("外部写执行器已关闭")

// compileTimeDefaults 是 S0 的编译期默认：全部不可逆外部写关闭，只能显式运行时打开。
var compileTimeDefaults = map[Action]bool{
	ActionPurchase:           false,
	ActionRefund:             false,
	ActionMessageSend:        false,
	ActionClaimReveal:        false,
	ActionSupplierSideEffect: false,
}

// Gate 同时检查编译默认与运行时开关，任一关闭即拒绝。
type Gate struct {
	// mu 保护 runtimeEnabled 的并发读写。
	mu sync.RWMutex
	// runtimeEnabled 保存运营者显式打开的动作；缺省为 false。
	runtimeEnabled map[Action]bool
}

// New 构造默认全关的双重写门禁。
func New() *Gate {
	return &Gate{runtimeEnabled: map[Action]bool{}}
}

// Allow 在编译默认与运行时开关同时为真时才放行；否则返回 ErrDisabled。
func (g *Gate) Allow(action Action) error {
	// compileOK 表示该动作在编译期默认是否允许。
	compileOK, known := compileTimeDefaults[action]
	if !known || !compileOK {
		// S0 故意让 compileTimeDefaults 全为 false，构成第一重关闭。
		return ErrDisabled
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g == nil || !g.runtimeEnabled[action] {
		return ErrDisabled
	}
	return nil
}

// SetRuntime 设置运行时开关；即使设为 true，编译默认仍为 false 时 Allow 继续拒绝。
func (g *Gate) SetRuntime(action Action, enabled bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.runtimeEnabled == nil {
		g.runtimeEnabled = map[Action]bool{}
	}
	g.runtimeEnabled[action] = enabled
}

// RuntimeEnabled 返回运行时开关快照，供审计与健康检查展示，不代表实际可执行。
func (g *Gate) RuntimeEnabled(action Action) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.runtimeEnabled[action]
}

// Snapshot 返回全部已知动作的双重门禁状态，用于 /health 与负向测试。
func (g *Gate) Snapshot() map[Action]ActionStatus {
	// out 保存每个动作的编译默认、运行时开关与最终可否执行。
	out := make(map[Action]ActionStatus, len(compileTimeDefaults))
	g.mu.RLock()
	defer g.mu.RUnlock()
	// action、compileOK 遍历编译期登记的全部外部写动作。
	for action, compileOK := range compileTimeDefaults {
		// runtimeOK 是运营者显式打开状态。
		runtimeOK := g.runtimeEnabled[action]
		out[action] = ActionStatus{
			CompileDefault: compileOK,
			RuntimeEnabled: runtimeOK,
			Executable:     compileOK && runtimeOK,
		}
	}
	return out
}

// ActionStatus 描述单个外部写动作的双重门禁观测结果。
type ActionStatus struct {
	// CompileDefault 是编译期默认是否允许。
	CompileDefault bool `json:"compile_default"`
	// RuntimeEnabled 是运行时是否被显式打开。
	RuntimeEnabled bool `json:"runtime_enabled"`
	// Executable 仅当两重门禁都打开时为 true。
	Executable bool `json:"executable"`
}
