package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"xianyu-go/internal/fulfillmentcore/api"
	"xianyu-go/internal/fulfillmentcore/channelinbox"
	"xianyu-go/internal/fulfillmentcore/role"
	"xianyu-go/internal/fulfillmentcore/w1"
	"xianyu-go/internal/fulfillmentcore/w2"
	"xianyu-go/internal/fulfillmentcore/writegate"
)

// startTestServer 启动绑定到随机端口的角色 HTTP 服务并在测试结束时关闭。
func startTestServer(t *testing.T, roleName role.Role) *api.Server {
	t.Helper()
	// inbox、err 是观察收件服务。
	inbox, err := channelinbox.NewService(channelinbox.NewMemoryStore())
	if err != nil {
		t.Fatal(err)
	}
	// contracts、contractsErr 是 W1 合同服务。
	contracts, contractsErr := w1.NewService(w1.NewMemoryStore())
	if contractsErr != nil {
		t.Fatal(contractsErr)
	}
	// gate 是双重写门禁。
	gate := writegate.New()
	// purchases、purchasesErr 是 W2 采购服务。
	purchases, purchasesErr := w2.NewService(w2.NewMemoryStore(), gate)
	if purchasesErr != nil {
		t.Fatal(purchasesErr)
	}
	// server、newErr 是角色 HTTP 服务。
	server, newErr := api.NewServer(api.Config{
		Role:      roleName,
		Addr:      "127.0.0.1:0",
		Inbox:     inbox,
		Contracts: contracts,
		Purchases: purchases,
		Gate:      gate,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if newErr != nil {
		t.Fatal(newErr)
	}
	// err 表示测试服务绑定随机端口失败。
	if err := server.Bind(); err != nil {
		t.Fatal(err)
	}
	// ctx、cancel 控制服务生命周期。
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		// shutdownCtx、shutdownCancel 限制测试清理时的 HTTP 关闭预算。
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutdownCancel()
		_ = server.Stop(shutdownCtx)
	})
	go func() { _ = server.Start(ctx) }()
	return server
}

