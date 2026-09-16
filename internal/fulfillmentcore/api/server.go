// Package api 提供履约角色进程的最小 HTTP 入口（健康检查、观察收件、回调/领取 stub）。
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"xianyu-go/internal/fulfillmentcore/channelinbox"
	"xianyu-go/internal/fulfillmentcore/role"
	"xianyu-go/internal/fulfillmentcore/w1"
	"xianyu-go/internal/fulfillmentcore/w2"
	"xianyu-go/internal/fulfillmentcore/writegate"
	"xianyu-go/internal/logsafe"
)

// Config 描述角色 HTTP 服务启动参数。
type Config struct {
	// Role 是当前进程角色。
	Role role.Role
	// Addr 是监听地址，例如 :59188。
	Addr string
	// Inbox 是可选的规范化事件收件服务。
	Inbox *channelinbox.Service
	// Contracts 是可选的 W1 经营合同服务。
	Contracts *w1.Service
	// Purchases 是可选的 W2 采购控制服务。
	Purchases *w2.Service
	// Gate 是外部写双重门禁。
	Gate *writegate.Gate
	// Logger 是结构化日志器。
	Logger *slog.Logger
}

// Server 是角色骨架 HTTP 服务。
type Server struct {
	cfg        Config
	httpServer *http.Server
	listener   net.Listener
}

// NewServer 校验依赖并构造尚未监听的 HTTP 服务。
func NewServer(cfg Config) (*Server, error) {
	if cfg.Gate == nil {
		return nil, errors.New("writegate 不能为空")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if strings.TrimSpace(cfg.Addr) == "" {
		cfg.Addr = ":59188"
	}
	// capabilities 决定路由装配。
	capabilities := role.CapabilitiesOf(cfg.Role)
	if capabilities.ObserveEvents && cfg.Inbox == nil {
		return nil, errors.New("具备观察能力的角色必须提供 channelinbox.Service")
	}
	if capabilities.ManageContracts && cfg.Contracts == nil {
		return nil, errors.New("具备合同管理能力的角色必须提供 w1.Service")
	}
	if capabilities.ManagePurchases && cfg.Purchases == nil {
		return nil, errors.New("具备采购控制能力的角色必须提供 w2.Service")
	}
	// router 挂载健康检查与角色能力路由。
	router := chi.NewRouter()
	// server 是返回对象，闭包内需要引用门禁与收件服务。
	server := &Server{cfg: cfg}
	router.Get("/", server.handleRoot)
	router.Get("/health", server.handleHealth)
	if capabilities.ObserveEvents {
		router.Post("/internal/v1/channel-events", server.handleIngestEvent)
	}
	if capabilities.AcceptSupplierCallback {
		router.Post("/callbacks/suppliers/{supplier}", server.handleSupplierCallback)
	}
	if capabilities.ExposeClaimStub {
		router.Post("/claim/{token}/reveal", server.handleClaimReveal)
	}
	if capabilities.ManageContracts {
		router.Post("/internal/v1/operating-policies/activate", server.handleActivatePolicy)
		router.Post("/internal/v1/operating-policies/stop-new-orders", server.handleStopNewOrders)
		router.Post("/internal/v1/order-identities", server.handleRegisterOrderIdentity)
		router.Post("/internal/v1/fulfillment-plans", server.handleProposePlan)
		router.Post("/internal/v1/fulfillment-plans/approve", server.handleApprovePlan)
	}
	if capabilities.ManagePurchases {
		router.Post("/internal/v1/order-facts/verify", server.handleVerifyOrderFact)
		router.Post("/internal/v1/reservations", server.handleReserveResource)
		router.Post("/internal/v1/action-leases", server.handleClaimActionLease)
		router.Post("/internal/v1/purchases/execute", server.handleExecutePurchase)
		router.Post("/internal/v1/purchases/verify-original", server.handleVerifyOriginalPurchase)
	}
	server.httpServer = &http.Server{
		Addr:              cfg.Addr,
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
	}
	return server, nil
}

// Bind 同步占用监听端口。
func (s *Server) Bind() error {
	// listener、err 是端口绑定结果。
	listener, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("绑定履约角色端口失败: %w", err)
	}
	s.listener = listener
	s.httpServer.Addr = listener.Addr().String()
	return nil
}

// Start 开始服务请求；调用前必须成功 Bind。
func (s *Server) Start(ctx context.Context) error {
	if s.listener == nil {
		return errors.New("履约角色 HTTP 尚未 Bind")
	}
	// errCh 接收 ListenAndServe 退出错误。
	errCh := make(chan error, 1)
	go func() {
		// serveErr 是监听循环退出原因。
		serveErr := s.httpServer.Serve(s.listener)
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			return
		}
		errCh <- nil
	}()
	select {
	case <-ctx.Done():
		return nil
	// serveErr 是监听循环结束后上报给调用方的错误。
	case serveErr := <-errCh:
		return serveErr
	}
}

