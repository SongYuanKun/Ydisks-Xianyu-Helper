// Package coredb 管理履约核心独立数据库（不进入 Ydisks 三方言迁移）。
package coredb

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	_ "modernc.org/sqlite"

	"xianyu-go/internal/fulfillmentcore/channelinbox"
)

// DB 是履约核心连接包装，负责关闭与 schema 就绪。
type DB struct {
	// SQL 是底层连接池，由调用方通过领域 store 使用。
	SQL *sql.DB
}

// OpenSQLite 打开履约核心 SQLite 文件并执行全部核心 schema。
func OpenSQLite(ctx context.Context, path string) (*DB, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("履约核心数据库路径不能为空")
	}
	// sqlDB、err 是打开结果。
	sqlDB, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("打开履约核心库失败: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	// err 是当前操作返回的错误。
	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("连接履约核心库失败: %w", err)
	}
	// err 是当前操作返回的错误。
	if err := migrate(ctx, sqlDB); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return &DB{SQL: sqlDB}, nil
}

// Close 关闭底层连接。
func (d *DB) Close() error {
	if d == nil || d.SQL == nil {
		return nil
	}
	return d.SQL.Close()
}

// migrate 安装观察收件箱、W1 经营合同与 W2 采购控制相关表。
func migrate(ctx context.Context, db *sql.DB) error {
	// err 是当前操作返回的错误。
	if err := channelinbox.EnsureSchema(ctx, db); err != nil {
		return err
	}
	// statements 是 W1 最小表结构，版本追加而非覆盖。
	statements := []string{
		`CREATE TABLE IF NOT EXISTS operating_policy (
  policy_id TEXT PRIMARY KEY,
  active INTEGER NOT NULL DEFAULT 0,
  daily_order_limit INTEGER NOT NULL DEFAULT 0,
  max_open_manual_tasks INTEGER NOT NULL DEFAULT 0,
  stop_new_orders INTEGER NOT NULL DEFAULT 0,
  stop_reason TEXT NOT NULL DEFAULT '',
  activated_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
)`,
		`CREATE TABLE IF NOT EXISTS order_identity (
  xianyu_order_id TEXT PRIMARY KEY,
  account_id TEXT NOT NULL DEFAULT '',
  item_id TEXT NOT NULL DEFAULT '',
  buyer_id TEXT NOT NULL DEFAULT '',
  quantity INTEGER NOT NULL DEFAULT 0,
  amount TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
)`,
		`CREATE TABLE IF NOT EXISTS fulfillment_plan (
  plan_id TEXT NOT NULL,
  version INTEGER NOT NULL,
  xianyu_order_id TEXT NOT NULL,
  internal_sku TEXT NOT NULL,
  quantity INTEGER NOT NULL,
  amount TEXT NOT NULL,
  state TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (plan_id, version)
)`,
		`CREATE TABLE IF NOT EXISTS approval_record (
  approval_id TEXT PRIMARY KEY,
  plan_id TEXT NOT NULL,
  plan_version INTEGER NOT NULL,
  approver TEXT NOT NULL,
  approved_at TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  consumed_at TEXT NOT NULL DEFAULT '',
  invalidated_at TEXT NOT NULL DEFAULT ''
)`,
		`CREATE INDEX IF NOT EXISTS idx_fulfillment_plan_order ON fulfillment_plan (xianyu_order_id)`,
		`CREATE INDEX IF NOT EXISTS idx_approval_plan ON approval_record (plan_id, plan_version)`,
		`CREATE TABLE IF NOT EXISTS payment_evidence (
  evidence_id TEXT NOT NULL,
  xianyu_order_id TEXT PRIMARY KEY,
  source TEXT NOT NULL,
  amount TEXT NOT NULL,
  status TEXT NOT NULL,
  trusted INTEGER NOT NULL DEFAULT 0,
  observed_at TEXT NOT NULL
)`,
		`CREATE TABLE IF NOT EXISTS business_order (
  order_id TEXT PRIMARY KEY,
  xianyu_order_id TEXT NOT NULL UNIQUE,
  unit_id TEXT NOT NULL UNIQUE,
  amount TEXT NOT NULL,
  created_at TEXT NOT NULL
)`,
		`CREATE TABLE IF NOT EXISTS reservation (
  reservation_id TEXT PRIMARY KEY,
  unit_id TEXT NOT NULL,
  amount TEXT NOT NULL,
  state TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
)`,
		`CREATE INDEX IF NOT EXISTS idx_reservation_unit_state ON reservation (unit_id, state)`,
		`CREATE TABLE IF NOT EXISTS action_lease (
  lease_id TEXT PRIMARY KEY,
  unit_id TEXT NOT NULL,
  generation INTEGER NOT NULL,
  holder TEXT NOT NULL,
  state TEXT NOT NULL,
  claimed_at TEXT NOT NULL
)`,
		`CREATE INDEX IF NOT EXISTS idx_action_lease_unit_state ON action_lease (unit_id, state)`,
		`CREATE TABLE IF NOT EXISTS purchase_attempt (
  attempt_id TEXT PRIMARY KEY,
  unit_id TEXT NOT NULL,
  lease_id TEXT NOT NULL,
  generation INTEGER NOT NULL,
  state TEXT NOT NULL,
  remote_ref TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
)`,
		`CREATE INDEX IF NOT EXISTS idx_purchase_attempt_unit_state ON purchase_attempt (unit_id, state)`,
		`CREATE TABLE IF NOT EXISTS supplier_event_inbox (
  event_id TEXT NOT NULL,
  supplier TEXT NOT NULL,
  raw_ref TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  seen_count INTEGER NOT NULL DEFAULT 1,
  PRIMARY KEY (event_id, supplier)
)`,
		`CREATE TABLE IF NOT EXISTS purchase_fact (
  unit_id TEXT PRIMARY KEY,
  attempt_id TEXT NOT NULL,
  state TEXT NOT NULL,
  handling_mode TEXT NOT NULL,
  updated_at TEXT NOT NULL
)`,
	}
	// stmt 是当前要执行的 DDL。
	for _, stmt := range statements {
		// err 是当前操作返回的错误。
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("履约核心迁移失败: %w", err)
		}
	}
	return nil
}
