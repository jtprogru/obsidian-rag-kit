//go:build sqlite_fts5 || fts5

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
	"github.com/jtprogru/obsidian-rag-kit/internal/engine"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func setupNative(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if err := os.CopyFS(filepath.Join(d, "vault"), os.DirFS("../../examples/vault")); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(d, "native.json")
	write(t, file, read(t, "../../examples/native.json"))
	return file
}

func TestNativeCLI(t *testing.T) {
	file := setupNative(t)
	t.Setenv("PATH", t.TempDir())
	for _, tc := range []struct {
		args string
		code int
		want string
	}{
		{"session", 64, ""}, {"session --scope missing", 64, ""}, {"session --scope manuals", 3, ""},
		{"sync", 3, ""}, {"index", 0, `"documents":2`}, {"sync", 0, `"updated":0`}, {"coverage --format json", 0, `"state":"OK"`}, {"doctor", 0, `"manifest":"OK"`}, {"search --scope manuals Пример", 0, `"section":"Пример"`}, {"search --scope manuals --cards Пример", 0, `"cards"`}, {"related Index.md", 0, `"relation":"wikilink"`}, {"serve", 64, ""}, {"search --mode semantic Пример", 3, ""}, {"search --scope missing Пример", 64, ""}, {"search --limit -2 Пример", 64, ""}, {"search --cards Пример", 64, ""},
	} {
		var out, diag bytes.Buffer
		args := strings.Fields(tc.args)
		code := run(append([]string{args[0], "--config", file}, args[1:]...), &out, &diag)
		if code != tc.code || (code == 0 && (!json.Valid(out.Bytes()) || !strings.Contains(out.String(), tc.want) || diag.Len() != 0)) || (code != 0 && (out.Len() != 0 || diag.Len() == 0)) {
			t.Fatalf("%s: %d %s %s", tc.args, code, out.String(), diag.String())
		}
	}
	var out, diag bytes.Buffer
	if code := runNative([]string{"search", "--config", file}, strings.NewReader("пример\n"), &out, &diag); code != 0 || !strings.Contains(out.String(), "Reference/Example.md") {
		t.Fatal(code, diag.String())
	}
}

func TestSearchMCP(t *testing.T) {
	file := setupNative(t)
	var out, diag bytes.Buffer
	if code := run([]string{"index", "--config", file}, &out, &diag); code != 0 {
		t.Fatal(code, diag.String())
	}
	c, err := coverage.LoadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a, b := mcp.NewInMemoryTransports()
	ss, err := server(c, "manuals", nil).Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ss.Close() }()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	tools, err := cs.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 3 {
		t.Fatal(tools, err)
	}
	for _, tool := range tools.Tools {
		if !tool.Annotations.ReadOnlyHint {
			t.Fatal(tool.Name)
		}
	}
	for _, name := range []string{"vault_search", "vault_cards"} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{"queries": []string{"Пример Указатель"}}})
		if err != nil || res.IsError {
			t.Fatal(name, res, err)
		}
		b, err := json.Marshal(res.StructuredContent)
		if err != nil || !bytes.Contains(b, []byte("Reference/Example.md")) || bytes.Contains(b, []byte("Index.md")) {
			t.Fatal(string(b), err)
		}
	}
	wide, err := searchCards(ctx, c, "library", engine.Query{Queries: []string{"Указатель Пример"}})
	if err != nil || len(wide.Context.Cards) != 2 {
		t.Fatal(wide, err)
	}
	for _, card := range wide.Context.Cards {
		want := "summary"
		if card.Path == "Index.md" {
			want = "index_excerpt"
		}
		if card.Kind == nil || *card.Kind != want || card.Abstract == nil || len([]rune(*card.Abstract)) > 200 {
			t.Fatal(card)
		}
	}
	for _, call := range []mcp.CallToolParams{{Name: "index", Arguments: map[string]any{}}, {Name: "vault_related", Arguments: map[string]any{"path": "Index.md"}}, {Name: "vault_search", Arguments: map[string]any{"scope": "root", "queries": []string{"Указатель"}}}} {
		if res, err := cs.CallTool(ctx, &call); err == nil && !res.IsError {
			t.Fatal("unexpectedly allowed", call.Name)
		}
	}
	before := read(t, c.Database)
	write(t, filepath.Join(c.Vault, "Reference", "New.md"), []byte("# Feldspar"))
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "vault_search", Arguments: engine.Query{Queries: []string{"feldspar"}}})
	if err != nil || res.IsError || !bytes.Equal(before, read(t, c.Database)) {
		t.Fatal("read-only MCP changed the database or refused search", err)
	}
	if err := os.Rename(c.Vault, c.Vault+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(c.Vault, os.DirFS("../../examples/vault")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"vault_search", "vault_cards", "vault_related"} {
		args := map[string]any{"queries": []string{"Пример"}}
		if name == "vault_related" {
			args = map[string]any{"path": "Reference/Example.md"}
		}
		result, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || !result.IsError || result.StructuredContent != nil {
			t.Fatal("unexpected MCP result after substitution", name, err)
		}
		body, err := json.Marshal(result.Content)
		if err != nil || !bytes.Contains(body, []byte("vault_mismatch")) || bytes.Contains(body, []byte(c.Vault)) || bytes.Contains(body, []byte("Пример")) {
			t.Fatal("unsafe MCP diagnostic", name, err)
		}
	}
}
