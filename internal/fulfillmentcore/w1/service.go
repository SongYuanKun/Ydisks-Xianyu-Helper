// Package w1 实现经营合同工作包的最小领域能力：策略、订单身份与不可变履约计划。
package w1

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	// ErrInvalidInput 表示必填字段缺失或取值非法。
	ErrInvalidInput = errors.New("W1 输入不合法")
	// ErrPolicyInactive 表示没有生效经营策略，禁止提出履约计划。
	ErrPolicyInactive = errors.New("经营策略未生效")
	// ErrOrdersStopped 表示已停接新单。
	ErrOrdersStopped = errors.New("已停止接收新订单")
	// ErrDuplicateOrder 表示 xianyu_order_id 已登记。
	ErrDuplicateOrder = errors.New("闲鱼订单身份已存在")
	// ErrOrderNotFound 表示计划引用的订单身份不存在。
	ErrOrderNotFound = errors.New("订单身份不存在")
	// ErrPlanNotFound 表示履约计划或版本不存在。
	ErrPlanNotFound = errors.New("履约计划不存在")
	// ErrPlanNotApprovable 表示计划状态不允许批准。
	ErrPlanNotApprovable = errors.New("履约计划不可批准")
	// ErrApprovalNotFound 表示批准记录不存在。
	ErrApprovalNotFound = errors.New("批准记录不存在")
)

// OperatingPolicy 是当前经营边界快照。
type OperatingPolicy struct {
	// PolicyID 是策略版本标识。
	PolicyID string `json:"policy_id"`
	// Active 表示策略是否生效。
	Active bool `json:"active"`
	// DailyOrderLimit 是日接单上限；0 表示未配置上限（S1 仍要求 Active）。
	DailyOrderLimit int `json:"daily_order_limit"`
	// MaxOpenManualTasks 是人工待办积压上限。
	MaxOpenManualTasks int `json:"max_open_manual_tasks"`
	// StopNewOrders 为 true 时禁止登记新订单与提出新计划。
	StopNewOrders bool `json:"stop_new_orders"`
	// StopReason 记录停单原因，供审计展示。
	StopReason string `json:"stop_reason"`
	// ActivatedAt 是策略激活时间。
	ActivatedAt time.Time `json:"activated_at"`
	// UpdatedAt 是最近更新时间。
	UpdatedAt time.Time `json:"updated_at"`
}

// OrderIdentity 是渠道订单的稳定业务身份，同一 xianyu_order_id 只能登记一次。
type OrderIdentity struct {
	// XianyuOrderID 是平台订单号，全局唯一。
	XianyuOrderID string `json:"xianyu_order_id"`
	// AccountID 是本地卖家账号标识。
	AccountID string `json:"account_id"`
	// ItemID 是平台商品标识。
	ItemID string `json:"item_id"`
	// BuyerID 是平台买家标识。
	BuyerID string `json:"buyer_id"`
	// Quantity 是订单数量。
	Quantity int `json:"quantity"`
	// Amount 是成交金额文本。
	Amount string `json:"amount"`
	// Status 是登记时观察到的状态摘要。
	Status string `json:"status"`
	// CreatedAt 是首次登记时间。
	CreatedAt time.Time `json:"created_at"`
}

// PlanState 表示履约计划版本状态。
type PlanState string

const (
	// PlanProposed 表示已提出、待批准。
	PlanProposed PlanState = "proposed"
	// PlanApproved 表示已批准但尚未消费执行权（S1 不消费、不采购）。
	PlanApproved PlanState = "approved"
	// PlanInvalidated 表示被更新计划替代或因停单/策略变化失效。
	PlanInvalidated PlanState = "invalidated"
)

// FulfillmentPlan 是不可变履约计划版本；修改必须新增 version。
type FulfillmentPlan struct {
	// PlanID 是同一订单计划族标识。
	PlanID string `json:"plan_id"`
	// Version 是递增版本号，从 1 开始。
	Version int `json:"version"`
	// XianyuOrderID 绑定的订单身份。
	XianyuOrderID string `json:"xianyu_order_id"`
	// InternalSKU 是内部 SKU；空值禁止提出计划。
	InternalSKU string `json:"internal_sku"`
	// Quantity 是计划履约数量。
	Quantity int `json:"quantity"`
	// Amount 是计划金额快照。
	Amount string `json:"amount"`
	// State 是该版本状态。
	State PlanState `json:"state"`
	// CreatedAt 是该版本创建时间。
	CreatedAt time.Time `json:"created_at"`
}

