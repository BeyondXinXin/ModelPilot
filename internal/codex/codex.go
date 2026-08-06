// Package codex 提供 Codex 桌面客户端的配置写入与进程重启能力。
package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Mode 表示 Codex 使用的连接模式。
type Mode string

const (
	// ModeOfficial 使用官方 OpenAI 账号直连。
	ModeOfficial Mode = "official"
	// ModeModelPilot 通过本地 ModelPilot 网关转发。
	ModeModelPilot Mode = "modelpilot"
)

const (
	providerName = "modelpilot"
	catalogFile  = "model-catalogs/modelpilot.json"
	providerKey  = "MODEL_PILOT_API_KEY"
)

// Options 是写入 ModelPilot 模式时需要的信息。
type Options struct {
	// BaseURL 是 ModelPilot 的 /v1 地址，如 http://127.0.0.1:8787/v1。
	BaseURL string
	// Model 是默认模型名，留空则保留 config.toml 现有值。
	Model string
}

// ConfigPath 返回 Codex 的 config.toml 路径，优先使用 CODEX_HOME 环境变量。
func ConfigPath() string {
	if home := strings.TrimSpace(os.Getenv("CODEX_HOME")); home != "" {
		return filepath.Join(home, "config.toml")
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return ".codex/config.toml"
	}
	return filepath.Join(userHome, ".codex", "config.toml")
}

// CurrentMode 读取 config.toml 当前使用的连接模式；文件不存在时视为官方模式。
func CurrentMode() (Mode, error) {
	data, err := os.ReadFile(ConfigPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ModeOfficial, nil
		}
		return ModeOfficial, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		value := strings.TrimSpace(line)
		if strings.HasPrefix(value, "model_provider") {
			if provider := extractQuoted(value); provider == providerName {
				return ModeModelPilot, nil
			}
			return ModeOfficial, nil
		}
	}
	return ModeOfficial, nil
}

// ApplyMode 将连接模式写入 config.toml，写入前自动备份为 config.toml.bak。
func ApplyMode(mode Mode, opts Options) error {
	path := ConfigPath()
	original, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("读取 %s 失败: %w", path, err)
	}
	lines := splitLines(original)
	var result []string
	switch mode {
	case ModeModelPilot:
		result = applyModelPilot(lines, opts)
	case ModeOfficial:
		result = applyOfficial(lines)
	default:
		return fmt.Errorf("未知的 Codex 模式: %s", mode)
	}
	updated := joinLines(result, detectNewline(original))
	if !bytes.Equal(updated, original) {
		if len(original) > 0 {
			if err := os.WriteFile(path+".bak", original, 0644); err != nil {
				return fmt.Errorf("备份配置失败: %w", err)
			}
		}
		if err := os.WriteFile(path, updated, 0644); err != nil {
			return fmt.Errorf("写入配置失败: %w", err)
		}
	}
	return nil
}

// StopCodex 结束 Codex 桌面应用：先尝试优雅关闭（WM_CLOSE），超时或应用无窗口时强杀，
// 并等待进程完全退出及应用状态清理完成。
func StopCodex() error {
	out, _ := exec.Command("powershell", "-NoProfile", "-Command",
		"$procs = Get-Process -Name codex -ErrorAction SilentlyContinue | Where-Object { $_.Path -like '*WindowsApps*OpenAI.Codex*' }; $any = $false; foreach ($p in $procs) { if ($p.CloseMainWindow()) { $any = $true } }; if ($any) { Write-Output 'CLOSED' } else { Write-Output 'NOWINDOW' }").Output()
	if strings.TrimSpace(string(out)) == "CLOSED" {
		// 有窗口：等待优雅退出（最多 8 秒），超时再强杀
		if waitForExit(8 * time.Second) {
			time.Sleep(1500 * time.Millisecond)
			return nil
		}
	}
	// 无窗口或优雅退出超时：强杀
	kill := exec.Command("powershell", "-NoProfile", "-Command",
		"Get-Process -Name codex -ErrorAction SilentlyContinue | Where-Object { $_.Path -like '*WindowsApps*OpenAI.Codex*' } | Stop-Process -Force")
	_ = kill.Run()
	if waitForExit(5 * time.Second) {
		time.Sleep(1500 * time.Millisecond)
		return nil
	}
	return errors.New("Codex 进程未能完全退出")
}

// waitForExit 轮询等待 Codex 进程全部退出，超时返回 false。
func waitForExit(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		out, _ := exec.Command("powershell", "-NoProfile", "-Command",
			"@(Get-Process -Name codex -ErrorAction SilentlyContinue | Where-Object { $_.Path -like '*WindowsApps*OpenAI.Codex*' }).Count").Output()
		if strings.TrimSpace(string(out)) == "0" {
			return true
		}
		time.Sleep(300 * time.Millisecond)
	}
	return false
}

