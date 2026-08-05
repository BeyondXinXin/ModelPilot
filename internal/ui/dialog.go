package ui

import (
	"fmt"
	"strings"

	"github.com/BeyondXinXin/modelpilot/internal/config"
	"github.com/lxn/walk"
)

func editProvider(owner walk.Form, initial config.Provider, existing []config.Provider) (config.Provider, bool) {
	dialog, err := walk.NewDialog(owner)
	if err != nil {
		return config.Provider{}, false
	}
	defer dialog.Dispose()
	dialog.SetTitle("Provider 配置")
	layout := walk.NewVBoxLayout()
	layout.SetMargins(walk.Margins{HNear: 14, VNear: 14, HFar: 14, VFar: 14})
	layout.SetSpacing(10)
	dialog.SetLayout(layout)

	form, _ := walk.NewComposite(dialog)
	grid := walk.NewGridLayout()
	grid.SetMargins(walk.Margins{})
	grid.SetSpacing(8)
	grid.SetColumnStretchFactor(1, 1)
	form.SetLayout(grid)

	nameEdit := addLineRow(form, 0, "名称", initial.Name)
	urlEdit := addLineRow(form, 1, "Base URL", initial.BaseURL)
	keyEdit := addLineRow(form, 2, "API Key", initial.APIKey)
	healthCombo := addComboRow(form, 3, "健康检测", []string{"TCP 连接检测", "API 请求检测"})
	if initial.HealthMode == config.HealthModeAPI {
		healthCombo.SetCurrentIndex(1)
	} else {
		healthCombo.SetCurrentIndex(0)
	}
	enabled := addCheckRow(form, 4, "启用", initial.EnabledValue())

	modelsLabel, _ := walk.NewLabel(form)
	modelsLabel.SetText("支持模型列表（每行一个，仅供展示）")
	grid.SetRange(modelsLabel, walk.Rectangle{X: 0, Y: 5, Width: 2, Height: 1})
	modelsEdit, _ := walk.NewTextEdit(form)
	modelsEdit.SetText(strings.Join(initial.Models, "\r\n"))
	modelsEdit.SetMinMaxSize(walk.Size{Width: 0, Height: 90}, walk.Size{})
	grid.SetRange(modelsEdit, walk.Rectangle{X: 0, Y: 6, Width: 2, Height: 1})

	buttons, _ := walk.NewComposite(dialog)
	buttonLayout := walk.NewHBoxLayout()
	buttonLayout.SetMargins(walk.Margins{})
	buttonLayout.SetSpacing(8)
	buttons.SetLayout(buttonLayout)
	_, _ = walk.NewHSpacer(buttons)
	saveButton, _ := walk.NewPushButton(buttons)
	saveButton.SetText("保存")
	cancelButton, _ := walk.NewPushButton(buttons)
	cancelButton.SetText("取消")
	cancelButton.Clicked().Attach(dialog.Cancel)

	result := initial
	saveButton.Clicked().Attach(func() {
		result = config.Provider{
			Name:       strings.TrimSpace(nameEdit.Text()),
			BaseURL:    strings.TrimSpace(urlEdit.Text()),
			APIKey:     strings.TrimSpace(keyEdit.Text()),
			Enabled:    boolValue(enabled.Checked()),
			HealthMode: config.HealthModeTCP,
		}
		if healthCombo.CurrentIndex() == 1 {
			result.HealthMode = config.HealthModeAPI
		}
		for _, line := range strings.Split(modelsEdit.Text(), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				result.Models = append(result.Models, line)
			}
		}
		if validateErr := config.ValidateProvider(result); validateErr != nil {
			walk.MsgBox(dialog, "配置错误", validateErr.Error(), walk.MsgBoxIconError)
			return
		}
		for _, existingProvider := range existing {
			if existingProvider.Name != initial.Name && existingProvider.Name == result.Name {
				walk.MsgBox(dialog, "配置错误", "Provider 名称已存在。", walk.MsgBoxIconError)
				return
			}
		}
		dialog.Accept()
	})

	dialog.SetMinMaxSize(walk.Size{Width: 440, Height: 420}, walk.Size{})
	dialog.SetSize(walk.Size{Width: 440, Height: 420})
	if dialog.Run() != int(walk.DlgCmdOK) {
		return config.Provider{}, false
	}
	return result, true
}

