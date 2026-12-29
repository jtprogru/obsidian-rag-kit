package coverage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNativeScopePaths(t *testing.T) {
	cfg, err := LoadConfig("../../examples/native.json")
	if err != nil {
		t.Fatal(err)
	}
	s := cfg.Scopes[2]
	if !s.Contains("Reference/n.md") || !s.Contains("root.md") || s.Contains("References/n.md") || s.Contains("other/n.md") {
		t.Fatal(s)
	}
	for _, bad := range []Scope{{Path: "x", Paths: []string{"y"}}, {Paths: []string{"../x"}}, {Paths: []string{}}} {
		bad.Name = "area"
		cfg.Scopes = []Scope{bad}
		if cfg.validate() == nil {
			t.Fatal(bad)
		}
	}
}

func TestConfig(t *testing.T) {
	const example = "../../examples/obsidian-rag-kit.json"
	cfg, err := LoadConfig(example)
	if err != nil || len(cfg.Scopes) != 3 || !cfg.Scopes[0].Required || cfg.Scopes[1].Name != "lab" ||
		cfg.Vault != "../../examples/vault" || cfg.Database != "../../examples/index.sqlite" || cfg.SyncInterval != 30*time.Second {
		t.Fatalf("example: %+v, %v", cfg, err)
	}
	data, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ field, old, bad string }{
		{"path", `"Reference"`, `"../escape"`},
		{"paths", `"path": "Reference"`, `"paths": ["Reference"]`},
		{"name", `"lab"`, `"manuals"`},
		{"required", `true`, `"true"`},
		{"timeout", `"10s"`, `"-10s"`},
		{"sync_interval", `"30s"`, `"30"`},
		{"warn_missing", `"warn_missing": 1`, `"warn_missing": 0`},
		{"git", `"respect"`, `"other"`},
		{"include", `["."]`, `[]`},
		{"exclude", `"Private"`, `"/tmp"`},
		{"config", `"database":`, `"database":"x", "database":`},
		{"config", `"database":`, `"unknown":`},
	} {
		t.Run(tc.field, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(file, []byte(strings.Replace(string(data), tc.old, tc.bad, 1)), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadConfig(file); err == nil || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("expected error for %s, got %v", tc.field, err)
			}
		})
	}
}
