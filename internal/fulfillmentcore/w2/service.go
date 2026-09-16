// Package w2 实现采购执行控制：可信付款、预留、单执行权、未知只查单与供应商 inbox。
package w2

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"xianyu-go/internal/fulfillmentcore/writegate"
)

var (
	// ErrInvalidInput 表示必填字段缺失或取值非法。
	ErrInvalidInput = errors.New("W2 输入不合法")
	// ErrPaymentUntrusted 表示付款证据来源或状态不可信，禁止采购侧动作。
	ErrPaymentUntrusted = errors.New("付款事实不可信")
	// ErrPaymentNotFound 表示订单尚无已核验付款证据。
	ErrPaymentNotFound = errors.New("付款证据不存在")
	// ErrOrderNotFound 表示业务订单不存在。
	ErrOrderNotFound = errors.New("业务订单不存在")
	// ErrReservationNotFound 表示预留不存在。
	ErrReservationNotFound = errors.New("预留不存在")
	// ErrReservationInactive 表示预留未处于占用态。
	ErrReservationInactive = errors.New("预留未占用")
	// ErrLeaseHeld 表示单元已有活动执行权。
	ErrLeaseHeld = errors.New("执行权已被占用")
	// ErrLeaseNotFound 表示执行权不存在。
	ErrLeaseNotFound = errors.New("执行权不存在")
	// ErrLeaseInactive 表示执行权不是活动态或 fencing 不匹配。
	ErrLeaseInactive = errors.New("执行权无效")
	// ErrAttemptNotFound 表示采购尝试不存在。
	ErrAttemptNotFound = errors.New("采购尝试不存在")
	// ErrUnknownMustVerify 表示结果未知时禁止再次外呼，只能查原单。
	ErrUnknownMustVerify = errors.New("采购结果未知，只允许查原单")
	// ErrExternalWriteDisabled 表示双重写门禁拒绝外呼。
	ErrExternalWriteDisabled = errors.New("外部写已关闭")
	// ErrSupplierEventInvalid 表示供应商 inbox 事件不合法。
	ErrSupplierEventInvalid = errors.New("供应商事件不合法")
)

// TrustedPaymentSources 列出可构成付款事实的受信来源；聊天/人工不得单独构造付款。
var TrustedPaymentSources = map[string]bool{
	"order_sync": true,
	"websocket":  true,
	"rpa":        true,
}

// PaymentEvidence 是核验后的付款事实快照。
type PaymentEvidence struct {
	EvidenceID    string    `json:"evidence_id"`
	XianyuOrderID string    `json:"xianyu_order_id"`
	Source        string    `json:"source"`
	Amount        string    `json:"amount"`
	Status        string    `json:"status"`
	Trusted       bool      `json:"trusted"`
	ObservedAt    time.Time `json:"observed_at"`
}

// BusinessOrder 是由可信付款派生的业务订单；同一闲鱼订单只允许一条。
type BusinessOrder struct {
	OrderID       string    `json:"order_id"`
	XianyuOrderID string    `json:"xianyu_order_id"`
	UnitID        string    `json:"unit_id"`
	Amount        string    `json:"amount"`
	CreatedAt     time.Time `json:"created_at"`
}

// ReservationState 表示资金/库存预留状态。
type ReservationState string

const (
	// ReservationHeld 表示预留占用中。
	ReservationHeld ReservationState = "held"
	// ReservationReleased 表示已释放。
	ReservationReleased ReservationState = "released"
	// ReservationConsumed 表示已消耗于采购尝试。
	ReservationConsumed ReservationState = "consumed"
)

// Reservation 是单元级资源预留。
type Reservation struct {
	ReservationID string           `json:"reservation_id"`
	UnitID        string           `json:"unit_id"`
	Amount        string           `json:"amount"`
	State         ReservationState `json:"state"`
	CreatedAt     time.Time        `json:"created_at"`
	UpdatedAt     time.Time        `json:"updated_at"`
}

// LeaseState 表示执行权状态。
type LeaseState string

const (
	// LeaseActive 表示活动执行权。
	LeaseActive LeaseState = "active"
	// LeaseRevoked 表示已撤销。
	LeaseRevoked LeaseState = "revoked"
)

// ActionLease 是单元级唯一活动执行权，带 generation fencing。
type ActionLease struct {
	LeaseID    string     `json:"lease_id"`
	UnitID     string     `json:"unit_id"`
	Generation int64      `json:"generation"`
	Holder     string     `json:"holder"`
	State      LeaseState `json:"state"`
	ClaimedAt  time.Time  `json:"claimed_at"`
}

