package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/BeyondXinXin/modelpilot/internal/config"
	"github.com/BeyondXinXin/modelpilot/internal/provider"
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

	// 模型列表：支持手动添加、自动获取，勾选控制激活状态，双击修改名称
	entries := make([]config.ProviderModel, len(initial.Models))
	copy(entries, initial.Models)

	modelsLabel, _ := walk.NewLabel(form)
	modelsLabel.SetText("模型列表（勾选 = 激活，双击可修改名称）")
	grid.SetRange(modelsLabel, walk.Rectangle{X: 0, Y: 5, Width: 2, Height: 1})

	toolbar, _ := walk.NewComposite(form)
	toolbarLayout := walk.NewHBoxLayout()
	toolbarLayout.SetMargins(walk.Margins{})
	toolbarLayout.SetSpacing(4)
	toolbar.SetLayout(toolbarLayout)
	grid.SetRange(toolbar, walk.Rectangle{X: 0, Y: 6, Width: 2, Height: 1})
	modelNameEdit, _ := walk.NewLineEdit(toolbar)
	modelNameEdit.SetToolTipText("输入模型名称后点击添加")
	addModelButton, _ := walk.NewPushButton(toolbar)
	addModelButton.SetText("添加")
	fetchButton, _ := walk.NewPushButton(toolbar)
	fetchButton.SetText("自动获取")
	fetchButton.SetToolTipText("从上游 /models 接口拉取模型列表")
	removeModelButton, _ := walk.NewPushButton(toolbar)
	removeModelButton.SetText("删除选中")

	modelsTable, tableErr := walk.NewTableView(form)
	if tableErr != nil {
		return config.Provider{}, false
	}
	editModel := &providerModelEditModel{rows: entries}
	if modelErr := modelsTable.SetModel(editModel); modelErr != nil {
		return config.Provider{}, false
	}
	modelsTable.SetCheckBoxes(true)
	nameColumn := walk.NewTableViewColumn()
	nameColumn.SetTitle("模型名称")
	nameColumn.SetWidth(220)
	if err := modelsTable.Columns().Add(nameColumn); err != nil {
		return config.Provider{}, false
	}
	enabledColumn := walk.NewTableViewColumn()
	enabledColumn.SetTitle("激活")
	enabledColumn.SetWidth(60)
	if err := modelsTable.Columns().Add(enabledColumn); err != nil {
		return config.Provider{}, false
	}
	grid.SetRange(modelsTable, walk.Rectangle{X: 0, Y: 7, Width: 2, Height: 4})

	refreshModels := func() {
		editModel.setRows(entries)
	}
	addModelButton.Clicked().Attach(func() {
		name := strings.TrimSpace(modelNameEdit.Text())
		if name == "" {
			walk.MsgBox(dialog, "无法添加", "请输入模型名称。", walk.MsgBoxIconWarning)
			return
		}
		for _, entry := range entries {
			if entry.Name == name {
				walk.MsgBox(dialog, "无法添加", "模型已存在。", walk.MsgBoxIconWarning)
				return
			}
		}
		entries = append(entries, config.ProviderModel{Name: name, Enabled: boolValue(true)})
		modelNameEdit.SetText("")
		refreshModels()
	})
	fetchButton.Clicked().Attach(func() {
		baseURL := strings.TrimSpace(urlEdit.Text())
		apiKey := strings.TrimSpace(keyEdit.Text())
		if baseURL == "" {
			walk.MsgBox(dialog, "无法获取", "请先填写 Base URL。", walk.MsgBoxIconWarning)
			return
		}
		fetchButton.SetEnabled(false)
		go func() {
			client := provider.New(15 * time.Second)
			models, fetchErr := client.ListModels(context.Background(), config.Provider{BaseURL: baseURL, APIKey: apiKey})
			if !dialog.Visible() {
				return
			}
			dialog.Synchronize(func() {
				fetchButton.SetEnabled(true)
				if fetchErr != nil {
					walk.MsgBox(dialog, "获取失败", fetchErr.Error(), walk.MsgBoxIconError)
					return
				}
				added := 0
				for _, name := range models {
					duplicate := false
					for _, entry := range entries {
						if entry.Name == name {
							duplicate = true
							break
						}
					}
					if duplicate {
						continue
					}
					entries = append(entries, config.ProviderModel{Name: name, Enabled: boolValue(true)})
					added++
				}
				refreshModels()
				if added == 0 {
					walk.MsgBox(dialog, "获取完成", "模型列表已是最新。", walk.MsgBoxIconInformation)
				} else {
					walk.MsgBox(dialog, "获取完成", fmt.Sprintf("新增 %d 个模型。", added), walk.MsgBoxIconInformation)
				}
			})
		}()
	})
	removeModelButton.Clicked().Attach(func() {
		index := modelsTable.CurrentIndex()
		if index < 0 || index >= len(entries) {
			walk.MsgBox(dialog, "无法删除", "请先选中要删除的模型。", walk.MsgBoxIconWarning)
			return
		}
		entries = append(entries[:index], entries[index+1:]...)
		refreshModels()
	})
	modelsTable.ItemActivated().Attach(func() {
		index := modelsTable.CurrentIndex()
		if index < 0 || index >= len(entries) {
			return
		}
		names := make([]string, 0, len(entries)-1)
		for i, entry := range entries {
			if i != index {
				names = append(names, entry.Name)
			}
		}
		name, ok := editModelName(dialog, entries[index].Name, names)
		if !ok {
			return
		}
		entries[index].Name = name
		refreshModels()
	})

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
		for _, model := range entries {
			result.Models = append(result.Models, model)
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

	dialog.SetMinMaxSize(walk.Size{Width: 460, Height: 560}, walk.Size{})
	dialog.SetSize(walk.Size{Width: 460, Height: 560})
	if dialog.Run() != int(walk.DlgCmdOK) {
		return config.Provider{}, false
	}
	return result, true
}

