package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	fulfillmentapi "xianyu-go/internal/fulfillmentcore/api"
	"xianyu-go/internal/fulfillmentcore/channelinbox"
	"xianyu-go/internal/fulfillmentcore/coredb"
	"xianyu-go/internal/fulfillmentcore/role"
	"xianyu-go/internal/fulfillmentcore/w1"
	"xianyu-go/internal/fulfillmentcore/w2"
	"xianyu-go/internal/fulfillmentcore/writegate"
	"xianyu-go/internal/logging"
	"xianyu-go/internal/logsafe"
)

// runRoleSkeleton 启动角色骨架：观察收件、W1 合同、双重写门禁与最小 HTTP，不装配 Ydisks 全量 worker。
func runRoleSkeleton(parent context.Context, opts serverOptions, parsedRole role.Role) error {
	// ctx、cancel 是角色进程取消上下文。
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	// startup、prepErr 复用目录/日志/密钥准备，确保数据目录权限一致。
	startup, prepErr := prepareServerStartup(&opts)
	if prepErr != nil {
		return prepErr
	}
	// logWriter、closeLog、logErr 管理角色进程日志输出。
	logWriter, closeLog, logErr := openServerLogWriter(startup.dataDir)
	if logErr != nil {
		return logErr
	}
	defer closeLog()
	// logger 是角色进程结构化日志器。
	logger := logging.NewLogger(logWriter, startup.resolvedLogFormat)
	slog.SetDefault(logger)

	// corePath 是独立于 Ydisks 主库的履约核心库文件。
	corePath := filepath.Join(resolveRoleDataDir(startup.dataDir), "fulfillment_core.db")
	// err 表示创建核心库父目录失败。
	if err := os.MkdirAll(filepath.Dir(corePath), 0o700); err != nil {
		return fmt.Errorf("创建履约核心目录失败: %w", err)
	}
	// core、coreErr 是履约核心数据库。
	core, coreErr := coredb.OpenSQLite(ctx, corePath)
	if coreErr != nil {
		return coreErr
	}
	defer func() { _ = core.Close() }()
	// inboxStore、inboxStoreErr 是共享核心库上的收件箱。
	inboxStore, inboxStoreErr := channelinbox.NewSQLStore(core.SQL)
	if inboxStoreErr != nil {
		return inboxStoreErr
	}
	// inbox、inboxErr 是收件领域服务。
	inbox, inboxErr := channelinbox.NewService(inboxStore)
	if inboxErr != nil {
		return inboxErr
	}
	// w1Store、w1StoreErr 是 W1 SQL 仓储。
	w1Store, w1StoreErr := w1.NewSQLStore(core.SQL)
	if w1StoreErr != nil {
		return w1StoreErr
	}
	// contracts、contractsErr 是经营合同服务。
	contracts, contractsErr := w1.NewService(w1Store)
	if contractsErr != nil {
		return contractsErr
	}
	// gate 默认双重关闭全部不可逆外部写。
	gate := writegate.New()
	// w2Store、w2StoreErr 是 W2 SQL 仓储。
	w2Store, w2StoreErr := w2.NewSQLStore(core.SQL)
	if w2StoreErr != nil {
		return w2StoreErr
	}
	// purchases、purchasesErr 是采购控制服务。
	purchases, purchasesErr := w2.NewService(w2Store, gate)
	if purchasesErr != nil {
		return purchasesErr
	}
	// server、serverErr 是角色 HTTP 骨架。
	server, serverErr := fulfillmentapi.NewServer(fulfillmentapi.Config{
		Role:      parsedRole,
		Addr:      opts.addr,
		Inbox:     inbox,
		Contracts: contracts,
		Purchases: purchases,
		Gate:      gate,
		Logger:    logger,
	})
	if serverErr != nil {
		return serverErr
	}
	// err 表示角色 HTTP 端口绑定失败。
	if err := server.Bind(); err != nil {
		return err
	}
	logger.Info("履约角色骨架已绑定", "role", string(parsedRole), "addr", server.Addr(), "observe_only", true)

	// startErrCh 接收 HTTP 服务异常退出。
	startErrCh := make(chan error, 1)
	go func() {
		startErrCh <- server.Start(ctx)
	}()

	select {
	case <-ctx.Done():
		// shutdownCtx 限制 HTTP 排空时间。
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), httpShutdownTimeout)
		defer shutdownCancel()
		// err 表示角色 HTTP 在关闭预算内未能排空。
		if err := server.Stop(shutdownCtx); err != nil {
			return fmt.Errorf("关闭履约角色 HTTP 失败: %w", err)
		}
		return nil
	// startErr 是 HTTP 监听循环退出时返回的错误。
	case startErr := <-startErrCh:
		if startErr != nil {
			return fmt.Errorf("履约角色 HTTP 退出: %s", logsafe.Error(startErr))
		}
		return nil
	}
}

// resolveRoleDataDir 在无桌面 dataDir 时回落到本地 data 目录。
func resolveRoleDataDir(dataDir string) string {
	if dataDir != "" {
		return dataDir
	}
	return "data"
}
