package ui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/BeyondXinXin/modelpilot/internal/codex"
	"github.com/BeyondXinXin/modelpilot/internal/config"
	"github.com/BeyondXinXin/modelpilot/internal/health"
	"github.com/BeyondXinXin/modelpilot/internal/router"
	"github.com/BeyondXinXin/modelpilot/internal/runlog"
	"github.com/BeyondXinXin/modelpilot/internal/stats"
	"github.com/BeyondXinXin/modelpilot/internal/winutil"
	"github.com/lxn/walk"
)

const WindowTitle = "ModelPilot - AI API 路由中枢"

type MainWindow struct {
	baseDir string
	config  config.Config
	router  *router.Server
	monitor *health.Monitor
	stats   *stats.Collector
	logger  *runlog.Logger
	window  *walk.MainWindow
	tabs    *walk.TabWidget

	// 总览页
	apiLabel            *walk.Label
	statsLabel          *walk.Label
	serviceToggleButton *walk.PushButton
	statusLight         *walk.CustomWidget
	lightRunning        bool

	// Provider 页
	providerTable *walk.TableView
	providerModel *providerTableModel

	// 模型页
	routeTable *walk.TableView
	routeModel *routeTableModel

	// Codex 页
	codexOfficialRadio   *walk.RadioButton
	codexModelPilotRadio *walk.RadioButton
	codexWriteButton     *walk.PushButton
	codexRestartButton   *walk.PushButton
	codexLogEdit         *walk.TextEdit
	codexPathEdit        *walk.LineEdit
	codexDetectButton    *walk.PushButton

	// 设置页
	portEdit       *walk.LineEdit
	apiKeyEdit     *walk.LineEdit
	intervalEdit   *walk.LineEdit
	timeoutEdit    *walk.LineEdit
	slowEdit       *walk.LineEdit
	autoStartCheck *walk.CheckBox

	tray        *walk.NotifyIcon
	trayShow    *walk.Action
	trayStop    *walk.Action
	icon        *walk.Icon
	quitting    atomic.Bool
	done        chan struct{}
	unsubHealth func()
}

func NewMainWindow(baseDir string, cfg config.Config, routerServer *router.Server, monitor *health.Monitor, statsCollector *stats.Collector, logger *runlog.Logger) (*MainWindow, error) {
	window, err := walk.NewMainWindow()
	if err != nil {
		return nil, err
	}
	ui := &MainWindow{
		baseDir: baseDir, config: cfg, router: routerServer, monitor: monitor,
		stats: statsCollector, logger: logger, window: window, done: make(chan struct{}),
	}
	if err := ui.build(); err != nil {
		window.Dispose()
		return nil, err
	}
	return ui, nil
}

func (ui *MainWindow) build() error {
	ui.window.SetTitle(WindowTitle)
	ui.window.SetSize(walk.Size{Width: 1080, Height: 680})
	ui.window.SetMinMaxSize(walk.Size{Width: 880, Height: 540}, walk.Size{})
	layout := walk.NewVBoxLayout()
	layout.SetMargins(walk.Margins{HNear: 10, VNear: 10, HFar: 10, VFar: 10})
	layout.SetSpacing(8)
	ui.window.SetLayout(layout)

	tabs, err := walk.NewTabWidget(ui.window)
	if err != nil {
		return err
	}
	ui.tabs = tabs
	if err := ui.buildOverviewPage(); err != nil {
		return err
	}
	if err := ui.buildSettingsPage(); err != nil {
		return err
	}

	ui.window.Closing().Attach(func(canceled *bool, reason walk.CloseReason) {
		if !ui.quitting.Load() {
			*canceled = true
			ui.window.Hide()
			ui.tray.ShowInfo("ModelPilot", "ModelPilot 正在托盘中运行。")
		}
	})
	if err := ui.buildTray(); err != nil {
		return err
	}

	updates, unsubscribe := ui.monitor.Subscribe()
	ui.unsubHealth = unsubscribe
	go func() {
		for range updates {
			ui.window.Synchronize(func() { ui.refreshProviderTable() })
		}
	}()
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ui.done:
				return
			case <-ticker.C:
				ui.window.Synchronize(func() { ui.refreshStats() })
			}
		}
	}()
	ui.refresh()
	return nil
}

