package coverage

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jtprogru/obsidian-rag-kit/internal/fixture"
)

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func exampleReport(t *testing.T, state State) Report {
	t.Helper()
	cfg := Config{WarnMissing: 1, WarnStale: 1}
	inv := &Inventory{}
	s := &Snapshot{ID: "synthetic"}
	for _, g := range []struct {
		name string
		size int
	}{{"knowledge", 4790}, {"archive", 304}, {"journal", 1578}, {"root", 2}} {
		path, prefix := g.name, g.name+"/"
		if path == "root" {
			path = "."
			prefix = ""
		}
		cfg.Scopes = append(cfg.Scopes, Scope{Name: g.name, Path: path, Required: true})
		for k := range g.size {
			name := fmt.Sprintf("%s%d.md", prefix, k)
			inv.Expected = append(inv.Expected, name)
			if state == Critical && (g.name == "archive" || g.name == "journal") || state == Warn && name == "0.md" {
				continue
			}
			s.Paths = append(s.Paths, name)
		}
	}
	n := len(inv.Expected)
	r := Report{SchemaVersion: 1, ObservedAt: epoch, State: Unknown, Reasons: []string{}, Scopes: []Area{}, PolicyHash: "profile"}
	r.Expected = &n
	if state == Unknown {
		r.Reasons = []string{"snapshot_unreadable"}
		return r
	}
	if state == Building {
		s.ID = ""
		s.Paths = nil
		s.Build = Build{Active: true, Staged: 10}
	}
	return assess(t.Context(), cfg, false, inv, s, r)
}

func TestCoverageGolden(t *testing.T) {
	for code, state := range []State{OK, Warn, Critical, Unknown, Building} {
		t.Run(string(state), func(t *testing.T) {
			r := exampleReport(t, state)
			if r.State != state || r.State.Code() != code {
				t.Fatalf("state %s code %d", r.State, r.State.Code())
			}
			for format, ext := range map[string]string{"json": "json", "text": "txt"} {
				got, err := r.Render(format)
				if err != nil {
					t.Fatal(err)
				}
				file := filepath.Join("../../testdata/coverage/v1", string(state), "report."+ext)
				want := contents(t, file)
				if format == "text" {
					if !bytes.Equal(got, want) {
						t.Fatalf("text mismatch: %s", got)
					}
					continue
				}
				var actual, expected map[string]any
				if json.Unmarshal(got, &actual) != nil || json.Unmarshal(want, &expected) != nil || !reflect.DeepEqual(actual, expected) {
					t.Fatalf("JSON mismatch: %s", got)
				}
				delete(actual, "stale")
				if reflect.DeepEqual(actual, expected) {
					t.Fatal("missing field undetected")
				}
			}
		})
	}
}

func TestQualitySignals(t *testing.T) {
	for _, tc := range []struct{ reason, sql string }{
		{"stale", "UPDATE notes SET mtime=1"},
		{"index_failures", "INSERT INTO index_failures VALUES('a.md')"},
		{"without_chunks", "DELETE FROM chunks"},
		{"vectors_incomplete", "UPDATE chunks SET embedding_status='failed'"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			db, path := fixture.DB(t, "a.md")
			fixture.Exec(t, db, tc.sql)
			cfg := Config{Vault: t.TempDir(), Database: path, Include: []string{"."}, Timeout: time.Second, WarnMissing: 1, WarnStale: 1}
			put(t, cfg.Vault, "a.md", "")
			r := Measure(t.Context(), cfg, false, epoch)
			if r.State != Warn || !slices.Equal(r.Reasons, []string{tc.reason}) || *r.Coverage != 1 {
				t.Fatalf("got %+v", r)
			}
		})
	}
}

func TestThresholdAndPriority(t *testing.T) {
	db, path := fixture.DB(t, "a.md")
	cfg := Config{Vault: t.TempDir(), Database: path, Include: []string{"."}, Timeout: time.Second, WarnMissing: 2, WarnStale: 1, Scopes: []Scope{{Name: "required", Path: "required", Required: true}}}
	put(t, cfg.Vault, "a.md", "")
	put(t, cfg.Vault, "b.md", "")
	if r := Measure(t.Context(), cfg, false, epoch); r.State != OK || *r.Missing != 1 {
		t.Fatalf("below threshold %+v", r)
	}
	put(t, cfg.Vault, "c.md", "")
	if r := Measure(t.Context(), cfg, false, epoch); r.State != Warn || *r.Missing != 2 {
		t.Fatalf("threshold %+v", r)
	}
	put(t, cfg.Vault, "required/new.md", "")
	fixture.Exec(t, db, "INSERT INTO index_rebuild VALUES('x')")
	if r := Measure(t.Context(), cfg, false, epoch); r.State != Critical || !slices.Equal(r.Reasons, []string{"scope_lost", "missing", "rebuilding"}) {
		t.Fatalf("rebuild %+v", r)
	}
}
