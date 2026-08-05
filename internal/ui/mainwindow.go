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

	// 状态页
	apiLabel    *walk.Label
	stateLabel  *walk.Label
	startButton *walk.PushButton
	stopButton  *walk.PushButton
	statsLabel  *walk.Label
	statsTable  *walk.TableView
	statsModel  *providerStatModel

	// Provider 页
	providerTable *walk.TableView
	providerModel *providerTableModel

	// 模型页
	routeTable *walk.TableView
	routeModel *routeTableModel

	// 设置页
	portEdit        *walk.LineEdit
	apiKeyEdit      *walk.LineEdit
	intervalEdit    *walk.LineEdit
	timeoutEdit     *walk.LineEdit
	slowEdit        *walk.LineEdit
	autoStartCheck  *walk.CheckBox
	configPathLabel *walk.Label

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
	if err := ui.buildStatusPage(); err != nil {
		return err
	}
	if err := ui.buildProviderPage(); err != nil {
		return err
	}
	if err := ui.buildRoutePage(); err != nil {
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

func (ui *MainWindow) buildStatusPage() error {
	page, err := walk.NewTabPage()
	if err != nil {
		return err
	}
	page.SetTitle("状态")
	ui.tabs.Pages().Add(page)
	layout := walk.NewVBoxLayout()
	layout.SetMargins(walk.Margins{HNear: 10, VNear: 10, HFar: 10, VFar: 10})
	layout.SetSpacing(8)
	page.SetLayout(layout)

	serviceGroup, _ := walk.NewGroupBox(page)
	serviceGroup.SetTitle("服务信息")
	serviceLayout := walk.NewGridLayout()
	serviceLayout.SetMargins(walk.Margins{HNear: 10, VNear: 8, HFar: 10, VFar: 8})
	serviceLayout.SetSpacing(8)
	serviceLayout.SetColumnStretchFactor(1, 1)
	serviceGroup.SetLayout(serviceLayout)

	addressLabel, _ := walk.NewLabel(serviceGroup)
	addressLabel.SetText("API 地址")
	serviceLayout.SetRange(addressLabel, walk.Rectangle{X: 0, Y: 0, Width: 1, Height: 1})
	apiLabel, _ := walk.NewLabel(serviceGroup)
	apiLabel.SetText("")
	serviceLayout.SetRange(apiLabel, walk.Rectangle{X: 1, Y: 0, Width: 1, Height: 1})
	ui.apiLabel = apiLabel
	copyButton, _ := walk.NewPushButton(serviceGroup)
	copyButton.SetText("复制地址")
	copyButton.Clicked().Attach(ui.copyAddress)
	serviceLayout.SetRange(copyButton, walk.Rectangle{X: 2, Y: 0, Width: 1, Height: 1})

	stateText, _ := walk.NewLabel(serviceGroup)
	stateText.SetText("服务状态")
	serviceLayout.SetRange(stateText, walk.Rectangle{X: 0, Y: 1, Width: 1, Height: 1})
	stateLabel, _ := walk.NewLabel(serviceGroup)
	stateLabel.SetText("")
	serviceLayout.SetRange(stateLabel, walk.Rectangle{X: 1, Y: 1, Width: 1, Height: 1})
	ui.stateLabel = stateLabel
	startButton, _ := walk.NewPushButton(serviceGroup)
	startButton.SetText("启动服务")
	startButton.Clicked().Attach(ui.startService)
	serviceLayout.SetRange(startButton, walk.Rectangle{X: 2, Y: 1, Width: 1, Height: 1})
	ui.startButton = startButton
	stopButton, _ := walk.NewPushButton(serviceGroup)
	stopButton.SetText("停止服务")
	stopButton.Clicked().Attach(ui.stopService)
	serviceLayout.SetRange(stopButton, walk.Rectangle{X: 3, Y: 1, Width: 1, Height: 1})
	ui.stopButton = stopButton

	statsGroup, _ := walk.NewGroupBox(page)
	statsGroup.SetTitle("请求统计")
	statsLayout := walk.NewVBoxLayout()
	statsLayout.SetMargins(walk.Margins{HNear: 10, VNear: 8, HFar: 10, VFar: 8})
	statsLayout.SetSpacing(8)
	statsGroup.SetLayout(statsLayout)

	statsBar, _ := walk.NewComposite(statsGroup)
	barLayout := walk.NewHBoxLayout()
	barLayout.SetMargins(walk.Margins{})
	barLayout.SetSpacing(8)
	statsBar.SetLayout(barLayout)
	statsLabel, _ := walk.NewLabel(statsBar)
	statsLabel.SetText("")
	ui.statsLabel = statsLabel
	_, _ = walk.NewHSpacer(statsBar)
	resetButton, _ := walk.NewPushButton(statsBar)
	resetButton.SetText("重置统计")
	resetButton.Clicked().Attach(func() {
		ui.stats.Reset()
		ui.refreshStats()
	})

	table, err := walk.NewTableView(statsGroup)
	if err != nil {
		return err
	}
	ui.statsTable = table
	ui.statsModel = &providerStatModel{}
	table.SetModel(ui.statsModel)
	for _, column := range []struct {
		title string
		width int
	}{{"Provider", 160}, {"请求", 90}, {"成功", 90}, {"失败", 90}, {"平均响应", 110}} {
		viewColumn := walk.NewTableViewColumn()
		viewColumn.SetTitle(column.title)
		viewColumn.SetWidth(column.width)
		if err := table.Columns().Add(viewColumn); err != nil {
			return err
		}
	}
	return nil
}

func (ui *MainWindow) buildProviderPage() error {
	page, err := walk.NewTabPage()
	if err != nil {
		return err
	}
	page.SetTitle("Provider")
	ui.tabs.Pages().Add(page)
	layout := walk.NewVBoxLayout()
	layout.SetMargins(walk.Margins{HNear: 10, VNear: 10, HFar: 10, VFar: 10})
	layout.SetSpacing(8)
	page.SetLayout(layout)

	toolbar, _ := walk.NewComposite(page)
	toolbarLayout := walk.NewHBoxLayout()
	toolbarLayout.SetMargins(walk.Margins{})
	toolbarLayout.SetSpacing(6)
	toolbar.SetLayout(toolbarLayout)
	ui.addButton(toolbar, "添加", ui.addProvider)
	ui.addButton(toolbar, "编辑", ui.editSelectedProvider)
	ui.addButton(toolbar, "删除", ui.deleteSelectedProvider)
	_, _ = walk.NewHSpacer(toolbar)

	table, err := walk.NewTableView(page)
	if err != nil {
		return err
	}
	ui.providerTable = table
	ui.providerModel = &providerTableModel{}
	table.SetModel(ui.providerModel)
	for _, column := range []struct {
		title string
		width int
	}{{"名称", 130}, {"Base URL", 300}, {"API Key", 160}, {"状态", 70}, {"延迟", 90}, {"启用", 60}} {
		viewColumn := walk.NewTableViewColumn()
		viewColumn.SetTitle(column.title)
		viewColumn.SetWidth(column.width)
		if err := table.Columns().Add(viewColumn); err != nil {
			return err
		}
	}
	table.ItemActivated().Attach(ui.editSelectedProvider)
	return nil
}

func (ui *MainWindow) buildRoutePage() error {
	page, err := walk.NewTabPage()
	if err != nil {
		return err
	}
	page.SetTitle("模型")
	ui.tabs.Pages().Add(page)
	layout := walk.NewVBoxLayout()
	layout.SetMargins(walk.Margins{HNear: 10, VNear: 10, HFar: 10, VFar: 10})
	layout.SetSpacing(8)
	page.SetLayout(layout)

	toolbar, _ := walk.NewComposite(page)
	toolbarLayout := walk.NewHBoxLayout()
	toolbarLayout.SetMargins(walk.Margins{})
	toolbarLayout.SetSpacing(6)
	toolbar.SetLayout(toolbarLayout)
	ui.addButton(toolbar, "添加", ui.addRoute)
	ui.addButton(toolbar, "编辑", ui.editSelectedRoute)
	ui.addButton(toolbar, "删除", ui.deleteSelectedRoute)
	_, _ = walk.NewHSpacer(toolbar)
	note, _ := walk.NewLabel(toolbar)
	note.SetText("客户端请求的模型名 → 上游 Provider（按顺序回退）")

	table, err := walk.NewTableView(page)
	if err != nil {
		return err
	}
	ui.routeTable = table
	ui.routeModel = &routeTableModel{}
	table.SetModel(ui.routeModel)
	for _, column := range []struct {
		title string
		width int
	}{{"模型名称", 160}, {"路由 Provider", 520}, {"回退", 70}} {
		viewColumn := walk.NewTableViewColumn()
		viewColumn.SetTitle(column.title)
		viewColumn.SetWidth(column.width)
		if err := table.Columns().Add(viewColumn); err != nil {
			return err
		}
	}
	table.ItemActivated().Attach(ui.editSelectedRoute)
	return nil
}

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

	form, _ := walk.NewComposite(page)
	grid := walk.NewGridLayout()
	grid.SetMargins(walk.Margins{})
	grid.SetSpacing(8)
	grid.SetColumnStretchFactor(1, 1)
	form.SetLayout(grid)

	ui.portEdit = addLineRow(form, 0, "服务端口", strconv.Itoa(ui.config.Service.Port))

	keyText, _ := walk.NewLabel(form)
	keyText.SetText("访问密钥")
	grid.SetRange(keyText, walk.Rectangle{X: 0, Y: 1, Width: 1, Height: 1})
	ui.apiKeyEdit, _ = walk.NewLineEdit(form)
	ui.apiKeyEdit.SetText(ui.config.APIKey)
	ui.apiKeyEdit.SetToolTipText("客户端连接 /v1 接口需携带 Authorization: Bearer <访问密钥>，留空则不校验")
	grid.SetRange(ui.apiKeyEdit, walk.Rectangle{X: 1, Y: 1, Width: 1, Height: 1})
	copyKeyButton, _ := walk.NewPushButton(form)
	copyKeyButton.SetText("复制")
	copyKeyButton.Clicked().Attach(func() {
		if copyErr := walk.Clipboard().SetText(strings.TrimSpace(ui.apiKeyEdit.Text())); copyErr != nil {
			walk.MsgBox(ui.window, "复制失败", copyErr.Error(), walk.MsgBoxIconError)
		}
	})
	grid.SetRange(copyKeyButton, walk.Rectangle{X: 2, Y: 1, Width: 1, Height: 1})
	regenerateButton, _ := walk.NewPushButton(form)
	regenerateButton.SetText("重新生成")
	regenerateButton.Clicked().Attach(func() {
		ui.apiKeyEdit.SetText(config.NewAPIKey())
	})
	grid.SetRange(regenerateButton, walk.Rectangle{X: 3, Y: 1, Width: 1, Height: 1})

	ui.intervalEdit = addLineRow(form, 2, "健康检测间隔（秒）", strconv.Itoa(ui.config.Health.IntervalSeconds))
	ui.timeoutEdit = addLineRow(form, 3, "健康检测超时（秒）", strconv.Itoa(ui.config.Health.TimeoutSeconds))
	ui.slowEdit = addLineRow(form, 4, "慢阈值（毫秒）", strconv.Itoa(ui.config.Health.SlowThresholdMs))
	autoStart, err := walk.NewCheckBox(form)
	if err != nil {
		return err
	}
	autoStart.SetText("开机自动启动")
	if enabled, queryErr := winutil.AutoStartEnabled(); queryErr == nil {
		autoStart.SetChecked(enabled)
	}
	grid.SetRange(autoStart, walk.Rectangle{X: 1, Y: 5, Width: 1, Height: 1})
	ui.autoStartCheck = autoStart

	pathText, _ := walk.NewLabel(form)
	pathText.SetText("配置文件")
	grid.SetRange(pathText, walk.Rectangle{X: 0, Y: 6, Width: 1, Height: 1})
	configDir, _, _ := config.Paths(ui.baseDir)
	ui.configPathLabel, _ = walk.NewLabel(form)
	ui.configPathLabel.SetText(filepath.Join(configDir, config.FileName))
	grid.SetRange(ui.configPathLabel, walk.Rectangle{X: 1, Y: 6, Width: 1, Height: 1})
	openButton, _ := walk.NewPushButton(form)
	openButton.SetText("打开配置目录")
	openButton.Clicked().Attach(func() {
		if openErr := winutil.Open(configDir); openErr != nil {
			walk.MsgBox(ui.window, "打开失败", openErr.Error(), walk.MsgBoxIconError)
		}
	})
	grid.SetRange(openButton, walk.Rectangle{X: 2, Y: 6, Width: 1, Height: 1})

	saveButton, _ := walk.NewPushButton(form)
	saveButton.SetText("保存设置")
	saveButton.Clicked().Attach(ui.saveSettings)
	grid.SetRange(saveButton, walk.Rectangle{X: 1, Y: 7, Width: 1, Height: 1})

	note, _ := walk.NewLabel(form)
	note.SetText("修改服务端口后需要重启服务才能生效。访问密钥修改后立即生效。")
	grid.SetRange(note, walk.Rectangle{X: 0, Y: 8, Width: 2, Height: 1})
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
}

