package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const FileName = "config.yaml"

const (
	vendorName = "BeyondXinXin"
	appName    = "ModelPilot"
)

const (
	HealthModeTCP = "tcp"
	HealthModeAPI = "api"
)

type ServiceConfig struct {
	Host string `yaml:"host"`
	Port int    `yaml:"port"`
}

type HealthConfig struct {
	IntervalSeconds int `yaml:"intervalSeconds"`
	TimeoutSeconds  int `yaml:"timeoutSeconds"`
	SlowThresholdMs int `yaml:"slowThresholdMs"`
}

type Provider struct {
	Name       string          `yaml:"name"`
	BaseURL    string          `yaml:"baseUrl"`
	APIKey     string          `yaml:"apiKey"`
	Enabled    *bool           `yaml:"enabled"`
	HealthMode string          `yaml:"healthMode"`
	Models     []ProviderModel `yaml:"models"`
}

func (p Provider) EnabledValue() bool {
	return p.Enabled == nil || *p.Enabled
}

// ProviderModel 是 Provider 支持的单个模型及其激活状态。
// 旧版配置中 models 是纯名称列表（标量），此结构兼容两种写法。
type ProviderModel struct {
	Name    string `yaml:"name"`
	Enabled *bool  `yaml:"enabled"`
}

func (m ProviderModel) EnabledValue() bool {
	return m.Enabled == nil || *m.Enabled
}

// UnmarshalYAML 兼容旧格式：models 列表项可以是纯字符串（如 gpt-4o）。
func (m *ProviderModel) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		m.Name = node.Value
		m.Enabled = nil
		return nil
	}
	type raw ProviderModel
	var value raw
	if err := node.Decode(&value); err != nil {
		return err
	}
	*m = ProviderModel(value)
	return nil
}

type RouteProvider struct {
	Provider string `yaml:"provider"`
	Model    string `yaml:"model"`
}

type ModelRoute struct {
	Name      string          `yaml:"name"`
	Fallback  *bool           `yaml:"fallback"`
	Providers []RouteProvider `yaml:"providers"`
}

func (r ModelRoute) FallbackEnabled() bool {
	return r.Fallback == nil || *r.Fallback
}

type Config struct {
	Service               ServiceConfig `yaml:"service"`
	Providers             []Provider    `yaml:"providers"`
	ModelRoutes           []ModelRoute  `yaml:"modelRoutes"`
	Health                HealthConfig  `yaml:"health"`
	RequestTimeoutSeconds int           `yaml:"requestTimeoutSeconds"`
	// APIKey 是本地统一访问密钥，客户端需携带 Authorization: Bearer <apiKey> 访问 /v1 接口；留空则不校验
	APIKey string `yaml:"apiKey"`
}

func Defaults() Config {
	return Config{
		Service:               ServiceConfig{Host: "127.0.0.1", Port: 8787},
		Health:                HealthConfig{IntervalSeconds: 30, TimeoutSeconds: 5, SlowThresholdMs: 2000},
		RequestTimeoutSeconds: 120,
	}
}

func Directory(fallbackDir string) string {
	if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
		return filepath.Join(localAppData, vendorName, appName)
	}
	return fallbackDir
}

func Paths(baseDir string) (configDir, logDir, resourceDir string) {
	root := Directory(baseDir)
	return filepath.Join(root, "config"), filepath.Join(root, "logs"), filepath.Join(root, "resources")
}

func Ensure(baseDir string) (string, error) {
	configDir, logDir, resourceDir := Paths(baseDir)
	for _, dir := range []string{configDir, logDir, resourceDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return "", err
		}
	}
	path := filepath.Join(configDir, FileName)
	if _, err := os.Stat(path); err == nil {
		return path, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := Save(baseDir, withAPIKey(Defaults())); err != nil {
		return "", err
	}
	return path, nil
}

// withAPIKey 返回带随机访问密钥的默认配置。
func withAPIKey(cfg Config) Config {
	if strings.TrimSpace(cfg.APIKey) == "" {
		cfg.APIKey = NewAPIKey()
	}
	return cfg
}