// TestRootServesStatusPage 验证根路径返回可打开的状态页而非 404。
func TestRootServesStatusPage(t *testing.T) {
	server := startTestServer(t, role.Control)
	resp, err := http.Get("http://" + server.Addr() + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码 %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if !bytes.Contains(body, []byte("observe-only")) || !bytes.Contains(body, []byte("/health")) {
		t.Fatalf("根路径页面内容异常: %s", text)
	}
}

// TestHealthExposesDisabledWriteGate 验证健康检查暴露双重关闭状态。
func TestHealthExposesDisabledWriteGate(t *testing.T) {
	// server 是 channel 角色测试服务。
	server := startTestServer(t, role.Channel)
	// resp、err 是健康检查响应。
	resp, err := http.Get("http://" + server.Addr() + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码 %d", resp.StatusCode)
	}
	// body 解码健康检查 JSON。
	var body map[string]any
	// err 表示健康检查响应 JSON 解码失败。
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["observe_only"] != true || body["role"] != "channel" {
		t.Fatalf("健康检查字段异常: %#v", body)
	}
}

// TestIngestDedupesOverHTTP 验证 HTTP 收件入口去重。
func TestIngestDedupesOverHTTP(t *testing.T) {
	// server 是 control 角色测试服务。
	server := startTestServer(t, role.Control)
	// payload 是同一事件的两次请求体。
	payload := []byte(`{"event_id":"http-1","source":"manual","xianyu_order_id":"o1","status":"paid"}`)
	// post 发送收件请求并返回 inserted 与 observe_count。
	post := func() (bool, float64) {
		// resp、err 是 HTTP 响应。
		resp, err := http.Post("http://"+server.Addr()+"/internal/v1/channel-events", "application/json", bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("状态码 %d", resp.StatusCode)
		}
		// body 保存响应 JSON。
		var body map[string]any
		// err 表示收件响应 JSON 解码失败。
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return body["inserted"].(bool), body["observe_count"].(float64)
	}
	// inserted1、count1 是首次结果。
	inserted1, count1 := post()
	// inserted2、count2 是重复结果。
	inserted2, count2 := post()
	if !inserted1 || count1 != 1 || inserted2 || count2 != 2 {
		t.Fatalf("去重结果异常: %v/%v then %v/%v", inserted1, count1, inserted2, count2)
	}
}

// TestClaimRevealForbiddenByWriteGate 验证领取揭示被门禁拒绝。
func TestClaimRevealForbiddenByWriteGate(t *testing.T) {
	// server 是 claim 角色测试服务。
	server := startTestServer(t, role.Claim)
	// resp、err 是揭示请求响应。
	resp, err := http.Post("http://"+server.Addr()+"/claim/token-1/reveal", "application/json", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("期望 403，实际 %d", resp.StatusCode)
	}
}

// TestW1HTTPFlowBlocksWithoutPolicyThenSucceeds 验证 W1 HTTP：无策略冲突，激活后可登记并提案。
func TestW1HTTPFlowBlocksWithoutPolicyThenSucceeds(t *testing.T) {
	// server 是 control 角色测试服务。
	server := startTestServer(t, role.Control)
	// base 是服务根地址。
	base := "http://" + server.Addr()
	// proposeResp、proposeErr 是无策略时的提案响应。
	proposeResp, proposeErr := http.Post(base+"/internal/v1/fulfillment-plans", "application/json", bytes.NewReader([]byte(`{"xianyu_order_id":"o1","internal_sku":"sku","quantity":1,"amount":"1"}`)))
	if proposeErr != nil {
		t.Fatal(proposeErr)
	}
	defer proposeResp.Body.Close()
	if proposeResp.StatusCode != http.StatusConflict {
		t.Fatalf("无策略时期望 409，实际 %d", proposeResp.StatusCode)
	}
	// activateResp、activateErr 是激活策略响应。
	activateResp, activateErr := http.Post(base+"/internal/v1/operating-policies/activate", "application/json", bytes.NewReader([]byte(`{"policy_id":"p-http","daily_order_limit":10}`)))
	if activateErr != nil {
		t.Fatal(activateErr)
	}
	defer activateResp.Body.Close()
	if activateResp.StatusCode != http.StatusOK {
		t.Fatalf("激活策略失败: %d", activateResp.StatusCode)
	}
	// orderResp、orderErr 是登记订单响应。
	orderResp, orderErr := http.Post(base+"/internal/v1/order-identities", "application/json", bytes.NewReader([]byte(`{"xianyu_order_id":"o1","quantity":1,"amount":"1"}`)))
	if orderErr != nil {
		t.Fatal(orderErr)
	}
	defer orderResp.Body.Close()
	if orderResp.StatusCode != http.StatusCreated {
		t.Fatalf("登记订单失败: %d", orderResp.StatusCode)
	}
	// planResp、planErr 是提案响应。
	planResp, planErr := http.Post(base+"/internal/v1/fulfillment-plans", "application/json", bytes.NewReader([]byte(`{"xianyu_order_id":"o1","internal_sku":"sku","quantity":1,"amount":"1"}`)))
	if planErr != nil {
		t.Fatal(planErr)
	}
	defer planResp.Body.Close()
	if planResp.StatusCode != http.StatusCreated {
		t.Fatalf("提案失败: %d", planResp.StatusCode)
	}
}

// TestCallbackAcceptedWithoutPurchase 验证回调仅收件且不因门禁打开而采购。
func TestCallbackAcceptedWithoutPurchase(t *testing.T) {
	// server 是 callback 角色测试服务。
	server := startTestServer(t, role.Callback)
	// resp、err 是回调收件响应。
	resp, err := http.Post("http://"+server.Addr()+"/callbacks/suppliers/xiaoxiao", "application/json", bytes.NewReader([]byte(`{"order":"1"}`)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("期望 202，实际 %d", resp.StatusCode)
	}
}

// TestPurchaseControlHTTPFlow 验证 W2 付款核验与门禁拒绝采购的 HTTP 路径。
func TestPurchaseControlHTTPFlow(t *testing.T) {
	// server 是 fulfillment 角色测试服务。
	server := startTestServer(t, role.Fulfillment)
	// verifyResp、verifyErr 是付款核验响应。
	verifyResp, verifyErr := http.Post("http://"+server.Addr()+"/internal/v1/order-facts/verify", "application/json", bytes.NewReader([]byte(`{"xianyu_order_id":"xy-http","source":"order_sync","amount":"5.00","status":"paid"}`)))
	if verifyErr != nil {
		t.Fatal(verifyErr)
	}
	defer verifyResp.Body.Close()
	if verifyResp.StatusCode != http.StatusOK {
		t.Fatalf("核验状态码 %d", verifyResp.StatusCode)
	}
	// verifyBody 保存核验 JSON。
	var verifyBody map[string]any
	if err := json.NewDecoder(verifyResp.Body).Decode(&verifyBody); err != nil {
		t.Fatal(err)
	}
	// order 是业务订单对象。
	order := verifyBody["business_order"].(map[string]any)
	// unitID 是履约单元。
	unitID := order["unit_id"].(string)
	// reserveResp、reserveErr 是预留响应。
	reserveResp, reserveErr := http.Post("http://"+server.Addr()+"/internal/v1/reservations", "application/json", bytes.NewReader([]byte(`{"unit_id":"`+unitID+`","amount":"5.00"}`)))
	if reserveErr != nil {
		t.Fatal(reserveErr)
	}
	defer reserveResp.Body.Close()
	if reserveResp.StatusCode != http.StatusOK {
		t.Fatalf("预留状态码 %d", reserveResp.StatusCode)
	}
	// leaseResp、leaseErr 是执行权响应。
	leaseResp, leaseErr := http.Post("http://"+server.Addr()+"/internal/v1/action-leases", "application/json", bytes.NewReader([]byte(`{"unit_id":"`+unitID+`","holder":"http-worker"}`)))
	if leaseErr != nil {
		t.Fatal(leaseErr)
	}
	defer leaseResp.Body.Close()
	if leaseResp.StatusCode != http.StatusCreated {
		t.Fatalf("执行权状态码 %d", leaseResp.StatusCode)
	}
	// leaseBody 保存执行权 JSON。
	var leaseBody map[string]any
	if err := json.NewDecoder(leaseResp.Body).Decode(&leaseBody); err != nil {
		t.Fatal(err)
	}
	// leaseID、generation 是 fencing 字段。
	leaseID := leaseBody["lease_id"].(string)
	generation := int64(leaseBody["generation"].(float64))
	// execPayload 是采购执行请求体。
	execPayload, _ := json.Marshal(map[string]any{
		"unit_id":    unitID,
		"lease_id":   leaseID,
		"generation": generation,
	})
	// execResp、execErr 是采购执行响应。
	execResp, execErr := http.Post("http://"+server.Addr()+"/internal/v1/purchases/execute", "application/json", bytes.NewReader(execPayload))
	if execErr != nil {
		t.Fatal(execErr)
	}
	defer execResp.Body.Close()
	if execResp.StatusCode != http.StatusConflict {
		t.Fatalf("门禁关闭时期望 409，实际 %d", execResp.StatusCode)
	}
}
