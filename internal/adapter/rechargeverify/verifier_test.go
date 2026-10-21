package rechargeverify

import (
	"context"
	"errors"
	"testing"
	"time"

	"xianyu-go/internal/xianyu/mtop"
)

// fakePlatform 注入平台分页与独立详情，测试从不连接外网。
type fakePlatform struct {
	// pages 保存按页码索引的已售订单快照。
	pages []*mtop.SoldOrdersPage
	// detail 保存独立详情响应。
	detail *mtop.OrderDetailResult
}

// FetchSoldOrdersPage 仅返回显式注入页面，缺页模拟不完整平台分页。
func (f fakePlatform) FetchSoldOrdersPage(_ context.Context, _ string, page, _ int) (*mtop.SoldOrdersPage, error) {
	if page > len(f.pages) {
		return nil, errors.New("missing page")
	}
	return f.pages[page-1], nil
}

// FetchOrderDetail 返回与列表独立的详情快照供身份交叉核验。
func (f fakePlatform) FetchOrderDetail(context.Context, string, string) (*mtop.OrderDetailResult, error) {
	return f.detail, nil
}

// TestVerifierRejectsIncompleteOrConflictingEvidence 覆盖缺数量、买家冲突、退款和分页丢失，均不能生成采购证据。
func TestVerifierRejectsIncompleteOrConflictingEvidence(t *testing.T) {
	// now 固定平台快照时间与订单创建边界。
	now := time.Now().UTC()
	// cases 改变一种独立证据，使未核验结果不能被当作付款事实。
	cases := []string{"valid", "quantity_missing", "list_quantity_missing", "buyer_conflict", "amount_conflict", "refunded", "page_missing", "duplicate_page", "total_incomplete", "wrong_account"}
	for /* name 表示当前证据失败场景。 */ _, name := range cases {
		t.Run(name, func(t *testing.T) {
			// detail 与 list 是两个独立平台读取结果，不共享身份来源。
			detail := &mtop.OrderDetailResult{OrderID: "o1", ItemID: "i1", BuyerID: "b1", Quantity: "1", QuantityPresent: true, Amount: "14.90", OrderStatus: "2"}
			// list 明确携带数量、付款状态和平台创建时间。
			list := &mtop.SoldOrdersPage{Items: []mtop.SoldOrder{{OrderID: "o1", ItemID: "i1", BuyerID: "b1", Quantity: "1", QuantityPresent: true, Amount: "14.90", OrderStatus: "pending_ship", CreatedAt: now.Add(-time.Minute).Format(time.RFC3339)}}}
			// pages、cookie 保存该场景的分页和实际请求账号。
			pages, cookie := []*mtop.SoldOrdersPage{list}, "unb=a1; _m_h5_tk=test;"
			switch name {
			case "quantity_missing":
				detail.QuantityPresent = false
			case "list_quantity_missing":
				list.Items[0].QuantityPresent = false
			case "total_incomplete":
				list.TotalCount = 2
			case "buyer_conflict":
				detail.BuyerID = "other"
			case "amount_conflict":
				detail.Amount = "1.00"
			case "refunded":
				detail.OrderStatus = "5"
			case "page_missing":
				list.NextPage = true
			case "duplicate_page":
				list.NextPage = true
				pages = append(pages, list)
			case "wrong_account":
				cookie = "unb=other; _m_h5_tk=test;"
			}
			// verifier 只读取测试平台与凭据，不依赖可编辑的本地订单。
			verifier := Verifier{Platform: fakePlatform{pages: pages, detail: detail}, Credentials: func(context.Context, string) (string, error) { return cookie, nil }}
			// order、err 是独立核验结果；仅完整有效场景允许成功。
			order, err := verifier.Verify(context.Background(), "a1", "o1")
			if (err == nil) != (name == "valid") {
				t.Fatalf("unexpected verification outcome: %v", err)
			}
			if err == nil && (order.AmountCents != 1490 || order.Quantity != 1 || order.BuyerID != "b1") {
				t.Fatal("verified identity or amount changed")
			}
		})
	}
}