func (ui *MainWindow) refreshService() {
	ui.apiLabel.SetText(ui.router.Address() + "/v1")
	running := ui.router.Running()
	if running {
		ui.stateLabel.SetText("运行中")
	} else {
		ui.stateLabel.SetText("已停止")
	}
	ui.startButton.SetEnabled(!running)
	ui.stopButton.SetEnabled(running)
	ui.trayShow.SetEnabled(!running)
	ui.trayStop.SetEnabled(running)
}

func (ui *MainWindow) refreshStats() {
	global := ui.stats.Global()
	ui.statsLabel.SetText(fmt.Sprintf("请求 %d 次 | 成功 %d 次 | 失败 %d 次 | 平均响应 %d ms",
		global.Requests, global.Successes, global.Failures, global.AverageLatency.Milliseconds()))
	rows := make([]stats.ProviderRow, 0, len(ui.config.Providers))
	for _, providerEntry := range ui.config.Providers {
		rows = append(rows, ui.stats.ProviderRow(providerEntry.Name))
	}
	ui.statsModel.setRows(rows)
}

func (ui *MainWindow) refreshProviderTable() {
	rows := make([]providerRow, 0, len(ui.config.Providers))
	for _, providerEntry := range ui.config.Providers {
		info := health.Info{ProviderName: providerEntry.Name, Status: health.HealthUnknown}
		if value, ok := ui.monitor.Status(providerEntry.Name); ok {
			info = value
		}
		rows = append(rows, providerRow{provider: providerEntry, health: info})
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

func (ui *MainWindow) selectedRoute() (config.ModelRoute, bool) {
	return ui.routeModel.row(ui.routeTable.CurrentIndex())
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
		if providers[index].Name == provider.Name {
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
	previous := ui.config.Providers
	ui.config.Providers = providers
	if err := ui.applyConfig(); err != nil {
		ui.config.Providers = previous
	}
}

func (ui *MainWindow) addRoute() {
	route, ok := editRoute(ui.window, config.ModelRoute{Fallback: boolValue(true)}, ui.config.Providers)
	if !ok {
		return
	}
	routes := append(append([]config.ModelRoute{}, ui.config.ModelRoutes...), route)
	ui.applyRoutes(routes)
}

func (ui *MainWindow) editSelectedRoute() {
	selected, ok := ui.selectedRoute()
	if !ok {
		return
	}
	route, accepted := editRoute(ui.window, selected, ui.config.Providers)
	if !accepted {
		return
	}
	routes := append([]config.ModelRoute{}, ui.config.ModelRoutes...)
	for index := range routes {
		if routes[index].Name == route.Name {
			routes[index] = route
			break
		}
	}
	ui.applyRoutes(routes)
}

func (ui *MainWindow) deleteSelectedRoute() {
	selected, ok := ui.selectedRoute()
	if !ok {
		return
	}
	if walk.MsgBox(ui.window, "删除模型路由", fmt.Sprintf("确定删除 %s？", selected.Name), walk.MsgBoxYesNo|walk.MsgBoxIconQuestion) != int(walk.DlgCmdYes) {
		return
	}
	routes := make([]config.ModelRoute, 0, len(ui.config.ModelRoutes))
	for _, route := range ui.config.ModelRoutes {
		if route.Name != selected.Name {
			routes = append(routes, route)
		}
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
	if port != previous.Service.Port && ui.router.Running() {
		if walk.MsgBox(ui.window, "端口已修改", "是否立即重启服务以应用新端口？", walk.MsgBoxYesNo|walk.MsgBoxIconQuestion) == int(walk.DlgCmdYes) {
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
	}
	walk.MsgBox(ui.window, "设置已保存", "设置已保存。", walk.MsgBoxIconInformation)
}

func (ui *MainWindow) startService() {
	ui.startButton.SetEnabled(false)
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
	ui.stopButton.SetEnabled(false)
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
		return
	}
	ui.stateLabel.SetText("已复制：" + target)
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
