package ui

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"math"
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
	"github.com/lxn/win"
)

const WindowTitle = "ModelPilot - AI API 路由中枢"

// 表格弹性列最小宽度：窗口水平缩至最小时仍保证固定列不截断、不出现水平滚动条
const (
	minBaseURLWidth  = 120 // 供应商 Base URL 列
	minScheduleWidth = 200 // 模型 Provider 调度列
)

// 设置页控件统一固定尺寸：所有按钮等宽、所有输入框等宽（访问密钥为两倍宽）。
// 控件均固定宽度靠左排列，窗口水平拉伸时仅右侧留白变化（类似 Qt 弹簧效果）。
const (
	settingWidth   = 110              // 按钮与普通输入框统一宽度
	keyEditWidth   = settingWidth * 2 // 访问密钥输入框宽度
	codexPathWidth = settingWidth * 3 // ChatGPT 路径输入框宽度（需容纳完整路径）
)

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
	// 服务状态指示灯位图缓存（按尺寸与颜色复用，避免每次重绘重建）
	lightBitmap        *walk.Bitmap
	lightBitmapSize    int
	lightBitmapRunning bool

	// Provider 页
	providerTable *walk.TableView
	providerModel *providerTableModel

	// 模型页
	routeTable *walk.TableView
	routeModel *routeTableModel

	// Codex 页
	codexOfficialRadio   *walk.RadioButton
	codexModelPilotRadio *walk.RadioButton
	codexModelCombo      *walk.ComboBox
	codexApplyButton     *walk.PushButton
	codexLogEdit         *walk.TextEdit
	codexPathEdit        *walk.LineEdit
	codexDetectButton    *walk.PushButton

	// 设置页
	portEdit       *walk.LineEdit
	apiKeyEdit     *walk.LineEdit
	apiKeyValue    string // 访问密钥真实值（输入框平时仅展示掩码，点击进入编辑态）
	apiKeyMasked   bool   // apiKeyEdit 当前是否处于掩码展示状态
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
	// 窗口水平尺寸变化时，将多余宽度分配给弹性列（供应商 Base URL / 模型调度）
	ui.window.SizeChanged().Attach(func() {
		ui.adjustTableColumns()
	})
	ui.refresh()
	return nil
}

// adjustTableColumns 将两表多余宽度分配给各自弹性列，消除窗口拉伸时的右侧空白。
func (ui *MainWindow) adjustTableColumns() {
	if ui.providerTable != nil {
		stretchTableColumn(ui.providerTable, 1, minBaseURLWidth)
	}
	if ui.routeTable != nil {
		stretchTableColumn(ui.routeTable, 1, minScheduleWidth)
	}
}

// stretchTableColumn 将表格多余水平空间分配给指定列：目标宽度 = 客户区宽度 - 滚动条宽度 - 其余列实际宽度。
func stretchTableColumn(tv *walk.TableView, index, minWidth int) {
	cols := tv.Columns()
	count := cols.Len()
	if count == 0 || index < 0 || index >= count {
		return
	}
	width := tv.ClientBoundsPixels().Width
	// 预留垂直滚动条宽度，避免列宽总和超出可视区域而出现水平滚动条
	width -= int(win.GetSystemMetricsForDpi(win.SM_CXVSCROLL, uint32(tv.DPI())))
	for i := 0; i < count; i++ {
		if i != index {
			width -= cols.At(i).Width()
		}
	}
	if width < minWidth {
		width = minWidth
	}
	setTableColumnWidth(cols.At(index), width)
}

