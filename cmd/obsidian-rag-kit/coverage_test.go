package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
	"github.com/jtprogru/obsidian-rag-kit/internal/fixture"
)

func read(t *testing.T, file string) []byte {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func write(t *testing.T, file string, data []byte) {
	t.Helper()
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestCoverageCLI(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "ork")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %s %v", out, err)
	}
	for code, state := range []string{"OK", "WARN", "CRITICAL", "UNKNOWN", "BUILDING"} {
		t.Run(state, func(t *testing.T) {
			dir := t.TempDir()
			vault := filepath.Join(dir, "ORK_CANARY_ROOT")
			if err := os.MkdirAll(filepath.Join(vault, "group"), 0700); err != nil {
				t.Fatal(err)
			}
			name := "group/ORK_CANARY_NAME.md"
			note := filepath.Join(vault, name)
			write(t, note, []byte("ORK_CANARY_BODY"))
			write(t, filepath.Join(vault, "ORK_CANARY_DENIED.md"), []byte("denied"))
			names := []string{"root.md"}
			write(t, filepath.Join(vault, "root.md"), nil)
			if state == "OK" {
				names = append(names, name)
			}
			if state == "WARN" {
				names = append(names, "group/other.md")
				write(t, filepath.Join(vault, "group/other.md"), nil)
			}
			if state == "BUILDING" {
				names = nil
			}
			db, path := fixture.DB(t, names...)
			if state == "BUILDING" {
				fixture.Exec(t, db, "UPDATE settings SET value='0' WHERE key='db_version'; INSERT INTO index_rebuild VALUES('r')")
			}
			if state == "UNKNOWN" {
				fixture.Exec(t, db, "DROP TABLE settings")
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			cfg := map[string]any{"vault": "ORK_CANARY_ROOT", "database": path, "include": []string{"."}, "exclude": []string{"ORK_CANARY_DENIED.md"}, "git": "off", "warn_missing": 1, "warn_stale": 1, "sync_interval": "30s", "timeout": "5s", "scopes": []coverage.Scope{{Name: "required", Path: "group", Required: true}}}
			data, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, "config.json")
			write(t, file, data)
			before := read(t, path)
			for _, format := range []string{"text", "json"} {
				cmd := exec.CommandContext(t.Context(), binary, "coverage", "--config", file, "--format", format)
				cmd.Env = []string{"HOME=" + dir, "OPENAI_API_KEY=ORK_CANARY_SECRET", "PATH="}
				cmd.Dir = dir
				var diag bytes.Buffer
				cmd.Stderr = &diag
				out, err := cmd.Output()
				var exit *exec.ExitError
				if err != nil && !errors.As(err, &exit) {
					t.Fatal(err)
				}
				fixture.AssertNoLeaks(t, out)
				fixture.AssertNoLeaks(t, diag.Bytes())
				if cmd.ProcessState.ExitCode() != code || diag.Len() != 0 || !bytes.Contains(out, []byte(state)) {
					t.Fatalf("wrong %s exit (%d) or diagnostic", state, cmd.ProcessState.ExitCode())
				}
				if format == "json" {
					var r coverage.Report
					if json.Unmarshal(out, &r) != nil || r.State.Code() != code || r.SchemaVersion != 1 || (state != "UNKNOWN" && (r.Build == nil || r.Build.Pending == nil || *r.Build.Pending != 0)) {
						t.Fatal("wrong JSON report")
					}
				}
			}
			if state == "CRITICAL" {
				var out, diag bytes.Buffer
				if run([]string{"coverage", "--config", file, "--paths"}, &out, &diag) != 2 || !strings.Contains(out.String(), name) {
					t.Fatal("missing local details")
				}
				fixture.AssertNoLeaks(t, bytes.ReplaceAll(out.Bytes(), []byte(name), nil))
				fixture.AssertNoLeaks(t, diag.Bytes())
			}
			if !bytes.Equal(before, read(t, path)) || !bytes.Equal(data, read(t, file)) || string(read(t, note)) != "ORK_CANARY_BODY" {
				t.Fatal("monitor wrote to source")
			}
		})
	}
}
