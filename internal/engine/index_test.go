//go:build sqlite_fts5 || fts5

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
	"github.com/jtprogru/obsidian-rag-kit/internal/embedding"
)

func note(t *testing.T, c coverage.Config, name, body string) {
	t.Helper()
	p := filepath.Join(c.Vault, name)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}
func vault(t *testing.T) coverage.Config {
	t.Helper()
	c, err := coverage.LoadConfig("../../examples/native.json")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	c.Vault = filepath.Join(root, "vault")
	c.Database = filepath.Join(root, "state", "index.sqlite")
	note(t, c, "Index.md", "# Старт\n[[Guide|читать]] и `[[Hidden]]`\n\n```\n[[Hidden]]\n```")
	note(t, c, "Reference/Guide.md", "---\ntitle: Сатурн\naliases: [Путеводитель]\nstatus: Done\nsources: ['[[Index]]']\n---\n# Факты\nКольца планеты.\n\n## История\nОткрытие телескопа")
	note(t, c, "Private/Denied.md", "ORK_CANARY_DENIED")
	return c
}
func apply(t *testing.T, c coverage.Config, rebuild bool) Stats {
	t.Helper()
	var s Stats
	err := Write(t.Context(), c, rebuild, false, func(r Stats) error { s = r; return nil })
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func discard(Stats) error { return nil }

func TestNativeSync(t *testing.T) {
	c := vault(t)
	ctx := t.Context()
	if _, err := Search(ctx, c, "", Query{Queries: []string{"test"}}); !errors.Is(err, ErrStorage) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(c.Database)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("reader created state")
	}
	first := apply(t, c, true)
	if first.Documents != 2 || first.Updated != 2 || first.Chunks != 3 || first.Vectors != 0 {
		t.Fatal(first)
	}
	if s := apply(t, c, false); s.Updated != 0 || s.Generation != first.Generation {
		t.Fatal(s)
	}
	if err := Check(ctx, c); err != nil {
		t.Fatal(err)
	}
	if r := coverage.Measure(ctx, c, false, time.Now()); r.State != coverage.OK || r.Vectors != nil {
		t.Fatal(r)
	}
	for _, word := range []string{"сатурн", "путеводитель", "телескопа", "КОЛЬЦА", "\" * OR телескопа"} {
		r, err := Search(ctx, c, "manuals", Query{Queries: []string{word}, Status: "Done"})
		if err != nil || len(r.Results) != 1 || r.Results[0].Path != "Reference/Guide.md" {
			t.Fatal(word, r, err)
		}
	}
	if r, err := Search(ctx, c, "root", Query{Queries: []string{"кольца", "ORK_CANARY_DENIED"}}); err != nil || len(r.Results) != 0 {
		t.Fatal(r, err)
	}
	if r, err := Related(ctx, c, "", "Index.md", 10); err != nil || len(r.Results) != 2 || r.Results[0].Relation != "wikilink" || r.Results[1].Direction != "in" {
		t.Fatal(r, err)
	}
	if r, err := Related(ctx, c, "root", "Index.md", 10); err != nil || len(r.Results) != 0 {
		t.Fatal(r, err)
	}
	if err := os.Remove(filepath.Join(c.Vault, "Index.md")); err != nil {
		t.Fatal(err)
	}
	note(t, c, "Reference/Guide.md", "# Новое\nМетеорит")
	note(t, c, "Reference/B.md", "Хлеб")
	if s := apply(t, c, false); s.Updated != 2 || s.Removed != 1 || s.Documents != 2 || s.Chunks != 2 {
		t.Fatal(s)
	}
	if r, err := Search(ctx, c, "", Query{Queries: []string{"старт кольца"}}); err != nil || len(r.Results) != 0 {
		t.Fatal(r, err)
	}
	if r, err := Search(ctx, c, "", Query{Queries: []string{"метеорит"}}); err != nil || len(r.Results) != 1 {
		t.Fatal(r, err)
	}
	if err := os.Remove(filepath.Join(c.Vault, "Reference/Guide.md")); err != nil {
		t.Fatal(err)
	}
	if r, err := Search(ctx, c, "", Query{Queries: []string{"метеорит"}}); err != nil || len(r.Results) != 0 {
		t.Fatal("stale path returned", r, err)
	}
}

