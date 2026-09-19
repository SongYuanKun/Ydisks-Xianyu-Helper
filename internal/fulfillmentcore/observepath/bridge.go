// Package observepath 将闲鱼系统事件桥接到履约观察收件箱（P0：只记不买）。
package observepath

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"xianyu-go/internal/automation"
	"xianyu-go/internal/fulfillmentcore/channelinbox"
	"xianyu-go/internal/fulfillmentcore/writegate"
)

// Bridge 负责系统事件观察入库，并暴露只读门禁/收件状态；不触发采购或发送。
type Bridge struct {
	inbox          *channelinbox.Service
	store          channelinbox.Store
	gate           *writegate.Gate
	skipAutomation bool
	logger         *slog.Logger
	now            func() time.Time
}

// Config 是 Bridge 构造参数。
type Config struct {
	// Inbox 是规范化事件收件服务。
	Inbox *channelinbox.Service
	// Store 提供列表与计数读取；可与 Inbox 共用同一底层仓储。
	Store channelinbox.Store
	// Gate 是外部写双重门禁；用于状态展示，观察路径本身不调用 Allow。
	Gate *writegate.Gate
	// SkipAutomation 为 true 时 Adapter 只观察、不转发自动化中心。
	SkipAutomation bool
	// Logger 是结构化日志器。
	Logger *slog.Logger
}