// Wait 等待服务退出；骨架阶段与 Start 共用生命周期，直接返回 nil。
func (s *Server) Wait() error {
	return nil
}

// Stop 在预算内关闭 HTTP 服务。
func (s *Server) Stop(ctx context.Context) error {
	if s.httpServer == nil {
		return nil
	}
	return s.httpServer.Shutdown(ctx)
}

// Addr 返回实际监听地址。
func (s *Server) Addr() string {
	if s.listener != nil {
		return s.listener.Addr().String()
	}
	return s.cfg.Addr
}

// handleRoot 返回测试部署可打开的状态页（非完整运营前端）。
func (s *Server) handleRoot(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>闲鱼履约测试 · control</title>
<style>
  :root { color-scheme: light; --bg:#f3efe6; --ink:#1c1917; --muted:#57534e; --line:#d6d3d1; --ok:#166534; }
  body { margin:0; min-height:100vh; font:16px/1.5 "IBM Plex Sans","Segoe UI",sans-serif; color:var(--ink); background:
    radial-gradient(circle at 12% 18%, #fde68a55, transparent 42%),
    radial-gradient(circle at 88% 0%, #bbf7d055, transparent 36%),
    var(--bg); }
  main { max-width:40rem; margin:0 auto; padding:4.5rem 1.25rem 3rem; }
  h1 { margin:0 0 .5rem; font:700 2rem/1.15 "Source Serif 4",Georgia,serif; }
  p { margin:0 0 1rem; color:var(--muted); }
  .meta { display:grid; gap:.55rem; padding:1rem 0; border-top:1px solid var(--line); border-bottom:1px solid var(--line); }
  .meta div { display:flex; justify-content:space-between; gap:1rem; }
  .ok { color:var(--ok); font-weight:600; }
  a { color:var(--ink); }
</style>
</head>
<body>
<main>
  <h1>闲鱼履约测试</h1>
  <p>当前为 observe-only 的 control 角色入口，不含完整运营前端与自动采购。</p>
  <div class="meta">
    <div><span>角色</span><strong>`+string(s.cfg.Role)+`</strong></div>
    <div><span>模式</span><strong class="ok">observe-only</strong></div>
    <div><span>探活</span><a href="/health">/health</a></div>
  </div>
</main>
</body>
</html>`)
}

// handleHealth 返回角色、观察模式与外部写门禁快照。
func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	// body 是健康检查 JSON。
	body := map[string]any{
		"ok":           true,
		"role":         string(s.cfg.Role),
		"observe_only": true,
		"write_gate":   s.cfg.Gate.Snapshot(),
	}
	writeJSON(w, http.StatusOK, body)
}

// ingestRequest 是观察收件 HTTP 请求体。
type ingestRequest struct {
	EventID       string `json:"event_id"`
	Source        string `json:"source"`
	AccountID     string `json:"account_id"`
	XianyuOrderID string `json:"xianyu_order_id"`
	ItemID        string `json:"item_id"`
	BuyerID       string `json:"buyer_id"`
	Status        string `json:"status"`
	Quantity      int    `json:"quantity"`
	Amount        string `json:"amount"`
	OccurredAt    string `json:"occurred_at"`
	ObservedAt    string `json:"observed_at"`
	RawRef        string `json:"raw_ref"`
}

// handleIngestEvent 接收规范化事件并只做持久化去重。
func (s *Server) handleIngestEvent(w http.ResponseWriter, r *http.Request) {
	// req 是解码后的请求体。
	var req ingestRequest
	// err 表示请求体 JSON 解码失败。
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON"})
		return
	}
	// event 是规范化领域事件。
	event := channelinbox.Event{
		EventID:       req.EventID,
		Source:        channelinbox.Source(req.Source),
		AccountID:     req.AccountID,
		XianyuOrderID: req.XianyuOrderID,
		ItemID:        req.ItemID,
		BuyerID:       req.BuyerID,
		Status:        req.Status,
		Quantity:      req.Quantity,
		Amount:        req.Amount,
		RawRef:        req.RawRef,
	}
	if req.OccurredAt != "" {
		// occurred、parseErr 是发生时间解析结果。
		occurred, parseErr := time.Parse(time.RFC3339Nano, req.OccurredAt)
		if parseErr != nil {
			occurred, parseErr = time.Parse(time.RFC3339, req.OccurredAt)
			if parseErr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "occurred_at 必须是 RFC3339"})
				return
			}
		}
		event.OccurredAt = occurred
	}
	if req.ObservedAt != "" {
		// observed、parseErr 是观测时间解析结果。
		observed, parseErr := time.Parse(time.RFC3339Nano, req.ObservedAt)
		if parseErr != nil {
			observed, parseErr = time.Parse(time.RFC3339, req.ObservedAt)
			if parseErr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "observed_at 必须是 RFC3339"})
				return
			}
		}
		event.ObservedAt = observed
	}
	// record、ingestErr 是收件结果。
	record, ingestErr := s.cfg.Inbox.Ingest(r.Context(), event)
	if ingestErr != nil {
		if errors.Is(ingestErr, channelinbox.ErrInvalidEvent) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": ingestErr.Error()})
			return
		}
		s.cfg.Logger.Error("渠道事件收件失败", "err", logsafe.Error(ingestErr))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "收件失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"inserted":      record.Inserted,
		"observe_count": record.ObserveCount,
		"event_id":      record.Event.EventID,
		"source":        record.Event.Source,
		"first_seen_at": record.FirstSeenAt.UTC().Format(time.RFC3339Nano),
		"last_seen_at":  record.LastSeenAt.UTC().Format(time.RFC3339Nano),
	})
}

// handleSupplierCallback 把回调原文引用写入收件箱，不触发采购。
func (s *Server) handleSupplierCallback(w http.ResponseWriter, r *http.Request) {
	// err 表示采购写门禁检查结果；S0 期望始终拒绝。
	if err := s.cfg.Gate.Allow(writegate.ActionPurchase); err == nil {
		// 防御保护：即便门禁被误开，回调入口也不得在 S0 直接采购。
		writeJSON(w, http.StatusConflict, map[string]string{"error": "S0 回调入口禁止采购"})
		return
	}
	// supplier 是路径中的供应商标识。
	supplier := chi.URLParam(r, "supplier")
	// body、readErr 是受限读取的回调原文。
	body, readErr := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if readErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "读取回调失败"})
		return
	}
	if s.cfg.Inbox == nil {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "accepted_untrusted", "supplier": supplier})
		return
	}
	// eventID 用方法、供应商与原文长度构成稳定弱键，避免把完整正文当主键。
	eventID := fmt.Sprintf("%s:%s:%d", r.Method, supplier, len(body))
	// rawRef 是脱敏后的证据引用。
	rawRef := fmt.Sprintf("supplier=%s;bytes=%d;content-type=%s", supplier, len(body), r.Header.Get("Content-Type"))
	// w2Seen 是 W2 供应商 inbox 观测次数；0 表示未写入。
	var w2Seen int64
	// w2EventID 是 W2 inbox 事件 ID。
	var w2EventID string
	if s.cfg.Purchases != nil {
		// ingested、ingestW2Err 是采购侧 inbox 结果。
		ingested, ingestW2Err := s.cfg.Purchases.IngestSupplierEvent(r.Context(), supplier, eventID, rawRef)
		if ingestW2Err != nil {
			s.cfg.Logger.Error("W2 供应商回调收件失败", "err", logsafe.Error(ingestW2Err))
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "W2 回调收件失败"})
			return
		}
		w2Seen = ingested.SeenCount
		w2EventID = ingested.EventID
	}
	if s.cfg.Inbox == nil {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"status":      "accepted_untrusted",
			"supplier":    supplier,
			"w2_event_id": w2EventID,
			"w2_seen":     w2Seen,
		})
		return
	}
	// record、ingestErr 是不可信回调的收件结果。
	record, ingestErr := s.cfg.Inbox.Ingest(r.Context(), channelinbox.Event{
		EventID: eventID,
		Source:  channelinbox.SourceSupplierCallback,
		RawRef:  rawRef,
	})
	if ingestErr != nil {
		s.cfg.Logger.Error("供应商回调收件失败", "err", logsafe.Error(ingestErr))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "回调收件失败"})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"status":        "accepted_untrusted",
		"inserted":      record.Inserted,
		"observe_count": record.ObserveCount,
		"event_id":      record.Event.EventID,
		"w2_event_id":   w2EventID,
		"w2_seen":       w2Seen,
	})
}

// handleClaimReveal S0 stub：写门禁拒绝真实揭示。
func (s *Server) handleClaimReveal(w http.ResponseWriter, _ *http.Request) {
	// err 表示领取揭示写门禁检查结果；S0 期望拒绝。
	if err := s.cfg.Gate.Allow(writegate.ActionClaimReveal); err != nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "领取揭示已关闭（observe-only）"})
		return
	}
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "领取揭示尚未实现"})
}

// writeJSON 写出 JSON 响应。
func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
