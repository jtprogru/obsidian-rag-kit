//go:build darwin && cgo

package coverage

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestVaultIdentity(t *testing.T) {
	uuid := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	const want = "a5515042d3fe4fcf7fb2e22d101d36a9c7cf1c935f1814821b4c5d1e07aaade4"
	st := syscall.Stat_t{Dev: 1, Ino: 42}
	for _, dev := range []int32{1, 2} {
		st.Dev = dev
		if id, err := vaultDigest("/vault", &st, uuid); err != nil || id != want {
			t.Fatal("mount number affected identity", err)
		}
	}
	for _, invalid := range [][]byte{nil, uuid[:15], make([]byte, 16)} {
		if _, err := vaultDigest("/vault", &st, invalid); err != ErrVaultUnavailable {
			t.Fatal("accepted missing or invalid UUID", err)
		}
	}
	for _, tc := range []struct {
		path string
		ino  uint64
		uuid []byte
	}{{"/other", 42, uuid}, {"/vault", 43, uuid}, {"/vault", 42, append([]byte{1}, uuid[1:]...)}} {
		st.Ino = tc.ino
		if id, err := vaultDigest(tc.path, &st, tc.uuid); err != nil || id == want {
			t.Fatal("substitution not detected", err)
		}
	}
}

func TestDarwinVaultDirectory(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	if err := os.Mkdir("vault", 0700); err != nil {
		t.Fatal(err)
	}
	c := Config{Vault: "vault"}
	id, err := c.VaultID()
	if err != nil {
		t.Fatal(err)
	}
	c.Vault = filepath.Join(root, "vault")
	if got, err := c.VaultID(); err != nil || got != id {
		t.Fatal("equivalent path", err)
	}
	if err := os.Rename("vault", "previous"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("vault", 0700); err != nil {
		t.Fatal(err)
	}
	if got, err := c.VaultID(); err != nil || got == id {
		t.Fatal("replacement directory", err)
	}
}