// setTableColumnWidth 设置列宽。SetWidth 内部以内存缓存值短路，用户拖动列头后缓存不更新，
// 故先按系统实际宽度校验，若被缓存短路则用 width+1 再 width 两次设置强制生效。
func setTableColumnWidth(col *walk.TableViewColumn, width int) {
	if col.Width() == width {
		return
	}
	_ = col.SetWidth(width)
	if col.Width() != width {
		_ = col.SetWidth(width + 1)
		_ = col.SetWidth(width)
	}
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
		// 用抗锯齿圆位图绘制，取客户区短边保证正圆并居中，不受控件被拉伸影响
		size := bounds.Width
		if bounds.Height < size {
			size = bounds.Height
		}
		if size <= 0 {
			return nil
		}
		bmp, bmpErr := ui.getLightBitmap(size, ui.lightRunning)
		if bmpErr != nil {
			return bmpErr
		}
		x := bounds.X + (bounds.Width-size)/2
		y := bounds.Y + (bounds.Height-size)/2
		return canvas.DrawImagePixels(bmp, walk.Point{X: x, Y: y})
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

	// 基本设置：控件统一固定宽度（按钮/输入框 110px、密钥框 220px），行内间距统一 8px，
	// 行尾 spacer 吸收窗口拉伸余量——窗口缩放仅影响行尾留白，控件宽度与位置恒定
	basicGroup, _ := walk.NewGroupBox(page)
	basicGroup.SetTitle("基本设置")
	basicLayout := walk.NewVBoxLayout()
	basicLayout.SetMargins(walk.Margins{HNear: 10, VNear: 8, HFar: 10, VFar: 8})
	basicLayout.SetSpacing(8)
	basicGroup.SetLayout(basicLayout)

	// 标签统一固定为最宽文本的宽度，保证各行输入框左对齐
	labels := make([]*walk.Label, 0, 6)
	addLabel := func(parent walk.Container, text string) *walk.Label {
		label, _ := walk.NewLabel(parent)
		_ = label.SetText(text)
		labels = append(labels, label)
		return label
	}
	fixLabelWidths := func() {
		maxWidth := 0
		for _, label := range labels {
			if w := walk.SizeTo96DPI(label.SizeHint(), label.DPI()).Width; w > maxWidth {
				maxWidth = w
			}
		}
		for _, label := range labels {
			_ = label.SetMinMaxSize(walk.Size{Width: maxWidth, Height: 0}, walk.Size{Width: maxWidth, Height: 0})
		}
	}

	// 第 1 行：服务端口、访问密钥、复制、重新生成
	row1, _ := walk.NewComposite(basicGroup)
	row1Layout := walk.NewHBoxLayout()
	row1Layout.SetMargins(walk.Margins{})
	row1Layout.SetSpacing(8)
	row1.SetLayout(row1Layout)
	addLabel(row1, "服务端口")
	ui.portEdit, _ = walk.NewLineEdit(row1)
	ui.portEdit.SetText(strconv.Itoa(ui.config.Service.Port))
	ui.portEdit.SetMinMaxSize(walk.Size{Width: settingWidth, Height: 0}, walk.Size{Width: settingWidth, Height: 0})

	addLabel(row1, "访问密钥")
	ui.apiKeyValue = ui.config.APIKey
	ui.apiKeyEdit, _ = walk.NewLineEdit(row1)
	ui.apiKeyEdit.SetText(maskAPIKey(ui.apiKeyValue))
	ui.apiKeyMasked = true
	ui.apiKeyEdit.SetToolTipText("客户端连接 /v1 接口需携带 Authorization: Bearer <访问密钥>，留空则不校验；点击输入框可查看并编辑完整密钥")
	ui.apiKeyEdit.SetMinMaxSize(walk.Size{Width: keyEditWidth, Height: 0}, walk.Size{Width: keyEditWidth, Height: 0})
	// 点击输入框进入编辑态（显示完整密钥）；输入框失去焦点（点击框外任意区域/切换页签/按回车）自动恢复掩码展示。
	// 注意：walk 鼠标事件不冒泡，不能用 MouseDown 监听父容器/窗口来恢复掩码（点击子控件时不会触发）。
	ui.apiKeyEdit.MouseDown().Attach(func(x, y int, button walk.MouseButton) {
		if button == walk.LeftButton && ui.apiKeyMasked {
			ui.apiKeyEdit.SetText(ui.apiKeyValue)
			ui.apiKeyMasked = false
		}
	})
	ui.apiKeyEdit.EditingFinished().Attach(func() { ui.maskAPIKeyEdit() })
	copyKeyButton, _ := walk.NewPushButton(row1)
	copyKeyButton.SetText("复制")
	copyKeyButton.Clicked().Attach(func() {
		ui.maskAPIKeyEdit() // 先同步编辑内容并恢复掩码，再复制真实密钥
		if copyErr := walk.Clipboard().SetText(strings.TrimSpace(ui.apiKeyValue)); copyErr != nil {
			walk.MsgBox(ui.window, "复制失败", copyErr.Error(), walk.MsgBoxIconError)
		}
	})
	copyKeyButton.SetMinMaxSize(walk.Size{Width: settingWidth, Height: 0}, walk.Size{Width: settingWidth, Height: 0})
	regenerateButton, _ := walk.NewPushButton(row1)
	regenerateButton.SetText("重新生成")
	regenerateButton.Clicked().Attach(func() {
		ui.apiKeyValue = config.NewAPIKey()
		ui.apiKeyEdit.SetText(maskAPIKey(ui.apiKeyValue))
		ui.apiKeyMasked = true
	})
	regenerateButton.SetMinMaxSize(walk.Size{Width: settingWidth, Height: 0}, walk.Size{Width: settingWidth, Height: 0})
	_, _ = walk.NewHSpacer(row1)

	// 第 2 行：健康检测间隔、检测超时、慢阈值
	row2, _ := walk.NewComposite(basicGroup)
	row2Layout := walk.NewHBoxLayout()
	row2Layout.SetMargins(walk.Margins{})
	row2Layout.SetSpacing(8)
	row2.SetLayout(row2Layout)
	addLabel(row2, "健康检测间隔（秒）")
	ui.intervalEdit, _ = walk.NewLineEdit(row2)
	ui.intervalEdit.SetText(strconv.Itoa(ui.config.Health.IntervalSeconds))
	ui.intervalEdit.SetMinMaxSize(walk.Size{Width: settingWidth, Height: 0}, walk.Size{Width: settingWidth, Height: 0})
	addLabel(row2, "检测超时（秒）")
	ui.timeoutEdit, _ = walk.NewLineEdit(row2)
	ui.timeoutEdit.SetText(strconv.Itoa(ui.config.Health.TimeoutSeconds))
	ui.timeoutEdit.SetMinMaxSize(walk.Size{Width: settingWidth, Height: 0}, walk.Size{Width: settingWidth, Height: 0})
	addLabel(row2, "慢阈值（毫秒）")
	ui.slowEdit, _ = walk.NewLineEdit(row2)
	ui.slowEdit.SetText(strconv.Itoa(ui.config.Health.SlowThresholdMs))
	ui.slowEdit.SetMinMaxSize(walk.Size{Width: settingWidth, Height: 0}, walk.Size{Width: settingWidth, Height: 0})
	_, _ = walk.NewHSpacer(row2)

	// 第 3 行：开机自动启动、重启服务、保存设置、打开配置目录（行内间距与其他行一致）
	row3, _ := walk.NewComposite(basicGroup)
	row3Layout := walk.NewHBoxLayout()
	row3Layout.SetMargins(walk.Margins{})
	row3Layout.SetSpacing(8)
	row3.SetLayout(row3Layout)
	autoStart, err := walk.NewCheckBox(row3)
	if err != nil {
		return err
	}
	autoStart.SetText("开机自动启动")
	if enabled, queryErr := winutil.AutoStartEnabled(); queryErr == nil {
		autoStart.SetChecked(enabled)
	}
	ui.autoStartCheck = autoStart

	restartButton, _ := walk.NewPushButton(row3)
	restartButton.SetText("重启服务")
	restartButton.Clicked().Attach(ui.restartService)
	restartButton.SetMinMaxSize(walk.Size{Width: settingWidth, Height: 0}, walk.Size{Width: settingWidth, Height: 0})

	saveButton, _ := walk.NewPushButton(row3)
	saveButton.SetText("保存设置")
	saveButton.Clicked().Attach(ui.saveSettings)
	saveButton.SetMinMaxSize(walk.Size{Width: settingWidth, Height: 0}, walk.Size{Width: settingWidth, Height: 0})

	configDir, _, _ := config.Paths(ui.baseDir)
	openButton, _ := walk.NewPushButton(row3)
	openButton.SetText("打开配置目录")
	openButton.Clicked().Attach(func() {
		if openErr := winutil.Open(configDir); openErr != nil {
			walk.MsgBox(ui.window, "打开失败", openErr.Error(), walk.MsgBoxIconError)
		}
	})
	openButton.SetMinMaxSize(walk.Size{Width: settingWidth, Height: 0}, walk.Size{Width: settingWidth, Height: 0})
	_, _ = walk.NewHSpacer(row3)
	fixLabelWidths()

	// ChatGPT 管理：与基本设置相同的行 HBox 布局规范
	codexGroup, _ := walk.NewGroupBox(page)
	codexGroup.SetTitle("ChatGPT 管理")
	codexLayout := walk.NewVBoxLayout()
	codexLayout.SetMargins(walk.Margins{HNear: 10, VNear: 8, HFar: 10, VFar: 8})
	codexLayout.SetSpacing(8)
	codexGroup.SetLayout(codexLayout)

	// 第 1 行：模式单选
	codexRow1, _ := walk.NewComposite(codexGroup)
	codexRow1Layout := walk.NewHBoxLayout()
	codexRow1Layout.SetMargins(walk.Margins{})
	codexRow1Layout.SetSpacing(8)
	codexRow1.SetLayout(codexRow1Layout)
	officialRadio, _ := walk.NewRadioButton(codexRow1)
	officialRadio.SetText("官方")
	officialRadio.SetToolTipText("使用 OpenAI 账号直连")
	ui.codexOfficialRadio = officialRadio
	modelPilotRadio, _ := walk.NewRadioButton(codexRow1)
	modelPilotRadio.SetText("ModelPilot")
	modelPilotRadio.SetToolTipText("通过本地网关转发")
	ui.codexModelPilotRadio = modelPilotRadio
	_, _ = walk.NewHSpacer(codexRow1)

	// 第 2 行：ChatGPT 路径、选择、自动探测
	codexRow2, _ := walk.NewComposite(codexGroup)
	codexRow2Layout := walk.NewHBoxLayout()
	codexRow2Layout.SetMargins(walk.Margins{})
	codexRow2Layout.SetSpacing(8)
	codexRow2.SetLayout(codexRow2Layout)
	pathLabel, _ := walk.NewLabel(codexRow2)
	pathLabel.SetText("ChatGPT 路径")
	pathWidth := walk.SizeTo96DPI(pathLabel.SizeHint(), pathLabel.DPI()).Width
	_ = pathLabel.SetMinMaxSize(walk.Size{Width: pathWidth, Height: 0}, walk.Size{Width: pathWidth, Height: 0})
	ui.codexPathEdit, _ = walk.NewLineEdit(codexRow2)
	ui.codexPathEdit.SetToolTipText("ChatGPT 可执行文件路径，可手动修改；留空则自动探测")
	ui.codexPathEdit.SetMinMaxSize(walk.Size{Width: codexPathWidth, Height: 0}, walk.Size{Width: codexPathWidth, Height: 0})
	chooseButton, _ := walk.NewPushButton(codexRow2)
	chooseButton.SetText("选择")
	chooseButton.SetToolTipText("打开文件对话框手动选择 ChatGPT 可执行文件")
	chooseButton.Clicked().Attach(ui.chooseCodexPath)
	chooseButton.SetMinMaxSize(walk.Size{Width: settingWidth, Height: 0}, walk.Size{Width: settingWidth, Height: 0})
	detectButton, _ := walk.NewPushButton(codexRow2)
	detectButton.SetText("自动探测")
	detectButton.Clicked().Attach(ui.detectCodexPath)
	detectButton.SetMinMaxSize(walk.Size{Width: settingWidth, Height: 0}, walk.Size{Width: settingWidth, Height: 0})
	ui.codexDetectButton = detectButton
	_, _ = walk.NewHSpacer(codexRow2)

	// 第 3 行：默认模型（ChatGPT 下拉白名单之外的模型靠这里指定）
	codexRowModel, _ := walk.NewComposite(codexGroup)
	codexRowModelLayout := walk.NewHBoxLayout()
	codexRowModelLayout.SetMargins(walk.Margins{})
	codexRowModelLayout.SetSpacing(8)
	codexRowModel.SetLayout(codexRowModelLayout)
	modelLabel, _ := walk.NewLabel(codexRowModel)
	modelLabel.SetText("默认模型")
	modelLabelWidth := walk.SizeTo96DPI(modelLabel.SizeHint(), modelLabel.DPI()).Width
	_ = modelLabel.SetMinMaxSize(walk.Size{Width: modelLabelWidth, Height: 0}, walk.Size{Width: modelLabelWidth, Height: 0})
	ui.codexModelCombo, _ = walk.NewComboBox(codexRowModel)
	ui.codexModelCombo.SetToolTipText("写入 ModelPilot 模式时使用的模型；ChatGPT 下拉只认官方白名单模型，其余模型通过这里指定后照常使用")
	ui.codexModelCombo.SetMinMaxSize(walk.Size{Width: codexPathWidth, Height: 0}, walk.Size{Width: codexPathWidth, Height: 0})
	_, _ = walk.NewHSpacer(codexRowModel)

	// 第 4 行：应用并重启（写入配置 + 重启 ChatGPT）
	codexRow3, _ := walk.NewComposite(codexGroup)
	codexRow3Layout := walk.NewHBoxLayout()
	codexRow3Layout.SetMargins(walk.Margins{})
	codexRow3Layout.SetSpacing(8)
	codexRow3.SetLayout(codexRow3Layout)
	applyButton, _ := walk.NewPushButton(codexRow3)
	applyButton.SetText("应用并重启")
	applyButton.SetToolTipText("将所选模式与默认模型写入 ChatGPT 配置，然后重启 ChatGPT 生效")
	applyButton.Clicked().Attach(ui.applyCodexConfig)
	applyButton.SetMinMaxSize(walk.Size{Width: settingWidth, Height: 0}, walk.Size{Width: settingWidth, Height: 0})
	ui.codexApplyButton = applyButton
	_, _ = walk.NewHSpacer(codexRow3)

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
	// 首次布局完成后初始化弹性列宽（窗口创建时的 WM_SIZE 早于事件挂载，不会触发回调）
	ui.adjustTableColumns()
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
	ui.refreshCodexModelCombo()
}