// ApprovalRecord 是精确绑定计划版本的批准；S1 只登记不消费。
type ApprovalRecord struct {
	// ApprovalID 是批准记录唯一标识。
	ApprovalID string `json:"approval_id"`
	// PlanID 是被批准的计划族。
	PlanID string `json:"plan_id"`
	// PlanVersion 是被批准的精确版本。
	PlanVersion int `json:"plan_version"`
	// Approver 是批准人标识。
	Approver string `json:"approver"`
	// ApprovedAt 是批准时间。
	ApprovedAt time.Time `json:"approved_at"`
	// ExpiresAt 是批准失效时间。
	ExpiresAt time.Time `json:"expires_at"`
	// ConsumedAt 非空表示已消费；S1 保持空。
	ConsumedAt time.Time `json:"consumed_at,omitempty"`
	// InvalidatedAt 非空表示批准已作废。
	InvalidatedAt time.Time `json:"invalidated_at,omitempty"`
}

// Store 定义 W1 持久化端口。
type Store interface {
	SavePolicy(ctx context.Context, policy OperatingPolicy) error
	GetActivePolicy(ctx context.Context) (OperatingPolicy, error)
	InsertOrderIdentity(ctx context.Context, identity OrderIdentity) error
	GetOrderIdentity(ctx context.Context, xianyuOrderID string) (OrderIdentity, error)
	LatestPlanVersion(ctx context.Context, planID string) (int, error)
	SavePlan(ctx context.Context, plan FulfillmentPlan) error
	GetPlan(ctx context.Context, planID string, version int) (FulfillmentPlan, error)
	InvalidateOpenPlansForOrder(ctx context.Context, xianyuOrderID string, at time.Time) error
	InvalidateApprovalsForPlan(ctx context.Context, planID string, at time.Time) error
	SaveApproval(ctx context.Context, approval ApprovalRecord) error
	GetApproval(ctx context.Context, approvalID string) (ApprovalRecord, error)
}

// Service 编排 W1 经营合同规则。
type Service struct {
	store Store
	now   func() time.Time
	newID func(prefix string) string
}

// NewService 构造 W1 服务。
func NewService(store Store) (*Service, error) {
	if store == nil {
		return nil, errors.New("W1 store 不能为空")
	}
	return &Service{
		store: store,
		now:   time.Now,
		newID: func(prefix string) string {
			return fmt.Sprintf("%s-%d", prefix, time.Now().UTC().UnixNano())
		},
	}, nil
}

// ActivateOperatingPolicy 激活经营策略；同一次激活会覆盖为唯一 active。
func (s *Service) ActivateOperatingPolicy(ctx context.Context, policy OperatingPolicy) (OperatingPolicy, error) {
	if strings.TrimSpace(policy.PolicyID) == "" {
		return OperatingPolicy{}, fmt.Errorf("%w: policy_id 不能为空", ErrInvalidInput)
	}
	if policy.DailyOrderLimit < 0 || policy.MaxOpenManualTasks < 0 {
		return OperatingPolicy{}, fmt.Errorf("%w: 限额不能为负数", ErrInvalidInput)
	}
	// now 是激活时间戳。
	now := s.now().UTC()
	policy.Active = true
	policy.ActivatedAt = now
	policy.UpdatedAt = now
	// err 是当前操作返回的错误。
	if err := s.store.SavePolicy(ctx, policy); err != nil {
		return OperatingPolicy{}, err
	}
	return policy, nil
}

// StopNewOrders 在当前生效策略上打开停单开关。
func (s *Service) StopNewOrders(ctx context.Context, reason string) (OperatingPolicy, error) {
	// policy、err 是当前生效策略。
	policy, err := s.store.GetActivePolicy(ctx)
	if err != nil {
		return OperatingPolicy{}, err
	}
	policy.StopNewOrders = true
	policy.StopReason = strings.TrimSpace(reason)
	policy.UpdatedAt = s.now().UTC()
	// err 是当前操作返回的错误。
	if err := s.store.SavePolicy(ctx, policy); err != nil {
		return OperatingPolicy{}, err
	}
	return policy, nil
}

// RegisterOrderIdentity 登记唯一订单身份；需要生效策略且未停单。
func (s *Service) RegisterOrderIdentity(ctx context.Context, identity OrderIdentity) (OrderIdentity, error) {
	if strings.TrimSpace(identity.XianyuOrderID) == "" {
		return OrderIdentity{}, fmt.Errorf("%w: xianyu_order_id 不能为空", ErrInvalidInput)
	}
	// err 是当前操作返回的错误。
	if err := s.ensureAcceptingOrders(ctx); err != nil {
		return OrderIdentity{}, err
	}
	identity.XianyuOrderID = strings.TrimSpace(identity.XianyuOrderID)
	identity.CreatedAt = s.now().UTC()
	// err 是当前操作返回的错误。
	if err := s.store.InsertOrderIdentity(ctx, identity); err != nil {
		return OrderIdentity{}, err
	}
	return identity, nil
}