// buildOverviewPage 构建总览页：服务信息、请求统计、Provider 与模型表格。
func (ui *MainWindow) buildOverviewPage() error {
	page, err := walk.NewTabPage()
	if err != nil {
		return err
	}
	page.SetTitle("总览")
	ui.tabs.Pages().Add(page)
	layout := walk.NewVBoxLayout()
	layout.SetMargins(walk.Margins{HNear: 10, VNear: 10, HFar: 10, VFar: 10})
	layout.SetSpacing(6)
	page.SetLayout(layout)

	// 服务信息行（顶部）：高度固定为内容高度（walk 中 StretchFactor(0) 会被视为 1，
	// 因此通过下方 Splitter 独占剩余空间 + 40 上限兜底实现），不随窗口尺寸拉伸
	serviceRow, _ := walk.NewComposite(page)
	serviceRow.SetMinMaxSize(walk.Size{}, walk.Size{Width: 0, Height: 40})
	serviceLayout := walk.NewHBoxLayout()
	serviceLayout.SetMargins(walk.Margins{})
	serviceLayout.SetSpacing(6)
	serviceRow.SetLayout(serviceLayout)
	addressText, _ := walk.NewLabel(serviceRow)
	addressText.SetText("API 地址")
	apiLabel, _ := walk.NewLabel(serviceRow)
	apiLabel.SetText("")
	ui.apiLabel = apiLabel
	copyButton, _ := walk.NewPushButton(serviceRow)
	copyButton.SetText("复制地址")
	copyButton.Clicked().Attach(ui.copyAddress)
	_, _ = walk.NewHSpacer(serviceRow)

	// 上下分割：上半供应商表格，下半模型表格
	splitter, err := walk.NewVSplitter(page)
	if err != nil {
		return err
	}
	// Splitter 独占全部剩余空间（大 StretchFactor），使顶部 API 地址行与底部统计行
	// 始终保持内容高度（最低一行）；Splitter 内部供应商/模型默认按 1:1 等分
	_ = layout.SetStretchFactor(splitter, 1000)

	providerPane, _ := walk.NewComposite(splitter)
	providerLayout := walk.NewVBoxLayout()
	providerLayout.SetMargins(walk.Margins{})
	providerLayout.SetSpacing(6)
	providerPane.SetLayout(providerLayout)
	providerGroup, _ := walk.NewGroupBox(providerPane)
	providerGroup.SetTitle("供应商")
	providerGroupLayout := walk.NewVBoxLayout()
	providerGroupLayout.SetMargins(walk.Margins{HNear: 8, VNear: 6, HFar: 8, VFar: 6})
	providerGroupLayout.SetSpacing(6)
	providerGroup.SetLayout(providerGroupLayout)
	providerToolbar, _ := walk.NewComposite(providerGroup)
	providerToolbarLayout := walk.NewHBoxLayout()
	providerToolbarLayout.SetMargins(walk.Margins{})
	providerToolbarLayout.SetSpacing(6)
	providerToolbar.SetLayout(providerToolbarLayout)
	ui.addButton(providerToolbar, "添加", ui.addProvider)
	ui.addButton(providerToolbar, "编辑", ui.editSelectedProvider)
	ui.addButton(providerToolbar, "删除", ui.deleteSelectedProvider)
	_, _ = walk.NewHSpacer(providerToolbar)
	providerTable, err := walk.NewTableView(providerGroup)
	if err != nil {
		return err
	}
	ui.providerTable = providerTable
	ui.providerModel = &providerTableModel{}
	providerTable.SetModel(ui.providerModel)
	for _, column := range []struct {
		title string
		width int
	}{{"名称", 110}, {"Base URL", 230}, {"API Key", 100}, {"状态", 60}, {"延迟", 70}, {"启用", 50}, {"请求", 60}, {"成功", 60}, {"失败", 60}, {"平均响应", 80}} {
		viewColumn := walk.NewTableViewColumn()
		viewColumn.SetTitle(column.title)
		viewColumn.SetWidth(column.width)
		if err := providerTable.Columns().Add(viewColumn); err != nil {
			return err
		}
	}
	providerTable.ItemActivated().Attach(ui.editSelectedProvider)

	routePane, _ := walk.NewComposite(splitter)
	routeLayout := walk.NewVBoxLayout()
	routeLayout.SetMargins(walk.Margins{})
	routeLayout.SetSpacing(6)
	routePane.SetLayout(routeLayout)
	routeGroup, _ := walk.NewGroupBox(routePane)
	routeGroup.SetTitle("模型")
	routeGroupLayout := walk.NewVBoxLayout()
	routeGroupLayout.SetMargins(walk.Margins{HNear: 8, VNear: 6, HFar: 8, VFar: 6})
	routeGroupLayout.SetSpacing(6)
	routeGroup.SetLayout(routeGroupLayout)
	routeTable, err := walk.NewTableView(routeGroup)
	if err != nil {
		return err
	}
	ui.routeTable = routeTable
	ui.routeModel = &routeTableModel{}
	routeTable.SetModel(ui.routeModel)
	for _, column := range []struct {
		title string
		width int
	}{{"模型名称", 180}, {"Provider 调度", 500}} {
		viewColumn := walk.NewTableViewColumn()
		viewColumn.SetTitle(column.title)
		viewColumn.SetWidth(column.width)
		if err := routeTable.Columns().Add(viewColumn); err != nil {
			return err
		}
	}
	// 双击：打开 Provider 调度设置
	routeTable.ItemActivated().Attach(ui.editSelectedRouteOrder)
	// 拖动：调整模型顺序（即 ChatGPT 模型展示顺序）
	dragFrom := -1
	routeTable.MouseDown().Attach(func(x, y int, button walk.MouseButton) {
		if button == walk.LeftButton {
			dragFrom = routeTable.IndexAt(x, y)
		}
	})
	routeTable.MouseUp().Attach(func(x, y int, button walk.MouseButton) {
		if dragFrom < 0 {
			return
		}
		target := routeTable.IndexAt(x, y)
		dragFrom = -1
		if target < 0 || target == dragFrom || target >= len(ui.config.ModelRoutes) || dragFrom >= len(ui.config.ModelRoutes) {
			return
		}
		routes := append([]config.ModelRoute{}, ui.config.ModelRoutes...)
		item := routes[dragFrom]
		routes = append(routes[:dragFrom], routes[dragFrom+1:]...)
		routes = append(routes[:target], append([]config.ModelRoute{item}, routes[target:]...)...)
		ui.applyRoutes(routes)
		routeTable.SetCurrentIndex(target)
	})

	// 底部状态行：重置统计在最前，右侧为服务状态红绿灯与启动/停止切换按钮
	// 底行高度固定为内容高度（Splitter 独占剩余空间 + 40 上限兜底），不随窗口尺寸拉伸
	statsRow, _ := walk.NewComposite(page)
	statsRow.SetMinMaxSize(walk.Size{}, walk.Size{Width: 0, Height: 40})
	statsLayout := walk.NewHBoxLayout()
	statsLayout.SetMargins(walk.Margins{})
	statsLayout.SetSpacing(6)
	statsRow.SetLayout(statsLayout)
	resetButton, _ := walk.NewPushButton(statsRow)
	resetButton.SetText("重置统计")
	resetButton.Clicked().Attach(func() {
		ui.stats.Reset()
		ui.refreshStats()
	})
	statsLabel, _ := walk.NewLabel(statsRow)
	statsLabel.SetText("")
	ui.statsLabel = statsLabel
	_, _ = walk.NewHSpacer(statsRow)
	stateText, _ := walk.NewLabel(statsRow)
	stateText.SetText("服务状态")
	light, lightErr := walk.NewCustomWidget(statsRow, 0, func(canvas *walk.Canvas, bounds walk.Rectangle) error {
		color := walk.RGB(225, 45, 45)
		if ui.lightRunning {
			color = walk.RGB(40, 190, 40)
		}
		brush, brushErr := walk.NewSolidColorBrush(color)
		if brushErr != nil {
			return brushErr
		}
		defer brush.Dispose()
		return canvas.FillEllipse(brush, bounds)
	})
	if lightErr != nil {
		return lightErr
	}
	light.SetMinMaxSize(walk.Size{Width: 14, Height: 14}, walk.Size{Width: 14, Height: 14})
	ui.statusLight = light
	toggleButton, _ := walk.NewPushButton(statsRow)
	toggleButton.SetText("启动服务")
	toggleButton.Clicked().Attach(ui.toggleService)
	ui.serviceToggleButton = toggleButton

	ui.refreshService()
	return nil
}

