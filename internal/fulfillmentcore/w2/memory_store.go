package w2

import (
	"context"
	"errors"
	"sync"
)

// MemoryStore 是并发安全的 W2 内存仓储，供单测使用。
type MemoryStore struct {
	mu           sync.Mutex
	payments     map[string]PaymentEvidence
	ordersByXY   map[string]BusinessOrder
	ordersByUnit map[string]BusinessOrder
	reservations map[string]Reservation
	leases       map[string]ActionLease
	attempts     map[string]PurchaseAttempt
	supplierEv   map[string]SupplierEvent
	facts        map[string]PurchaseFact
}

// NewMemoryStore 构造空的 W2 内存仓储。
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		payments:     map[string]PaymentEvidence{},
		ordersByXY:   map[string]BusinessOrder{},
		ordersByUnit: map[string]BusinessOrder{},
		reservations: map[string]Reservation{},
		leases:       map[string]ActionLease{},
		attempts:     map[string]PurchaseAttempt{},
		supplierEv:   map[string]SupplierEvent{},
		facts:        map[string]PurchaseFact{},
	}
}

// SavePaymentEvidence 按闲鱼订单覆盖保存最新可信付款。
func (s *MemoryStore) SavePaymentEvidence(_ context.Context, evidence PaymentEvidence) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.payments[evidence.XianyuOrderID] = evidence
	return nil
}

// GetTrustedPayment 读取可信付款；不存在或不信任时返回 ErrPaymentNotFound。
func (s *MemoryStore) GetTrustedPayment(_ context.Context, xianyuOrderID string) (PaymentEvidence, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// evidence、ok 是查询结果。
	evidence, ok := s.payments[xianyuOrderID]
	if !ok || !evidence.Trusted {
		return PaymentEvidence{}, ErrPaymentNotFound
	}
	return evidence, nil
}

// InsertBusinessOrder 插入唯一业务订单。
func (s *MemoryStore) InsertBusinessOrder(_ context.Context, order BusinessOrder) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.ordersByXY[order.XianyuOrderID]; exists {
		return errors.New("业务订单已存在")
	}
	s.ordersByXY[order.XianyuOrderID] = order
	s.ordersByUnit[order.UnitID] = order
	return nil
}

// GetBusinessOrderByXianyu 按闲鱼订单读取业务订单。
func (s *MemoryStore) GetBusinessOrderByXianyu(_ context.Context, xianyuOrderID string) (BusinessOrder, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// order、ok 是查询结果。
	order, ok := s.ordersByXY[xianyuOrderID]
	if !ok {
		return BusinessOrder{}, ErrOrderNotFound
	}
	return order, nil
}

// GetBusinessOrderByUnit 按履约单元读取业务订单。
func (s *MemoryStore) GetBusinessOrderByUnit(_ context.Context, unitID string) (BusinessOrder, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// order、ok 是查询结果。
	order, ok := s.ordersByUnit[unitID]
	if !ok {
		return BusinessOrder{}, ErrOrderNotFound
	}
	return order, nil
}

// SaveReservation 按预留 ID 写入。
func (s *MemoryStore) SaveReservation(_ context.Context, reservation Reservation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reservations[reservation.ReservationID] = reservation
	return nil
}

// GetActiveReservation 返回单元上 held 状态预留。
func (s *MemoryStore) GetActiveReservation(_ context.Context, unitID string) (Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// reservation 遍历全部预留。
	for _, reservation := range s.reservations {
		if reservation.UnitID == unitID && reservation.State == ReservationHeld {
			return reservation, nil
		}
	}
	return Reservation{}, ErrReservationNotFound
}

// GetActiveLease 返回单元上活动执行权。
func (s *MemoryStore) GetActiveLease(_ context.Context, unitID string) (ActionLease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// lease 遍历全部执行权。
	for _, lease := range s.leases {
		if lease.UnitID == unitID && lease.State == LeaseActive {
			return lease, nil
		}
	}
	return ActionLease{}, ErrLeaseNotFound
}

// SaveLease 写入执行权。
func (s *MemoryStore) SaveLease(_ context.Context, lease ActionLease) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leases[lease.LeaseID] = lease
	return nil
}

// SaveAttempt 写入采购尝试。
func (s *MemoryStore) SaveAttempt(_ context.Context, attempt PurchaseAttempt) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attempts[attempt.AttemptID] = attempt
	return nil
}

// GetAttempt 按 ID 读取采购尝试。
func (s *MemoryStore) GetAttempt(_ context.Context, attemptID string) (PurchaseAttempt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// attempt、ok 是查询结果。
	attempt, ok := s.attempts[attemptID]
	if !ok {
		return PurchaseAttempt{}, ErrAttemptNotFound
	}
	return attempt, nil
}

// GetOpenAttemptForUnit 返回单元上未终态采购尝试。
func (s *MemoryStore) GetOpenAttemptForUnit(_ context.Context, unitID string) (PurchaseAttempt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// attempt 遍历采购尝试。
	for _, attempt := range s.attempts {
		if attempt.UnitID != unitID {
			continue
		}
		switch attempt.State {
		case AttemptNotSent, AttemptMaybeSent, AttemptUnknown:
			return attempt, nil
		}
	}
	return PurchaseAttempt{}, ErrAttemptNotFound
}

// SaveSupplierEvent 写入或累加供应商事件观测次数。
func (s *MemoryStore) SaveSupplierEvent(_ context.Context, event SupplierEvent) (SupplierEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// key 是供应商事件去重键。
	key := event.Supplier + "\x00" + event.EventID
	// existing、ok 是已有事件。
	existing, ok := s.supplierEv[key]
	if !ok {
		s.supplierEv[key] = event
		return event, nil
	}
	existing.SeenCount++
	s.supplierEv[key] = existing
	return existing, nil
}

// SavePurchaseFact 写入采购侧事实。
func (s *MemoryStore) SavePurchaseFact(_ context.Context, fact PurchaseFact) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.facts[fact.UnitID] = fact
	return nil
}

// GetPurchaseFact 读取采购侧事实。
func (s *MemoryStore) GetPurchaseFact(_ context.Context, unitID string) (PurchaseFact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// fact、ok 是查询结果。
	fact, ok := s.facts[unitID]
	if !ok {
		return PurchaseFact{}, ErrAttemptNotFound
	}
	return fact, nil
}