// AttemptState 表示采购尝试相对供应商的派发边界。
type AttemptState string

const (
	// AttemptNotSent 表示尚未外呼。
	AttemptNotSent AttemptState = "not_sent"
	// AttemptMaybeSent 表示可能已发（崩溃窗口）。
	AttemptMaybeSent AttemptState = "maybe_sent"
	// AttemptAccepted 表示供应商明确受理。
	AttemptAccepted AttemptState = "accepted"
	// AttemptRejected 表示供应商明确拒绝。
	AttemptRejected AttemptState = "rejected"
	// AttemptUnknown 表示结果不确定，只能查原单。
	AttemptUnknown AttemptState = "unknown"
)

// PurchaseAttempt 是一次采购尝试；未知态禁止再开新尝试。
type PurchaseAttempt struct {
	AttemptID  string       `json:"attempt_id"`
	UnitID     string       `json:"unit_id"`
	LeaseID    string       `json:"lease_id"`
	Generation int64        `json:"generation"`
	State      AttemptState `json:"state"`
	RemoteRef  string       `json:"remote_ref,omitempty"`
	CreatedAt  time.Time    `json:"created_at"`
	UpdatedAt  time.Time    `json:"updated_at"`
}

// SupplierEvent 是供应商回调 inbox 中的不可信原文引用。
type SupplierEvent struct {
	EventID   string    `json:"event_id"`
	Supplier  string    `json:"supplier"`
	RawRef    string    `json:"raw_ref"`
	CreatedAt time.Time `json:"created_at"`
	SeenCount int64     `json:"seen_count"`
}

// PurchaseFact 是采购侧正交事实摘要（不覆盖交付/渠道/账务）。
type PurchaseFact struct {
	UnitID       string       `json:"unit_id"`
	AttemptID    string       `json:"attempt_id"`
	State        AttemptState `json:"state"`
	HandlingMode string       `json:"handling_mode"`
	UpdatedAt    time.Time    `json:"updated_at"`
}

// Store 定义 W2 持久化端口。
type Store interface {
	SavePaymentEvidence(ctx context.Context, evidence PaymentEvidence) error
	GetTrustedPayment(ctx context.Context, xianyuOrderID string) (PaymentEvidence, error)
	InsertBusinessOrder(ctx context.Context, order BusinessOrder) error
	GetBusinessOrderByXianyu(ctx context.Context, xianyuOrderID string) (BusinessOrder, error)
	GetBusinessOrderByUnit(ctx context.Context, unitID string) (BusinessOrder, error)
	SaveReservation(ctx context.Context, reservation Reservation) error
	GetActiveReservation(ctx context.Context, unitID string) (Reservation, error)
	GetActiveLease(ctx context.Context, unitID string) (ActionLease, error)
	SaveLease(ctx context.Context, lease ActionLease) error
	SaveAttempt(ctx context.Context, attempt PurchaseAttempt) error
	GetAttempt(ctx context.Context, attemptID string) (PurchaseAttempt, error)
	GetOpenAttemptForUnit(ctx context.Context, unitID string) (PurchaseAttempt, error)
	SaveSupplierEvent(ctx context.Context, event SupplierEvent) (SupplierEvent, error)
	SavePurchaseFact(ctx context.Context, fact PurchaseFact) error
	GetPurchaseFact(ctx context.Context, unitID string) (PurchaseFact, error)
}

// Service 编排 W2 采购控制规则；默认依赖写门禁拒绝真实外呼。
type Service struct {
	store Store
	gate  *writegate.Gate
	now   func() time.Time
	newID func(prefix string) string
}

// NewService 构造 W2 服务；store 与 gate 不可为空。
func NewService(store Store, gate *writegate.Gate) (*Service, error) {
	if store == nil {
		return nil, errors.New("W2 store 不能为空")
	}
	if gate == nil {
		return nil, errors.New("W2 writegate 不能为空")
	}
	return &Service{
		store: store,
		gate:  gate,
		now:   time.Now,
		newID: func(prefix string) string {
			return fmt.Sprintf("%s-%d", prefix, time.Now().UTC().UnixNano())
		},
	}, nil
}