func Load(baseDir string) (Config, error) {
	path, err := Ensure(baseDir)
	if err != nil {
		return Config{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	cfg := Defaults()
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("读取配置失败: %w", err)
	}
	cfg = normalize(cfg)
	if err := validate(cfg); err != nil {
		return Config{}, err
	}
	// 旧版配置没有 apiKey 字段时自动生成，保证默认开启本地鉴权
	if !hasField(data, "apiKey") {
		cfg.APIKey = NewAPIKey()
		if err := Save(baseDir, cfg); err != nil {
			return Config{}, err
		}
	}
	return cfg, nil
}

// hasField 判断 YAML 顶层是否包含指定字段。
func hasField(data []byte, field string) bool {
	var node yaml.Node
	if err := yaml.Unmarshal(data, &node); err != nil || len(node.Content) == 0 {
		return false
	}
	document := node.Content[0]
	for index := 0; index+1 < len(document.Content); index += 2 {
		if document.Content[index].Value == field {
			return true
		}
	}
	return false
}

// NewAPIKey 生成随机访问密钥，格式为 mp- 前缀加 32 位十六进制。
func NewAPIKey() string {
	var random [16]byte
	if _, err := rand.Read(random[:]); err == nil {
		return "mp-" + hex.EncodeToString(random[:])
	}
	return "mp-" + fmt.Sprintf("%d", time.Now().UnixNano())
}

func Save(baseDir string, cfg Config) error {
	configDir, logDir, resourceDir := Paths(baseDir)
	for _, dir := range []string{configDir, logDir, resourceDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	var buffer strings.Builder
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	if err := encoder.Encode(cfg); err != nil {
		return err
	}
	if err := encoder.Close(); err != nil {
		return err
	}
	data := []byte(strings.ReplaceAll(buffer.String(), "\n", "\r\n") + "\r\n")
	path := filepath.Join(configDir, FileName)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(path)
		if retryErr := os.Rename(tmp, path); retryErr != nil {
			_ = os.Remove(tmp)
			return retryErr
		}
	}
	return nil
}

func normalize(cfg Config) Config {
	defaults := Defaults()
	if strings.TrimSpace(cfg.Service.Host) == "" {
		cfg.Service.Host = defaults.Service.Host
	}
	if cfg.Service.Port < 1 || cfg.Service.Port > 65535 {
		cfg.Service.Port = defaults.Service.Port
	}
	if cfg.RequestTimeoutSeconds < 1 {
		cfg.RequestTimeoutSeconds = defaults.RequestTimeoutSeconds
	}
	if cfg.Health.IntervalSeconds < 1 {
		cfg.Health.IntervalSeconds = defaults.Health.IntervalSeconds
	}
	if cfg.Health.TimeoutSeconds < 1 {
		cfg.Health.TimeoutSeconds = defaults.Health.TimeoutSeconds
	}
	if cfg.Health.SlowThresholdMs < 1 {
		cfg.Health.SlowThresholdMs = defaults.Health.SlowThresholdMs
	}
	for index := range cfg.Providers {
		cfg.Providers[index] = normalizeProvider(cfg.Providers[index])
	}
	for index := range cfg.ModelRoutes {
		cfg.ModelRoutes[index] = normalizeRoute(cfg.ModelRoutes[index])
	}
	return cfg
}

func normalizeProvider(provider Provider) Provider {
	provider.Name = strings.TrimSpace(provider.Name)
	provider.BaseURL = strings.TrimSpace(provider.BaseURL)
	provider.APIKey = strings.TrimSpace(provider.APIKey)
	if provider.HealthMode == "" {
		provider.HealthMode = HealthModeTCP
	}
	models := make([]ProviderModel, 0, len(provider.Models))
	seen := make(map[string]struct{}, len(provider.Models))
	for _, model := range provider.Models {
		name := strings.TrimSpace(model.Name)
		if name == "" {
			continue
		}
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		models = append(models, ProviderModel{Name: name, Enabled: model.Enabled})
	}
	provider.Models = models
	return provider
}

func normalizeRoute(route ModelRoute) ModelRoute {
	route.Name = strings.TrimSpace(route.Name)
	providers := make([]RouteProvider, 0, len(route.Providers))
	for _, entry := range route.Providers {
		entry.Provider = strings.TrimSpace(entry.Provider)
		entry.Model = strings.TrimSpace(entry.Model)
		if entry.Provider != "" {
			providers = append(providers, entry)
		}
	}
	route.Providers = providers
	return route
}

func validate(cfg Config) error {
	providerNames := make(map[string]struct{}, len(cfg.Providers))
	for _, provider := range cfg.Providers {
		if err := ValidateProvider(provider); err != nil {
			return fmt.Errorf("Provider %q 配置无效: %w", provider.Name, err)
		}
		if _, exists := providerNames[provider.Name]; exists {
			return fmt.Errorf("Provider 名称重复: %s", provider.Name)
		}
		providerNames[provider.Name] = struct{}{}
	}
	routeNames := make(map[string]struct{}, len(cfg.ModelRoutes))
	for _, route := range cfg.ModelRoutes {
		if err := ValidateRoute(route); err != nil {
			return fmt.Errorf("模型路由 %q 配置无效: %w", route.Name, err)
		}
		if _, exists := routeNames[route.Name]; exists {
			return fmt.Errorf("模型路由名称重复: %s", route.Name)
		}
		routeNames[route.Name] = struct{}{}
		for _, entry := range route.Providers {
			if _, exists := providerNames[entry.Provider]; !exists {
				return fmt.Errorf("模型路由 %q 引用了不存在的 Provider %q", route.Name, entry.Provider)
			}
		}
	}
	return nil
}

func ValidateProvider(provider Provider) error {
	if strings.TrimSpace(provider.Name) == "" {
		return errors.New("名称不能为空")
	}
	parsed, err := url.Parse(provider.BaseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return errors.New("baseUrl 必须是完整的 http:// 或 https:// 地址")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("baseUrl 只支持 http 或 https")
	}
	if provider.HealthMode != HealthModeTCP && provider.HealthMode != HealthModeAPI {
		return fmt.Errorf("healthMode 必须是 %s 或 %s", HealthModeTCP, HealthModeAPI)
	}
	return nil
}

func ValidateRoute(route ModelRoute) error {
	if strings.TrimSpace(route.Name) == "" {
		return errors.New("模型名称不能为空")
	}
	if len(route.Providers) == 0 {
		return errors.New("至少需要一个 Provider")
	}
	return nil
}

// DeriveRoutes 根据 Provider 的激活模型自动生成模型路由。
// 每个激活模型生成一条路由，providers 为所有提供该模型且启用的 Provider（按传入顺序），启用故障回退。
// 已有路由中仍然存在的模型保持其相对顺序，新模型按出现顺序追加到末尾。
func DeriveRoutes(providers []Provider, previous []ModelRoute) []ModelRoute {
	type modelEntry struct {
		name      string
		providers []string
		order     int
	}
	byModel := make(map[string]*modelEntry)
	nextOrder := 0
	for _, provider := range providers {
		if !provider.EnabledValue() {
			continue
		}
		for _, model := range provider.Models {
			if !model.EnabledValue() {
				continue
			}
			entry, exists := byModel[model.Name]
			if !exists {
				entry = &modelEntry{name: model.Name, order: nextOrder}
				nextOrder++
				byModel[model.Name] = entry
			}
			if !containsString(entry.providers, provider.Name) {
				entry.providers = append(entry.providers, provider.Name)
			}
		}
	}

	routes := make([]ModelRoute, 0, len(byModel))
	added := make(map[string]struct{}, len(byModel))
	build := func(entry *modelEntry) {
		routeProviders := make([]RouteProvider, 0, len(entry.providers))
		for _, name := range entry.providers {
			routeProviders = append(routeProviders, RouteProvider{Provider: name})
		}
		routes = append(routes, ModelRoute{Name: entry.name, Fallback: boolPtr(true), Providers: routeProviders})
	}
	for _, route := range previous {
		entry, exists := byModel[route.Name]
		if !exists {
			continue
		}
		if _, done := added[route.Name]; done {
			continue
		}
		added[route.Name] = struct{}{}
		// 沿用已有路由的 Provider 调度顺序，再追加新出现的 Provider
		ordered := make([]string, 0, len(entry.providers))
		seenOrder := make(map[string]struct{}, len(entry.providers))
		for _, routeProvider := range route.Providers {
			if !containsString(entry.providers, routeProvider.Provider) {
				continue
			}
			if _, done := seenOrder[routeProvider.Provider]; done {
				continue
			}
			seenOrder[routeProvider.Provider] = struct{}{}
			ordered = append(ordered, routeProvider.Provider)
		}
		for _, name := range entry.providers {
			if _, done := seenOrder[name]; done {
				continue
			}
			seenOrder[name] = struct{}{}
			ordered = append(ordered, name)
		}
		entry.providers = ordered
		build(entry)
	}
	remaining := make([]*modelEntry, 0, len(byModel))
	for name, entry := range byModel {
		if _, done := added[name]; done {
			continue
		}
		remaining = append(remaining, entry)
	}
	sort.Slice(remaining, func(i, j int) bool { return remaining[i].order < remaining[j].order })
	for _, entry := range remaining {
		build(entry)
	}
	return routes
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func boolPtr(value bool) *bool {
	return &value
}