func boolValue(value bool) *bool {
	return &value
}

// editRouteProviders 调整模型的路由 Provider 调度顺序（回退顺序）。
func editRouteProviders(owner walk.Form, route config.ModelRoute) (config.ModelRoute, bool) {
	dialog, err := walk.NewDialog(owner)
	if err != nil {
		return config.ModelRoute{}, false
	}
	defer dialog.Dispose()
	dialog.SetTitle("模型 Provider 调度")
	layout := walk.NewVBoxLayout()
	layout.SetMargins(walk.Margins{HNear: 14, VNear: 14, HFar: 14, VFar: 14})
	layout.SetSpacing(10)
	dialog.SetLayout(layout)

	modelLabel, _ := walk.NewLabel(dialog)
	modelLabel.SetText("模型：" + route.Name)

	list, _ := walk.NewListBox(dialog)
	list.SetMinMaxSize(walk.Size{Width: 320, Height: 160}, walk.Size{})
	names := make([]string, 0, len(route.Providers))
	for _, entry := range route.Providers {
		names = append(names, entry.Provider)
	}
	if len(names) > 0 {
		_ = list.SetModel(names)
		_ = list.SetCurrentIndex(0)
	}

	buttons, _ := walk.NewComposite(dialog)
	buttonLayout := walk.NewHBoxLayout()
	buttonLayout.SetMargins(walk.Margins{})
	buttonLayout.SetSpacing(8)
	buttons.SetLayout(buttonLayout)
	_, _ = walk.NewHSpacer(buttons)
	upButton, _ := walk.NewPushButton(buttons)
	upButton.SetText("上移")
	downButton, _ := walk.NewPushButton(buttons)
	downButton.SetText("下移")
	saveButton, _ := walk.NewPushButton(buttons)
	saveButton.SetText("保存")
	cancelButton, _ := walk.NewPushButton(buttons)
	cancelButton.SetText("取消")
	cancelButton.Clicked().Attach(dialog.Cancel)

	refreshList := func() {
		current := list.CurrentIndex()
		_ = list.SetModel(names)
		if current >= 0 && current < len(names) {
			_ = list.SetCurrentIndex(current)
		}
	}
	upButton.Clicked().Attach(func() {
		index := list.CurrentIndex()
		if index > 0 {
			names[index-1], names[index] = names[index], names[index-1]
			refreshList()
			_ = list.SetCurrentIndex(index - 1)
		}
	})
	downButton.Clicked().Attach(func() {
		index := list.CurrentIndex()
		if index >= 0 && index < len(names)-1 {
			names[index+1], names[index] = names[index], names[index+1]
			refreshList()
			_ = list.SetCurrentIndex(index + 1)
		}
	})

	note, _ := walk.NewLabel(dialog)
	note.SetText("Provider 顺序即故障回退顺序：优先使用上方的 Provider。")

	result := route
	saveButton.Clicked().Attach(func() {
		ordered := make([]config.RouteProvider, 0, len(names))
		for _, name := range names {
			for _, entry := range route.Providers {
				if entry.Provider == name {
					ordered = append(ordered, entry)
					break
				}
			}
		}
		result.Providers = ordered
		dialog.Accept()
	})

	dialog.SetMinMaxSize(walk.Size{Width: 360, Height: 320}, walk.Size{})
	dialog.SetSize(walk.Size{Width: 360, Height: 320})
	if dialog.Run() != int(walk.DlgCmdOK) {
		return config.ModelRoute{}, false
	}
	return result, true
}