// StartCodex 启动 Codex 应用。MSIX（WindowsApps）路径不能直接执行（会弹控制台并崩溃），
// 一律走应用 ID 启动；自定义的非 MSIX 路径直接执行；启动后验证进程存活。
func StartCodex(customPath string) error {
	path := strings.TrimSpace(customPath)
	if path != "" && !isMSIXPath(path) {
		if err := exec.Command(path).Start(); err == nil {
			return verifyCodexStarted()
		}
	}
	if err := launchCodex(); err != nil {
		return err
	}
	return verifyCodexStarted()
}

// isMSIXPath 判断路径是否为 WindowsApps 下的 MSIX 包内文件。
func isMSIXPath(path string) bool {
	lower := strings.ToLower(path)
	return strings.Contains(lower, "windowsapps") && strings.Contains(lower, "openai.codex")
}

// verifyCodexStarted 启动后短暂等待并确认 Codex 进程存活。
func verifyCodexStarted() error {
	time.Sleep(3 * time.Second)
	out, err := exec.Command("powershell", "-NoProfile", "-Command",
		"@(Get-Process -Name codex -ErrorAction SilentlyContinue | Where-Object { $_.Path -like '*WindowsApps*OpenAI.Codex*' }).Count").Output()
	if err != nil {
		return nil
	}
	if strings.TrimSpace(string(out)) == "0" {
		return errors.New("Codex 启动后立即退出，可能显示意外停止页面，请手动重启")
	}
	return nil
}

// DetectCodex 探测 Codex 可执行文件路径（MSIX 包优先取最新版本）。
func DetectCodex() (string, error) {
	return findCodexExecutable()
}

// SyncCatalog 将 Codex 模型目录文件（model-catalogs/modelpilot.json）同步为激活模型列表。
// 保留已有条目的完整定义，新模型使用默认条目；catalog 文件不存在时忽略。
func SyncCatalog(activeModels []string) error {
	path := filepath.Join(filepath.Dir(ConfigPath()), "model-catalogs", "modelpilot.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var catalog struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(data, &catalog); err != nil {
		return fmt.Errorf("解析模型目录失败: %w", err)
	}
	bySlug := make(map[string]map[string]any, len(catalog.Models))
	for _, model := range catalog.Models {
		if slug, _ := model["slug"].(string); slug != "" {
			bySlug[slug] = model
		}
	}
	kept := make([]map[string]any, 0, len(activeModels))
	for _, name := range activeModels {
		if model, exists := bySlug[name]; exists {
			kept = append(kept, model)
			continue
		}
		kept = append(kept, defaultCatalogEntry(name))
	}
	catalog.Models = kept
	payload, err := json.MarshalIndent(catalog, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, payload, 0644)
}

// defaultCatalogEntry 为目录中不存在的模型生成默认条目。
func defaultCatalogEntry(name string) map[string]any {
	return map[string]any{
		"slug":                    name,
		"display_name":            name,
		"description":             "",
		"default_reasoning_level": "medium",
		"supported_reasoning_levels": []map[string]any{
			{"effort": "low", "description": "Fast responses with lighter reasoning"},
			{"effort": "medium", "description": "Balanced speed and depth"},
			{"effort": "high", "description": "Greater reasoning depth"},
		},
		"shell_type":         "shell_command",
		"visibility":         "list",
		"supported_in_api":   true,
		"priority":           1000,
	}
}

// launchCodex 启动 Codex：优先通过 MSIX 应用 ID（Get-StartApps），再尝试常见安装路径。
func launchCodex() error {
	out, err := exec.Command("powershell", "-NoProfile", "-Command",
		"$a = Get-StartApps | Where-Object { $_.AppID -like '*OpenAI.Codex*' } | Select-Object -First 1 -ExpandProperty AppID; if ($a) { Write-Output $a }").Output()
	if err == nil {
		if appID := strings.TrimSpace(string(out)); appID != "" {
			cmd := exec.Command("explorer.exe", "shell:AppsFolder\\"+appID)
			if startErr := cmd.Start(); startErr == nil {
				return nil
			}
		}
	}
	executable, findErr := findCodexExecutable()
	if findErr != nil {
		return findErr
	}
	if isMSIXPath(executable) {
		return errors.New("未找到可执行的 Codex，请从开始菜单手动启动")
	}
	cmd := exec.Command(executable)
	if startErr := cmd.Start(); startErr != nil {
		return fmt.Errorf("启动 Codex 失败: %w", startErr)
	}
	return nil
}