// VerifyOrderFact 核验付款事实；仅受信来源且状态为 paid 时可信任，并确保业务订单唯一。
func (s *Service) VerifyOrderFact(ctx context.Context, xianyuOrderID, source, amount, status string, observedAt time.Time) (PaymentEvidence, BusinessOrder, error) {
	xianyuOrderID = strings.TrimSpace(xianyuOrderID)
	source = strings.ToLower(strings.TrimSpace(source))
	status = strings.ToLower(strings.TrimSpace(status))
	amount = strings.TrimSpace(amount)
	if xianyuOrderID == "" || source == "" || amount == "" || status == "" {
		return PaymentEvidence{}, BusinessOrder{}, fmt.Errorf("%w: 付款核验字段不能为空", ErrInvalidInput)
	}
	if !TrustedPaymentSources[source] || status != "paid" {
		return PaymentEvidence{}, BusinessOrder{}, ErrPaymentUntrusted
	}
	if observedAt.IsZero() {
		observedAt = s.now().UTC()
	} else {
		observedAt = observedAt.UTC()
	}
	// evidence 是核验通过的付款快照。
	evidence := PaymentEvidence{
		EvidenceID:    s.newID("pay"),
		XianyuOrderID: xianyuOrderID,
		Source:        source,
		Amount:        amount,
		Status:        status,
		Trusted:       true,
		ObservedAt:    observedAt,
	}
	// err 是当前操作返回的错误。
	if err := s.store.SavePaymentEvidence(ctx, evidence); err != nil {
		return PaymentEvidence{}, BusinessOrder{}, err
	}
	// existing、existingErr 用于保证同一闲鱼订单只生成一个业务订单。
	existing, existingErr := s.store.GetBusinessOrderByXianyu(ctx, xianyuOrderID)
	if existingErr == nil {
		return evidence, existing, nil
	}
	if !errors.Is(existingErr, ErrOrderNotFound) {
		return PaymentEvidence{}, BusinessOrder{}, existingErr
	}
	// now 是业务订单创建时间。
	now := s.now().UTC()
	// order 是由付款派生的业务订单与单元。
	order := BusinessOrder{
		OrderID:       s.newID("bo"),
		XianyuOrderID: xianyuOrderID,
		UnitID:        s.newID("unit"),
		Amount:        amount,
		CreatedAt:     now,
	}
	// err 是当前操作返回的错误。
	if err := s.store.InsertBusinessOrder(ctx, order); err != nil {
		return PaymentEvidence{}, BusinessOrder{}, err
	}
	return evidence, order, nil
}

