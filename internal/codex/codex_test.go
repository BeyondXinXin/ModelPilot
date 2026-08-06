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
	writeConfig(t, "model_provider = \"modelpilot\"\nmodel = \"gpt-5.6-sol\"\n")
	mode, err := CurrentMode()
	if err != nil || mode != ModeModelPilot {
		t.Fatalf("expected modelpilot mode, got %q (%v)", mode, err)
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
		`model_provider = "modelpilot"`,
		`model = "gpt-5.6-sol"`,
		`model_catalog_json = "model-catalogs/modelpilot.json"`,
		`[model_providers.modelpilot]`,
		`base_url = "http://127.0.0.1:8787/v1"`,
		`wire_api = "responses"`,
		`env_key = "MODEL_PILOT_API_KEY"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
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
	if strings.Count(string(data2), "[model_providers.modelpilot]") != 1 {
		t.Fatalf("duplicate section:\n%s", data2)
	}
}

func TestApplyModelPilotFromScratch(t *testing.T) {
	path := writeConfig(t, "")
	if err := ApplyMode(ModeModelPilot, Options{BaseURL: "http://127.0.0.1:8787/v1", Model: "gpt-5.6-sol"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	text := string(data)
	for _, want := range []string{`model = "gpt-5.6-sol"`, `model_provider = "modelpilot"`, `model_catalog_json`, `[model_providers.modelpilot]`, `base_url = "http://127.0.0.1:8787/v1"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
}

func TestApplyOfficial(t *testing.T) {
	path := writeConfig(t, "model = \"gpt-5.6-sol\"\nmodel_provider = \"modelpilot\"\nmodel_catalog_json = \"model-catalogs/modelpilot.json\"\n[model_providers.modelpilot]\nname = \"ModelPilot\"\nbase_url = \"http://127.0.0.1:8787/v1\"\nwire_api = \"responses\"\nenv_key = \"MODEL_PILOT_API_KEY\"\n\n[plugins]\n")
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
	if strings.Contains(text, "modelpilot") {
		t.Fatalf("modelpilot content not removed:\n%s", text)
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
