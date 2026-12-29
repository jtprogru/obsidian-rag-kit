package coverage

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func put(t *testing.T, dir, name, data string) {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestScan(t *testing.T) {
	vault := t.TempDir()
	for _, name := range []string{"root.md", "book/sub/one.MD", "book/skip.md", "books/other.md", "book/ignored.md", "book/one.txt", ".git/hidden.md"} {
		put(t, vault, name, "")
	}
	put(t, vault, ".gitignore", "ignored.md\n")
	cfg := Config{Vault: vault, Database: filepath.Join(t.TempDir(), "db"), Include: []string{"book", "root.md"}, Exclude: []string{"book/skip.md"}}
	for _, tc := range []struct {
		git           string
		want, ignored []string
	}{
		{"off", []string{"book/ignored.md", "book/sub/one.MD", "root.md"}, nil},
		{"respect", []string{"book/sub/one.MD", "root.md"}, []string{"book/ignored.md"}},
	} {
		t.Run(tc.git, func(t *testing.T) {
			cfg.Git = tc.git
			for _, policy := range []string{"exclude=book", "exclude=root.md"} {
				put(t, filepath.Dir(cfg.Database), "db", policy)
				inv, err := Scan(t.Context(), cfg)
				if err != nil || !slices.Equal(inv.Expected, tc.want) || !slices.Equal(inv.GitIgnored, tc.ignored) ||
					!slices.Equal(inv.Excluded, []string{"book/skip.md", "books/other.md"}) {
					t.Fatalf("got %+v, %v", inv, err)
				}
			}
		})
	}
}

func TestPolicyCoverage(t *testing.T) {
	dir := t.TempDir()
	data, err := os.ReadFile("../../examples/obsidian-rag-kit.json")
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, "config.json", string(data))
	put(t, dir, "vault/Reference/a.md", "")
	put(t, dir, "vault/Private/b.md", "")
	put(t, dir, "vault/index.md", "")
	cfg, err := LoadConfig(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	inv, err := Scan(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Compare(inv.Expected, []string{"index.md", "Private/b.md"}, cfg.Scopes)
	if err != nil || got.Counts != (Counts{2, 1, 1, 1}) || got.Scopes[0].Missing != 1 || got.Scopes[2].Present != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
	t.Setenv("PATH", t.TempDir())
	if inv, err := Scan(t.Context(), cfg); inv != nil || err == nil {
		t.Fatal("missing Git must not silently disable ignore rules")
	}
}

type deniedDir struct {
	fs.ReadDirFS
	called bool
}

func (d *deniedDir) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == "denied" {
		d.called = true
		return nil, fs.ErrPermission
	}
	return d.ReadDirFS.ReadDir(name)
}

func TestIncompleteObservation(t *testing.T) {
	vault, outside := t.TempDir(), t.TempDir()
	put(t, outside, "external.md", "must not open")
	put(t, vault, "denied/note.md", "")
	put(t, vault, "cloud.md", "")
	for link, target := range map[string]string{"outside": outside, "loop": "."} {
		if err := os.Symlink(target, filepath.Join(vault, link)); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{Vault: vault, Include: []string{"."}, Git: "off"}
	root, err := os.OpenRoot(vault)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	tree := &deniedDir{ReadDirFS: root.FS().(fs.ReadDirFS)}
	checked := false
	inv, err := scan(t.Context(), cfg, tree, func(info fs.FileInfo) bool {
		switch info.Name() {
		case "external.md":
			t.Fatal("followed symlink")
		case "cloud.md":
			checked = true
			return false
		}
		return true
	})
	if inv != nil || err == nil || !tree.called || !checked || strings.Count(err.Error(), "symlink_skipped") != 2 ||
		!strings.Contains(err.Error(), "directory_unreadable") || !strings.Contains(err.Error(), "not_downloaded") {
		t.Fatalf("partial inventory=%+v err=%v readDir=%v availability=%v", inv, err, tree.called, checked)
	}
	files := fstest.MapFS{"й.md": {}, "и\u0306.md": {}}
	inv, err = scan(t.Context(), cfg, files, func(fs.FileInfo) bool { return true })
	var collision *Collision
	if inv != nil || !errors.As(err, &collision) {
		t.Fatalf("ambiguous inventory=%+v, err=%v", inv, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if inv, err := Scan(ctx, cfg); inv != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %+v, %v", inv, err)
	}
}

func TestExplicitLinkExclusion(t *testing.T) {
	cfg := Config{Engine: "native", Vault: t.TempDir(), Git: "off", Include: []string{"."}, Exclude: []string{"alias.md"}}
	put(t, cfg.Vault, "note.md", "ok")
	if err := os.Symlink("missing", filepath.Join(cfg.Vault, "alias.md")); err != nil {
		t.Fatal(err)
	}
	inv, err := Scan(t.Context(), cfg)
	if err != nil || !slices.Equal(inv.Expected, []string{"note.md"}) {
		t.Fatal(inv, err)
	}
	cfg.Exclude = nil
	if _, err := Scan(t.Context(), cfg); err == nil {
		t.Fatal("implicit exclusion")
	}
	cfg.Git = "respect"
	cfg.Exclude = []string{"alias.md", ".gitignore"}
	if err := os.Symlink("missing", filepath.Join(cfg.Vault, ".gitignore")); err != nil {
		t.Fatal(err)
	}
	if _, err := Scan(t.Context(), cfg); err == nil {
		t.Fatal("skipped rules")
	}
}

func TestClassifyUnexpected(t *testing.T) {
	vault, outside := t.TempDir(), t.TempDir()
	put(t, vault, "private/и\u0306.md", "forbidden")
	put(t, outside, "outside.md", "outside")
	if err := os.Symlink(outside, filepath.Join(vault, "link")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(vault)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	}()
	inv := Inventory{Excluded: []string{"private/и\u0306.md"}}
	want := map[string]string{"private/й.md": "forbidden", "gone.md": "deleted", "link/outside.md": "unknown", "../escape.md": "unknown"}
	if got := inv.ClassifyUnexpected(root, slices.Collect(maps.Keys(want))); !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := classify("no-access.md", func(string) (fs.FileInfo, error) { return nil, fs.ErrPermission }); got != "unknown" {
		t.Fatalf("denied: %s", got)
	}
}
