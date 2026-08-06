package app

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/BeyondXinXin/modelpilot/internal/codex"
	"github.com/BeyondXinXin/modelpilot/internal/config"
	"github.com/BeyondXinXin/modelpilot/internal/health"
	"github.com/BeyondXinXin/modelpilot/internal/portcheck"
	"github.com/BeyondXinXin/modelpilot/internal/router"
	"github.com/BeyondXinXin/modelpilot/internal/runlog"
	"github.com/BeyondXinXin/modelpilot/internal/stats"
	"github.com/BeyondXinXin/modelpilot/internal/ui"
	"github.com/BeyondXinXin/modelpilot/internal/winutil"
	"github.com/lxn/walk"
)

//go:embed modelpilot.ico
var iconData []byte

func Main() {
	runtime.LockOSThread()
	instance, alreadyRunning, err := winutil.AcquireSingleInstance(`Local\BeyondXinXin.ModelPilot.Instance`)
	if err != nil {
		walk.MsgBox(nil, "ModelPilot", "创建单进程锁失败：\r\n"+err.Error(), walk.MsgBoxIconError)
		return
	}
	if alreadyRunning {
		// 窗口仍能正常响应消息：激活已有实例
		if winutil.WindowResponds(ui.WindowTitle, 2*time.Second) {
			_ = winutil.ActivateWindow(ui.WindowTitle, 3*time.Second)
			return
		}
		// 窗口无响应或不存在：若端口被残留的 ModelPilot 占用，按僵尸处理并清理后继续启动
		if !rescueZombie() {
			walk.MsgBox(nil, "ModelPilot", "ModelPilot 已在运行。\r\n若无法打开界面，请在任务管理器中结束 ModelPilot.exe 后重试。", walk.MsgBoxIconWarning)
			return
		}
		instance, alreadyRunning, err = winutil.AcquireSingleInstance(`Local\BeyondXinXin.ModelPilot.Instance`)
		if err != nil {
			walk.MsgBox(nil, "ModelPilot", "创建单进程锁失败：\r\n"+err.Error(), walk.MsgBoxIconError)
			return
		}
		if alreadyRunning {
			walk.MsgBox(nil, "ModelPilot", "ModelPilot 已在运行。", walk.MsgBoxIconInformation)
			return
		}
	}
	defer instance.Close()

	executableDirectory := executableDir()
	dataDirectory := config.Directory(executableDirectory)
	if _, err := config.Ensure(executableDirectory); err != nil {
		walk.MsgBox(nil, "ModelPilot", "创建运行目录失败：\r\n"+err.Error(), walk.MsgBoxIconError)
		return
	}
	if err := ui.EnsureResourceIcon(dataDirectory, iconData); err != nil {
		walk.MsgBox(nil, "ModelPilot", "写入资源失败：\r\n"+err.Error(), walk.MsgBoxIconError)
		return
	}
	cfg, err := config.Load(executableDirectory)
	if err != nil {
		walk.MsgBox(nil, "ModelPilot", err.Error(), walk.MsgBoxIconError)
		return
	}
	logger, err := runlog.Open(dataDirectory)
	if err != nil {
		walk.MsgBox(nil, "ModelPilot", "打开日志失败：\r\n"+err.Error(), walk.MsgBoxIconError)
		return
	}
	defer logger.Close()
	logger.Printf("ModelPilot 启动")

	statsCollector := stats.New()
	monitor := health.New(cfg, logger)
	routerServer := router.New(cfg, statsCollector, monitor, logger)
	if err := routerServer.Start(); err != nil {
		logger.Printf("API 服务启动失败: %v", err)
		walk.MsgBox(nil, "ModelPilot", "API 服务启动失败：\r\n"+err.Error(), walk.MsgBoxIconError)
	}
	// 同步 Codex 模型目录与当前激活模型一致
	routes := config.DeriveRoutes(cfg.Providers, nil)
	modelNames := make([]string, 0, len(routes))
	for _, route := range routes {
		modelNames = append(modelNames, route.Name)
	}
	if err := codex.SyncCatalog(modelNames); err != nil {
		logger.Printf("同步 Codex 模型目录失败: %v", err)
	}
	if err := codex.SyncModelsCache(modelNames); err != nil {
		logger.Printf("同步 ChatGPT 模型缓存失败: %v", err)
	}
	monitorContext, stopMonitor := context.WithCancel(context.Background())
	go monitor.Run(monitorContext)
	defer stopMonitor()

	mainWindow, err := ui.NewMainWindow(dataDirectory, cfg, routerServer, monitor, statsCollector, logger)
	if err != nil {
		walk.MsgBox(nil, "ModelPilot", fmt.Sprintf("创建主界面失败：\r\n%v", err), walk.MsgBoxIconError)
		_ = routerServer.Stop(context.Background())
		return
	}
	mainWindow.Run()
	stopMonitor()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := routerServer.Stop(ctx); err != nil {
		logger.Printf("退出清理失败: %v", err)
	}
	cancel()
	logger.Printf("ModelPilot 已退出")
}

func executableDir() string {
	executable, err := os.Executable()
	if err != nil {
		workingDir, _ := os.Getwd()
		return workingDir
	}
	return filepath.Dir(executable)
}

// rescueZombie 清理占用配置端口的僵尸 ModelPilot 实例（无窗口响应但端口未释放），返回是否成功清理。
func rescueZombie() bool {
	cfg, err := config.Load(executableDir())
	if err != nil {
		rescueLog("读取配置失败: %v", err)
		return false
	}
	info, err := portcheck.Inspect(cfg.Service.Host, cfg.Service.Port)
	if err != nil || !info.Occupied || info.PID == 0 {
		rescueLog("端口 %d 未被占用或无法定位占用进程 (err=%v occupied=%v pid=%d)", cfg.Service.Port, err, info.Occupied, info.PID)
		return false
	}
	if !winutil.IsSelfProcess(info.ProcessName) {
		rescueLog("端口 %d 被 %s (PID %d) 占用，非 ModelPilot，不清理", cfg.Service.Port, info.ProcessName, info.PID)
		return false
	}
	rescueLog("清理僵尸 ModelPilot (PID %d)", info.PID)
	if err := portcheck.Terminate(info); err != nil {
		rescueLog("清理僵尸失败: %v", err)
		return false
	}
	if _, err := portcheck.WaitUntilFree(cfg.Service.Host, cfg.Service.Port, 6*time.Second); err != nil {
		rescueLog("僵尸已结束但端口未释放: %v", err)
		return false
	}
	rescueLog("僵尸已清理，端口 %d 可用", cfg.Service.Port)
	return true
}

// rescueLog 在日志器打开前直接追加救援日志。
func rescueLog(format string, args ...any) {
	dir := config.Directory(executableDir())
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0755); err != nil {
		return
	}
	file, err := os.OpenFile(filepath.Join(dir, "logs", "ModelPilot.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return
	}
	defer file.Close()
	fmt.Fprintf(file, "%s [rescue] %s\r\n", time.Now().Format("2006/01/02 15:04:05"), fmt.Sprintf(format, args...))
}
