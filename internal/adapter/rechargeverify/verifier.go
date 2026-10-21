// Package rechargeverify 从两个独立平台接口核验直充订单，不读取本地订单缓存。
package rechargeverify

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"xianyu-go/internal/xianyu/mtop"
	"xianyu-go/internal/xianyu/protocol"
)

// Platform 是只读平台订单能力；测试与生产均须提供完整已售分页和独立详情。
type Platform interface {
	// FetchSoldOrdersPage 读取指定账号的一页已售订单，任何未知响应返回错误。
	FetchSoldOrdersPage(context.Context, string, int, int) (*mtop.SoldOrdersPage, error)
	// FetchOrderDetail 独立读取平台订单详情，不从本地缓存补齐字段。
	FetchOrderDetail(context.Context, string, string) (*mtop.OrderDetailResult, error)
}

// Order 是传给直充worker的可信快照；JSON不含登录态或买家手机号。
type Order struct {
	// OrderID 是独立平台确认的订单号。
	OrderID string `json:"order_id"`
	// AccountID 是实际请求Cookie中的卖家身份。
	AccountID string `json:"account_id"`
	// ItemID 是已付款的指定商品。
	ItemID string `json:"item_id"`
	// BuyerID 是订单付款买家，用于绑定聊天消息来源。
	BuyerID string `json:"buyer_id"`
	// Quantity 是两个接口一致且显式提供的购买数量。
	Quantity int `json:"quantity"`
	// AmountCents 是人民币成交金额，使用整数分而非浮点数。
	AmountCents int64 `json:"amount_cents"`
	// CreatedAt 是平台订单创建时间，单位为Unix秒。
	CreatedAt int64 `json:"created_at"`
	// VerifiedAt 是此次独立核验时间，单位为Unix秒。
	VerifiedAt int64 `json:"verified_at"`
}

// Verifier 按调用读取当前凭据；明文只在此次请求上下文中存活，不记录日志。
type Verifier struct {
	// Platform 注入仅能读取平台订单的接口。
	Platform Platform
	// Credentials 只读取账号登录凭据，不得读取本地订单作为付款证据。
	Credentials func(context.Context, string) (string, error)
}

// MoneyCents 严格解析人民币金额；兼容平台人民币符号，拒绝其他币种与多余精度。
func MoneyCents(raw string) (int64, error) {
	raw = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(raw), "¥"), "￥"))
	if !regexp.MustCompile(`^(0|[1-9][0-9]{0,8})(\.[0-9]{1,2})?$`).MatchString(raw) {
		return 0, errors.New("invalid_money")
	}
	// parts 分隔整数元与最多两位小数，避免浮点累计误差。
	parts := strings.Split(raw, ".")
	// yuan 是已限制长度的整数元，不会溢出整数分。
	yuan, _ := strconv.ParseInt(parts[0], 10, 64)
	// cents 保存不足一元的补齐小数。
	var cents int64
	if len(parts) == 2 {
		cents, _ = strconv.ParseInt((parts[1] + "0")[:2], 10, 64)
	}
	if yuan*100+cents <= 0 {
		return 0, errors.New("invalid_money")
	}
	return yuan*100 + cents, nil
}

// load 完整读取实际卖家的已售列表；缺页、重复订单或超分页上限均拒绝。
func (v Verifier) load(ctx context.Context, account string) (context.Context, string, []mtop.SoldOrder, error) {
	// cookie、err 保存只读凭据结果，错误统一为固定码，禁止泄漏Cookie。
	cookie, err := v.Credentials(ctx, account)
	if err != nil || protocol.TransCookies(cookie)["unb"] != account {
		return ctx, "", nil, errors.New("account_mismatch")
	}
	ctx, _ = mtop.WithFlatCookieSession(ctx, cookie)
	if protocol.SignToken(cookie) == "" {
		// refresher 仅在官方客户端支持临时Token恢复时使用，不合成凭据。
		refresher, ok := v.Platform.(interface {
			RefreshTokenContext(context.Context, string) (*mtop.RefreshResult, error)
		})
		if !ok {
			return ctx, "", nil, errors.New("token_missing")
		}
		// refreshed、refreshErr 是官方Token恢复结果，错误正文不外传。
		refreshed, refreshErr := refresher.RefreshTokenContext(ctx, cookie)
		if refreshErr != nil {
			return ctx, "", nil, errors.New("platform_token_failed")
		}
		cookie = refreshed.UpdatedCookies
	}
	// seen、orders 保证全部分页中每个订单只出现一次。
	seen, orders := map[string]bool{}, []mtop.SoldOrder{}
	for /* page 表示从1开始的完整分页序号。 */ page := 1; page <= 100; page++ {
		// result、pageErr 是这一页的平台只读结果。
		result, pageErr := v.Platform.FetchSoldOrdersPage(ctx, cookie, page, 30)
		if pageErr != nil || result == nil || (result.NextPage && len(result.Items) == 0) {
			return ctx, "", nil, errors.New("platform_list_failed")
		}
		for /* order 表示本页的一笔平台订单。 */ _, order := range result.Items {
			if order.OrderID == "" || seen[order.OrderID] {
				return ctx, "", nil, errors.New("pagination_conflict")
			}
			seen[order.OrderID] = true
			orders = append(orders, order)
		}
		if !result.NextPage {
			if result.TotalCount > 0 && result.TotalCount != len(orders) {
				return ctx, "", nil, errors.New("pagination_incomplete")
			}
			return ctx, cookie, orders, nil
		}
	}
	return ctx, "", nil, errors.New("pagination_incomplete")
}

