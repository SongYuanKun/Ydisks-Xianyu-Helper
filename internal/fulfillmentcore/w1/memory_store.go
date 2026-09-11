package w1

import (
	"context"
	"strconv"
	"sync"
	"time"
)

// MemoryStore 是并发安全的 W1 内存仓储，供单测使用。
type MemoryStore struct {
	mu        sync.Mutex
	policy    *OperatingPolicy
	orders    map[string]OrderIdentity
	plans     map[string]FulfillmentPlan
	approvals map[string]ApprovalRecord
}

// NewMemoryStore 构造空的 W1 内存仓储。
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		orders:    map[string]OrderIdentity{},
		plans:     map[string]FulfillmentPlan{},
		approvals: map[string]ApprovalRecord{},
	}
}

// planKey 组合计划主键。
func planKey(planID string, version int) string {
	return planID + "#" + strconv.Itoa(version)
}

// SavePolicy 保存并设为唯一生效策略。
func (s *MemoryStore) SavePolicy(_ context.Context, policy OperatingPolicy) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// copied 是写入仓储前的策略快照副本。
	copied := policy
	s.policy = &copied
	return nil
}

// GetActivePolicy 返回当前生效策略。
func (s *MemoryStore) GetActivePolicy(_ context.Context) (OperatingPolicy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.policy == nil || !s.policy.Active {
		return OperatingPolicy{}, ErrPolicyInactive
	}
	return *s.policy, nil
}

// InsertOrderIdentity 插入唯一订单身份。
func (s *MemoryStore) InsertOrderIdentity(_ context.Context, identity OrderIdentity) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// exists 表示订单身份是否已登记。
	if _, exists := s.orders[identity.XianyuOrderID]; exists {
		return ErrDuplicateOrder
	}
	s.orders[identity.XianyuOrderID] = identity
	return nil
}

// GetOrderIdentity 读取订单身份。
func (s *MemoryStore) GetOrderIdentity(_ context.Context, xianyuOrderID string) (OrderIdentity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// identity、ok 是查询结果。
	identity, ok := s.orders[xianyuOrderID]
	if !ok {
		return OrderIdentity{}, ErrOrderNotFound
	}
	return identity, nil
}

// LatestPlanVersion 返回计划族最大版本；不存在时返回 ErrPlanNotFound。
func (s *MemoryStore) LatestPlanVersion(_ context.Context, planID string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// latest 是已见最大版本。
	latest := 0
	// plan 遍历全部计划版本。
	for _, plan := range s.plans {
		if plan.PlanID == planID && plan.Version > latest {
			latest = plan.Version
		}
	}
	if latest == 0 {
		return 0, ErrPlanNotFound
	}
	return latest, nil
}

// SavePlan 按主键写入计划版本。
func (s *MemoryStore) SavePlan(_ context.Context, plan FulfillmentPlan) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.plans[planKey(plan.PlanID, plan.Version)] = plan
	return nil
}

// GetPlan 读取指定计划版本。
func (s *MemoryStore) GetPlan(_ context.Context, planID string, version int) (FulfillmentPlan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// plan、ok 是查询结果。
	plan, ok := s.plans[planKey(planID, version)]
	if !ok {
		return FulfillmentPlan{}, ErrPlanNotFound
	}
	return plan, nil
}

// InvalidateOpenPlansForOrder 将订单下未终态计划标为失效。
func (s *MemoryStore) InvalidateOpenPlansForOrder(_ context.Context, xianyuOrderID string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// key、plan 遍历订单相关计划。
	for key, plan := range s.plans {
		if plan.XianyuOrderID == xianyuOrderID && (plan.State == PlanProposed || plan.State == PlanApproved) {
			plan.State = PlanInvalidated
			s.plans[key] = plan
		}
	}
	return nil
}

// InvalidateApprovalsForPlan 作废计划族下未消费批准。
func (s *MemoryStore) InvalidateApprovalsForPlan(_ context.Context, planID string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// id、approval 遍历批准记录。
	for id, approval := range s.approvals {
		if approval.PlanID == planID && approval.ConsumedAt.IsZero() && approval.InvalidatedAt.IsZero() {
			approval.InvalidatedAt = at
			s.approvals[id] = approval
		}
	}
	return nil
}

// SaveApproval 写入批准记录。
func (s *MemoryStore) SaveApproval(_ context.Context, approval ApprovalRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.approvals[approval.ApprovalID] = approval
	return nil
}

// GetApproval 读取批准记录。
func (s *MemoryStore) GetApproval(_ context.Context, approvalID string) (ApprovalRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// approval、ok 是查询结果。
	approval, ok := s.approvals[approvalID]
	if !ok {
		return ApprovalRecord{}, ErrApprovalNotFound
	}
	return approval, nil
}