// ReserveResource 在已核验付款的单元上占用资源预留。
func (s *Service) ReserveResource(ctx context.Context, unitID, amount string) (Reservation, error) {
	unitID = strings.TrimSpace(unitID)
	amount = strings.TrimSpace(amount)
	if unitID == "" || amount == "" {
		return Reservation{}, fmt.Errorf("%w: unit_id/amount 不能为空", ErrInvalidInput)
	}
	// order、err 用于确认单元归属业务订单。
	order, err := s.store.GetBusinessOrderByUnit(ctx, unitID)
	if err != nil {
		return Reservation{}, err
	}
	// err 是当前操作返回的错误。
	if _, err := s.store.GetTrustedPayment(ctx, order.XianyuOrderID); err != nil {
		return Reservation{}, err
	}
	// existing、existErr 用于避免重复占用。
	existing, existErr := s.store.GetActiveReservation(ctx, unitID)
	if existErr == nil {
		return existing, nil
	}
	if !errors.Is(existErr, ErrReservationNotFound) {
		return Reservation{}, existErr
	}
	// now 是预留时间戳。
	now := s.now().UTC()
	// reservation 是新占用记录。
	reservation := Reservation{
		ReservationID: s.newID("rsv"),
		UnitID:        unitID,
		Amount:        amount,
		State:         ReservationHeld,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	// err 是当前操作返回的错误。
	if err := s.store.SaveReservation(ctx, reservation); err != nil {
		return Reservation{}, err
	}
	return reservation, nil
}

// ClaimActionLease 为单元申请唯一活动执行权；已有活动权时拒绝。
func (s *Service) ClaimActionLease(ctx context.Context, unitID, holder string) (ActionLease, error) {
	unitID = strings.TrimSpace(unitID)
	holder = strings.TrimSpace(holder)
	if unitID == "" || holder == "" {
		return ActionLease{}, fmt.Errorf("%w: unit_id/holder 不能为空", ErrInvalidInput)
	}
	// err 是当前操作返回的错误。
	if _, err := s.store.GetBusinessOrderByUnit(ctx, unitID); err != nil {
		return ActionLease{}, err
	}
	// existing、existErr 检查是否已有活动执行权。
	existing, existErr := s.store.GetActiveLease(ctx, unitID)
	if existErr == nil {
		return ActionLease{}, fmt.Errorf("%w: holder=%s generation=%d", ErrLeaseHeld, existing.Holder, existing.Generation)
	}
	if !errors.Is(existErr, ErrLeaseNotFound) {
		return ActionLease{}, existErr
	}
	// lease 是新的 fencing 执行权。
	lease := ActionLease{
		LeaseID:    s.newID("lease"),
		UnitID:     unitID,
		Generation: s.now().UTC().UnixNano(),
		Holder:     holder,
		State:      LeaseActive,
		ClaimedAt:  s.now().UTC(),
	}
	// err 是当前操作返回的错误。
	if err := s.store.SaveLease(ctx, lease); err != nil {
		return ActionLease{}, err
	}
	return lease, nil
}

// ExecutePurchase 在可信付款、占用预留与匹配执行权齐备时尝试采购；写门禁关闭则不得外呼。
func (s *Service) ExecutePurchase(ctx context.Context, unitID, leaseID string, generation int64) (PurchaseAttempt, error) {
	unitID = strings.TrimSpace(unitID)
	leaseID = strings.TrimSpace(leaseID)
	if unitID == "" || leaseID == "" || generation <= 0 {
		return PurchaseAttempt{}, fmt.Errorf("%w: unit_id/lease_id/generation 不能为空", ErrInvalidInput)
	}
	// order、err 校验单元。
	order, err := s.store.GetBusinessOrderByUnit(ctx, unitID)
	if err != nil {
		return PurchaseAttempt{}, err
	}
	// err 是当前操作返回的错误。
	if _, err := s.store.GetTrustedPayment(ctx, order.XianyuOrderID); err != nil {
		return PurchaseAttempt{}, err
	}
	// reservation、err 要求预留占用中。
	reservation, err := s.store.GetActiveReservation(ctx, unitID)
	if err != nil {
		return PurchaseAttempt{}, err
	}
	if reservation.State != ReservationHeld {
		return PurchaseAttempt{}, ErrReservationInactive
	}
	// lease、err 要求活动执行权与 fencing 匹配。
	lease, err := s.store.GetActiveLease(ctx, unitID)
	if err != nil {
		return PurchaseAttempt{}, err
	}
	if lease.LeaseID != leaseID || lease.Generation != generation || lease.State != LeaseActive {
		return PurchaseAttempt{}, ErrLeaseInactive
	}
	// open、openErr 检查是否已有未知/可能已发尝试。
	open, openErr := s.store.GetOpenAttemptForUnit(ctx, unitID)
	if openErr == nil {
		if open.State == AttemptMaybeSent || open.State == AttemptUnknown {
			return open, ErrUnknownMustVerify
		}
		if open.State == AttemptNotSent {
			return open, nil
		}
	} else if !errors.Is(openErr, ErrAttemptNotFound) {
		return PurchaseAttempt{}, openErr
	}
	// now 是尝试创建时间。
	now := s.now().UTC()
	// attempt 先以 not_sent 落盘，只有门禁放行才进入 maybe_sent。
	attempt := PurchaseAttempt{
		AttemptID:  s.newID("att"),
		UnitID:     unitID,
		LeaseID:    leaseID,
		Generation: generation,
		State:      AttemptNotSent,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	// err 是当前操作返回的错误。
	if err := s.store.SaveAttempt(ctx, attempt); err != nil {
		return PurchaseAttempt{}, err
	}
	// err 是写门禁检查结果；S2 编译默认关闭采购。
	if err := s.gate.Allow(writegate.ActionPurchase); err != nil {
		return attempt, ErrExternalWriteDisabled
	}
	// 门禁意外打开时仍只标记 maybe_sent，不在此包内真实外呼供应商。
	attempt.State = AttemptMaybeSent
	attempt.RemoteRef = "local-pending:" + attempt.AttemptID
	attempt.UpdatedAt = s.now().UTC()
	// err 是当前操作返回的错误。
	if err := s.store.SaveAttempt(ctx, attempt); err != nil {
		return PurchaseAttempt{}, err
	}
	// fact 记录采购侧正交事实。
	fact := PurchaseFact{
		UnitID:       unitID,
		AttemptID:    attempt.AttemptID,
		State:        attempt.State,
		HandlingMode: "auto",
		UpdatedAt:    attempt.UpdatedAt,
	}
	// err 是当前操作返回的错误。
	if err := s.store.SavePurchaseFact(ctx, fact); err != nil {
		return PurchaseAttempt{}, err
	}
	return attempt, nil
}

// MarkAttemptUnknown 将可能已发尝试标记为未知，强制后续只查原单。
func (s *Service) MarkAttemptUnknown(ctx context.Context, attemptID string) (PurchaseAttempt, error) {
	attemptID = strings.TrimSpace(attemptID)
	if attemptID == "" {
		return PurchaseAttempt{}, fmt.Errorf("%w: attempt_id 不能为空", ErrInvalidInput)
	}
	// attempt、err 是待更新尝试。
	attempt, err := s.store.GetAttempt(ctx, attemptID)
	if err != nil {
		return PurchaseAttempt{}, err
	}
	if attempt.State != AttemptMaybeSent && attempt.State != AttemptUnknown {
		return PurchaseAttempt{}, fmt.Errorf("%w: 仅 maybe_sent/unknown 可标为未知", ErrInvalidInput)
	}
	attempt.State = AttemptUnknown
	attempt.UpdatedAt = s.now().UTC()
	// err 是当前操作返回的错误。
	if err := s.store.SaveAttempt(ctx, attempt); err != nil {
		return PurchaseAttempt{}, err
	}
	// err 是当前操作返回的错误。
	if err := s.store.SavePurchaseFact(ctx, PurchaseFact{
		UnitID:       attempt.UnitID,
		AttemptID:    attempt.AttemptID,
		State:        AttemptUnknown,
		HandlingMode: "verify_only",
		UpdatedAt:    attempt.UpdatedAt,
	}); err != nil {
		return PurchaseAttempt{}, err
	}
	return attempt, nil
}

// VerifyOriginalPurchase 对未知/可能已发尝试只查原单，不创建新采购尝试。
func (s *Service) VerifyOriginalPurchase(ctx context.Context, attemptID, remoteStatus string) (PurchaseAttempt, error) {
	attemptID = strings.TrimSpace(attemptID)
	remoteStatus = strings.ToLower(strings.TrimSpace(remoteStatus))
	if attemptID == "" || remoteStatus == "" {
		return PurchaseAttempt{}, fmt.Errorf("%w: attempt_id/remote_status 不能为空", ErrInvalidInput)
	}
	// attempt、err 是原尝试。
	attempt, err := s.store.GetAttempt(ctx, attemptID)
	if err != nil {
		return PurchaseAttempt{}, err
	}
	if attempt.State != AttemptMaybeSent && attempt.State != AttemptUnknown {
		return PurchaseAttempt{}, fmt.Errorf("%w: 仅未知或可能已发可查原单", ErrInvalidInput)
	}
	switch remoteStatus {
	case "accepted", "success", "paid":
		attempt.State = AttemptAccepted
	case "rejected", "failed", "cancelled":
		attempt.State = AttemptRejected
	default:
		attempt.State = AttemptUnknown
	}
	attempt.UpdatedAt = s.now().UTC()
	// err 是当前操作返回的错误。
	if err := s.store.SaveAttempt(ctx, attempt); err != nil {
		return PurchaseAttempt{}, err
	}
	// mode 是处理模式；未知继续只查。
	mode := "auto"
	if attempt.State == AttemptUnknown {
		mode = "verify_only"
	}
	// err 是当前操作返回的错误。
	if err := s.store.SavePurchaseFact(ctx, PurchaseFact{
		UnitID:       attempt.UnitID,
		AttemptID:    attempt.AttemptID,
		State:        attempt.State,
		HandlingMode: mode,
		UpdatedAt:    attempt.UpdatedAt,
	}); err != nil {
		return PurchaseAttempt{}, err
	}
	return attempt, nil
}

// IngestSupplierEvent 将供应商回调写入 inbox；重复事件只累加计数，不触发采购。
func (s *Service) IngestSupplierEvent(ctx context.Context, supplier, eventID, rawRef string) (SupplierEvent, error) {
	supplier = strings.TrimSpace(supplier)
	eventID = strings.TrimSpace(eventID)
	rawRef = strings.TrimSpace(rawRef)
	if supplier == "" || eventID == "" {
		return SupplierEvent{}, fmt.Errorf("%w: supplier/event_id 不能为空", ErrSupplierEventInvalid)
	}
	return s.store.SaveSupplierEvent(ctx, SupplierEvent{
		EventID:   eventID,
		Supplier:  supplier,
		RawRef:    rawRef,
		CreatedAt: s.now().UTC(),
		SeenCount: 1,
	})
}
