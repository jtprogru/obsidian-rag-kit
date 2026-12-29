package audit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
	"github.com/jtprogru/obsidian-rag-kit/internal/fixture"
)

func observations(t *testing.T) (coverage.Config, coverage.Report, *coverage.Snapshot, Evidence) {
	t.Helper()
	db, path := fixture.DB(t, "a.md")
	vault := t.TempDir()
	if err := os.WriteFile(filepath.Join(vault, "a.md"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	cfg := coverage.Config{Vault: vault, Database: path, Include: []string{"."}, WarnMissing: 1, WarnStale: 1, Git: "off", Scopes: []coverage.Scope{{Name: "archives", Path: "archive"}, {Name: "diary", Path: "journal"}}, Timeout: time.Second}
	if _, err := db.Exec(`INSERT INTO settings VALUES ('vault_path',?),('ignore_patterns','["private/**","hidden/**"]'),('ignore_state_signature','{"ignorePatterns":["hidden/**","private/**"],"includePatterns":[],"respectGitignore":false}'),('chunk_tokens','128'),('context_length','512'),('embedding_dim','768'),('embedding_model','test')`, vault); err != nil {
		t.Fatal(err)
	}
	s, err := coverage.ReadSnapshot(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	git := false
	p := Profile{PolicyHash: coverage.PolicyHash(cfg), Vault: vault, Database: path, Git: &git, Include: []string{}, Ignore: []string{"hidden/**", "private/**"}, Chunk: 128, Context: 512, Schema: "1", Provider: "local", Endpoint: "localhost", Runtime: "test", OHS: "0.17.11", Snapshot: s.ID, Encoder: Encoder{"A", "test", "v1", 768, "doc1", "query1", "mean", "l2", "cosine"}}
	a, b, c := p, p, p
	full := 1.0
	return cfg, coverage.Report{State: coverage.OK, Metrics: coverage.Metrics{Coverage: &full}, SnapshotID: &s.ID, Vectors: s.Vectors}, s, Evidence{&p, &a, &b, &c}
}

func TestDrift(t *testing.T) {
	cfg, r, s, e := observations(t)
	if got := Check(cfg, r, s, e); got.State != coverage.OK || !got.AllowVector || got.Writer != coverage.Unknown {
		t.Fatalf("matching profile: %+v", got)
	}
	changed := cfg
	changed.Exclude = []string{"journal"}
	if got := Check(changed, r, s, e); got.Drift != coverage.Critical || got.Differences[0].Field != "policy_hash" {
		t.Fatal("changed owner policy accepted")
	}
	e.Launch.Chunk = 100
	e.Runtime = nil
	if got := Check(cfg, r, s, e); got.Drift != coverage.Critical || len(got.Differences) != 2 || got.Differences[0].Source != "launch" || got.Differences[1].State != coverage.Unknown {
		t.Fatalf("layers: %+v", got)
	}
	e.Launch.Chunk = 128
	if got := Check(cfg, r, s, e); got.State != coverage.Unknown || got.AllowVector {
		t.Fatal("missing runtime accepted")
	}
	cfg, r, s, e = observations(t)
	s.Settings["ignore_patterns"] = `["hidden/**","private/**","archive/**","journal/**"]`
	got := Check(cfg, r, s, e)
	if got.State != coverage.Critical || len(got.Differences) != 1 || got.Differences[0].Source != "sqlite" || !slices.Equal(got.Differences[0].Areas, []string{"archives", "diary"}) {
		t.Fatalf("SQL drift: %+v", got)
	}
}

func TestIncompatibleSpaces(t *testing.T) {
	cfg, r, s, e := observations(t)
	e.Runtime.Encoder.Space = "different"
	got := Check(cfg, r, s, e)
	if got.Compatibility != coverage.Critical || got.AllowVector || *got.Coverage.Coverage != 1 {
		t.Fatal("same dimension was accepted")
	}
	e.Runtime.Encoder = e.Owner.Encoder
	e.Manifest.Snapshot = "other"
	if got = Check(cfg, r, s, e); got.AllowVector || got.Compatibility != coverage.Unknown {
		t.Fatal("wrong generation accepted")
	}
	e.Manifest.Snapshot = s.ID
	e.Runtime.Encoder.Query = "changed"
	if got = Check(cfg, r, s, e); got.AllowVector || got.Compatibility != coverage.Unknown {
		t.Fatal("query change without retrieval check")
	}
	e.Runtime.Encoder = e.Owner.Encoder
	r.Vectors = &coverage.Vectors{Ready: 2, Known: 3}
	if got = Check(cfg, r, s, e); got.AllowVector || got.Coverage.Vectors.Ready != 2 || *got.Coverage.Coverage != 1 {
		t.Fatal("incomplete vectors")
	}
}

func TestAgentOnlyChange(t *testing.T) {
	cfg, r, s, e := observations(t)
	before, err := json.Marshal(Check(cfg, r, s, e))
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"Claude", "Qwen", "GPT"} {
		if err := json.Unmarshal([]byte(`{"agent":"`+agent+`","scope":["x"],"key":"ORK_CANARY_SECRET"}`), e.Runtime); err != nil {
			t.Fatal(err)
		}
		out, err := json.Marshal(Check(cfg, r, s, e))
		if err != nil || string(out) != string(before) {
			t.Fatal("agent changed audit")
		}
		fixture.AssertNoLeaks(t, out)
	}
}

func TestInvalidTemplates(t *testing.T) {
	for _, tc := range []struct {
		model, role, text string
		valid             bool
	}{
		{"nomic", "query", "question", false}, {"nomic", "query", "search_query: question", true}, {"nomic", "document", "search_document: doc", true}, {"nomic", "document", "search_query: x", false}, {"qwen3", "query", "Instruct: find\nQuery:x", true}, {"qwen3", "query", "Instruct: find\nQuery:Instruct: find\nQuery:x", false}, {"qwen3", "document", "Instruct: find\nQuery:x", false},
	} {
		if ValidTemplate(tc.model, tc.role, tc.text) != tc.valid {
			t.Errorf("%s %s: %q", tc.model, tc.role, tc.text)
		}
	}
}
