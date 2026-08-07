package codex

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	path := filepath.Join(dir, "config.toml")
	if content != "" {
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestCurrentMode(t *testing.T) {
	// 历史遗留的 modelpilot provider 仍识别为 ModelPilot 模式
	writeConfig(t, "model_provider = \"modelpilot\"\nmodel = \"gpt-5.6-sol\"\n")
	mode, err := CurrentMode()
	if err != nil || mode != ModeModelPilot {
		t.Fatalf("expected modelpilot mode, got %q (%v)", mode, err)
	}

	// 新方案：[model_providers.OpenAI] 覆盖段存在即为 ModelPilot 模式
	writeConfig(t, "model_provider = \"OpenAI\"\n\n[model_providers.OpenAI]\nbase_url = \"http://127.0.0.1:8787/v1\"\n")
	mode, err = CurrentMode()
	if err != nil || mode != ModeModelPilot {
		t.Fatalf("expected modelpilot mode for OpenAI override, got %q (%v)", mode, err)
	}

	writeConfig(t, "model_provider = \"openai\"\n")
	mode, err = CurrentMode()
	if err != nil || mode != ModeOfficial {
		t.Fatalf("expected official mode, got %q (%v)", mode, err)
	}

	writeConfig(t, "")
	mode, err = CurrentMode()
	if err != nil || mode != ModeOfficial {
		t.Fatalf("expected official mode for empty file, got %q (%v)", mode, err)
	}
}

func TestApplyModelPilot(t *testing.T) {
	path := writeConfig(t, "model = \"gpt-5.6-sol\"\nmodel_provider = \"openai\"\nnotify = [\"x\"]\n")
	if err := ApplyMode(ModeModelPilot, Options{BaseURL: "http://127.0.0.1:8787/v1", Model: "gpt-5.6-sol"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		`model_provider = "OpenAI"`,
		`model = "gpt-5.6-sol"`,
		`[model_providers.OpenAI]`,
		`base_url = "http://127.0.0.1:8787/v1"`,
		`wire_api = "responses"`,
		`requires_openai_auth = true`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "model_catalog_json") {
		t.Fatalf("不再注入 catalog，但配置中仍有 model_catalog_json:\n%s", text)
	}
	if !strings.Contains(text, `notify = ["x"]`) {
		t.Fatalf("existing line lost:\n%s", text)
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Fatalf("backup not created: %v", err)
	}

	// 重复应用应幂等，不产生重复段
	if err := ApplyMode(ModeModelPilot, Options{BaseURL: "http://127.0.0.1:8787/v1", Model: "gpt-5.6-sol"}); err != nil {
		t.Fatal(err)
	}
	data2, _ := os.ReadFile(path)
	if strings.Count(string(data2), "[model_providers.OpenAI]") != 1 {
		t.Fatalf("duplicate section:\n%s", data2)
	}
}

func TestApplyModeAuthJSON(t *testing.T) {
	writeConfig(t, "model_provider = \"openai\"\n")
	if err := ApplyMode(ModeModelPilot, Options{BaseURL: "http://127.0.0.1:8787/v1", Model: "gpt-5.6-sol", APIKey: "mp-test"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(AuthPath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"OPENAI_API_KEY": "mp-test"`) || !strings.Contains(string(data), `"auth_mode": "apikey"`) {
		t.Fatalf("auth.json 未写入密钥:\n%s", data)
	}

	if err := ApplyMode(ModeOfficial, Options{}); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(AuthPath())
	if !strings.Contains(string(data), `"OPENAI_API_KEY": null`) || !strings.Contains(string(data), `"auth_mode": "chatgpt"`) {
		t.Fatalf("auth.json 未恢复:\n%s", data)
	}
}

func TestApplyModelPilotFromScratch(t *testing.T) {
	path := writeConfig(t, "")
	if err := ApplyMode(ModeModelPilot, Options{BaseURL: "http://127.0.0.1:8787/v1", Model: "gpt-5.6-sol"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	text := string(data)
	for _, want := range []string{`model = "gpt-5.6-sol"`, `model_provider = "OpenAI"`, `[model_providers.OpenAI]`, `base_url = "http://127.0.0.1:8787/v1"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
}

func TestApplyModelPilotRemovesLegacyCatalog(t *testing.T) {
	// 历史遗留的 model_catalog_json 行（无论在哪个位置）都应被清理，不再注入。
	path := writeConfig(t, "model_provider = \"openai\"\n\n[projects.'e:\\code\\go\\modelpilot']\ntrust_level = \"trusted\"\n\nmodel_catalog_json = \"model-catalogs/modelpilot.json\"\n")
	if err := ApplyMode(ModeModelPilot, Options{BaseURL: "http://127.0.0.1:8787/v1", Model: "gpt-5.6-terra"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "model_catalog_json") {
		t.Fatalf("遗留 catalog 配置行未清理:\n%s", data)
	}
	if !strings.Contains(string(data), `model_provider = "OpenAI"`) {
		t.Fatalf("provider 未写入:\n%s", data)
	}
}

func TestApplyOfficial(t *testing.T) {
	path := writeConfig(t, "model = \"gpt-5.6-sol\"\nmodel_provider = \"OpenAI\"\nmodel_catalog_json = \"model-catalogs/modelpilot.json\"\n[model_providers.OpenAI]\nname = \"ModelPilot\"\nbase_url = \"http://127.0.0.1:8787/v1\"\nwire_api = \"responses\"\nrequires_openai_auth = true\n\n[plugins]\n")
	if err := ApplyMode(ModeOfficial, Options{}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	text := string(data)
	if !strings.Contains(text, `model_provider = "openai"`) {
		t.Fatalf("provider not switched:\n%s", text)
	}
	if strings.Contains(text, "model_catalog_json") {
		t.Fatalf("catalog line not removed:\n%s", text)
	}
	if strings.Contains(text, "model_providers.OpenAI") || strings.Contains(text, "requires_openai_auth") {
		t.Fatalf("OpenAI override section not removed:\n%s", text)
	}
	if !strings.Contains(text, "[plugins]") {
		t.Fatalf("following section lost:\n%s", text)
	}
	if !strings.Contains(text, `model = "gpt-5.6-sol"`) {
		t.Fatalf("model line lost:\n%s", text)
	}
}

func TestApplyOfficialFromScratch(t *testing.T) {
	path := writeConfig(t, "")
	if err := ApplyMode(ModeOfficial, Options{}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `model_provider = "openai"`) {
		t.Fatalf("provider line missing:\n%s", data)
	}
}

func TestVersionOf(t *testing.T) {
	cases := map[string]string{
		`C:\Program Files\WindowsApps\OpenAI.Codex_26.730.8199.0_x64__2p2nqsd0c76g0\app\resources\codex.exe`: "26.730.8199.0",
		`C:\Program Files\WindowsApps\OpenAI.Codex_26.730.100.0_x64__2p2nqsd0c76g0\app\resources\codex.exe`: "26.730.100.0",
		`C:\Program Files\WindowsApps\Other.App_1.0.0.0_x64__abc\app\x.exe`:                     "",
	}
	for path, want := range cases {
		if got := versionOf(path); got != want {
			t.Fatalf("versionOf(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestVersionGreater(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"26.730.8199.0", "26.730.100.0", true},
		{"26.730.100.0", "26.730.8199.0", false},
		{"26.730.99.0", "26.730.100.0", false},
		{"26.730.100.0", "26.730.100.0", false},
		{"26.730.100.0", "26.730.100.1", false},
	}
	for _, c := range cases {
		if got := versionGreater(c.a, c.b); got != c.want {
			t.Fatalf("versionGreater(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}
