package audit

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
)

type launch struct {
	Config       coverage.Config
	Observations Evidence
}

func TestConflictingWriter(t *testing.T) {
	if os.Getenv("ORK_TEST_CHILD") == "1" {
		var l launch
		if err := json.NewDecoder(os.Stdin).Decode(&l); err != nil {
			t.Fatal(err)
		}
		err := Guard(t.Context(), l.Config, l.Observations, func(ctx context.Context) error {
			fmt.Println("locked")
			<-ctx.Done()
			return ctx.Err()
		})
		t.Fatal(err)
	}
	cfg, _, s, e := observations(t)
	data, err := json.Marshal(launch{cfg, e})
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestConflictingWriter$")
	child.Env = []string{"ORK_TEST_CHILD=1"}
	child.Stdin = bytes.NewReader(data)
	pipe, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	if line, err := bufio.NewReader(pipe).ReadString('\n'); err != nil || line != "locked\n" {
		t.Fatalf("helper: %s %v", line, err)
	}
	started := 0
	start := func(context.Context) error { started++; return nil }
	alias := filepath.Join(t.TempDir(), "alias")
	if err = os.Symlink(cfg.Vault, alias); err != nil {
		t.Fatal(err)
	}
	alt := cfg
	alt.Vault = alias
	bad := *e.Launch
	bad.Ignore = []string{"archive/**"}
	other := e
	other.Launch = &bad
	if err := Guard(t.Context(), alt, other, start); !errors.Is(err, ErrBusy) {
		t.Fatalf("alias: %v", err)
	}
	// An unrelated process can still write; the advisory lock alone is not admission.
	external, err := sql.Open("sqlite3", cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = external.Exec("INSERT INTO settings VALUES('outside','true')"); err != nil {
		t.Fatal(err)
	}
	if err = external.Close(); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(cfg.Database+".new", data, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(cfg.Database+".new", cfg.Database); err != nil {
		t.Fatal(err)
	}
	if err = Guard(t.Context(), cfg, e, start); !errors.Is(err, ErrBusy) || started != 0 {
		t.Fatal("guard lost after replacement")
	}
	if err = child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err = child.Wait(); err == nil {
		t.Fatal("expected helper crash")
	}
	if err = Guard(t.Context(), cfg, e, start); err == nil || errors.Is(err, ErrBusy) {
		t.Fatal("stale proof accepted or lock not released")
	}
	next, err := coverage.ReadSnapshot(t.Context(), cfg.Database)
	if err != nil || s.ID == next.ID || len(next.Paths) != 1 {
		t.Fatal("wrong generation")
	}
	e.Manifest.Snapshot = next.ID
	e.Runtime.Snapshot = next.ID
	if err = Guard(t.Context(), cfg, other, start); err == nil || started != 0 {
		t.Fatal("incompatible restart")
	}
	if err = Guard(t.Context(), cfg, e, start); err != nil || started != 1 {
		t.Fatalf("compatible restart: %v", err)
	}
}
