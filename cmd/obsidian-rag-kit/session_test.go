//go:build sqlite_fts5 || fts5

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
	"github.com/jtprogru/obsidian-rag-kit/internal/engine"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c, err := coverage.LoadConfig(setupNative(t))
	if err != nil {
		t.Fatal(err)
	}
	c.SyncInterval = 50 * time.Millisecond
	discard := func(engine.Stats) error { return nil }
	if err := engine.Write(ctx, c, true, false, discard); err != nil {
		t.Fatal(err)
	}
	start := func() (*mcp.ClientSession, func()) {
		a, b := mcp.NewInMemoryTransports()
		done := make(chan error, 1)
		go func() { done <- runSession(ctx, c, "manuals", a) }()
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		cs, err := client.Connect(ctx, b, nil)
		if err != nil {
			t.Fatal(err)
		}
		return cs, func() {
			if err := cs.Close(); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("watcher survived EOF")
			}
		}
	}
	wait := func(cs *mcp.ClientSession, state string) {
		t.Helper()
		for {
			res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "vault_status", Arguments: struct{}{}})
			if err != nil || res.IsError {
				t.Fatal(res, err)
			}
			data, err := json.Marshal(res.StructuredContent)
			var status syncStatus
			if err != nil || json.Unmarshal(data, &status) != nil || strings.Contains(string(data), c.Vault) {
				t.Fatal(string(data), err)
			}
			if status.State == state {
				if state == "watching" && status.LastSuccess == "" || state != "watching" && status.Warning == "" {
					t.Fatal(status)
				}
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	write(t, filepath.Join(c.Vault, "Reference", "New.md"), []byte("quartz"))
	write(t, filepath.Join(c.Vault, "Outside.md"), []byte("# Feldspar"))
	first, stopFirst := start()
	wait(first, "watching")
	if result, err := engine.Search(ctx, c, "root", engine.Query{Queries: []string{"feldspar"}}); err != nil || len(result.Results) != 1 {
		t.Fatal("session did not sync the whole profile", err)
	}
	second, stopSecond := start()
	wait(second, "standby")
	if err := engine.Write(ctx, c, false, false, discard); !errors.Is(err, engine.ErrBusy) {
		t.Fatal(err)
	}
	search := func(word string, warning bool) {
		t.Helper()
		res, err := second.CallTool(ctx, &mcp.CallToolParams{Name: "vault_search", Arguments: engine.Query{Queries: []string{word}}})
		if err != nil || res.IsError {
			t.Fatal(res, err)
		}
		data, err := json.Marshal(res.StructuredContent)
		if err != nil || !strings.Contains(string(data), "Reference/New.md") || strings.Contains(string(data), `"warning"`) != warning {
			t.Fatal(string(data), err)
		}
	}
	search("quartz", true)
	stopFirst()
	write(t, filepath.Join(c.Vault, "Reference", "New.md"), []byte("granite"))
	wait(second, "watching")
	search("granite", false)
	link := filepath.Join(c.Vault, "broken.md")
	if err := os.Symlink(c.Database, link); err != nil {
		t.Fatal(err)
	}
	wait(second, "error")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	wait(second, "watching")
	stopSecond()
	if err := engine.Write(ctx, c, false, false, discard); err != nil {
		t.Fatal(err)
	}
}
