// Package channelinbox 提供 observe-only 规范化渠道事件收件、去重与审计。
package channelinbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Source 标识规范化事件的来源通道。
type Source string

const (
	// SourceWebSocket 表示闲鱼 WebSocket 推送。
	SourceWebSocket Source = "websocket"
	// SourceOrderSync 表示订单同步或导入。
	SourceOrderSync Source = "order_sync"
	// SourceRPA 表示浏览器核对或补偿。
	SourceRPA Source = "rpa"
	// SourceManual 表示人工录入。
	SourceManual Source = "manual"
	// SourceSupplierCallback 表示供应商回调收件（仍视为不可信原文）。
	SourceSupplierCallback Source = "supplier_callback"
)

// Event 是进入履约核心前的规范化渠道事件；不得携带明文卡密或完整 Cookie。
type Event struct {
	// EventID 是来源侧稳定去重键，与 Source 组成唯一约束。
	EventID string `json:"event_id"`
	// Source 是事件来源通道。
	Source Source `json:"source"`
	// AccountID 是本地账号标识，可为空（例如纯供应商回调）。
	AccountID string `json:"account_id,omitempty"`
	// XianyuOrderID 是平台订单号，多来源去重与后续履约挂靠使用。
	XianyuOrderID string `json:"xianyu_order_id,omitempty"`
	// ItemID 是平台商品标识。
	ItemID string `json:"item_id,omitempty"`
	// BuyerID 是平台买家标识。
	BuyerID string `json:"buyer_id,omitempty"`
	// Status 是观察到的订单或会话状态摘要，取值由上游归一。
	Status string `json:"status,omitempty"`
	// Quantity 是数量；未知时为 0。
	Quantity int `json:"quantity,omitempty"`
	// Amount 是金额字符串，保留原始小数文本避免浮点误差。
	Amount string `json:"amount,omitempty"`
	// OccurredAt 是事件在平台侧发生时间。
	OccurredAt time.Time `json:"occurred_at"`
	// ObservedAt 是本系统观测到该事件的时间。
	ObservedAt time.Time `json:"observed_at"`
	// RawRef 是脱敏后的证据引用，禁止写入完整敏感原文。
	RawRef string `json:"raw_ref,omitempty"`
}

// Record 是持久化后的收件记录，含审计字段。
type Record struct {
	// Event 是规范化事件本体。
	Event Event `json:"event"`
	// Inserted 为 true 表示本次新建；false 表示命中去重。
	Inserted bool `json:"inserted"`
	// FirstSeenAt 是该去重键首次入库时间。
	FirstSeenAt time.Time `json:"first_seen_at"`
	// LastSeenAt 是该去重键最近一次观测时间。
	LastSeenAt time.Time `json:"last_seen_at"`
	// ObserveCount 是同一去重键被观测到的累计次数。
	ObserveCount int64 `json:"observe_count"`
}

// Store 定义收件箱持久化端口；实现必须保证 (event_id, source) 唯一。
type Store interface {
	// UpsertObserve 以 observe-only 方式写入或更新观测计数，不得触发采购或发送。
	UpsertObserve(ctx context.Context, event Event) (Record, error)
	// Get 按去重键读取已有记录；不存在时返回 ErrNotFound。
	Get(ctx context.Context, eventID string, source Source) (Record, error)
	// ListRecent 按最近观测时间倒序返回记录；limit<=0 时使用默认上限。
	ListRecent(ctx context.Context, limit int) ([]Record, error)
	// Count 返回收件箱事件总数。
	Count(ctx context.Context) (int64, error)
}

// Count 是 Store.Count 的包级便捷封装。
func Count(ctx context.Context, store Store) (int64, error) {
	if store == nil {
		return 0, errors.New("收件箱 store 不能为空")
	}
	return store.Count(ctx)
}

// ListRecent 是 Store.ListRecent 的包级便捷封装。
func ListRecent(ctx context.Context, store Store, limit int) ([]Record, error) {
	if store == nil {
		return nil, errors.New("收件箱 store 不能为空")
	}
	return store.ListRecent(ctx, limit)
}

// ErrNotFound 表示收件箱中不存在对应去重键。
var ErrNotFound = errors.New("渠道事件不存在")

// ErrInvalidEvent 表示事件缺少强制字段或取值非法。
var ErrInvalidEvent = errors.New("渠道事件不合法")

// Service 封装 observe-only 收件业务规则与审计语义。
type Service struct {
	// store 负责唯一约束与观测计数持久化。
	store Store
	// now 返回当前时间，测试可注入。
	now func() time.Time
}

// NewService 构造收件服务；store 不可为空。
func NewService(store Store) (*Service, error) {
	if store == nil {
		return nil, errors.New("channelinbox store 不能为空")
	}
	return &Service{store: store, now: time.Now}, nil
}

// Ingest 校验并持久化规范化事件；重复事件只增加观测计数，不改变业务事实。
func (s *Service) Ingest(ctx context.Context, event Event) (Record, error) {
	// err 表示规范化事件字段校验失败。
	if err := validateEvent(event); err != nil {
		return Record{}, err
	}
	if event.ObservedAt.IsZero() {
		event.ObservedAt = s.now().UTC()
	} else {
		event.ObservedAt = event.ObservedAt.UTC()
	}
	if !event.OccurredAt.IsZero() {
		event.OccurredAt = event.OccurredAt.UTC()
	}
	return s.store.UpsertObserve(ctx, event)
}

// validateEvent 检查强制去重键与来源取值。
func validateEvent(event Event) error {
	if strings.TrimSpace(event.EventID) == "" {
		return fmt.Errorf("%w: event_id 不能为空", ErrInvalidEvent)
	}
	switch event.Source {
	case SourceWebSocket, SourceOrderSync, SourceRPA, SourceManual, SourceSupplierCallback:
	default:
		return fmt.Errorf("%w: 不支持的 source %q", ErrInvalidEvent, event.Source)
	}
	return nil
}