func TestNativeVectors(t *testing.T) {
	for _, provider := range []string{"lmstudio", "ollama"} {
		t.Run(provider, func(t *testing.T) {
			var requests atomic.Int32
			var fail atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/tags" {
					_, _ = io.WriteString(w, `{"models":[{"name":"local","digest":"v1"}]}`)
					return
				}
				if r.URL.Path == "/api/show" {
					_, _ = io.WriteString(w, `{"model_info":{"dim":2}}`)
					return
				}
				requests.Add(1)
				if fail.Load() {
					http.Error(w, "ORK_CANARY_SECRET", http.StatusServiceUnavailable)
					return
				}
				var req struct {
					Input []string `json:"input"`
				}
				if json.NewDecoder(r.Body).Decode(&req) != nil {
					t.Error("bad request")
					return
				}
				var data []map[string]any
				var vectors [][]int
				for i, s := range req.Input {
					if strings.Contains(s, "ORK_CANARY_DENIED") {
						t.Error("excluded text leaked")
					}
					v := []int{0, 1}
					if strings.Contains(s, "Кольца") || strings.HasPrefix(s, "search_query:") {
						v = []int{1, 0}
					}
					vectors = append(vectors, v)
					data = append(data, map[string]any{"index": i, "embedding": v})
				}
				response := map[string]any{"model": "local"}
				if provider == "ollama" {
					response["embeddings"] = vectors
				} else {
					response["data"] = data
				}
				if err := json.NewEncoder(w).Encode(response); err != nil {
					t.Error(err)
				}
			}))
			defer srv.Close()
			c := vault(t)
			ctx := t.Context()
			c.Embedding = &embedding.Profile{Provider: provider, Port: uint16(srv.Listener.Addr().(*net.TCPAddr).Port), Template: "nomic", Revision: "v1", Model: "local", Dimensions: 2}
			if s := apply(t, c, true); s.Vectors != 3 {
				t.Fatal(s)
			}
			before := requests.Load()
			apply(t, c, false)
			if requests.Load() != before {
				t.Fatal("re-encoded unchanged documents")
			}
			if r := coverage.Measure(ctx, c, false, time.Now()); r.State != coverage.OK || r.Vectors == nil || r.Vectors.Ready != 3 || requests.Load() != before {
				t.Fatal(r)
			}
			q := Query{Queries: []string{"объект", "планеты"}, Mode: "hybrid"}
			r, err := Search(ctx, c, "", q)
			if err != nil || r.Mode != "hybrid" || len(r.Results) != 2 || r.Results[0].Section != "Факты" {
				t.Fatal(r, err)
			}
			before = requests.Load()
			c.Embedding.Revision = "v2"
			if _, err = Search(ctx, c, "", q); !errors.Is(err, ErrSpace) || requests.Load() != before {
				t.Fatal("untrusted space", err)
			}
			if err := Write(ctx, c, false, false, discard); !errors.Is(err, ErrSpace) {
				t.Fatal(err)
			}
			other := c
			other.Vault = t.TempDir()
			other.Exclude = nil
			if _, err := Search(ctx, other, "", q); !errors.Is(err, coverage.ErrVaultMismatch) || requests.Load() != before {
				t.Fatal("mismatched vault must block the model", err)
			}
			c.Embedding.Revision = "v1"
			fail.Store(true)
			note(t, c, "Reference/Guide.md", "новое")
			if err := Write(ctx, c, false, false, discard); !errors.Is(err, embedding.ErrUnavailable) {
				t.Fatal(err)
			}
			r, err = Search(ctx, c, "", q)
			if err != nil || r.Warning == "" || r.Mode != "lexical" || r.Generation != 1 || len(r.Results) != 1 {
				t.Fatal("lost previous publication", r, err)
			}
			q.Mode = "semantic"
			if _, err = Search(ctx, c, "", q); !errors.Is(err, embedding.ErrUnavailable) {
				t.Fatal(err)
			}
			fail.Store(false)
			if s := apply(t, c, false); s.Updated != 1 || s.Vectors != 2 {
				t.Fatal(s)
			}
		})
	}
}

func TestWriterIsolation(t *testing.T) {
	c := vault(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.SyncInterval = time.Millisecond
	observed := 0
	err := Write(ctx, c, true, true, func(s Stats) error {
		observed++
		if observed == 1 {
			if err := Write(ctx, c, false, false, discard); !errors.Is(err, ErrBusy) {
				t.Fatal(err)
			}
			note(t, c, "new.md", "text")
		} else {
			if s.Updated != 1 {
				t.Fatal(s)
			}
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) || observed != 2 {
		t.Fatal(err)
	}
	apply(t, c, false)
	copy := c
	copy.Database = filepath.Join(c.Vault, "state", "index.sqlite")
	if err := Write(t.Context(), copy, true, false, discard); !errors.Is(err, ErrStorage) {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Dir(copy.Database)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("wrote inside vault")
	}
	copy.Database = c.Database + ".unrelated"
	if err := os.WriteFile(copy.Database, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Write(t.Context(), copy, true, false, discard); !errors.Is(err, ErrStorage) {
		t.Fatal(err)
	}
	b, err := os.ReadFile(copy.Database)
	if err != nil || string(b) != "unrelated" {
		t.Fatal(err)
	}
	copy = c
	copy.Vault = t.TempDir()
	if r := coverage.Measure(t.Context(), copy, false, time.Now()); r.State != coverage.Unknown || len(r.Reasons) == 0 || r.Reasons[0] != "vault_mismatch" {
		t.Fatal(r)
	}
	if err := Write(t.Context(), copy, true, false, discard); !errors.Is(err, coverage.ErrVaultMismatch) {
		t.Fatal(err)
	}
	copy = c
	copy.Exclude = []string{"Reference"}
	if err := Write(t.Context(), copy, false, false, discard); !errors.Is(err, ErrPolicy) {
		t.Fatal(err)
	}
	if err := os.Symlink(c.Database, filepath.Join(c.Vault, "bad.md")); err != nil {
		t.Fatal(err)
	}
	if err := Write(t.Context(), c, false, false, discard); !errors.Is(err, ErrScan) {
		t.Fatal(err)
	}
}
