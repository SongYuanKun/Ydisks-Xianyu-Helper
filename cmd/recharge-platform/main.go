// Package main 为直充worker提供只读平台核验CLI；登录态只在内存中解密。
package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	_ "modernc.org/sqlite"
	"xianyu-go/internal/adapter/rechargeverify"
	"xianyu-go/internal/xianyu/mtop"
)

// readCredential 只读已启用账号的加密Cookie；不迁移数据库、不读取订单缓存。
func readCredential(ctx context.Context, database, account string) (string, error) {
	// connection、err 是只读SQLite连接，凭据错误不能带出数据库内容。
	connection, err := sql.Open("sqlite", "file:"+database+"?mode=ro")
	if err != nil {
		return "", errors.New("credential_database_failed")
	}
	defer connection.Close()
	// value 保存受限生命周期的凭据密文或兼容旧明文，禁止输出。
	var value string
	if err = connection.QueryRowContext(ctx, `SELECT c.value FROM cookies c JOIN cookie_status s ON s.cookie_id=c.id WHERE c.id=? AND s.enabled=1`, account).Scan(&value); err != nil {
		return "", errors.New("credential_read_failed")
	}
	if !strings.HasPrefix(value, "enc:v1:") {
		return value, nil
	}
	// key、digest 复用主应用同一加密协议；明文密钥只来自受限环境变量。
	key := os.Getenv("XIANYU_DATA_KEY")
	if key == "" {
		return "", errors.New("credential_key_missing")
	}
	// digest 是主应用AES-256密钥派生结果，禁止序列化或记录。
	digest := sha256.Sum256([]byte(key))
	// block、err 是AES加密原语，不输出密钥或密文错误细节。
	block, err := aes.NewCipher(digest[:])
	if err != nil {
		return "", errors.New("credential_decryption_failed")
	}
	// aead、err 使用与主应用一致的AES-GCM协议。
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", errors.New("credential_decryption_failed")
	}
	// raw、err 保存仅在此次读取中存在的密文及随机nonce。
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(value, "enc:v1:"))
	if err != nil || len(raw) < aead.NonceSize() {
		return "", errors.New("credential_decryption_failed")
	}
	// plain、err 必须校验账号绑定的附加认证数据，禁止跨账号解密。
	plain, err := aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], []byte("cookie\x00"+account))
	if err != nil {
		return "", errors.New("credential_decryption_failed")
	}
	return string(plain), nil
}

// main 以固定安全错误码输出核验结果；实际Cookie、Token和平台正文从不进入输出。
func main() {
	// database、account、item、order、since 是worker传入的公开订单范围参数。
	database := flag.String("db", "/app/data/data/xianyu_data.db", "只读主应用数据库")
	// account 是调用方显式传入的已授权卖家账号，禁止使用本机默认账号。
	account := flag.String("account", "", "卖家账号（必填）")
	// item 是已授权的唯一闲鱼商品。
	item := flag.String("item", "1087671602332", "闲鱼商品")
	// order 非空时执行采购前的第二次独立核验。
	order := flag.String("order", "", "独立核验订单号")
	// since 限定首次启用之后的平台订单，单位Unix秒。
	since := flag.Int64("since", time.Now().Unix(), "首次启用时间")
	flag.Parse()
	if strings.TrimSpace(*account) == "" {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"ok": false, "reason": "account_required"})
		os.Exit(2)
	}
	// ctx、cancel 限定一次完整核验，失败时worker保留任务而不采购。
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	// client 沿用主应用官方MTOP协议，禁用日志避免泄漏平台请求。
	client := mtop.NewClient()
	client.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	// verifier 每次读取主应用最新凭据，但不会修改主数据库。
	verifier := rechargeverify.Verifier{Platform: client, Credentials: func(readCtx context.Context, id string) (string, error) {
		return readCredential(readCtx, *database, id)
	}}
	// output、err 保存不含凭据的业务核验结果及固定错误码。
	output := map[string]any{"ok": true, "checked_at": time.Now().Unix()}
	// err 保留核验失败的固定原因，不输出平台正文。
	var err error
	if *order != "" {
		output["order"], err = verifier.Verify(ctx, *account, *order)
	} else {
		output["orders"], err = verifier.Discover(ctx, *account, *item, *since)
	}
	if err != nil {
		output = map[string]any{"ok": false, "reason": err.Error()}
	}
	_ = json.NewEncoder(os.Stdout).Encode(output)
	if err != nil {
		os.Exit(1)
	}
}