// buildSettingsPage 构建设置页：基本设置与 Codex 管理。
func (ui *MainWindow) buildSettingsPage() error {
	page, err := walk.NewTabPage()
	if err != nil {
		return err
	}
	page.SetTitle("设置")
	ui.tabs.Pages().Add(page)
	layout := walk.NewVBoxLayout()
	layout.SetMargins(walk.Margins{HNear: 10, VNear: 10, HFar: 10, VFar: 10})
	layout.SetSpacing(8)
	page.SetLayout(layout)

	// 基本设置
	basicGroup, _ := walk.NewGroupBox(page)
	basicGroup.SetTitle("基本设置")
	grid := walk.NewGridLayout()
	grid.SetMargins(walk.Margins{HNear: 10, VNear: 8, HFar: 10, VFar: 8})
	grid.SetSpacing(8)
	basicGroup.SetLayout(grid)

	portLabel, _ := walk.NewLabel(basicGroup)
	portLabel.SetText("服务端口")
	grid.SetRange(portLabel, walk.Rectangle{X: 0, Y: 0, Width: 1, Height: 1})
	ui.portEdit, _ = walk.NewLineEdit(basicGroup)
	ui.portEdit.SetText(strconv.Itoa(ui.config.Service.Port))
	ui.portEdit.SetMinMaxSize(walk.Size{Width: 110, Height: 0}, walk.Size{Width: 110, Height: 0})
	grid.SetRange(ui.portEdit, walk.Rectangle{X: 1, Y: 0, Width: 1, Height: 1})

	keyText, _ := walk.NewLabel(basicGroup)
	keyText.SetText("访问密钥")
	grid.SetRange(keyText, walk.Rectangle{X: 2, Y: 0, Width: 1, Height: 1})
	ui.apiKeyEdit, _ = walk.NewLineEdit(basicGroup)
	ui.apiKeyEdit.SetText(ui.config.APIKey)
	ui.apiKeyEdit.SetPasswordMode(true)
	ui.apiKeyEdit.SetToolTipText("客户端连接 /v1 接口需携带 Authorization: Bearer <访问密钥>，留空则不校验")
	ui.apiKeyEdit.SetMinMaxSize(walk.Size{Width: 110, Height: 0}, walk.Size{Width: 110, Height: 0})
	grid.SetRange(ui.apiKeyEdit, walk.Rectangle{X: 3, Y: 0, Width: 1, Height: 1})
	copyKeyButton, _ := walk.NewPushButton(basicGroup)
	copyKeyButton.SetText("复制")
	copyKeyButton.Clicked().Attach(func() {
		if copyErr := walk.Clipboard().SetText(strings.TrimSpace(ui.apiKeyEdit.Text())); copyErr != nil {
			walk.MsgBox(ui.window, "复制失败", copyErr.Error(), walk.MsgBoxIconError)
		}
	})
	copyKeyButton.SetMinMaxSize(walk.Size{Width: 80, Height: 0}, walk.Size{Width: 80, Height: 0})
	grid.SetRange(copyKeyButton, walk.Rectangle{X: 4, Y: 0, Width: 1, Height: 1})
	regenerateButton, _ := walk.NewPushButton(basicGroup)
	regenerateButton.SetText("重新生成")
	regenerateButton.Clicked().Attach(func() {
		ui.apiKeyEdit.SetText(config.NewAPIKey())
	})
	regenerateButton.SetMinMaxSize(walk.Size{Width: 80, Height: 0}, walk.Size{Width: 80, Height: 0})
	grid.SetRange(regenerateButton, walk.Rectangle{X: 5, Y: 0, Width: 1, Height: 1})

	intervalLabel, _ := walk.NewLabel(basicGroup)
	intervalLabel.SetText("健康检测间隔（秒）")
	grid.SetRange(intervalLabel, walk.Rectangle{X: 0, Y: 1, Width: 1, Height: 1})
	ui.intervalEdit, _ = walk.NewLineEdit(basicGroup)
	ui.intervalEdit.SetText(strconv.Itoa(ui.config.Health.IntervalSeconds))
	ui.intervalEdit.SetMinMaxSize(walk.Size{Width: 110, Height: 0}, walk.Size{Width: 110, Height: 0})
	grid.SetRange(ui.intervalEdit, walk.Rectangle{X: 1, Y: 1, Width: 1, Height: 1})

	timeoutLabel, _ := walk.NewLabel(basicGroup)
	timeoutLabel.SetText("检测超时（秒）")
	grid.SetRange(timeoutLabel, walk.Rectangle{X: 2, Y: 1, Width: 1, Height: 1})
	ui.timeoutEdit, _ = walk.NewLineEdit(basicGroup)
	ui.timeoutEdit.SetText(strconv.Itoa(ui.config.Health.TimeoutSeconds))
	ui.timeoutEdit.SetMinMaxSize(walk.Size{Width: 110, Height: 0}, walk.Size{Width: 110, Height: 0})
	grid.SetRange(ui.timeoutEdit, walk.Rectangle{X: 3, Y: 1, Width: 1, Height: 1})

	slowLabel, _ := walk.NewLabel(basicGroup)
	slowLabel.SetText("慢阈值（毫秒）")
	grid.SetRange(slowLabel, walk.Rectangle{X: 4, Y: 1, Width: 1, Height: 1})
	ui.slowEdit, _ = walk.NewLineEdit(basicGroup)
	ui.slowEdit.SetText(strconv.Itoa(ui.config.Health.SlowThresholdMs))
	ui.slowEdit.SetMinMaxSize(walk.Size{Width: 110, Height: 0}, walk.Size{Width: 110, Height: 0})
	grid.SetRange(ui.slowEdit, walk.Rectangle{X: 5, Y: 1, Width: 1, Height: 1})

	// 操作行：四个控件等宽，放入独立 HBox 避免被 grid 的 stretch 列拉伸
	buttonRow, _ := walk.NewComposite(basicGroup)
	buttonRowLayout := walk.NewHBoxLayout()
	buttonRowLayout.SetMargins(walk.Margins{})
	buttonRowLayout.SetSpacing(4)
	buttonRow.SetLayout(buttonRowLayout)
	grid.SetRange(buttonRow, walk.Rectangle{X: 0, Y: 2, Width: 6, Height: 1})

	autoStart, err := walk.NewCheckBox(buttonRow)
	if err != nil {
		return err
	}
	autoStart.SetText("开机自动启动")
	if enabled, queryErr := winutil.AutoStartEnabled(); queryErr == nil {
		autoStart.SetChecked(enabled)
	}
	autoStart.SetMinMaxSize(walk.Size{Width: 110, Height: 0}, walk.Size{Width: 110, Height: 0})
	ui.autoStartCheck = autoStart

	restartButton, _ := walk.NewPushButton(buttonRow)
	restartButton.SetText("重启服务")
	restartButton.Clicked().Attach(ui.restartService)
	restartButton.SetMinMaxSize(walk.Size{Width: 110, Height: 0}, walk.Size{Width: 110, Height: 0})

	saveButton, _ := walk.NewPushButton(buttonRow)
	saveButton.SetText("保存设置")
	saveButton.Clicked().Attach(ui.saveSettings)
	saveButton.SetMinMaxSize(walk.Size{Width: 110, Height: 0}, walk.Size{Width: 110, Height: 0})

	configDir, _, _ := config.Paths(ui.baseDir)
	openButton, _ := walk.NewPushButton(buttonRow)
	openButton.SetText("打开配置目录")
	openButton.Clicked().Attach(func() {
		if openErr := winutil.Open(configDir); openErr != nil {
			walk.MsgBox(ui.window, "打开失败", openErr.Error(), walk.MsgBoxIconError)
		}
	})
	openButton.SetMinMaxSize(walk.Size{Width: 110, Height: 0}, walk.Size{Width: 110, Height: 0})

	// ChatGPT 管理
	codexGroup, _ := walk.NewGroupBox(page)
	codexGroup.SetTitle("ChatGPT 管理")
	cgGrid := walk.NewGridLayout()
	cgGrid.SetMargins(walk.Margins{HNear: 10, VNear: 8, HFar: 10, VFar: 8})
	cgGrid.SetSpacing(8)
	codexGroup.SetLayout(cgGrid)

	officialRadio, _ := walk.NewRadioButton(codexGroup)
	officialRadio.SetText("官方")
	officialRadio.SetToolTipText("使用 OpenAI 账号直连")
	cgGrid.SetRange(officialRadio, walk.Rectangle{X: 0, Y: 0, Width: 1, Height: 1})
	ui.codexOfficialRadio = officialRadio

	modelPilotRadio, _ := walk.NewRadioButton(codexGroup)
	modelPilotRadio.SetText("ModelPilot")
	modelPilotRadio.SetToolTipText("通过本地网关转发")
	cgGrid.SetRange(modelPilotRadio, walk.Rectangle{X: 1, Y: 0, Width: 1, Height: 1})
	ui.codexModelPilotRadio = modelPilotRadio

	pathLabel, _ := walk.NewLabel(codexGroup)
	pathLabel.SetText("ChatGPT 路径")
	cgGrid.SetRange(pathLabel, walk.Rectangle{X: 0, Y: 1, Width: 1, Height: 1})
	ui.codexPathEdit, _ = walk.NewLineEdit(codexGroup)
	ui.codexPathEdit.SetToolTipText("ChatGPT 可执行文件路径，可手动修改；留空则自动探测")
	ui.codexPathEdit.SetMinMaxSize(walk.Size{Width: 280, Height: 0}, walk.Size{Width: 280, Height: 0})
	cgGrid.SetRange(ui.codexPathEdit, walk.Rectangle{X: 1, Y: 1, Width: 1, Height: 1})
	chooseButton, _ := walk.NewPushButton(codexGroup)
	chooseButton.SetText("选择")
	chooseButton.SetToolTipText("打开文件对话框手动选择 ChatGPT 可执行文件")
	chooseButton.Clicked().Attach(ui.chooseCodexPath)
	cgGrid.SetRange(chooseButton, walk.Rectangle{X: 2, Y: 1, Width: 1, Height: 1})
	detectButton, _ := walk.NewPushButton(codexGroup)
	detectButton.SetText("自动探测")
	detectButton.Clicked().Attach(ui.detectCodexPath)
	cgGrid.SetRange(detectButton, walk.Rectangle{X: 3, Y: 1, Width: 1, Height: 1})
	ui.codexDetectButton = detectButton

	writeButton, _ := walk.NewPushButton(codexGroup)
	writeButton.SetText("写入配置")
	writeButton.SetToolTipText("将所选模式写入 ChatGPT 配置文件（不重启）")
	writeButton.Clicked().Attach(ui.writeCodexConfig)
	writeButton.SetMinMaxSize(walk.Size{Width: 110, Height: 0}, walk.Size{Width: 110, Height: 0})
	cgGrid.SetRange(writeButton, walk.Rectangle{X: 0, Y: 2, Width: 1, Height: 1})
	ui.codexWriteButton = writeButton

	restartCodexButton, _ := walk.NewPushButton(codexGroup)
	restartCodexButton.SetText("重启 ChatGPT")
	restartCodexButton.SetToolTipText("按当前配置关闭并重新启动 ChatGPT（不写入配置）")
	restartCodexButton.Clicked().Attach(ui.restartCodex)
	restartCodexButton.SetMinMaxSize(walk.Size{Width: 110, Height: 0}, walk.Size{Width: 110, Height: 0})
	cgGrid.SetRange(restartCodexButton, walk.Rectangle{X: 1, Y: 2, Width: 1, Height: 1})
	ui.codexRestartButton = restartCodexButton

	// 操作日志
	logLabel, _ := walk.NewLabel(page)
	logLabel.SetText("操作日志")
	ui.codexLogEdit, _ = walk.NewTextEdit(page)
	ui.codexLogEdit.SetReadOnly(true)

	ui.refreshCodexStatus()
	return nil
}