// NewBridge 构造观察桥；Inbox、Store、Gate 不可为空。
func NewBridge(cfg Config) (*Bridge, error) {
	if cfg.Inbox == nil {
		return nil, fmt.Errorf("观察桥 Inbox 不能为空")
	}
	if cfg.Store == nil {
		return nil, fmt.Errorf("观察桥 Store 不能为空")
	}
	if cfg.Gate == nil {
		return nil, fmt.Errorf("观察桥 writegate 不能为空")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Bridge{
		inbox:          cfg.Inbox,
		store:          cfg.Store,
		gate:           cfg.Gate,
		skipAutomation: cfg.SkipAutomation,
		logger:         cfg.Logger,
		now:            time.Now,
	}, nil
}

// SkipAutomation 告知 Adapter 是否跳过自动化执行（P0 只记不买/不发）。
func (b *Bridge) SkipAutomation() bool {
	return b != nil && b.skipAutomation
}

// ObserveSystemEvent 将自动化 Task 规范化后写入观察收件箱；重复只累加观测次数。
func (b *Bridge) ObserveSystemEvent(ctx context.Context, task automation.Task) error {
	if b == nil {
		return nil
	}
	// event、buildErr 是规范化事件及其构造错误。
	event, buildErr := EventFromTask(task, b.now())
	if buildErr != nil {
		return buildErr
	}
	// record、ingestErr 是收件结果。
	record, ingestErr := b.inbox.Ingest(ctx, event)
	if ingestErr != nil {
		return ingestErr
	}
	b.logger.Info("履约观察事件已入库",
		"event_id", record.Event.EventID,
		"source", string(record.Event.Source),
		"account", record.Event.AccountID,
		"order_id", record.Event.XianyuOrderID,
		"trigger", task.TriggerType,
		"inserted", record.Inserted,
		"observe_count", record.ObserveCount,
		"skip_automation", b.skipAutomation,
	)
	return nil
}

// Status 返回 P0 观察健康快照：门禁全部不可执行 + 收件计数。
func (b *Bridge) Status(ctx context.Context) (Status, error) {
	if b == nil {
		return Status{}, fmt.Errorf("观察桥未初始化")
	}
	// total、countErr 是收件箱事件总数。
	total, countErr := channelinbox.Count(ctx, b.store)
	if countErr != nil {
		return Status{}, countErr
	}
	// gateSnap 是外部写双重门禁快照。
	gateSnap := b.gate.Snapshot()
	// executable 统计仍可执行的外部写；P0 期望为 0。
	executable := 0
	for _, status := range gateSnap {
		if status.Executable {
			executable++
		}
	}
	return Status{
		ObserveOnly:             true,
		SkipAutomation:          b.skipAutomation,
		InboxEventCount:         total,
		ExternalWriteExecutable: executable,
		WriteGate:               gateSnap,
	}, nil
}

// IngestManual 供管理端注入观察事件，用于去重验证；仍不触发采购。
func (b *Bridge) IngestManual(ctx context.Context, event channelinbox.Event) (channelinbox.Record, error) {
	if b == nil {
		return channelinbox.Record{}, fmt.Errorf("观察桥未初始化")
	}
	if strings.TrimSpace(string(event.Source)) == "" {
		event.Source = channelinbox.SourceManual
	}
	return b.inbox.Ingest(ctx, event)
}

// GetEvent 按去重键读取观察记录。
func (b *Bridge) GetEvent(ctx context.Context, eventID string, source channelinbox.Source) (channelinbox.Record, error) {
	if b == nil {
		return channelinbox.Record{}, fmt.Errorf("观察桥未初始化")
	}
	return b.store.Get(ctx, eventID, source)
}

// ListRecent 返回最近观察事件。
func (b *Bridge) ListRecent(ctx context.Context, limit int) ([]channelinbox.Record, error) {
	if b == nil {
		return nil, fmt.Errorf("观察桥未初始化")
	}
	return channelinbox.ListRecent(ctx, b.store, limit)
}

// Status 是观察桥对外健康快照。
type Status struct {
	ObserveOnly             bool                                        `json:"observe_only"`
	SkipAutomation          bool                                        `json:"skip_automation"`
	InboxEventCount         int64                                       `json:"inbox_event_count"`
	ExternalWriteExecutable int                                         `json:"external_write_executable"`
	WriteGate               map[writegate.Action]writegate.ActionStatus `json:"write_gate"`
}

// EventFromTask 把自动化 Task 转为观察事件；禁止携带 Cookie 明文。
func EventFromTask(task automation.Task, now time.Time) (channelinbox.Event, error) {
	// eventID 优先使用平台 updateKey，否则用 trigger:order 组合键。
	eventID := strings.TrimSpace(task.UpdateKey)
	if eventID == "" && strings.TrimSpace(task.OrderID) != "" {
		eventID = strings.TrimSpace(task.TriggerType) + ":" + strings.TrimSpace(task.OrderID)
	}
	if eventID == "" && strings.TrimSpace(task.TriggerType) != "" && strings.TrimSpace(task.AccountID) != "" {
		eventID = strings.TrimSpace(task.TriggerType) + ":" + strings.TrimSpace(task.AccountID)
	}
	if eventID == "" {
		return channelinbox.Event{}, fmt.Errorf("%w: 无法构造 event_id", channelinbox.ErrInvalidEvent)
	}
	// qty 是解析后的数量；非法文本记 0。
	qty := 0
	if n, err := strconv.Atoi(strings.TrimSpace(task.Quantity)); err == nil {
		qty = n
	}
	return channelinbox.Event{
		EventID:       eventID,
		Source:        mapTaskSource(task.Source),
		AccountID:     strings.TrimSpace(task.AccountID),
		XianyuOrderID: strings.TrimSpace(task.OrderID),
		ItemID:        strings.TrimSpace(task.ItemID),
		BuyerID:       strings.TrimSpace(task.BuyerID),
		Status:        firstNonEmpty(strings.TrimSpace(task.OrderStatus), strings.TrimSpace(task.TriggerType)),
		Quantity:      qty,
		Amount:        strings.TrimSpace(task.Amount),
		OccurredAt:    now.UTC(),
		ObservedAt:    now.UTC(),
		RawRef:        fmt.Sprintf("%s:%s", mapTaskSource(task.Source), strings.TrimSpace(task.TriggerType)),
	}, nil
}

// mapTaskSource 将自动化来源映射为收件箱 Source。
func mapTaskSource(source string) channelinbox.Source {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "ws", "websocket", "":
		return channelinbox.SourceWebSocket
	case "scheduler", "order_sync", "api":
		return channelinbox.SourceOrderSync
	case "rpa":
		return channelinbox.SourceRPA
	case "manual":
		return channelinbox.SourceManual
	default:
		return channelinbox.SourceWebSocket
	}
}

// firstNonEmpty 返回第一个非空字符串。
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// EnvSkipAutomation 读取 XIANYU_P0_OBSERVE_ONLY，默认 false。
func EnvSkipAutomation() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("XIANYU_P0_OBSERVE_ONLY"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
