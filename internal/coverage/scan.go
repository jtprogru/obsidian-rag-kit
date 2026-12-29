package coverage

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Inventory separates exclusions by the rule that removed each file.
type Inventory struct {
	Expected, Excluded, GitIgnored []string           `json:"-"`
	Modified                       map[string]float64 `json:"-"`
}

// Scan returns no inventory if the expected set cannot be trusted.
func Scan(ctx context.Context, cfg Config) (*Inventory, error) {
	root, err := os.OpenRoot(cfg.Vault)
	if err != nil {
		return nil, errors.New("vault_unavailable")
	}
	inv, err := scan(ctx, cfg, root.FS(), local)
	if closeErr := root.Close(); closeErr != nil && err == nil {
		return nil, errors.New("vault_close_failed")
	}
	return inv, err
}

func scan(ctx context.Context, cfg Config, tree fs.FS, available func(fs.FileInfo) bool) (*Inventory, error) {
	inv := Inventory{Modified: make(map[string]float64)}
	var paths []string
	var issues []error
	err := fs.WalkDir(tree, ".", func(name string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			issues = append(issues, errors.New("directory_unreadable"))
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return fs.SkipDir
		}
		isRules := cfg.Git == "respect" && d.Name() == ".gitignore"
		if d.Type()&fs.ModeSymlink != 0 {
			// Only an explicit literal exclusion can waive a link, never an active rules file.
			if cfg.Engine == "native" && !isRules && slices.Contains(cfg.Exclude, name) {
				return nil
			}
			issues = append(issues, errors.New("symlink_skipped"))
			return nil
		}
		if !d.IsDir() && !isRules && !strings.EqualFold(path.Ext(name), ".md") {
			return nil
		}
		info, err := d.Info()
		if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
			issues = append(issues, errors.New("metadata_unavailable"))
		} else if !available(info) {
			issues = append(issues, errors.New("not_downloaded"))
		} else {
			if !d.IsDir() && !isRules {
				paths = append(paths, name)
				inv.Modified[norm.NFC.String(name)] = float64(info.ModTime().UnixNano()) / 1e6
			}
			return nil
		}
		if d.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if _, err := pathSet("vault", paths); err != nil {
		issues = append(issues, err)
	}
	if err := errors.Join(issues...); err != nil {
		return nil, err
	}
	var candidates []string
	for _, name := range paths {
		key := norm.NFC.String(name)
		if !matches(cfg.Include, key) || matches(cfg.Exclude, key) {
			delete(inv.Modified, key)
			inv.Excluded = append(inv.Excluded, name)
		} else {
			candidates = append(candidates, name)
		}
	}
	var ignored map[string]bool
	if cfg.Git == "respect" && len(candidates) > 0 {
		ignored, err = gitIgnored(ctx, cfg.Vault, candidates)
		if err != nil {
			return nil, err
		}
	}
	for _, name := range candidates {
		if ignored[name] {
			delete(inv.Modified, norm.NFC.String(name))
			inv.GitIgnored = append(inv.GitIgnored, name)
		} else {
			inv.Expected = append(inv.Expected, name)
		}
	}
	return &inv, nil
}

func matches(rules []string, key string) bool {
	for _, rule := range rules {
		prefix := norm.NFC.String(rule)
		if prefix == "." || key == prefix || strings.HasPrefix(key, prefix+"/") {
			return true
		}
	}
	return false
}

// ClassifyUnexpected checks metadata only, using the disk spelling for NFC matches.
func (v *Inventory) ClassifyUnexpected(root *os.Root, paths []string) map[string]string {
	onDisk := make(map[string]string)
	for _, list := range [][]string{v.Excluded, v.GitIgnored} {
		for _, name := range list {
			onDisk[norm.NFC.String(name)] = name
		}
	}
	reasons := make(map[string]string, len(paths))
	for _, name := range paths {
		actual := onDisk[norm.NFC.String(name)]
		if actual == "" {
			actual = name
		}
		reasons[name] = classify(actual, root.Lstat)
	}
	return reasons
}

func classify(name string, lstat func(string) (fs.FileInfo, error)) string {
	if !validRelative(name) || name == "." {
		return "unknown"
	}
	info, err := lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "deleted"
	case err != nil || !info.Mode().IsRegular():
		return "unknown"
	default:
		return "forbidden"
	}
}
