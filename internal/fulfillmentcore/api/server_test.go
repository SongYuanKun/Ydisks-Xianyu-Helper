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
	// server、newErr 是角色 HTTP 服务。
	server, newErr := api.NewServer(api.Config{
		Role:      roleName,
		Addr:      "127.0.0.1:0",
		Inbox:     inbox,
		Contracts: contracts,
		Gate:      writegate.New(),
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
