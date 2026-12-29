//go:build sqlite_fts5 || fts5

package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
)

func nativeRun(t *testing.T, profile string, code int, args ...string) string {
	t.Helper()
	var out, diag bytes.Buffer
	cmd := append([]string{args[0], "--config", profile}, args[1:]...)
	got := run(cmd, &out, &diag)
	if got != code || (diag.Len() != 0 && out.Len() != 0) {
		t.Fatalf("%s: exit %d: %s %s", args[0], got, out.String(), diag.String())
	}
	if args[0] == "doctor" || args[0] == "coverage" || code == 0 {
		if !json.Valid(out.Bytes()) || diag.Len() != 0 {
			t.Fatalf("%s: expected JSON on stdout", args[0])
		}
		return out.String()
	}
	if diag.Len() == 0 {
		t.Fatal("missing diagnostic")
	}
	return diag.String()
}

func changeSettings(t *testing.T, path, query string) {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(query); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestManifestRefusal(t *testing.T) {
	for _, tc := range []struct{ name, change, reason string }{
		{"legacy", `DELETE FROM settings WHERE key='vault_id_version'`, "vault_identity_legacy"},
		{"unknown", `INSERT OR REPLACE INTO settings VALUES('vault_id_version','99')`, "manifest_invalid"},
		{"empty", `INSERT OR REPLACE INTO settings VALUES('vault_id_version','')`, "manifest_invalid"},
		{"damaged", `UPDATE settings SET value='ORK_CANARY_SECRET' WHERE key='vault_id'`, "manifest_invalid"},
		{"missing", `DELETE FROM settings WHERE key='vault_id'`, "manifest_invalid"},
		{"different", `UPDATE settings SET value=lower(hex(zeroblob(32))) WHERE key='vault_id'`, "vault_mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "legacy" && coverage.VaultIDVersion == "" {
				t.Skip("unversioned on this platform")
			}
			file := setupNative(t)
			cfg, err := coverage.LoadConfig(file)
			if err != nil {
				t.Fatal(err)
			}
			nativeRun(t, file, 0, "index")
			changeSettings(t, cfg.Database, tc.change)
			before := read(t, cfg.Database)
			for _, args := range [][]string{{"doctor"}, {"coverage", "--format", "json"}, {"index"}, {"sync"}, {"session", "--scope", "manuals"}, {"search", "ORK_CANARY_QUERY"}, {"related", "Index.md"}} {
				result := nativeRun(t, file, 3, args...)
				if !strings.Contains(result, tc.reason) || strings.Contains(result, "ORK_CANARY") || strings.Contains(result, filepath.Dir(file)) {
					t.Fatalf("%s: incorrect or unsafe reason", args[0])
				}
				if args[0] == "doctor" && (!strings.Contains(result, `"manifest_reason":"`+tc.reason+`"`) || !strings.Contains(result, `"last_checked_at":null`) || !strings.Contains(result, `"present":null`)) {
					t.Fatal("untrusted publication in doctor")
				}
			}
			if tc.name == "legacy" {
				next := filepath.Join(filepath.Dir(file), "next.json")
				write(t, next, bytes.Replace(read(t, file), []byte("./state/"), []byte("./new/"), 1))
				nativeRun(t, next, 0, "index")
				nativeRun(t, next, 0, "doctor")
				if !strings.Contains(nativeRun(t, next, 0, "search", "--scope", "manuals", "Пример"), "Example.md") {
					t.Fatal("new publication unavailable")
				}
			}
			files, err := os.ReadDir(filepath.Dir(cfg.Database))
			if err != nil || len(files) != 1 || !bytes.Equal(before, read(t, cfg.Database)) {
				t.Fatal("original database changed", err)
			}
		})
	}
}

func TestDoctorFreshness(t *testing.T) {
	file := setupNative(t)
	cfg, err := coverage.LoadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	type status struct {
		Checked   *time.Time      `json:"last_checked_at"`
		Published *time.Time      `json:"last_published_at"`
		Coverage  coverage.Report `json:"coverage"`
		Hint      string          `json:"hint"`
	}
	doctor := func(code int) status {
		t.Helper()
		var s status
		if err := json.Unmarshal([]byte(nativeRun(t, file, code, "doctor")), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	nativeRun(t, file, 0, "index")
	first := doctor(0)
	if first.Checked == nil || first.Published == nil || !first.Checked.Equal(*first.Published) {
		t.Fatal("initial publication")
	}
	changeSettings(t, cfg.Database, `UPDATE settings SET value='2000-01-01T00:00:00Z' WHERE key='last_checked_at'`)
	nativeRun(t, file, 0, "sync")
	next := doctor(0)
	if next.Checked == nil || next.Checked.Year() == 2000 || !next.Published.Equal(*first.Published) || *next.Coverage.SnapshotID != *first.Coverage.SnapshotID {
		t.Fatal("unchanged pass changed the publication or failed to record a check")
	}
	write(t, filepath.Join(cfg.Vault, "New.md"), []byte("# Новая"))
	if stale := doctor(1); !strings.Contains(stale.Hint, "sync") || !stale.Checked.Equal(*next.Checked) {
		t.Fatal("missing sync hint or doctor wrote a timestamp")
	}
	nativeRun(t, file, 0, "sync")
	updated := doctor(0)
	if !updated.Checked.Equal(*updated.Published) || *updated.Coverage.SnapshotID == *first.Coverage.SnapshotID {
		t.Fatal("missing new publication")
	}
	changeSettings(t, cfg.Database, `DELETE FROM settings WHERE key='last_published_at'; UPDATE settings SET value='bad' WHERE key='last_checked_at'`)
	if unknown := doctor(0); unknown.Checked != nil || unknown.Published != nil {
		t.Fatal("invented timestamps")
	}
	for _, tc := range []struct{ key, reason string }{{"policy", "policy_mismatch"}, {"space", "embedding_mismatch"}} {
		changeSettings(t, cfg.Database, `UPDATE settings SET value=lower(hex(zeroblob(32))) WHERE key='`+tc.key+`'`)
		if !strings.Contains(nativeRun(t, file, 3, "doctor"), `"manifest_reason":"`+tc.reason+`"`) || !strings.Contains(nativeRun(t, file, 3, "sync"), tc.reason) {
			t.Fatal(tc.reason)
		}
		nativeRun(t, file, 0, "index")
	}
}