func (ui *MainWindow) buildTray() error {
	tray, err := walk.NewNotifyIcon(ui.window)
	if err != nil {
		return err
	}
	ui.tray = tray
	iconPath := filepath.Join(ui.baseDir, "resources", "modelpilot.ico")
	if icon, iconErr := walk.NewIconFromFile(iconPath); iconErr == nil {
		ui.icon = icon
		_ = tray.SetIcon(icon)
		_ = ui.window.SetIcon(icon)
	}
	tray.SetToolTip("ModelPilot")
	ui.addTrayAction("打开控制面板", ui.show)
	ui.trayShow = ui.addTrayActionReturned("启动服务", ui.startService)
	ui.trayStop = ui.addTrayActionReturned("停止服务", ui.stopService)
	ui.addTrayAction("查看日志", ui.openLog)
	ui.addTrayAction("打开配置目录", ui.openConfigDir)
	separator := walk.NewSeparatorAction()
	_ = tray.ContextMenu().Actions().Add(separator)
	ui.addTrayAction("退出", ui.exit)
	tray.MouseDown().Attach(func(x, y int, button walk.MouseButton) {
		if button == walk.LeftButton {
			ui.show()
		}
	})
	return tray.SetVisible(true)
}

func (ui *MainWindow) Run() int {
	ui.window.Show()
	code := ui.window.Run()
	if ui.unsubHealth != nil {
		ui.unsubHealth()
	}
	close(ui.done)
	if ui.tray != nil {
		ui.tray.Dispose()
	}
	if ui.icon != nil {
		ui.icon.Dispose()
	}
	return code
}

