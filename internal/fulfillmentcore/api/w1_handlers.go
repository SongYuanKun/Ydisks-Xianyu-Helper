package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"xianyu-go/internal/fulfillmentcore/w1"
	"xianyu-go/internal/logsafe"
)

// handleActivatePolicy 激活经营策略。
func (s *Server) handleActivatePolicy(w http.ResponseWriter, r *http.Request) {
	// req 是请求体。
	var req struct {
		PolicyID           string `json:"policy_id"`
		DailyOrderLimit    int    `json:"daily_order_limit"`
		MaxOpenManualTasks int    `json:"max_open_manual_tasks"`
	}
	// err 是当前操作返回的错误。
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON"})
		return
	}
	// policy、err 是激活结果。
	policy, err := s.cfg.Contracts.ActivateOperatingPolicy(r.Context(), w1.OperatingPolicy{
		PolicyID:           req.PolicyID,
		DailyOrderLimit:    req.DailyOrderLimit,
		MaxOpenManualTasks: req.MaxOpenManualTasks,
	})
	if err != nil {
		writeW1Error(w, err)
		return
	}
	writeJSON(w, http.StatusOK, policy)
}

// handleStopNewOrders 打开停单开关。
func (s *Server) handleStopNewOrders(w http.ResponseWriter, r *http.Request) {
	// req 是停单原因。
	var req struct {
		Reason string `json:"reason"`
	}
	// err 是当前操作返回的错误。
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON"})
		return
	}
	// policy、err 是更新后的策略。
	policy, err := s.cfg.Contracts.StopNewOrders(r.Context(), req.Reason)
	if err != nil {
		writeW1Error(w, err)
		return
	}
	writeJSON(w, http.StatusOK, policy)
}

// handleRegisterOrderIdentity 登记唯一订单身份。
func (s *Server) handleRegisterOrderIdentity(w http.ResponseWriter, r *http.Request) {
	// req 是订单身份字段。
	var req struct {
		XianyuOrderID string `json:"xianyu_order_id"`
		AccountID     string `json:"account_id"`
		ItemID        string `json:"item_id"`
		BuyerID       string `json:"buyer_id"`
		Quantity      int    `json:"quantity"`
		Amount        string `json:"amount"`
		Status        string `json:"status"`
	}
	// err 是当前操作返回的错误。
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON"})
		return
	}
	// identity、err 是登记结果。
	identity, err := s.cfg.Contracts.RegisterOrderIdentity(r.Context(), w1.OrderIdentity{
		XianyuOrderID: req.XianyuOrderID,
		AccountID:     req.AccountID,
		ItemID:        req.ItemID,
		BuyerID:       req.BuyerID,
		Quantity:      req.Quantity,
		Amount:        req.Amount,
		Status:        req.Status,
	})
	if err != nil {
		writeW1Error(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, identity)
}

// handleProposePlan 提出不可变履约计划版本。
func (s *Server) handleProposePlan(w http.ResponseWriter, r *http.Request) {
	// req 是计划提案。
	var req struct {
		XianyuOrderID string `json:"xianyu_order_id"`
		InternalSKU   string `json:"internal_sku"`
		Quantity      int    `json:"quantity"`
		Amount        string `json:"amount"`
	}
	// err 是当前操作返回的错误。
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON"})
		return
	}
	// plan、err 是提案结果。
	plan, err := s.cfg.Contracts.ProposeFulfillmentPlan(r.Context(), req.XianyuOrderID, req.InternalSKU, req.Quantity, req.Amount)
	if err != nil {
		writeW1Error(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, plan)
}

// handleApprovePlan 批准计划版本；不触发采购。
func (s *Server) handleApprovePlan(w http.ResponseWriter, r *http.Request) {
	// req 是批准请求。
	var req struct {
		PlanID   string `json:"plan_id"`
		Version  int    `json:"version"`
		Approver string `json:"approver"`
		TTLH     int    `json:"ttl_hours"`
	}
	// err 是当前操作返回的错误。
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON"})
		return
	}
	// ttl 是批准有效期。
	ttl := time.Duration(req.TTLH) * time.Hour
	if req.TTLH <= 0 {
		ttl = time.Hour
	}
	// approval、err 是批准结果。
	approval, err := s.cfg.Contracts.ApprovePlan(r.Context(), req.PlanID, req.Version, req.Approver, ttl)
	if err != nil {
		writeW1Error(w, err)
		return
	}
	writeJSON(w, http.StatusOK, approval)
}

// writeW1Error 将 W1 领域错误映射为 HTTP 状态。
func writeW1Error(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, w1.ErrInvalidInput):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, w1.ErrPolicyInactive), errors.Is(err, w1.ErrOrdersStopped), errors.Is(err, w1.ErrPlanNotApprovable):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, w1.ErrDuplicateOrder):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, w1.ErrOrderNotFound), errors.Is(err, w1.ErrPlanNotFound), errors.Is(err, w1.ErrApprovalNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "合同操作失败", "detail": logsafe.Error(err)})
	}
}
