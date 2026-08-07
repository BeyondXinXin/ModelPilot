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
	// providerName 直接覆盖内置 openai provider（Codex++ 同款做法）：
	// 桌面端仍认为自己在用官方 provider，保留登录/MCP/插件/Computer Use，
	// 但流量实际指向 ModelPilot。自定义 provider id（如 modelpilot）会触发
	// 桌面端的 Windows 设置页并卡住，不能用。
	providerName = "OpenAI"
)

// Options 是写入 ModelPilot 模式时需要的信息。
type Options struct {
	// BaseURL 是 ModelPilot 的 /v1 地址，如 http://127.0.0.1:8787/v1。
	BaseURL string
	// Model 是默认模型名，留空则保留 config.toml 现有值。
	Model string
	// APIKey 是 ModelPilot 的访问密钥，写入 auth.json 的 OPENAI_API_KEY。
	APIKey string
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
// ModelPilot 模式的特征：存在 [model_providers.OpenAI] 覆盖段（指向本地网关），
// 或历史遗留的 model_provider = "modelpilot"。
func CurrentMode() (Mode, error) {
	data, err := os.ReadFile(ConfigPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ModeOfficial, nil
		}
		return ModeOfficial, err
	}
	lines := splitLines(data)
	if hasSection(lines, "[model_providers."+providerName+"]") {
		return ModeModelPilot, nil
	}
	for _, line := range lines {
		value := strings.TrimSpace(line)
		if strings.HasPrefix(value, "model_provider") {
			if provider := extractQuoted(value); provider == "modelpilot" {
				return ModeModelPilot, nil
			}
			return ModeOfficial, nil
		}
	}
	return ModeOfficial, nil
}

// CurrentModel 读取 config.toml 顶层的 model 配置（仅取第一个 section 之前的行），读不到返回空串。
func CurrentModel() string {
	data, err := os.ReadFile(ConfigPath())
	if err != nil {
		return ""
	}
	for _, line := range splitLines(data) {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			break
		}
		if strings.HasPrefix(trimmed, "model ") || strings.HasPrefix(trimmed, "model=") {
			return extractQuoted(trimmed)
		}
	}
	return ""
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
		return fmt.Errorf("未知的 ChatGPT 模式: %s", mode)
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
	// 同步 auth.json：ModelPilot 模式写访问密钥，官方模式清除，恢复账号登录态
	switch mode {
	case ModeModelPilot:
		if err := WriteAuthKey(opts.APIKey); err != nil {
			return err
		}
	case ModeOfficial:
		if err := ClearAuthKey(); err != nil {
			return err
		}
	}
	return nil
}

// AuthPath 返回 Codex 的 auth.json 路径（与 config.toml 同目录）。
func AuthPath() string {
	return filepath.Join(filepath.Dir(ConfigPath()), "auth.json")
}

// WriteAuthKey 将 ModelPilot 访问密钥写入 auth.json 的 OPENAI_API_KEY，
// 并把 auth_mode 切为 apikey；保留登录令牌等其余字段（先备份为 auth.json.bak）。
func WriteAuthKey(key string) error {
	return updateAuth(func(auth map[string]any) {
		auth["auth_mode"] = "apikey"
		auth["OPENAI_API_KEY"] = key
	})
}

// ClearAuthKey 清除 auth.json 的 OPENAI_API_KEY 并恢复 auth_mode 为 chatgpt，
// 使桌面端回到账号登录态。
func ClearAuthKey() error {
	return updateAuth(func(auth map[string]any) {
		auth["auth_mode"] = "chatgpt"
		auth["OPENAI_API_KEY"] = nil
	})
}

// updateAuth 读取 auth.json、应用修改并写回；文件不存在时创建。
func updateAuth(mutate func(map[string]any)) error {
	path := AuthPath()
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("读取认证文件失败: %w", err)
	}
	var auth map[string]any
	if len(data) > 0 {
		if err := json.Unmarshal(data, &auth); err != nil {
			return fmt.Errorf("解析认证文件失败: %w", err)
		}
	}
	if auth == nil {
		auth = make(map[string]any)
	}
	mutate(auth)
	out, err := json.MarshalIndent(auth, "", "  ")
	if err != nil {
		return err
	}
	if bytes.Equal(out, data) {
		return nil
	}
	if len(data) > 0 {
		if err := os.WriteFile(path+".bak", data, 0644); err != nil {
			return fmt.Errorf("备份认证文件失败: %w", err)
		}
	}
	if err := os.WriteFile(path, out, 0644); err != nil {
		return fmt.Errorf("写入认证文件失败: %w", err)
	}
	return nil
}

// StopCodex 结束 Codex 桌面应用的全部进程：codex.exe（app-server）与 ChatGPT.exe（Electron 主进程及子进程）。
// 只杀其中一个会导致下次启动时实例状态错乱，必须全部终止。
func StopCodex() error {
	kill := exec.Command("powershell", "-NoProfile", "-Command",
		"Get-Process -Name codex,ChatGPT -ErrorAction SilentlyContinue | Where-Object { $_.Path -like '*WindowsApps*OpenAI.Codex*' } | Stop-Process -Force")
	_ = kill.Run()
	if waitForExit(5 * time.Second) {
		time.Sleep(1500 * time.Millisecond)
		return nil
	}
	return errors.New("ChatGPT 进程未能完全退出")
}

