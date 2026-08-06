package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveLoad(t *testing.T) {
	base := t.TempDir()
	t.Setenv("LOCALAPPDATA", filepath.Join(base, "LocalAppData"))
	enabled := true
	fallback := true
	cfg := Defaults()
	cfg.Providers = []Provider{
		{Name: "openai", BaseURL: "https://api.openai.com/v1", APIKey: "sk-test", Enabled: &enabled, HealthMode: HealthModeAPI},
	}
	cfg.ModelRoutes = []ModelRoute{
		{Name: "gpt-5.6", Fallback: &fallback, Providers: []RouteProvider{{Provider: "openai", Model: "gpt-5.6-sol"}}},
	}
	if err := Save(base, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(base)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Service.Port != 8787 {
		t.Fatalf("unexpected default port %d", loaded.Service.Port)
	}
	if len(loaded.Providers) != 1 {
		t.Fatalf("unexpected provider count %d", len(loaded.Providers))
	}
	if !loaded.Providers[0].EnabledValue() {
		t.Fatal("expected provider enabled")
	}
	if loaded.Providers[0].HealthMode != HealthModeAPI {
		t.Fatalf("unexpected health mode %q", loaded.Providers[0].HealthMode)
	}
	if !loaded.ModelRoutes[0].FallbackEnabled() {
		t.Fatal("expected fallback enabled")
	}
	if loaded.ModelRoutes[0].Providers[0].Model != "gpt-5.6-sol" {
		t.Fatalf("unexpected upstream model %q", loaded.ModelRoutes[0].Providers[0].Model)
	}
}

func TestLoadDefaults(t *testing.T) {
	base := t.TempDir()
	t.Setenv("LOCALAPPDATA", filepath.Join(base, "LocalAppData"))
	cfg, err := Load(base)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Service.Host != "127.0.0.1" {
		t.Fatalf("unexpected host %q", cfg.Service.Host)
	}
	if cfg.Service.Port != 8787 {
		t.Fatalf("unexpected port %d", cfg.Service.Port)
	}
	if cfg.Health.IntervalSeconds != 30 || cfg.Health.TimeoutSeconds != 5 || cfg.Health.SlowThresholdMs != 2000 {
		t.Fatalf("unexpected health defaults: %+v", cfg.Health)
	}
	if cfg.RequestTimeoutSeconds != 120 {
		t.Fatalf("unexpected request timeout %d", cfg.RequestTimeoutSeconds)
	}
}

func TestDuplicateProviderName(t *testing.T) {
	base := t.TempDir()
	t.Setenv("LOCALAPPDATA", filepath.Join(base, "LocalAppData"))
	enabled := true
	cfg := Defaults()
	cfg.Providers = []Provider{
		{Name: "a", BaseURL: "https://one.example.com/v1", Enabled: &enabled},
		{Name: "a", BaseURL: "https://two.example.com/v1", Enabled: &enabled},
	}
	if err := Save(base, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(base); err == nil {
		t.Fatal("expected duplicate provider error")
	}
}

func TestRouteUnknownProvider(t *testing.T) {
	base := t.TempDir()
	t.Setenv("LOCALAPPDATA", filepath.Join(base, "LocalAppData"))
	enabled := true
	cfg := Defaults()
	cfg.Providers = []Provider{{Name: "a", BaseURL: "https://one.example.com/v1", Enabled: &enabled}}
	cfg.ModelRoutes = []ModelRoute{{Name: "gpt-x", Providers: []RouteProvider{{Provider: "missing"}}}}
	if err := Save(base, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(base); err == nil {
		t.Fatal("expected unknown provider error")
	}
}

func TestInvalidBaseURL(t *testing.T) {
	enabled := true
	cfg := Defaults()
	cfg.Providers = []Provider{{Name: "a", BaseURL: "not-a-url", Enabled: &enabled}}
	if err := validate(cfg); err == nil {
		t.Fatal("expected invalid base url error")
	}
}

func TestOldStyleProviderModels(t *testing.T) {
	base := t.TempDir()
	t.Setenv("LOCALAPPDATA", filepath.Join(base, "LocalAppData"))
	content := "providers:\n  - name: a\n    baseUrl: https://api.example.com/v1\n    models:\n      - gpt-4o\n      - name: gemini-2.5-pro\n        enabled: false\n"
	configDir := filepath.Join(base, "LocalAppData", "BeyondXinXin", "ModelPilot", "config")
	if err := os.MkdirAll(configDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, FileName), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(base)
	if err != nil {
		t.Fatal(err)
	}
	models := cfg.Providers[0].Models
	if len(models) != 2 {
		t.Fatalf("unexpected model count %d", len(models))
	}
	if models[0].Name != "gpt-4o" || !models[0].EnabledValue() {
		t.Fatalf("unexpected first model %+v", models[0])
	}
	if models[1].Name != "gemini-2.5-pro" || models[1].EnabledValue() {
		t.Fatalf("unexpected second model %+v", models[1])
	}
}

func TestDeriveRoutes(t *testing.T) {
	enabled, disabled := true, false
	providers := []Provider{
		{Name: "a", Enabled: &enabled, Models: []ProviderModel{{Name: "m1", Enabled: &enabled}, {Name: "m2"}}},
		{Name: "b", Enabled: &enabled, Models: []ProviderModel{{Name: "m1"}}},
		{Name: "c", Enabled: &disabled, Models: []ProviderModel{{Name: "m3"}}},
	}
	routes := DeriveRoutes(providers, nil)
	if len(routes) != 2 {
		t.Fatalf("unexpected route count %d", len(routes))
	}
	if routes[0].Name != "m1" || len(routes[0].Providers) != 2 {
		t.Fatalf("unexpected first route %+v", routes[0])
	}
	if routes[0].Providers[0].Provider != "a" || routes[0].Providers[1].Provider != "b" {
		t.Fatalf("unexpected provider order %+v", routes[0].Providers)
	}
	if !routes[0].FallbackEnabled() {
		t.Fatal("expected fallback enabled")
	}
	if routes[1].Name != "m2" || len(routes[1].Providers) != 1 {
		t.Fatalf("unexpected second route %+v", routes[1])
	}
}

func TestDeriveRoutesKeepsOrder(t *testing.T) {
	enabled := true
	providers := []Provider{
		{Name: "a", Enabled: &enabled, Models: []ProviderModel{{Name: "m1"}, {Name: "m2"}, {Name: "m3"}}},
	}
	previous := []ModelRoute{
		{Name: "m3"},
		{Name: "m1"},
	}
	routes := DeriveRoutes(providers, previous)
	if len(routes) != 3 {
		t.Fatalf("unexpected route count %d", len(routes))
	}
	if routes[0].Name != "m3" || routes[1].Name != "m1" || routes[2].Name != "m2" {
		t.Fatalf("unexpected order %v %v %v", routes[0].Name, routes[1].Name, routes[2].Name)
	}
}

func TestDeriveRoutesKeepsProviderOrder(t *testing.T) {
	enabled := true
	providers := []Provider{
		{Name: "a", Enabled: &enabled, Models: []ProviderModel{{Name: "m1"}}},
		{Name: "b", Enabled: &enabled, Models: []ProviderModel{{Name: "m1"}}},
		{Name: "c", Enabled: &enabled, Models: []ProviderModel{{Name: "m1"}}},
	}
	// 用户把 m1 的 Provider 调度顺序调成 b, c, a
	previous := []ModelRoute{
		{Name: "m1", Providers: []RouteProvider{{Provider: "b"}, {Provider: "c"}, {Provider: "a"}}},
	}
	routes := DeriveRoutes(providers, previous)
	if len(routes) != 1 || len(routes[0].Providers) != 3 {
		t.Fatalf("unexpected routes %+v", routes)
	}
	if routes[0].Providers[0].Provider != "b" || routes[0].Providers[1].Provider != "c" || routes[0].Providers[2].Provider != "a" {
		t.Fatalf("provider order not kept: %+v", routes[0].Providers)
	}
}