func (ui *MainWindow) addButton(parent walk.Container, text string, handler func()) {
	button, _ := walk.NewPushButton(parent)
	button.SetText(text)
	button.Clicked().Attach(handler)
}

func (ui *MainWindow) addTrayAction(text string, handler func()) {
	ui.addTrayActionReturned(text, handler)
}

func (ui *MainWindow) addTrayActionReturned(text string, handler func()) *walk.Action {
	action := walk.NewAction()
	action.SetText(text)
	action.Triggered().Attach(handler)
	_ = ui.tray.ContextMenu().Actions().Add(action)
	return action
}

func (ui *MainWindow) show() {
	ui.window.Show()
	ui.window.BringToTop()
}

func (ui *MainWindow) refresh() {
	ui.refreshService()
	ui.refreshStats()
	ui.refreshProviderTable()
	ui.refreshRouteTable()
	ui.refreshCodexStatus()
}

func (ui *MainWindow) refreshService() {
	ui.apiLabel.SetText(ui.router.Address() + "/v1")
	running := ui.router.Running()
	if ui.lightRunning != running {
		ui.lightRunning = running
		if ui.statusLight != nil {
			ui.statusLight.Invalidate()
		}
	}
	if ui.serviceToggleButton != nil {
		ui.serviceToggleButton.SetEnabled(true)
		if running {
			ui.serviceToggleButton.SetText("停止服务")
		} else {
			ui.serviceToggleButton.SetText("启动服务")
		}
	}
	if ui.trayShow != nil {
		ui.trayShow.SetEnabled(!running)
	}
	if ui.trayStop != nil {
		ui.trayStop.SetEnabled(running)
	}
}

