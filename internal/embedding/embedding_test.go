package embedding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func endpoint(t *testing.T, provider string, h http.HandlerFunc) Profile {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if provider == "ollama" && r.URL.Path == "/api/tags" {
			if r.Method != http.MethodGet {
				t.Error("expected GET")
			}
			_, _ = io.WriteString(w, `{"models":[{"name":"local","digest":"v1"}]}`)
			return
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return Profile{Provider: provider, Port: uint16(srv.Listener.Addr().(*net.TCPAddr).Port), Model: "local", Revision: "v1", Dimensions: 2, Template: "nomic"}
}

func TestProviders(t *testing.T) {
	for _, provider := range []string{"ollama", "lmstudio", "openai"} {
		t.Run(provider, func(t *testing.T) {
			p := endpoint(t, provider, func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Model    string   `json:"model"`
					Input    []string `json:"input"`
					Truncate *bool    `json:"truncate"`
				}
				if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "local" {
					t.Error("bad request")
					return
				}
				if provider == "ollama" && r.URL.Path == "/api/show" {
					if req.Input != nil {
						t.Error("sent input to metadata endpoint")
					}
					_, _ = io.WriteString(w, `{"model_info":{"a":1}}`)
					return
				}
				if !reflect.DeepEqual(req.Input, []string{"search_document: один", "search_document: два"}) && !reflect.DeepEqual(req.Input, []string{"search_query: один", "search_query: два"}) {
					t.Errorf("input %q", req.Input)
				}
				if provider == "ollama" {
					if r.URL.Path != "/api/embed" || req.Truncate == nil || *req.Truncate {
						t.Error("bad ollama request")
					}
					_, _ = io.WriteString(w, `{"model":"local","embeddings":[[0,2],[3,4]]}`)
					return
				}
				if r.URL.Path != "/v1/embeddings" || req.Truncate != nil {
					t.Error("bad v1 request")
				}
				_, _ = io.WriteString(w, `{"model":"local","data":[{"index":1,"embedding":[3,4]},{"index":0,"embedding":[0,2]}]}`)
			})
			c, err := New(t.Context(), p, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			for _, role := range []Role{Query, Document} {
				v, err := c.Embed(t.Context(), role, []string{"один", "два"})
				if err != nil || !reflect.DeepEqual(v, [][]float32{{0, 1}, {0.6, 0.8}}) {
					t.Fatal(v, err)
				}
			}
			if _, err = c.Embed(t.Context(), Query, []string{"search_query: двойной"}); err == nil {
				t.Fatal("double prefix")
			}
		})
	}
}

func TestInvalidResponse(t *testing.T) {
	for _, body := range []string{`{"data":[]}`, `{"model":"local","data":[]}`, `{"model":"other","data":[{"index":0,"embedding":[1,1]}]}`, `{"model":"local","data":[{"embedding":[1,1]}]}`, `{"model":"local","data":[{"index":2,"embedding":[1,1]}]}`, `{"model":"local","data":[{"index":0,"embedding":[null,1]}]}`, `{"model":"local","data":[{"index":0,"embedding":[0,0]}]}`, `{"model":"local","data":[{"index":0,"embedding":[1]}]}`, `{"model":"local","data":[{"index":0,"embedding":[1e88,1]}]}`, `{ORK_CANARY_SECRET`} {
		p := endpoint(t, "lmstudio", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
		c, err := New(t.Context(), p, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = c.Embed(t.Context(), Query, []string{"text"}); !errors.Is(err, ErrResponse) {
			t.Fatal(body, err)
		}
	}
}

func TestRuntimeBoundary(t *testing.T) {
	p := endpoint(t, "ollama", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/show" {
			t.Error("contacted remote model")
		}
		_, _ = io.WriteString(w, `{"remote_host":"example.org","model_info":{"a":1}}`)
	})
	if _, err := New(t.Context(), p, time.Second); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	p.Revision = "v2"
	if _, err := New(t.Context(), p, time.Second); !errors.Is(err, ErrRevision) {
		t.Fatal(err)
	}
	p = endpoint(t, "lmstudio", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			t.Error("redirect followed")
		}
		http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
	})
	c, err := New(t.Context(), p, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Embed(t.Context(), Query, []string{"text"}); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = c.Embed(ctx, Query, []string{"text"}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, change := range []func(*Profile){func(p *Profile) { p.Model = "x:cloud" }, func(p *Profile) { p.Template = "magic" }, func(p *Profile) { p.Dimensions = 0 }, func(p *Profile) { p.Provider = "unknown" }, func(p *Profile) { p.Revision = "" }} {
		q := p
		change(&q)
		if q.Validate() == nil || q.Fingerprint() == p.Fingerprint() {
			t.Fatal("invalid or indistinct profile")
		}
	}
}

func TestQwen(t *testing.T) {
	p := endpoint(t, "openai", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input []string `json:"input"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Input) != 1 {
			t.Error("missing input")
			return
		}
		s := req.Input[0]
		if s != "document" && (!strings.HasPrefix(s, "Instruct: ") || !strings.HasSuffix(s, "\nQuery:query")) {
			t.Error(s)
		}
		_, _ = fmt.Fprint(w, `{"model":"local","data":[{"index":0,"embedding":[1,1]}]}`)
	})
	p.Template = "qwen3"
	c, err := New(t.Context(), p, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []Role{Query, Document} {
		if _, err := c.Embed(t.Context(), role, []string{string(role)}); err != nil {
			t.Fatal(err)
		}
	}
}
