package coverage

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
)

// Use only the vault's .gitignore files, never a user's config, index or hooks.
func gitIgnored(ctx context.Context, vault string, paths []string) (result map[string]bool, err error) {
	failure := errors.New("git_rules_unavailable")
	dir, err := os.MkdirTemp("", "ork-git-*")
	if err != nil {
		return nil, failure
	}
	defer func() {
		if cleanup := os.RemoveAll(dir); cleanup != nil && err == nil {
			result, err = nil, failure
		}
	}()
	env := []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
	init := exec.CommandContext(ctx, "git", "init", "--quiet", "--bare", "--template=", dir)
	init.Dir, init.Env = dir, env
	if err := init.Run(); err != nil {
		return nil, failure
	}
	cmd := exec.CommandContext(ctx, "git", "--git-dir="+dir, "--work-tree=.", "-c", "core.ignoreCase=false", "check-ignore", "--no-index", "--stdin", "-z")
	cmd.Dir, cmd.Env = vault, env
	cmd.Stdin = strings.NewReader(strings.Join(paths, "\x00") + "\x00")
	var diag bytes.Buffer
	cmd.Stderr = &diag
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var exit *exec.ExitError
	if diag.Len() != 0 || (err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1)) {
		return nil, failure
	}
	ignored := make(map[string]bool)
	for name := range strings.SplitSeq(string(out), "\x00") {
		if name != "" {
			ignored[name] = true
		}
	}
	return ignored, nil
}