// toggleService 根据当前运行状态切换启动/停止服务。
func (ui *MainWindow) toggleService() {
	if ui.router.Running() {
		ui.stopService()
	} else {
		ui.startService()
	}
}

func (ui *MainWindow) refreshStats() {
	global := ui.stats.Global()
	ui.statsLabel.SetText(fmt.Sprintf("请求 %d 次 | 成功 %d 次 | 失败 %d 次 | 平均响应 %d ms",
		global.Requests, global.Successes, global.Failures, global.AverageLatency.Milliseconds()))
}

func (ui *MainWindow) refreshProviderTable() {
	rows := make([]providerRow, 0, len(ui.config.Providers))
	for _, providerEntry := range ui.config.Providers {
		info := health.Info{ProviderName: providerEntry.Name, Status: health.HealthUnknown}
		if value, ok := ui.monitor.Status(providerEntry.Name); ok {
			info = value
		}
		rows = append(rows, providerRow{provider: providerEntry, health: info, stats: ui.stats.ProviderRow(providerEntry.Name)})
	}
	ui.providerModel.setRows(rows)
}

func (ui *MainWindow) refreshRouteTable() {
	ui.routeModel.setRows(ui.config.ModelRoutes)
}

func (ui *MainWindow) selectedProvider() (config.Provider, bool) {
	row, ok := ui.providerModel.row(ui.providerTable.CurrentIndex())
	return row.provider, ok
}

func (ui *MainWindow) addProvider() {
	provider, ok := editProvider(ui.window, config.Provider{Enabled: boolValue(true), HealthMode: config.HealthModeTCP}, ui.config.Providers)
	if !ok {
		return
	}
	providers := append(append([]config.Provider{}, ui.config.Providers...), provider)
	ui.applyProviders(providers)
}

func (ui *MainWindow) editSelectedProvider() {
	selected, ok := ui.selectedProvider()
	if !ok {
		return
	}
	provider, accepted := editProvider(ui.window, selected, ui.config.Providers)
	if !accepted {
		return
	}
	providers := append([]config.Provider{}, ui.config.Providers...)
	for index := range providers {
		if providers[index].Name == selected.Name {
			providers[index] = provider
			break
		}
	}
	ui.applyProviders(providers)
}

func (ui *MainWindow) deleteSelectedProvider() {
	selected, ok := ui.selectedProvider()
	if !ok {
		return
	}
	if routeNames := ui.referencesProvider(selected.Name); len(routeNames) > 0 {
		walk.MsgBox(ui.window, "无法删除", fmt.Sprintf("Provider %s 被模型路由引用：%s。请先删除相关路由。", selected.Name, strings.Join(routeNames, "、")), walk.MsgBoxIconWarning)
		return
	}
	if walk.MsgBox(ui.window, "删除 Provider", fmt.Sprintf("确定删除 %s？", selected.Name), walk.MsgBoxYesNo|walk.MsgBoxIconQuestion) != int(walk.DlgCmdYes) {
		return
	}
	providers := make([]config.Provider, 0, len(ui.config.Providers))
	for _, provider := range ui.config.Providers {
		if provider.Name != selected.Name {
			providers = append(providers, provider)
		}
	}
	ui.applyProviders(providers)
}

func (ui *MainWindow) referencesProvider(name string) []string {
	var routeNames []string
	for _, route := range ui.config.ModelRoutes {
		for _, entry := range route.Providers {
			if entry.Provider == name {
				routeNames = append(routeNames, route.Name)
				break
			}
		}
	}
	return routeNames
}

func (ui *MainWindow) applyProviders(providers []config.Provider) {
	previous := ui.config
	ui.config.Providers = providers
	ui.config.ModelRoutes = config.DeriveRoutes(providers, ui.config.ModelRoutes)
	if err := ui.applyConfig(); err != nil {
		ui.config = previous
	}
}