// ProposeFulfillmentPlan 提出不可变计划版本；要求策略生效、未停单、订单已登记且 SKU 非空。
func (s *Service) ProposeFulfillmentPlan(ctx context.Context, xianyuOrderID, internalSKU string, quantity int, amount string) (FulfillmentPlan, error) {
	xianyuOrderID = strings.TrimSpace(xianyuOrderID)
	internalSKU = strings.TrimSpace(internalSKU)
	if xianyuOrderID == "" || internalSKU == "" {
		return FulfillmentPlan{}, fmt.Errorf("%w: 订单号与 internal_sku 不能为空", ErrInvalidInput)
	}
	if quantity <= 0 {
		return FulfillmentPlan{}, fmt.Errorf("%w: quantity 必须为正整数", ErrInvalidInput)
	}
	// err 是当前操作返回的错误。
	if err := s.ensureAcceptingOrders(ctx); err != nil {
		return FulfillmentPlan{}, err
	}
	// err 是当前操作返回的错误。
	if _, err := s.store.GetOrderIdentity(ctx, xianyuOrderID); err != nil {
		return FulfillmentPlan{}, err
	}
	// planID 按订单稳定生成，便于同单多版本演进。
	planID := "plan-" + xianyuOrderID
	// latest、verErr 是已有最大版本。
	latest, verErr := s.store.LatestPlanVersion(ctx, planID)
	if verErr != nil && !errors.Is(verErr, ErrPlanNotFound) {
		return FulfillmentPlan{}, verErr
	}
	if latest > 0 {
		// err 是当前操作返回的错误。
		if err := s.store.InvalidateOpenPlansForOrder(ctx, xianyuOrderID, s.now().UTC()); err != nil {
			return FulfillmentPlan{}, err
		}
		// err 是当前操作返回的错误。
		if err := s.store.InvalidateApprovalsForPlan(ctx, planID, s.now().UTC()); err != nil {
			return FulfillmentPlan{}, err
		}
	}
	// plan 是新提出的不可变版本。
	plan := FulfillmentPlan{
		PlanID:        planID,
		Version:       latest + 1,
		XianyuOrderID: xianyuOrderID,
		InternalSKU:   internalSKU,
		Quantity:      quantity,
		Amount:        amount,
		State:         PlanProposed,
		CreatedAt:     s.now().UTC(),
	}
	// err 是当前操作返回的错误。
	if err := s.store.SavePlan(ctx, plan); err != nil {
		return FulfillmentPlan{}, err
	}
	return plan, nil
}

// ApprovePlan 批准指定计划版本；不消费执行权、不触发采购。
func (s *Service) ApprovePlan(ctx context.Context, planID string, version int, approver string, ttl time.Duration) (ApprovalRecord, error) {
	if strings.TrimSpace(planID) == "" || version <= 0 || strings.TrimSpace(approver) == "" {
		return ApprovalRecord{}, fmt.Errorf("%w: plan_id/version/approver 不能为空", ErrInvalidInput)
	}
	if ttl <= 0 {
		ttl = time.Hour
	}
	// plan、err 是待批准版本。
	plan, err := s.store.GetPlan(ctx, planID, version)
	if err != nil {
		return ApprovalRecord{}, err
	}
	if plan.State != PlanProposed {
		return ApprovalRecord{}, ErrPlanNotApprovable
	}
	// now 是批准时刻。
	now := s.now().UTC()
	plan.State = PlanApproved
	// err 是当前操作返回的错误。
	if err := s.store.SavePlan(ctx, plan); err != nil {
		return ApprovalRecord{}, err
	}
	// approval 精确绑定计划版本。
	approval := ApprovalRecord{
		ApprovalID:  s.newID("appr"),
		PlanID:      planID,
		PlanVersion: version,
		Approver:    strings.TrimSpace(approver),
		ApprovedAt:  now,
		ExpiresAt:   now.Add(ttl),
	}
	// err 是当前操作返回的错误。
	if err := s.store.SaveApproval(ctx, approval); err != nil {
		return ApprovalRecord{}, err
	}
	return approval, nil
}

// ensureAcceptingOrders 校验存在生效策略且未停单。
func (s *Service) ensureAcceptingOrders(ctx context.Context) error {
	// policy、err 是生效策略查询结果。
	policy, err := s.store.GetActivePolicy(ctx)
	if err != nil {
		if errors.Is(err, ErrPolicyInactive) {
			return err
		}
		return err
	}
	if !policy.Active {
		return ErrPolicyInactive
	}
	if policy.StopNewOrders {
		return ErrOrdersStopped
	}
	return nil
}
