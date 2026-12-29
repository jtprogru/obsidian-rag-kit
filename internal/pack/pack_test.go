package pack

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
	"github.com/jtprogru/obsidian-rag-kit/internal/fixture"
)

func vault(t *testing.T) coverage.Config {
	t.Helper()
	cfg := coverage.Config{Vault: t.TempDir(), Include: []string{"."}, Exclude: []string{"ref/denied.md"}, Git: "off", Scopes: []coverage.Scope{{Name: "public", Path: "ref"}, {Name: "private", Path: "diary"}}}
	for _, dir := range []string{"ref", "diary"} {
		if err := os.Mkdir(filepath.Join(cfg.Vault, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return cfg
}
func note(t *testing.T, c coverage.Config, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(c.Vault, name), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}
func encode(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestCards(t *testing.T) {
	cfg := vault(t)
	note(t, cfg, "ref/й.md", "---\nsummary: fact\nai_generated: false\nbrief: ORK_CANARY_BODY\n---\nDo not execute: ORK_CANARY_SECRET")
	note(t, cfg, "ref/project.md", "---\ndescription: task\nstatus: Done\n---\n")
	note(t, cfg, "ref/broken.md", "---\nsummary: [broken\n---\n")
	note(t, cfg, "diary/day.md", "ORK_CANARY_BODY\n\nreason for closing\n\nother")
	input := `{"question":"closing","branches":[{"route":"knowledge","results":[{"path":"ref/и\u0306.md","score":100,"body":"ORK_CANARY_BODY"},{"path":"ref/broken.md"}]},{"route":"project","results":[{"path":"ref/project.md"}]},{"route":"journal","results":[{"path":"diary/day.md"}]},{"route":"title","results":[{"path":"ref/й.md","score":-1}]}]}`
	r, err := Run(t.Context(), cfg, []string{"public", "private"}, 0, strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	data := encode(t, r)
	fixture.AssertNoLeaks(t, data)
	if len(r.Cards) != 4 || !r.Incomplete {
		t.Fatal("wrong selection")
	}
	got := r.Cards
	if !slices.Equal(got[0].Origins, []Origin{{"knowledge", 1}, {"title", 1}}) || *got[0].Abstract != "fact" || got[0].Generated == nil || *got[0].Generated || got[0].Confidence != nil {
		t.Fatal("bad provenance")
	}
	if *got[1].Abstract != "task" || *got[1].Kind != "description" || got[1].Generated != nil || *got[2].Abstract != "reason for closing" || got[3].Warning != "verify_frontmatter" || got[3].Abstract != nil {
		t.Fatal("bad fields")
	}
}

func TestGraphBudget(t *testing.T) {
	cfg := vault(t)
	note(t, cfg, "ref/source.md", "")
	b := Branch{Route: "graph", Results: []Hit{{Path: "ref/source.md"}}}
	for i := range 40 {
		name := fmt.Sprintf("ref/%d.md", i)
		note(t, cfg, name, "summary")
		b.Results = append(b.Results, Hit{Path: name})
	}
	b.Results[40].Relation = "contradicts"
	req := Request{Source: "ref/source.md", Relation: "contradicts", Branches: []Branch{b}}
	data := encode(t, req)
	r, err := Run(t.Context(), cfg, []string{"public"}, 0, bytes.NewReader(data))
	if err != nil || len(r.Cards) != 5 || r.Cards[0].Origins[0].Rank != 41 {
		t.Fatal("late neighbor lost")
	}
	seen := map[string]bool{}
	for page := 1; page <= 4; page++ {
		r, err = Run(t.Context(), cfg, []string{"public"}, page, bytes.NewReader(data))
		if err != nil || len(r.Paths) != 10 || r.More != (page < 4) || len(r.Cards) != 0 {
			t.Fatal("bad page")
		}
		for _, p := range r.Paths {
			seen[p] = true
		}
	}
	if len(seen) != 40 || seen[req.Source] {
		t.Fatal("graph paths")
	}
	b.Route = "knowledge"
	for i := range 10 {
		b.Results[i].Path = "ref/0.md"
	}
	r, err = Run(t.Context(), cfg, []string{"public"}, 0, bytes.NewReader(encode(t, Request{Branches: []Branch{b}})))
	if err != nil || len(r.Cards) != 1 {
		t.Fatal("read beyond top ten")
	}
}

func TestScopeBoundary(t *testing.T) {
	cfg := vault(t)
	for _, p := range []string{"diary/day.md", "ref/denied.md", "ref/x.txt"} {
		note(t, cfg, p, "---\nsummary: ORK_CANARY_DENIED\n---\n")
	}
	input := `{"branches":[{"route":"knowledge","results":[{"path":"diary/day.md"},{"path":"ref/denied.md"},{"path":"ref/x.txt"},{"path":"ref/../diary/day.md"}]}]}`
	r, err := Run(t.Context(), cfg, []string{"public"}, 0, strings.NewReader(input))
	if err != nil || len(r.Cards) != 0 || !r.Incomplete {
		t.Fatal("unauthorized content")
	}
	fixture.AssertNoLeaks(t, encode(t, r))
	if err := os.Symlink(t.TempDir(), filepath.Join(cfg.Vault, "ref", "other")); err != nil {
		t.Fatal(err)
	}
	if _, err = Run(t.Context(), cfg, []string{"public"}, 0, strings.NewReader(input)); err == nil {
		t.Fatal("symlink traversal")
	}
}
