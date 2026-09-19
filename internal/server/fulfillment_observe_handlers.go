package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"xianyu-go/internal/auth"
	"xianyu-go/internal/fulfillmentcore/channelinbox"
	"xianyu-go/internal/fulfillmentcore/observepath"
)

// FulfillmentObservePort 是 P0 履约观察 HTTP 所需的最小能力。
type FulfillmentObservePort interface {
	Status(ctx context.Context) (observepath.Status, error)
	IngestManual(ctx context.Context, event channelinbox.Event) (channelinbox.Record, error)
	GetEvent(ctx context.Context, eventID string, source channelinbox.Source) (channelinbox.Record, error)
	ListRecent(ctx context.Context, limit int) ([]channelinbox.Record, error)
}

// mountFulfillmentObserveRoutes 挂载内部观察接口；不进入 /api/v1 OpenAPI 契约。
func (s *Server) mountFulfillmentObserveRoutes(r chi.Router) {
	if s == nil || s.fulfillmentObserve == nil {
		return
	}
	r.Group(func(r chi.Router) {
		r.Use(s.Auth.Middleware)
		r.Use(auth.RequireAuth)
		r.Get("/internal/v1/fulfillment/observe/status", s.fulfillmentObserveStatus)
		r.Get("/internal/v1/fulfillment/channel-events", s.fulfillmentListChannelEvents)
		r.Post("/internal/v1/fulfillment/channel-events", s.fulfillmentIngestChannelEvent)
		r.Get("/internal/v1/fulfillment/channel-events/{eventID}", s.fulfillmentGetChannelEvent)
	})
}

// fulfillmentObserveStatus 返回观察模式与写门禁快照。
func (s *Server) fulfillmentObserveStatus(w http.ResponseWriter, r *http.Request) {
	status, err := s.fulfillmentObserve.Status(r.Context())
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "observe_status_failed", err.Error(), "")
		return
	}
	writeJSON(w, http.StatusOK, status)
}

// fulfillmentListChannelEvents 列出最近观察事件。
func (s *Server) fulfillmentListChannelEvents(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
	records, err := s.fulfillmentObserve.ListRecent(r.Context(), limit)
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "observe_list_failed", err.Error(), "")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": records, "count": len(records)})
}

// fulfillmentIngestChannelEvent 人工注入观察事件，用于去重验证。
func (s *Server) fulfillmentIngestChannelEvent(w http.ResponseWriter, r *http.Request) {
	// req 是注入请求体。
	var req struct {
		EventID       string `json:"event_id"`
		Source        string `json:"source"`
		AccountID     string `json:"account_id"`
		XianyuOrderID string `json:"xianyu_order_id"`
		ItemID        string `json:"item_id"`
		BuyerID       string `json:"buyer_id"`
		Status        string `json:"status"`
		Quantity      int    `json:"quantity"`
		Amount        string `json:"amount"`
		RawRef        string `json:"raw_ref"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid_json", "请求体必须是 JSON", "")
		return
	}
	now := time.Now().UTC()
	record, err := s.fulfillmentObserve.IngestManual(r.Context(), channelinbox.Event{
		EventID: req.EventID, Source: channelinbox.Source(strings.TrimSpace(req.Source)),
		AccountID: req.AccountID, XianyuOrderID: req.XianyuOrderID, ItemID: req.ItemID, BuyerID: req.BuyerID,
		Status: req.Status, Quantity: req.Quantity, Amount: req.Amount, OccurredAt: now, ObservedAt: now, RawRef: req.RawRef,
	})
	if err != nil {
		if errors.Is(err, channelinbox.ErrInvalidEvent) {
			writeErrCode(w, http.StatusBadRequest, "invalid_event", err.Error(), "")
			return
		}
		writeErrCode(w, http.StatusInternalServerError, "observe_ingest_failed", err.Error(), "")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"inserted": record.Inserted, "observe_count": record.ObserveCount, "event": record.Event,
	})
}

// fulfillmentGetChannelEvent 按 event_id + source 读取观察记录。
func (s *Server) fulfillmentGetChannelEvent(w http.ResponseWriter, r *http.Request) {
	eventID := strings.TrimSpace(chi.URLParam(r, "eventID"))
	source := channelinbox.Source(strings.TrimSpace(r.URL.Query().Get("source")))
	if source == "" {
		source = channelinbox.SourceManual
	}
	record, err := s.fulfillmentObserve.GetEvent(r.Context(), eventID, source)
	if err != nil {
		if errors.Is(err, channelinbox.ErrNotFound) {
			writeErrCode(w, http.StatusNotFound, "not_found", "观察事件不存在", "")
			return
		}
		writeErrCode(w, http.StatusInternalServerError, "observe_get_failed", err.Error(), "")
		return
	}
	writeJSON(w, http.StatusOK, record)
}