// chooseCodexPath 打开文件选择对话框，手动选择 ChatGPT 可执行文件。
func (ui *MainWindow) chooseCodexPath() {
	dlg := new(walk.FileDialog)
	dlg.Title = "选择 ChatGPT 可执行文件"
	dlg.Filter = "可执行文件 (*.exe)|*.exe"
	accepted, err := dlg.ShowOpen(ui.window)
	if err != nil {
		walk.MsgBox(ui.window, "选择失败", err.Error(), walk.MsgBoxIconError)
		return
	}
	if accepted {
		ui.codexPathEdit.SetText(dlg.FilePath)
		ui.appendCodexLog("已选择 ChatGPT 路径：%s", dlg.FilePath)
	}
}

// detectCodexPath 重新探测 ChatGPT 路径并填入输入框。
func (ui *MainWindow) detectCodexPath() {
	path, err := codex.DetectCodex()
	if err != nil {
		ui.appendCodexLog("自动探测 ChatGPT 路径失败：%v；重启时将使用应用 ID 方式启动", err)
		return
	}
	ui.codexPathEdit.SetText(path)
	ui.appendCodexLog("探测到 ChatGPT 路径：%s", path)
}

// appendCodexLog 向 Codex 页操作日志追加一行。
func (ui *MainWindow) appendCodexLog(format string, args ...any) {
	if ui.codexLogEdit == nil {
		return
	}
	ui.codexLogEdit.AppendText(time.Now().Format("15:04:05") + " " + fmt.Sprintf(format, args...) + "\r\n")
}

// refreshCodexStatus 读取 ChatGPT 当前连接模式，更新单选状态并填充路径。
func (ui *MainWindow) refreshCodexStatus() {
	mode, err := codex.CurrentMode()
	if err != nil {
		ui.appendCodexLog("读取 ChatGPT 配置失败：%v", err)
		return
	}
	if ui.codexModelPilotRadio != nil && ui.codexOfficialRadio != nil {
		ui.codexModelPilotRadio.SetChecked(mode == codex.ModeModelPilot)
		ui.codexOfficialRadio.SetChecked(mode != codex.ModeModelPilot)
	}
	if ui.codexPathEdit != nil && strings.TrimSpace(ui.codexPathEdit.Text()) == "" {
		if path, detectErr := codex.DetectCodex(); detectErr == nil {
			ui.codexPathEdit.SetText(path)
		}
	}
}

// writeCodexConfig 将所选模式写入 ChatGPT 配置（不重启）。
func (ui *MainWindow) writeCodexConfig() {
	mode := codex.ModeOfficial
	if ui.codexModelPilotRadio.Checked() {
		mode = codex.ModeModelPilot
	}
	opts := codex.Options{BaseURL: ui.router.Address() + "/v1"}
	if len(ui.config.ModelRoutes) > 0 {
		opts.Model = ui.config.ModelRoutes[0].Name
	}
	ui.codexWriteButton.SetEnabled(false)
	go func() {
		// 先关闭 ChatGPT，避免运行中的 ChatGPT 写回配置覆盖我们的修改，再写入配置
		stopErr := codex.StopCodex()
		var applyErr error
		if stopErr == nil {
			applyErr = codex.ApplyMode(mode, opts)
		}
		ui.window.Synchronize(func() {
			ui.codexWriteButton.SetEnabled(true)
			ui.refreshCodexStatus()
			if stopErr != nil {
				ui.appendCodexLog("关闭 ChatGPT 失败：%v", stopErr)
				return
			}
			if applyErr != nil {
				ui.appendCodexLog("写入配置失败：%v", applyErr)
				return
			}
			label := "官方"
			if mode == codex.ModeModelPilot {
				label = "ModelPilot"
			}
			ui.appendCodexLog("已写入 %s 模式配置", label)
		})
	}()
}

// restartCodex 按当前配置关闭并重新启动 ChatGPT（不写入配置）。
func (ui *MainWindow) restartCodex() {
	ui.codexRestartButton.SetEnabled(false)
	go func() {
		stopErr := codex.StopCodex()
		var startErr error
		if stopErr == nil {
			startErr = codex.StartCodex(strings.TrimSpace(ui.codexPathEdit.Text()))
		}
		ui.window.Synchronize(func() {
			ui.codexRestartButton.SetEnabled(true)
			ui.refreshCodexStatus()
			if stopErr != nil {
				ui.appendCodexLog("关闭 ChatGPT 失败：%v", stopErr)
				return
			}
			if startErr != nil {
				ui.appendCodexLog("重启 ChatGPT 失败：%v", startErr)
				return
			}
			ui.appendCodexLog("ChatGPT 已重新启动")
		})
	}()
}

// restartService 重启本地 API 服务（用于端口等修改后手动生效）。
func (ui *MainWindow) restartService() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		restartErr := ui.router.Restart(ctx)
		cancel()
		ui.window.Synchronize(func() {
			if restartErr != nil {
				walk.MsgBox(ui.window, "重启失败", restartErr.Error(), walk.MsgBoxIconError)
			}
			ui.refreshService()
		})
	}()
}