type routeEntry struct {
	providerIndex int
	model         string
}

func editRoute(owner walk.Form, initial config.ModelRoute, providers []config.Provider) (config.ModelRoute, bool) {
	dialog, err := walk.NewDialog(owner)
	if err != nil {
		return config.ModelRoute{}, false
	}
	defer dialog.Dispose()
	dialog.SetTitle("模型路由配置")
	layout := walk.NewVBoxLayout()
	layout.SetMargins(walk.Margins{HNear: 14, VNear: 14, HFar: 14, VFar: 14})
	layout.SetSpacing(10)
	dialog.SetLayout(layout)

	form, _ := walk.NewComposite(dialog)
	grid := walk.NewGridLayout()
	grid.SetMargins(walk.Margins{})
	grid.SetSpacing(8)
	grid.SetColumnStretchFactor(1, 1)
	form.SetLayout(grid)

	nameEdit := addLineRow(form, 0, "模型名称", initial.Name)
	fallback := addCheckRow(form, 1, "启用故障回退（按顺序尝试下一个 Provider）", initial.FallbackEnabled())

	providerNames := make([]string, 0, len(providers))
	for _, provider := range providers {
		providerNames = append(providerNames, provider.Name)
	}

	entries := make([]routeEntry, 0, len(initial.Providers))
	for _, entry := range initial.Providers {
		index := indexOf(providerNames, entry.Provider)
		if index < 0 {
			index = 0
		}
		entries = append(entries, routeEntry{providerIndex: index, model: entry.Model})
	}
	if len(entries) == 0 {
		entries = append(entries, routeEntry{})
	}

	rowsComposite, _ := walk.NewComposite(form)
	rowsLayout := walk.NewVBoxLayout()
	rowsLayout.SetMargins(walk.Margins{})
	rowsLayout.SetSpacing(4)
	rowsComposite.SetLayout(rowsLayout)
	grid.SetRange(rowsComposite, walk.Rectangle{X: 0, Y: 2, Width: 2, Height: 5})

	var rebuild func()
	rebuild = func() {
		for index := rowsComposite.Children().Len() - 1; index >= 0; index-- {
			rowsComposite.Children().At(index).Dispose()
		}
		for index := range entries {
			addRouteRow(rowsComposite, providerNames, index, entries, rebuild)
		}
	}

	addButton, _ := walk.NewPushButton(form)
	addButton.SetText("添加 Provider")
	addButton.Clicked().Attach(func() {
		if len(providers) == 0 {
			walk.MsgBox(dialog, "无法添加", "请先在 Provider 页面添加 Provider。", walk.MsgBoxIconWarning)
			return
		}
		entries = append(entries, routeEntry{})
		rebuild()
	})
	grid.SetRange(addButton, walk.Rectangle{X: 0, Y: 7, Width: 2, Height: 1})

	buttons, _ := walk.NewComposite(dialog)
	buttonLayout := walk.NewHBoxLayout()
	buttonLayout.SetMargins(walk.Margins{})
	buttonLayout.SetSpacing(8)
	buttons.SetLayout(buttonLayout)
	_, _ = walk.NewHSpacer(buttons)
	saveButton, _ := walk.NewPushButton(buttons)
	saveButton.SetText("保存")
	cancelButton, _ := walk.NewPushButton(buttons)
	cancelButton.SetText("取消")
	cancelButton.Clicked().Attach(dialog.Cancel)

	result := initial
	saveButton.Clicked().Attach(func() {
		result = config.ModelRoute{
			Name:     strings.TrimSpace(nameEdit.Text()),
			Fallback: boolValue(fallback.Checked()),
		}
		seen := make(map[string]struct{}, len(entries))
		for _, entry := range entries {
			providerName := providerNames[entry.providerIndex]
			if _, exists := seen[providerName]; exists {
				walk.MsgBox(dialog, "配置错误", fmt.Sprintf("Provider %s 重复出现。", providerName), walk.MsgBoxIconError)
				return
			}
			seen[providerName] = struct{}{}
			result.Providers = append(result.Providers, config.RouteProvider{
				Provider: providerName,
				Model:    strings.TrimSpace(entry.model),
			})
		}
		if validateErr := config.ValidateRoute(result); validateErr != nil {
			walk.MsgBox(dialog, "配置错误", validateErr.Error(), walk.MsgBoxIconError)
			return
		}
		dialog.Accept()
	})

	rebuild()
	dialog.SetMinMaxSize(walk.Size{Width: 520, Height: 430}, walk.Size{})
	dialog.SetSize(walk.Size{Width: 520, Height: 430})
	if dialog.Run() != int(walk.DlgCmdOK) {
		return config.ModelRoute{}, false
	}
	return result, true
}