// waitForExit 轮询等待 Codex 相关进程（codex.exe/ChatGPT.exe）全部退出，超时返回 false。
func waitForExit(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		out, _ := exec.Command("powershell", "-NoProfile", "-Command",
			"@(Get-Process -Name codex,ChatGPT -ErrorAction SilentlyContinue | Where-Object { $_.Path -like '*WindowsApps*OpenAI.Codex*' }).Count").Output()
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

// verifyCodexStarted 启动后短暂等待并确认 Codex 相关进程存活。
func verifyCodexStarted() error {
	time.Sleep(3 * time.Second)
	out, err := exec.Command("powershell", "-NoProfile", "-Command",
		"@(Get-Process -Name codex,ChatGPT -ErrorAction SilentlyContinue | Where-Object { $_.Path -like '*WindowsApps*OpenAI.Codex*' }).Count").Output()
	if err != nil {
		return nil
	}
	if strings.TrimSpace(string(out)) == "0" {
		return errors.New("ChatGPT 启动后立即退出，可能显示意外停止页面，请手动重启")
	}
	return nil
}

// DetectCodex 探测 Codex 可执行文件路径（MSIX 包优先取最新版本）。
func DetectCodex() (string, error) {
	return findCodexExecutable()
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
		return errors.New("未找到可执行的 ChatGPT，请从开始菜单手动启动")
	}
	cmd := exec.Command(executable)
	if startErr := cmd.Start(); startErr != nil {
		return fmt.Errorf("启动 ChatGPT 失败: %w", startErr)
	}
	return nil
}

// applyModelPilot 将配置改为 ModelPilot 模式：覆盖内置 OpenAI provider 指向本地网关，
// 保持 model_provider = "OpenAI" 不变（桌面端继续走官方登录/MCP/插件等能力），
// 认证走 auth.json 的 OPENAI_API_KEY（requires_openai_auth）。
// 不注入 model_catalog_json：桌面端下拉有官方硬编码白名单，第三方模型靠顶层 model 指定，
// 选择器显示 Custom 即可，同时清理历史遗留的 catalog 配置行。
func applyModelPilot(lines []string, opts Options) []string {
	// 幂等：先移除旧的 [model_providers.OpenAI] 段，稍后在文件末尾重写
	lines = removeSection(lines, "[model_providers."+providerName+"]")
	var result []string
	providerSet, modelSet := false, false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "model_provider"):
			result = append(result, `model_provider = "`+providerName+`"`)
			providerSet = true
		case strings.HasPrefix(trimmed, "model_catalog_json"):
			// 清理历史遗留的 catalog 配置行，不再注入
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
	var topLevel []string
	if !providerSet {
		topLevel = append(topLevel, `model_provider = "`+providerName+`"`)
	}
	if !modelSet && opts.Model != "" {
		topLevel = append(topLevel, `model = "`+opts.Model+`"`)
	}
	result = insertTopLevelKeys(result, topLevel)
	result = append(result, "", "[model_providers."+providerName+"]",
		`name = "ModelPilot"`,
		`base_url = "`+opts.BaseURL+`"`,
		`wire_api = "responses"`,
		`requires_openai_auth = true`)
	return result
}

// insertTopLevelKeys 将键值行插入到顶层区域：优先紧跟已有的 model_provider 行，
// 否则插到第一个 [section] 之前，确保不会被 TOML 解析归入某个段。
func insertTopLevelKeys(lines, additions []string) []string {
	insertAt := -1
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "model_provider") {
			insertAt = i + 1
			break
		}
	}
	if insertAt < 0 {
		insertAt = len(lines)
		for i, line := range lines {
			if strings.HasPrefix(strings.TrimSpace(line), "[") {
				insertAt = i
				break
			}
		}
	}
	out := make([]string, 0, len(lines)+len(additions))
	out = append(out, lines[:insertAt]...)
	out = append(out, additions...)
	out = append(out, lines[insertAt:]...)
	return out
}

// applyOfficial 将配置改为官方模式：移除 OpenAI provider 覆盖段与自定义 catalog，
// model_provider 指回内置 openai。
func applyOfficial(lines []string) []string {
	lines = removeSection(lines, "[model_providers."+providerName+"]")
	// 兼容旧版：同时清理历史遗留的 [model_providers.modelpilot] 段
	lines = removeSection(lines, "[model_providers.modelpilot]")
	var result []string
	providerSet := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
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

// removeSection 删除指定 TOML 段（从段头到下一个段头之前）。
func removeSection(lines []string, header string) []string {
	var result []string
	inSection := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			inSection = trimmed == header
		}
		if inSection {
			continue
		}
		result = append(result, line)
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
	return "", errors.New("未找到 ChatGPT 可执行文件，请从开始菜单手动启动 ChatGPT")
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