// editSelectedRouteOrder 双击模型，打开 Provider 调度顺序设置。
func (ui *MainWindow) editSelectedRouteOrder() {
	index := ui.routeTable.CurrentIndex()
	route, ok := ui.routeModel.row(index)
	if !ok {
		return
	}
	updated, accepted := editRouteProviders(ui.window, route)
	if !accepted {
		return
	}
	routes := append([]config.ModelRoute{}, ui.config.ModelRoutes...)
	if index >= 0 && index < len(routes) {
		routes[index] = updated
	}
	ui.applyRoutes(routes)
}

func (ui *MainWindow) applyRoutes(routes []config.ModelRoute) {
	previous := ui.config.ModelRoutes
	ui.config.ModelRoutes = routes
	if err := ui.applyConfig(); err != nil {
		ui.config.ModelRoutes = previous
	}
}

func (ui *MainWindow) applyConfig() error {
	if err := config.Save(ui.baseDir, ui.config); err != nil {
		walk.MsgBox(ui.window, "配置未保存", err.Error(), walk.MsgBoxIconError)
		return err
	}
	ui.router.UpdateConfig(ui.config)
	ui.monitor.UpdateConfig(ui.config)
	// 同步 Codex 模型目录与激活模型一致
	routes := config.DeriveRoutes(ui.config.Providers, nil)
	modelNames := make([]string, 0, len(routes))
	for _, route := range routes {
		modelNames = append(modelNames, route.Name)
	}
	if err := codex.SyncCatalog(modelNames); err != nil {
		ui.logger.Printf("同步 Codex 模型目录失败: %v", err)
	}
	if err := codex.SyncModelsCache(modelNames); err != nil {
		ui.logger.Printf("同步 ChatGPT 模型缓存失败: %v", err)
	}
	ui.refresh()
	return nil
}

func (ui *MainWindow) saveSettings() {
	port, parseErr := strconv.Atoi(strings.TrimSpace(ui.portEdit.Text()))
	if parseErr != nil || port < 1 || port > 65535 {
		walk.MsgBox(ui.window, "配置错误", "服务端口必须是 1 到 65535 之间的数字。", walk.MsgBoxIconError)
		return
	}
	interval, _ := strconv.Atoi(strings.TrimSpace(ui.intervalEdit.Text()))
	timeout, _ := strconv.Atoi(strings.TrimSpace(ui.timeoutEdit.Text()))
	slow, _ := strconv.Atoi(strings.TrimSpace(ui.slowEdit.Text()))
	previous := ui.config
	ui.config.Service.Port = port
	ui.config.APIKey = strings.TrimSpace(ui.apiKeyEdit.Text())
	if interval > 0 {
		ui.config.Health.IntervalSeconds = interval
	}
	if timeout > 0 {
		ui.config.Health.TimeoutSeconds = timeout
	}
	if slow > 0 {
		ui.config.Health.SlowThresholdMs = slow
	}
	if err := ui.applyConfig(); err != nil {
		ui.config = previous
		return
	}
	if enabled, queryErr := winutil.AutoStartEnabled(); queryErr == nil && enabled != ui.autoStartCheck.Checked() {
		if err := winutil.SetAutoStart(ui.autoStartCheck.Checked()); err != nil {
			walk.MsgBox(ui.window, "设置失败", err.Error(), walk.MsgBoxIconError)
		}
	}
	walk.MsgBox(ui.window, "设置已保存", "设置已保存。", walk.MsgBoxIconInformation)
}

func (ui *MainWindow) startService() {
	ui.serviceToggleButton.SetEnabled(false)
	go func() {
		startErr := ui.router.Start()
		ui.window.Synchronize(func() {
			if startErr != nil {
				walk.MsgBox(ui.window, "启动失败", startErr.Error(), walk.MsgBoxIconError)
			}
			ui.refreshService()
		})
	}()
}

func (ui *MainWindow) stopService() {
	ui.serviceToggleButton.SetEnabled(false)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		stopErr := ui.router.Stop(ctx)
		cancel()
		ui.window.Synchronize(func() {
			if stopErr != nil {
				walk.MsgBox(ui.window, "停止失败", stopErr.Error(), walk.MsgBoxIconError)
			}
			ui.refreshService()
		})
	}()
}

func (ui *MainWindow) copyAddress() {
	target := ui.router.Address() + "/v1"
	if err := walk.Clipboard().SetText(target); err != nil {
		walk.MsgBox(ui.window, "复制失败", err.Error(), walk.MsgBoxIconError)
	}
}

func (ui *MainWindow) openLog() {
	if err := winutil.Open(ui.logger.Path); err != nil {
		walk.MsgBox(ui.window, "打开日志失败", err.Error(), walk.MsgBoxIconError)
	}
}

func (ui *MainWindow) openConfigDir() {
	configDir, _, _ := config.Paths(ui.baseDir)
	if err := winutil.Open(configDir); err != nil {
		walk.MsgBox(ui.window, "打开失败", err.Error(), walk.MsgBoxIconError)
	}
}

func (ui *MainWindow) exit() {
	if ui.quitting.Swap(true) {
		return
	}
	if ui.tray != nil {
		_ = ui.tray.SetVisible(false)
	}
	ui.window.Close()
	// 双保险：即使窗口关闭流程被取消，也强制退出消息循环
	walk.App().Exit(0)
}

func EnsureResourceIcon(baseDir string, data []byte) error {
	path := filepath.Join(baseDir, "resources", "modelpilot.ico")
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0644)
}