// verifyOne 交叉核对列表与独立详情的显式身份、付款、数量、金额和创建时间。
func (v Verifier) verifyOne(ctx context.Context, cookie, account string, listed mtop.SoldOrder) (Order, error) {
	// detail、err 是按平台订单号发起的独立详情查询。
	detail, err := v.Platform.FetchOrderDetail(ctx, cookie, listed.OrderID)
	if err != nil || detail == nil || detail.IdentityConflict || !detail.QuantityPresent || detail.OrderID != listed.OrderID || detail.ItemID != listed.ItemID || detail.BuyerID != listed.BuyerID || listed.ItemID == "" || listed.BuyerID == "" {
		return Order{}, errors.New("detail_identity_failed")
	}
	if listed.OrderStatus != "pending_ship" || detail.OrderStatus != "2" {
		return Order{}, errors.New("order_not_paid")
	}
	// quantity、quantityErr 拒绝缺失默认值、非法整数和不同接口数量冲突。
	quantity, quantityErr := strconv.Atoi(listed.Quantity)
	if quantityErr != nil || !listed.QuantityPresent || quantity < 1 || quantity > 10000 || detail.Quantity != listed.Quantity {
		return Order{}, errors.New("quantity_failed")
	}
	// amount、amountErr 与 detailAmount、detailAmountErr 分别来自两个独立付款金额。
	amount, amountErr := MoneyCents(listed.Amount)
	// detailAmount、detailAmountErr 不允许取列表金额填补详情缺失。
	detailAmount, detailAmountErr := MoneyCents(detail.Amount)
	if amountErr != nil || detailAmountErr != nil || amount != detailAmount {
		return Order{}, errors.New("amount_failed")
	}
	// created、createdErr 是平台归一化的UTC订单创建时间。
	created, createdErr := time.Parse(time.RFC3339, listed.CreatedAt)
	if createdErr != nil {
		created, createdErr = time.Parse("2006-01-02 15:04:05", listed.CreatedAt)
	}
	if createdErr != nil || created.After(time.Now().Add(time.Minute)) {
		return Order{}, errors.New("created_at_failed")
	}
	return Order{OrderID: listed.OrderID, AccountID: account, ItemID: listed.ItemID, BuyerID: listed.BuyerID, Quantity: quantity, AmountCents: amount, CreatedAt: created.Unix(), VerifiedAt: time.Now().Unix()}, nil
}

// Verify 独立读取完整列表和详情；任何不确定证据都返回固定错误码且不生成可信结果。
func (v Verifier) Verify(ctx context.Context, account, orderID string) (Order, error) {
	// readCtx、cookie、orders、err 保存一次完整平台核验会话。
	readCtx, cookie, orders, err := v.load(ctx, account)
	if err != nil {
		return Order{}, err
	}
	for /* order 表示已完成分页中的候选订单。 */ _, order := range orders {
		if order.OrderID == orderID {
			return v.verifyOne(readCtx, cookie, account, order)
		}
	}
	return Order{}, errors.New("order_not_found")
}

// Discover 只发现指定商品、启用之后的待发货订单；每笔再用独立详情核验。
func (v Verifier) Discover(ctx context.Context, account, item string, enabledAt int64) ([]Order, error) {
	// readCtx、cookie、orders、err 是完整已售分页快照。
	readCtx, cookie, orders, err := v.load(ctx, account)
	if err != nil {
		return nil, err
	}
	// verified 仅包含两个平台接口都确认的新付款订单。
	verified := []Order{}
	for /* listed 表示指定商品的一笔平台订单候选。 */ _, listed := range orders {
		if listed.ItemID != item || listed.OrderStatus != "pending_ship" {
			continue
		}
		// order、verifyErr 不以本地订单或观察事件补齐任何缺失证据。
		order, verifyErr := v.verifyOne(readCtx, cookie, account, listed)
		if verifyErr != nil {
			return nil, verifyErr
		}
		if order.CreatedAt >= enabledAt {
			verified = append(verified, order)
		}
	}
	return verified, nil
}
