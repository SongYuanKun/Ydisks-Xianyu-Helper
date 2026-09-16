package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"xianyu-go/internal/fulfillmentcore/w2"
	"xianyu-go/internal/logsafe"
)

// handleVerifyOrderFact 核验可信付款并确保业务订单唯一。
func (s *Server) handleVerifyOrderFact(w http.ResponseWriter, r *http.Request) {
	// req 是付款核验请求体。
	var req struct {
		XianyuOrderID string `json:"xianyu_order_id"`
		Source        string `json:"source"`
		Amount        string `json:"amount"`
		Status        string `json:"status"`
		ObservedAt    string `json:"observed_at"`
	}
	// err 是 JSON 解码错误。
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON"})
		return
	}
	// observed 是可选观测时间。
	var observed time.Time
	if req.ObservedAt != "" {
		// parsed、parseErr 是时间解析结果。
		parsed, parseErr := time.Parse(time.RFC3339Nano, req.ObservedAt)
		if parseErr != nil {
			parsed, parseErr = time.Parse(time.RFC3339, req.ObservedAt)
			if parseErr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "observed_at 必须是 RFC3339"})
				return
			}
		}
		observed = parsed
	}
	// evidence、order、err 是核验结果。
	evidence, order, err := s.cfg.Purchases.VerifyOrderFact(r.Context(), req.XianyuOrderID, req.Source, req.Amount, req.Status, observed)
	if err != nil {
		writeW2Error(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"evidence": evidence, "business_order": order})
}

// handleReserveResource 占用单元资源预留。
func (s *Server) handleReserveResource(w http.ResponseWriter, r *http.Request) {
	// req 是预留请求体。
	var req struct {
		UnitID string `json:"unit_id"`
		Amount string `json:"amount"`
	}
	// err 是 JSON 解码错误。
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON"})
		return
	}
	// reservation、err 是预留结果。
	reservation, err := s.cfg.Purchases.ReserveResource(r.Context(), req.UnitID, req.Amount)
	if err != nil {
		writeW2Error(w, err)
		return
	}
	writeJSON(w, http.StatusOK, reservation)
}

// handleClaimActionLease 认领单元唯一执行权。
func (s *Server) handleClaimActionLease(w http.ResponseWriter, r *http.Request) {
	// req 是执行权请求体。
	var req struct {
		UnitID string `json:"unit_id"`
		Holder string `json:"holder"`
	}
	// err 是 JSON 解码错误。
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON"})
		return
	}
	// lease、err 是认领结果。
	lease, err := s.cfg.Purchases.ClaimActionLease(r.Context(), req.UnitID, req.Holder)
	if err != nil {
		writeW2Error(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, lease)
}

// handleExecutePurchase 在门禁与前置条件允许时发起采购尝试。
func (s *Server) handleExecutePurchase(w http.ResponseWriter, r *http.Request) {
	// req 是采购执行请求体。
	var req struct {
		UnitID     string `json:"unit_id"`
		LeaseID    string `json:"lease_id"`
		Generation int64  `json:"generation"`
	}
	// err 是 JSON 解码错误。
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON"})
		return
	}
	// attempt、err 是采购尝试结果。
	attempt, err := s.cfg.Purchases.ExecutePurchase(r.Context(), req.UnitID, req.LeaseID, req.Generation)
	if err != nil && !errors.Is(err, w2.ErrExternalWriteDisabled) && !errors.Is(err, w2.ErrUnknownMustVerify) {
		writeW2Error(w, err)
		return
	}
	// status 是 HTTP 状态；门禁关闭与未知禁重买返回 409 并附带 attempt。
	status := http.StatusOK
	if errors.Is(err, w2.ErrExternalWriteDisabled) || errors.Is(err, w2.ErrUnknownMustVerify) {
		status = http.StatusConflict
	}
	writeJSON(w, status, map[string]any{
		"attempt": attempt,
		"error":   errorString(err),
	})
}

// handleVerifyOriginalPurchase 对未知采购只查原单。
func (s *Server) handleVerifyOriginalPurchase(w http.ResponseWriter, r *http.Request) {
	// req 是查原单请求体。
	var req struct {
		AttemptID    string `json:"attempt_id"`
		RemoteStatus string `json:"remote_status"`
	}
	// err 是 JSON 解码错误。
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON"})
		return
	}
	// attempt、err 是查原单结果。
	attempt, err := s.cfg.Purchases.VerifyOriginalPurchase(r.Context(), req.AttemptID, req.RemoteStatus)
	if err != nil {
		writeW2Error(w, err)
		return
	}
	writeJSON(w, http.StatusOK, attempt)
}

// writeW2Error 将 W2 领域错误映射为 HTTP 状态。
func writeW2Error(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, w2.ErrInvalidInput), errors.Is(err, w2.ErrSupplierEventInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, w2.ErrPaymentUntrusted), errors.Is(err, w2.ErrLeaseHeld),
		errors.Is(err, w2.ErrLeaseInactive), errors.Is(err, w2.ErrReservationInactive),
		errors.Is(err, w2.ErrUnknownMustVerify), errors.Is(err, w2.ErrExternalWriteDisabled):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, w2.ErrPaymentNotFound), errors.Is(err, w2.ErrOrderNotFound),
		errors.Is(err, w2.ErrReservationNotFound), errors.Is(err, w2.ErrLeaseNotFound),
		errors.Is(err, w2.ErrAttemptNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "采购操作失败", "detail": logsafe.Error(err)})
	}
}

// errorString 将可空错误转为响应字段。
func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
