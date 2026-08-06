package ui

import (
	"fmt"
	"strings"

	"github.com/BeyondXinXin/modelpilot/internal/config"
	"github.com/BeyondXinXin/modelpilot/internal/health"
	"github.com/BeyondXinXin/modelpilot/internal/stats"
	"github.com/lxn/walk"
)

type providerRow struct {
	provider config.Provider
	health   health.Info
	stats    stats.ProviderRow
}

type providerTableModel struct {
	walk.TableModelBase
	rows []providerRow
}

func (m *providerTableModel) RowCount() int {
	return len(m.rows)
}

func (m *providerTableModel) Value(row, column int) any {
	if row < 0 || row >= len(m.rows) {
		return ""
	}
	item := m.rows[row]
	switch column {
	case 0:
		return item.provider.Name
	case 1:
		return item.provider.BaseURL
	case 2:
		return maskKey(item.provider.APIKey)
	case 3:
		return health.StatusLabel(item.health.Status)
	case 4:
		if item.health.Status == health.HealthUnknown {
			return "-"
		}
		return fmt.Sprintf("%d ms", item.health.Latency.Milliseconds())
	case 5:
		if item.provider.EnabledValue() {
			return "是"
		}
		return "否"
	case 6:
		return item.stats.Requests
	case 7:
		return item.stats.Successes
	case 8:
		return item.stats.Failures
	case 9:
		return fmt.Sprintf("%d ms", item.stats.AverageLatency.Milliseconds())
	default:
		return ""
	}
}

func (m *providerTableModel) setRows(rows []providerRow) {
	m.rows = rows
	m.PublishRowsReset()
}

func (m *providerTableModel) row(index int) (providerRow, bool) {
	if index < 0 || index >= len(m.rows) {
		return providerRow{}, false
	}
	return m.rows[index], true
}

type routeTableModel struct {
	walk.TableModelBase
	rows []config.ModelRoute
}

func (m *routeTableModel) RowCount() int {
	return len(m.rows)
}

func (m *routeTableModel) Value(row, column int) any {
	if row < 0 || row >= len(m.rows) {
		return ""
	}
	item := m.rows[row]
	switch column {
	case 0:
		return item.Name
	case 1:
		return routeDisplay(item)
	case 2:
		if item.FallbackEnabled() {
			return "是"
		}
		return "否"
	default:
		return ""
	}
}

func (m *routeTableModel) setRows(rows []config.ModelRoute) {
	m.rows = rows
	m.PublishRowsReset()
}

func (m *routeTableModel) row(index int) (config.ModelRoute, bool) {
	if index < 0 || index >= len(m.rows) {
		return config.ModelRoute{}, false
	}
	return m.rows[index], true
}

func routeDisplay(route config.ModelRoute) string {
	parts := make([]string, 0, len(route.Providers))
	for _, entry := range route.Providers {
		model := entry.Model
		if strings.TrimSpace(model) == "" {
			model = route.Name
		}
		parts = append(parts, fmt.Sprintf("%s(%s)", entry.Provider, model))
	}
	return strings.Join(parts, " → ")
}

// providerModelEditModel 是 Provider 编辑对话框中的模型列表模型（含激活 checkbox）。
type providerModelEditModel struct {
	walk.TableModelBase
	rows []config.ProviderModel
}

func (m *providerModelEditModel) RowCount() int {
	return len(m.rows)
}

func (m *providerModelEditModel) Value(row, column int) any {
	if row < 0 || row >= len(m.rows) {
		return ""
	}
	return m.rows[row].Name
}

func (m *providerModelEditModel) Checked(row int) bool {
	if row < 0 || row >= len(m.rows) {
		return false
	}
	return m.rows[row].EnabledValue()
}

func (m *providerModelEditModel) SetChecked(row int, checked bool) error {
	if row >= 0 && row < len(m.rows) {
		m.rows[row].Enabled = boolValue(checked)
	}
	return nil
}

func (m *providerModelEditModel) setRows(rows []config.ProviderModel) {
	m.rows = rows
	m.PublishRowsReset()
}

func maskKey(key string) string {
	if key == "" {
		return "(无)"
	}
	if len(key) <= 8 {
		return "****"
	}
	return key[:4] + "****" + key[len(key)-4:]
}
