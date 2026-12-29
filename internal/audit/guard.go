package audit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
)

// ErrBusy prevents a second managed watcher from starting.
var ErrBusy = errors.New("managed writer already active")

// Guard holds advisory locks across verification and the entire managed operation.
// The database parent is locked conservatively: replacing a DB cannot release it.
// This does not isolate an external writer that ignores flock.
func Guard(ctx context.Context, cfg coverage.Config, e Evidence, run func(context.Context) error) error {
	path, err := filepath.EvalSymlinks(cfg.Database)
	if err != nil {
		return errors.New("database unavailable")
	}
	vault, err := os.Open(cfg.Vault)
	if err != nil {
		return errors.New("vault unavailable")
	}
	defer func() { _ = vault.Close() }()
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return errors.New("database directory unavailable")
	}
	defer func() { _ = dir.Close() }()
	v, err := vault.Stat()
	if err != nil || !v.IsDir() {
		return errors.New("vault unavailable")
	}
	d, err := dir.Stat()
	if err != nil {
		return errors.New("database directory unavailable")
	}
	for _, f := range []*os.File{vault, dir} {
		if f == dir && os.SameFile(v, d) {
			continue
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return ErrBusy
			}
			return errors.New("lock unavailable")
		}
	}
	index, s := coverage.Inspect(ctx, cfg, false, time.Now())
	report := Check(cfg, index, s, e)
	if report.Drift != coverage.OK || report.Compatibility != coverage.OK || index.State != coverage.OK || index.Build == nil || index.Build.Active {
		return errors.New("writer preflight failed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return run(ctx)
}