// refreshCodexModelCombo 刷新默认模型下拉：激活模型列表 + config.toml 当前模型（若不在列表中）。
func (ui *MainWindow) refreshCodexModelCombo() {
	if ui.codexModelCombo == nil {
		return
	}
	routes := config.DeriveRoutes(ui.config.Providers, nil)
	names := make([]string, 0, len(routes)+1)
	for _, route := range routes {
		names = append(names, route.Name)
	}
	current := codex.CurrentModel()
	index := 0
	found := false
	for i, name := range names {
		if name == current {
			index = i
			found = true
			break
		}
	}
	if current != "" && !found {
		names = append(names, current)
		index = len(names) - 1
	}
	if err := ui.codexModelCombo.SetModel(names); err != nil {
		return
	}
	ui.codexModelCombo.SetCurrentIndex(index)
}

// applyCodexConfig 将所选模式与默认模型写入 ChatGPT 配置，然后重启 ChatGPT 生效。
func (ui *MainWindow) applyCodexConfig() {
	mode := codex.ModeOfficial
	if ui.codexModelPilotRadio.Checked() {
		mode = codex.ModeModelPilot
	}
	opts := codex.Options{BaseURL: ui.router.Address() + "/v1", APIKey: ui.config.APIKey}
	// 优先使用默认模型下拉框的选择，其次才回退到第一个路由
	if ui.codexModelCombo != nil {
		if names, ok := ui.codexModelCombo.Model().([]string); ok {
			idx := ui.codexModelCombo.CurrentIndex()
			if idx >= 0 && idx < len(names) && strings.TrimSpace(names[idx]) != "" {
				opts.Model = strings.TrimSpace(names[idx])
			}
		}
	}
	if opts.Model == "" && len(ui.config.ModelRoutes) > 0 {
		opts.Model = ui.config.ModelRoutes[0].Name
	}
	ui.codexApplyButton.SetEnabled(false)
	go func() {
		// 先关闭 ChatGPT，避免运行中的 ChatGPT 写回配置覆盖我们的修改
		stopErr := codex.StopCodex()
		var applyErr, startErr error
		if stopErr == nil {
			applyErr = codex.ApplyMode(mode, opts)
			if applyErr == nil {
				startErr = codex.StartCodex(strings.TrimSpace(ui.codexPathEdit.Text()))
			}
		}
		ui.window.Synchronize(func() {
			ui.codexApplyButton.SetEnabled(true)
			ui.refreshCodexStatus()
			if stopErr != nil {
				ui.appendCodexLog("关闭 ChatGPT 失败：%v", stopErr)
				return
			}
			if applyErr != nil {
				ui.appendCodexLog("写入配置失败：%v", applyErr)
				return
			}
			if startErr != nil {
				ui.appendCodexLog("重启 ChatGPT 失败：%v", startErr)
				return
			}
			label := "官方"
			if mode == codex.ModeModelPilot {
				label = "ModelPilot（模型：" + opts.Model + "）"
			}
			ui.appendCodexLog("已应用 %s 模式并重启 ChatGPT", label)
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

// syncCodexModels 已移除：不再注入 catalog/模型缓存，第三方模型通过默认模型指定。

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

// maskAPIKey 将访问密钥掩码为「前5位 + **** + 后5位」形式用于展示；空值原样返回。
func maskAPIKey(key string) string {
	if key == "" {
		return ""
	}
	if len(key) <= 10 {
		return "****"
	}
	return key[:5] + "****" + key[len(key)-5:]
}

// maskAPIKeyEdit 若密钥输入框处于编辑态（显示完整密钥），先同步真实值再恢复掩码展示。
func (ui *MainWindow) maskAPIKeyEdit() {
	if ui.apiKeyMasked {
		return
	}
	ui.apiKeyValue = ui.apiKeyEdit.Text()
	ui.apiKeyEdit.SetText(maskAPIKey(ui.apiKeyValue))
	ui.apiKeyMasked = true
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
	ui.maskAPIKeyEdit() // 若正在编辑密钥，先同步真实值并恢复掩码展示
	previous := ui.config
	ui.config.Service.Port = port
	ui.config.APIKey = strings.TrimSpace(ui.apiKeyValue)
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

// getLightBitmap 返回服务状态指示灯位图，按尺寸与颜色缓存复用。
func (ui *MainWindow) getLightBitmap(size int, running bool) (*walk.Bitmap, error) {
	if ui.lightBitmap != nil && ui.lightBitmapSize == size && ui.lightBitmapRunning == running {
		return ui.lightBitmap, nil
	}
	if ui.lightBitmap != nil {
		ui.lightBitmap.Dispose()
		ui.lightBitmap = nil
	}
	bmp, err := makeLightBitmap(size, running)
	if err != nil {
		return nil, err
	}
	ui.lightBitmap = bmp
	ui.lightBitmapSize = size
	ui.lightBitmapRunning = running
	return bmp, nil
}

// makeLightBitmap 生成抗锯齿圆点位图（size 为物理像素边长）。
// 采用 4x 超采样 + 盒式滤波缩小，替代 GDI 的 Ellipse 绘制（无抗锯齿且会被控件拉伸变形）；
// 像素为预乘 alpha（AlphaBlend AC_SRC_ALPHA 要求），边缘平滑无马赛克。
func makeLightBitmap(size int, running bool) (*walk.Bitmap, error) {
	const sample = 4
	big := image.NewRGBA(image.Rect(0, 0, size*sample, size*sample))
	center := float64(size*sample-1) / 2
	radius := float64(size)*float64(sample)/2 - float64(sample)*0.35
	cr, cg, cb := 225.0, 45.0, 45.0
	if running {
		cr, cg, cb = 40.0, 190.0, 40.0
	}
	for y := 0; y < size*sample; y++ {
		for x := 0; x < size*sample; x++ {
			dx := float64(x) - center
			dy := float64(y) - center
			d := math.Sqrt(dx*dx + dy*dy)
			a := radius - d + 0.5
			if a < 0 {
				a = 0
			} else if a > 1 {
				a = 1
			}
			// 预乘 alpha：颜色乘以覆盖率，避免边缘出现黑边
			big.SetRGBA(x, y, color.RGBA{
				R: uint8(cr*a + 0.5),
				G: uint8(cg*a + 0.5),
				B: uint8(cb*a + 0.5),
				A: uint8(a*255 + 0.5),
			})
		}
	}
	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var r, g, b, a int
			for sy := 0; sy < sample; sy++ {
				for sx := 0; sx < sample; sx++ {
					p := big.RGBAAt(x*sample+sx, y*sample+sy)
					r += int(p.R)
					g += int(p.G)
					b += int(p.B)
					a += int(p.A)
				}
			}
			n := sample * sample
			dst.SetRGBA(x, y, color.RGBA{R: uint8(r / n), G: uint8(g / n), B: uint8(b / n), A: uint8(a / n)})
		}
	}
	return walk.NewBitmapFromImageForDPI(dst, 96)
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