func addRouteRow(container *walk.Composite, providerNames []string, index int, entries []routeEntry, rebuild func()) {
	row, _ := walk.NewComposite(container)
	rowLayout := walk.NewHBoxLayout()
	rowLayout.SetMargins(walk.Margins{})
	rowLayout.SetSpacing(4)
	row.SetLayout(rowLayout)

	combo, _ := walk.NewComboBox(row)
	_ = combo.SetModel(providerNames)
	if entries[index].providerIndex >= 0 && entries[index].providerIndex < len(providerNames) {
		combo.SetCurrentIndex(entries[index].providerIndex)
	}
	combo.SetMinMaxSize(walk.Size{Width: 140, Height: 0}, walk.Size{Width: 140, Height: 0})
	combo.CurrentIndexChanged().Attach(func() {
		entries[index].providerIndex = combo.CurrentIndex()
	})

	modelEdit, _ := walk.NewLineEdit(row)
	modelEdit.SetText(entries[index].model)
	modelEdit.SetToolTipText("上游模型名称，留空则与客户端模型名一致")
	modelEdit.TextChanged().Attach(func() {
		entries[index].model = modelEdit.Text()
	})

	upButton, _ := walk.NewPushButton(row)
	upButton.SetText("上移")
	upButton.Clicked().Attach(func() {
		if index > 0 {
			entries[index-1], entries[index] = entries[index], entries[index-1]
			rebuild()
		}
	})
	downButton, _ := walk.NewPushButton(row)
	downButton.SetText("下移")
	downButton.Clicked().Attach(func() {
		if index < len(entries)-1 {
			entries[index+1], entries[index] = entries[index], entries[index+1]
			rebuild()
		}
	})
	removeButton, _ := walk.NewPushButton(row)
	removeButton.SetText("移除")
	removeButton.Clicked().Attach(func() {
		if len(entries) == 1 {
			walk.MsgBox(nil, "无法移除", "至少需要一个 Provider。", walk.MsgBoxIconWarning)
			return
		}
		entries = append(entries[:index], entries[index+1:]...)
		rebuild()
	})
}

func indexOf(values []string, target string) int {
	for index, value := range values {
		if value == target {
			return index
		}
	}
	return -1
}

func boolValue(value bool) *bool {
	return &value
}

func addLineRow(parent *walk.Composite, row int, labelText, value string) *walk.LineEdit {
	grid := parent.Layout().(*walk.GridLayout)
	label, _ := walk.NewLabel(parent)
	label.SetText(labelText)
	grid.SetRange(label, walk.Rectangle{X: 0, Y: row, Width: 1, Height: 1})
	edit, _ := walk.NewLineEdit(parent)
	edit.SetText(value)
	grid.SetRange(edit, walk.Rectangle{X: 1, Y: row, Width: 1, Height: 1})
	return edit
}

func addComboRow(parent *walk.Composite, row int, labelText string, values []string) *walk.ComboBox {
	grid := parent.Layout().(*walk.GridLayout)
	label, _ := walk.NewLabel(parent)
	label.SetText(labelText)
	grid.SetRange(label, walk.Rectangle{X: 0, Y: row, Width: 1, Height: 1})
	combo, _ := walk.NewComboBox(parent)
	_ = combo.SetModel(values)
	grid.SetRange(combo, walk.Rectangle{X: 1, Y: row, Width: 1, Height: 1})
	return combo
}

func addCheckRow(parent *walk.Composite, row int, text string, checked bool) *walk.CheckBox {
	grid := parent.Layout().(*walk.GridLayout)
	check, _ := walk.NewCheckBox(parent)
	check.SetText(text)
	check.SetChecked(checked)
	grid.SetRange(check, walk.Rectangle{X: 1, Y: row, Width: 1, Height: 1})
	return check
}