// applyModelPilot 将配置改为 ModelPilot 模式：更新 model_provider/model/model_catalog_json，
// 确保 [model_providers.modelpilot] 段存在。
func applyModelPilot(lines []string, opts Options) []string {
	var result []string
	providerSet, modelSet, catalogSet := false, false, false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "model_provider"):
			result = append(result, `model_provider = "`+providerName+`"`)
			providerSet = true
		case strings.HasPrefix(trimmed, "model_catalog_json"):
			if !catalogSet {
				result = append(result, `model_catalog_json = "`+catalogFile+`"`)
				catalogSet = true
			}
		case strings.HasPrefix(trimmed, "model ") || strings.HasPrefix(trimmed, "model="):
			if opts.Model != "" && !modelSet {
				result = append(result, `model = "`+opts.Model+`"`)
				modelSet = true
			} else {
				result = append(result, line)
			}
		default:
			result = append(result, line)
		}
	}
	if !providerSet {
		result = append(result, `model_provider = "`+providerName+`"`)
	}
	if !modelSet && opts.Model != "" {
		result = append(result, `model = "`+opts.Model+`"`)
	}
	if !catalogSet {
		result = append(result, `model_catalog_json = "`+catalogFile+`"`)
	}
	if !hasSection(lines, "[model_providers."+providerName+"]") {
		result = append(result, "", "[model_providers."+providerName+"]",
			`name = "ModelPilot"`,
			`base_url = "`+opts.BaseURL+`"`,
			`wire_api = "responses"`,
			`env_key = "`+providerKey+`"`,
			`env_key_instructions = "Set `+providerKey+` to the access key shown in the ModelPilot Settings page."`)
	}
	return result
}

// applyOfficial 将配置改为官方模式：model_provider 指向官方，删除自定义 catalog 与 modelpilot 段。
func applyOfficial(lines []string) []string {
	var result []string
	inProviderSection := false
	providerSet := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			if trimmed == "[model_providers."+providerName+"]" {
				inProviderSection = true
				continue
			}
			inProviderSection = false
		}
		if inProviderSection {
			continue
		}
		switch {
		case strings.HasPrefix(trimmed, "model_provider"):
			result = append(result, `model_provider = "openai"`)
			providerSet = true
		case strings.HasPrefix(trimmed, "model_catalog_json"):
			// 官方模式不需要自定义模型目录
		default:
			result = append(result, line)
		}
	}
	if !providerSet {
		result = append(result, `model_provider = "openai"`)
	}
	return result
}

// findCodexExecutable 定位 Codex 可执行文件：先取运行中的 MSIX 进程路径，再探测常见安装位置。
func findCodexExecutable() (string, error) {
	out, err := exec.Command("powershell", "-NoProfile", "-Command",
		"Get-Process -Name codex -ErrorAction SilentlyContinue | Where-Object { $_.Path -like '*WindowsApps*OpenAI.Codex*' } | Select-Object -First 1 -ExpandProperty Path").Output()
	if err == nil {
		if path := strings.TrimSpace(string(out)); path != "" {
			return path, nil
		}
	}
	base := os.Getenv("LOCALAPPDATA")
	programFiles := os.Getenv("ProgramFiles")
	candidates := []string{
		filepath.Join(base, "Programs", "Codex", "Codex.exe"),
		filepath.Join(base, "OpenAI", "Codex", "Codex.exe"),
		filepath.Join(base, "Codex", "Codex.exe"),
	}
	// MSIX 包目录：取版本号最大的一个
	if matches, globErr := filepath.Glob(filepath.Join(programFiles, "WindowsApps", "OpenAI.Codex_*", "app", "resources", "codex.exe")); globErr == nil {
		candidates = append(candidates, matches...)
	}
	var best string
	for _, candidate := range candidates {
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			if strings.Contains(candidate, "WindowsApps") {
				if best == "" || versionGreater(versionOf(candidate), versionOf(best)) {
					best = candidate
				}
			} else {
				return candidate, nil
			}
		}
	}
	if best != "" {
		return best, nil
	}
	return "", errors.New("未找到 Codex 可执行文件，请从开始菜单手动启动 Codex")
}

// versionOf 提取 MSIX 包目录中的版本号，如 OpenAI.Codex_26.730.8199.0_x64__... → 26.730.8199.0。
func versionOf(packagePath string) string {
	const prefix = "OpenAI.Codex_"
	for _, part := range strings.FieldsFunc(packagePath, func(r rune) bool { return r == '\\' || r == '/' }) {
		if strings.HasPrefix(part, prefix) {
			rest := strings.TrimPrefix(part, prefix)
			if index := strings.Index(rest, "_"); index >= 0 {
				rest = rest[:index]
			}
			return rest
		}
	}
	return ""
}

func versionGreater(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		ai, aErr := strconv.Atoi(as[i])
		bi, bErr := strconv.Atoi(bs[i])
		if aErr != nil || bErr != nil {
			return a > b
		}
		if ai != bi {
			return ai > bi
		}
	}
	return len(as) > len(bs)
}

func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	return strings.Split(text, "\n")
}

func joinLines(lines []string, newline string) []byte {
	if len(lines) == 0 {
		return nil
	}
	return []byte(strings.Join(lines, newline))
}

func detectNewline(data []byte) string {
	if bytes.Contains(data, []byte{'\r', '\n'}) {
		return "\r\n"
	}
	return "\n"
}

func hasSection(lines []string, header string) bool {
	for _, line := range lines {
		if strings.TrimSpace(line) == header {
			return true
		}
	}
	return false
}

func extractQuoted(line string) string {
	start := strings.IndexByte(line, '"')
	if start < 0 {
		return ""
	}
	end := strings.IndexByte(line[start+1:], '"')
	if end < 0 {
		return ""
	}
	return line[start+1 : start+1+end]
}
