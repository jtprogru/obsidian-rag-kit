//go:build sqlite_fts5 || fts5

package engine

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
)

func TestRootSwapDuringSync(t *testing.T) {
	for _, name := range []string{"unchanged", "changed"} {
		t.Run(name, func(t *testing.T) {
			c := vault(t)
			c.Git = "respect"
			apply(t, c, true)
			before, err := os.ReadFile(c.Database)
			if err != nil {
				t.Fatal(err)
			}
			if name == "changed" {
				note(t, c, "New.md", "# Added")
			}
			// Swap only after the second walk, so both inventories still match.
			bin := filepath.Dir(c.Vault)
			const git = `#!/bin/sh
set -eu
if [ "$1" = init ]; then exit 0; fi
/bin/cat >/dev/null
cd "${0%/*}"
if [ -f second ]; then
  /bin/mv vault previous
  /bin/mkdir vault
else
  : >second
fi
exit 1
`
			if err := os.WriteFile(filepath.Join(bin, "git"), []byte(git), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			if err := Write(t.Context(), c, false, false, discard); !errors.Is(err, coverage.ErrVaultMismatch) {
				t.Fatalf("expected vault mismatch, got %v", err)
			}
			if after, err := os.ReadFile(c.Database); err != nil || !bytes.Equal(before, after) {
				t.Fatal("root substitution advanced the publication or timestamp", err)
			}
		})
	}
}

func TestPublicationTransition(t *testing.T) {
	ctx := t.Context()
	c := vault(t)
	apply(t, c, true)
	original, err := coverage.ReadSnapshot(ctx, c.Database)
	if err != nil || original.Settings["vault_id_version"] != coverage.VaultIDVersion {
		t.Fatal("binding version", err)
	}
	next := c
	next.Database = filepath.Join(filepath.Dir(c.Vault), "next", "index.sqlite")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := Write(canceled, next, true, false, discard); err == nil {
		t.Fatal("canceled build succeeded")
	}
	note(t, c, "New.md", "\xff")
	if err := Write(ctx, next, true, false, discard); err == nil {
		t.Fatal("invalid input accepted")
	}
	if _, err := os.Lstat(next.Database); !os.IsNotExist(err) {
		t.Fatal("failed build published", err)
	}
	if err := CheckSnapshot(ctx, c, original); err != nil {
		t.Fatal("lost original publication", err)
	}
	note(t, c, "New.md", "# New")
	apply(t, next, true)
	if err := CheckSnapshot(ctx, next, original); !errors.Is(err, ErrChanged) {
		t.Fatal("accepted different file with same generation", err)
	}
	apply(t, c, false)
	if err := CheckSnapshot(ctx, c, original); !errors.Is(err, ErrChanged) {
		t.Fatal("accepted later generation", err)
	}
}
