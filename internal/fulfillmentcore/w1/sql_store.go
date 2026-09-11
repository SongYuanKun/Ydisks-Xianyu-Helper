package w1

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SQLStore 使用履约核心 SQLite/兼容 SQL 方言持久化 W1 实体。
type SQLStore struct {
	db *sql.DB
}

// NewSQLStore 构造 W1 SQL 仓储；调用方须已完成 coredb 迁移。
func NewSQLStore(db *sql.DB) (*SQLStore, error) {
	if db == nil {
		return nil, errors.New("W1 数据库连接不能为空")
	}
	return &SQLStore{db: db}, nil
}

// SavePolicy 先清除其它 active，再写入当前策略。
func (s *SQLStore) SavePolicy(ctx context.Context, policy OperatingPolicy) error {
	// tx、err 是写事务。
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开启策略事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// err 是当前操作返回的错误。
	if _, err := tx.ExecContext(ctx, `UPDATE operating_policy SET active = 0 WHERE active = 1`); err != nil {
		return fmt.Errorf("清除旧策略失败: %w", err)
	}
	// err 是当前操作返回的错误。
	if _, err := tx.ExecContext(ctx, `
INSERT INTO operating_policy (
  policy_id, active, daily_order_limit, max_open_manual_tasks, stop_new_orders, stop_reason, activated_at, updated_at
) VALUES (?, 1, ?, ?, ?, ?, ?, ?)
ON CONFLICT(policy_id) DO UPDATE SET
  active = 1,
  daily_order_limit = excluded.daily_order_limit,
  max_open_manual_tasks = excluded.max_open_manual_tasks,
  stop_new_orders = excluded.stop_new_orders,
  stop_reason = excluded.stop_reason,
  activated_at = excluded.activated_at,
  updated_at = excluded.updated_at
`, policy.PolicyID, policy.DailyOrderLimit, policy.MaxOpenManualTasks, boolToInt(policy.StopNewOrders), policy.StopReason, policy.ActivatedAt.UTC().Format(time.RFC3339Nano), policy.UpdatedAt.UTC().Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("保存经营策略失败: %w", err)
	}
	return tx.Commit()
}

// GetActivePolicy 读取当前生效策略。
func (s *SQLStore) GetActivePolicy(ctx context.Context) (OperatingPolicy, error) {
	// row 扫描目标。
	var (
		policy  OperatingPolicy
		active  int
		stopNew int
		actRaw  string
		updRaw  string
	)
	// err 是查询错误。
	err := s.db.QueryRowContext(ctx, `
SELECT policy_id, active, daily_order_limit, max_open_manual_tasks, stop_new_orders, stop_reason, activated_at, updated_at
FROM operating_policy WHERE active = 1 LIMIT 1`).Scan(
		&policy.PolicyID, &active, &policy.DailyOrderLimit, &policy.MaxOpenManualTasks, &stopNew, &policy.StopReason, &actRaw, &updRaw,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return OperatingPolicy{}, ErrPolicyInactive
	}
	if err != nil {
		return OperatingPolicy{}, fmt.Errorf("读取经营策略失败: %w", err)
	}
	policy.Active = active == 1
	policy.StopNewOrders = stopNew == 1
	policy.ActivatedAt = parseTime(actRaw)
	policy.UpdatedAt = parseTime(updRaw)
	return policy, nil
}

