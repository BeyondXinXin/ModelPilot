package config

import (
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
