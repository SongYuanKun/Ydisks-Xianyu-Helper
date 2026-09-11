package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	fulfillmentapi "xianyu-go/internal/fulfillmentcore/api"
	"xianyu-go/internal/fulfillmentcore/channelinbox"
	"xianyu-go/internal/fulfillmentcore/role"
	"xianyu-go/internal/fulfillmentcore/writegate"
	"xianyu-go/internal/logging"
	"xianyu-go/internal/logsafe"
)

// runRoleSkeleton 启动 S0 五角色骨架：观察收件、双重写门禁与最小 HTTP，不装配 Ydisks 全量 worker。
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

	// inboxPath 是独立于 Ydisks 主库的 observe-only 收件箱文件。
	inboxPath := filepath.Join(resolveRoleDataDir(startup.dataDir), "fulfillment_channel_inbox.db")
	// err 表示创建收件箱父目录失败。
	if err := os.MkdirAll(filepath.Dir(inboxPath), 0o700); err != nil {
		return fmt.Errorf("创建履约收件箱目录失败: %w", err)
	}
	// store、storeErr 是 SQLite 收件箱。
	store, storeErr := channelinbox.OpenSQLiteStore(ctx, inboxPath)
	if storeErr != nil {
		return storeErr
	}
	defer func() { _ = store.Close() }()
	// inbox、inboxErr 是收件领域服务。
	inbox, inboxErr := channelinbox.NewService(store)
	if inboxErr != nil {
		return inboxErr
	}
	// gate 默认双重关闭全部不可逆外部写。
	gate := writegate.New()
	// server、serverErr 是角色 HTTP 骨架。
	server, serverErr := fulfillmentapi.NewServer(fulfillmentapi.Config{
		Role:   parsedRole,
		Addr:   opts.addr,
		Inbox:  inbox,
		Gate:   gate,
		Logger: logger,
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