// InsertOrderIdentity 插入唯一订单身份。
func (s *SQLStore) InsertOrderIdentity(ctx context.Context, identity OrderIdentity) error {
	// result、err 是插入结果。
	_, err := s.db.ExecContext(ctx, `
INSERT INTO order_identity (
  xianyu_order_id, account_id, item_id, buyer_id, quantity, amount, status, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		identity.XianyuOrderID, identity.AccountID, identity.ItemID, identity.BuyerID, identity.Quantity, identity.Amount, identity.Status, identity.CreatedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		if isUniqueViolation(err) {
			return ErrDuplicateOrder
		}
		return fmt.Errorf("登记订单身份失败: %w", err)
	}
	return nil
}

// GetOrderIdentity 读取订单身份。
func (s *SQLStore) GetOrderIdentity(ctx context.Context, xianyuOrderID string) (OrderIdentity, error) {
	// identity 是扫描目标。
	var identity OrderIdentity
	// createdRaw 是创建时间文本。
	var createdRaw string
	// err 是查询错误。
	err := s.db.QueryRowContext(ctx, `
SELECT xianyu_order_id, account_id, item_id, buyer_id, quantity, amount, status, created_at
FROM order_identity WHERE xianyu_order_id = ?`, xianyuOrderID).Scan(
		&identity.XianyuOrderID, &identity.AccountID, &identity.ItemID, &identity.BuyerID, &identity.Quantity, &identity.Amount, &identity.Status, &createdRaw,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return OrderIdentity{}, ErrOrderNotFound
	}
	if err != nil {
		return OrderIdentity{}, fmt.Errorf("读取订单身份失败: %w", err)
	}
	identity.CreatedAt = parseTime(createdRaw)
	return identity, nil
}

// LatestPlanVersion 返回最大版本号。
func (s *SQLStore) LatestPlanVersion(ctx context.Context, planID string) (int, error) {
	// latest 是聚合结果。
	var latest sql.NullInt64
	// err 是查询错误。
	err := s.db.QueryRowContext(ctx, `SELECT MAX(version) FROM fulfillment_plan WHERE plan_id = ?`, planID).Scan(&latest)
	if err != nil {
		return 0, fmt.Errorf("读取计划版本失败: %w", err)
	}
	if !latest.Valid || latest.Int64 == 0 {
		return 0, ErrPlanNotFound
	}
	return int(latest.Int64), nil
}

// SavePlan 写入或覆盖指定计划版本行（状态更新场景）。
func (s *SQLStore) SavePlan(ctx context.Context, plan FulfillmentPlan) error {
	// err 是 SQL 执行返回的错误。
	_, err := s.db.ExecContext(ctx, `
INSERT INTO fulfillment_plan (
  plan_id, version, xianyu_order_id, internal_sku, quantity, amount, state, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(plan_id, version) DO UPDATE SET
  state = excluded.state,
  internal_sku = excluded.internal_sku,
  quantity = excluded.quantity,
  amount = excluded.amount
`, plan.PlanID, plan.Version, plan.XianyuOrderID, plan.InternalSKU, plan.Quantity, plan.Amount, string(plan.State), plan.CreatedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("保存履约计划失败: %w", err)
	}
	return nil
}

// GetPlan 读取计划版本。
func (s *SQLStore) GetPlan(ctx context.Context, planID string, version int) (FulfillmentPlan, error) {
	// plan 是扫描目标。
	var plan FulfillmentPlan
	// stateRaw、createdRaw 是文本字段。
	var stateRaw, createdRaw string
	// err 是查询错误。
	err := s.db.QueryRowContext(ctx, `
SELECT plan_id, version, xianyu_order_id, internal_sku, quantity, amount, state, created_at
FROM fulfillment_plan WHERE plan_id = ? AND version = ?`, planID, version).Scan(
		&plan.PlanID, &plan.Version, &plan.XianyuOrderID, &plan.InternalSKU, &plan.Quantity, &plan.Amount, &stateRaw, &createdRaw,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return FulfillmentPlan{}, ErrPlanNotFound
	}
	if err != nil {
		return FulfillmentPlan{}, fmt.Errorf("读取履约计划失败: %w", err)
	}
	plan.State = PlanState(stateRaw)
	plan.CreatedAt = parseTime(createdRaw)
	return plan, nil
}

// InvalidateOpenPlansForOrder 将订单下开放计划标为失效。
func (s *SQLStore) InvalidateOpenPlansForOrder(ctx context.Context, xianyuOrderID string, _ time.Time) error {
	// err 是 SQL 执行返回的错误。
	_, err := s.db.ExecContext(ctx, `
UPDATE fulfillment_plan SET state = ?
WHERE xianyu_order_id = ? AND state IN (?, ?)`, string(PlanInvalidated), xianyuOrderID, string(PlanProposed), string(PlanApproved))
	if err != nil {
		return fmt.Errorf("失效履约计划失败: %w", err)
	}
	return nil
}

// InvalidateApprovalsForPlan 作废未消费批准。
func (s *SQLStore) InvalidateApprovalsForPlan(ctx context.Context, planID string, at time.Time) error {
	// err 是 SQL 执行返回的错误。
	_, err := s.db.ExecContext(ctx, `
UPDATE approval_record SET invalidated_at = ?
WHERE plan_id = ? AND consumed_at = '' AND invalidated_at = ''`, at.UTC().Format(time.RFC3339Nano), planID)
	if err != nil {
		return fmt.Errorf("作废批准失败: %w", err)
	}
	return nil
}

// SaveApproval 插入批准记录。
func (s *SQLStore) SaveApproval(ctx context.Context, approval ApprovalRecord) error {
	// err 是 SQL 执行返回的错误。
	_, err := s.db.ExecContext(ctx, `
INSERT INTO approval_record (
  approval_id, plan_id, plan_version, approver, approved_at, expires_at, consumed_at, invalidated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		approval.ApprovalID, approval.PlanID, approval.PlanVersion, approval.Approver,
		approval.ApprovedAt.UTC().Format(time.RFC3339Nano), approval.ExpiresAt.UTC().Format(time.RFC3339Nano),
		formatOptionalTime(approval.ConsumedAt), formatOptionalTime(approval.InvalidatedAt))
	if err != nil {
		return fmt.Errorf("保存批准失败: %w", err)
	}
	return nil
}

// GetApproval 读取批准记录。
func (s *SQLStore) GetApproval(ctx context.Context, approvalID string) (ApprovalRecord, error) {
	// approval 是扫描目标。
	var approval ApprovalRecord
	// approvedRaw、expiresRaw、consumedRaw、invalidRaw 是时间文本。
	var approvedRaw, expiresRaw, consumedRaw, invalidRaw string
	// err 是查询错误。
	err := s.db.QueryRowContext(ctx, `
SELECT approval_id, plan_id, plan_version, approver, approved_at, expires_at, consumed_at, invalidated_at
FROM approval_record WHERE approval_id = ?`, approvalID).Scan(
		&approval.ApprovalID, &approval.PlanID, &approval.PlanVersion, &approval.Approver,
		&approvedRaw, &expiresRaw, &consumedRaw, &invalidRaw,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ApprovalRecord{}, ErrApprovalNotFound
	}
	if err != nil {
		return ApprovalRecord{}, fmt.Errorf("读取批准失败: %w", err)
	}
	approval.ApprovedAt = parseTime(approvedRaw)
	approval.ExpiresAt = parseTime(expiresRaw)
	approval.ConsumedAt = parseTime(consumedRaw)
	approval.InvalidatedAt = parseTime(invalidRaw)
	return approval, nil
}

// boolToInt 将布尔值编码为 SQLite 整型开关。
func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// formatOptionalTime 将零值时间编码为空串以便 SQL 存储。
func formatOptionalTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// parseTime 解析 RFC3339/Nano 时间文本。
func parseTime(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	// parsed、err 是解析结果。
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		parsed, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return time.Time{}
		}
	}
	return parsed.UTC()
}

// isUniqueViolation 判断错误是否为唯一约束冲突。
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	// msg 是错误文本，用于识别 SQLite 唯一约束冲突。
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") || strings.Contains(msg, "unique constraint")
}