// editModelName 弹窗修改模型名称，existing 为不可重复的模型名列表（不含当前值）。
func editModelName(owner walk.Form, current string, existing []string) (string, bool) {
	dialog, err := walk.NewDialog(owner)
	if err != nil {
		return "", false
	}
	defer dialog.Dispose()
	dialog.SetTitle("修改模型名称")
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

	nameEdit := addLineRow(form, 0, "模型名称", current)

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

	result := current
	saveButton.Clicked().Attach(func() {
		name := strings.TrimSpace(nameEdit.Text())
		if name == "" {
			walk.MsgBox(dialog, "配置错误", "模型名称不能为空。", walk.MsgBoxIconError)
			return
		}
		for _, entry := range existing {
			if entry == name {
				walk.MsgBox(dialog, "配置错误", "模型名称已存在。", walk.MsgBoxIconError)
				return
			}
		}
		result = name
		dialog.Accept()
	})

	dialog.SetMinMaxSize(walk.Size{Width: 320, Height: 140}, walk.Size{})
	dialog.SetSize(walk.Size{Width: 320, Height: 140})
	if dialog.Run() != int(walk.DlgCmdOK) {
		return "", false
	}
	return result, true
}

func addLineRow(parent walk.Container, row int, labelText, value string) *walk.LineEdit {
	grid := parent.Layout().(*walk.GridLayout)
	label, _ := walk.NewLabel(parent)
	label.SetText(labelText)
	grid.SetRange(label, walk.Rectangle{X: 0, Y: row, Width: 1, Height: 1})
	edit, _ := walk.NewLineEdit(parent)
	edit.SetText(value)
	grid.SetRange(edit, walk.Rectangle{X: 1, Y: row, Width: 1, Height: 1})
	return edit
}

func addComboRow(parent walk.Container, row int, labelText string, values []string) *walk.ComboBox {
	grid := parent.Layout().(*walk.GridLayout)
	label, _ := walk.NewLabel(parent)
	label.SetText(labelText)
	grid.SetRange(label, walk.Rectangle{X: 0, Y: row, Width: 1, Height: 1})
	combo, _ := walk.NewComboBox(parent)
	_ = combo.SetModel(values)
	grid.SetRange(combo, walk.Rectangle{X: 1, Y: row, Width: 1, Height: 1})
	return combo
}

func addCheckRow(parent walk.Container, row int, text string, checked bool) *walk.CheckBox {
	grid := parent.Layout().(*walk.GridLayout)
	check, _ := walk.NewCheckBox(parent)
	check.SetText(text)
	check.SetChecked(checked)
	grid.SetRange(check, walk.Rectangle{X: 1, Y: row, Width: 1, Height: 1})
	return check
}
