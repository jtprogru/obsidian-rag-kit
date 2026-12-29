package coverage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Baseline contains no document names, scopes, config values or note bodies.
type Baseline struct {
	Policy   string `json:"policy_hash"`
	Snapshot string `json:"snapshot_id"`
	Expected int    `json:"expected"`
}

func statePath(vault string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".local", "state", "obsidian-rag-kit", "coverage")
	root, err := filepath.EvalSymlinks(vault)
	if err != nil {
		return "", err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", err
	}
	// Resolve the closest existing ancestor before creating anything.
	parent := dir
	for {
		_, err = os.Lstat(parent)
		if !errors.Is(err, os.ErrNotExist) {
			break
		}
		if filepath.Dir(parent) == parent {
			return "", err
		}
		parent = filepath.Dir(parent)
	}
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		return "", err
	}
	if rel, e := filepath.Rel(root, parent); e != nil || filepath.IsLocal(rel) {
		return "", errors.New("state in vault")
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return "", errors.New("unsafe state directory")
	}
	return filepath.Join(dir, digest(root)+".json"), nil
}

func loadBaseline(file, policy string) Baseline {
	var b Baseline
	st, err := os.Lstat(file)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > 1024 {
		return b
	}
	data, err := os.ReadFile(file)
	if err != nil || json.Unmarshal(data, &b) != nil || b.Policy != policy || len(b.Snapshot) != 64 || b.Expected < 1 {
		return Baseline{}
	}
	return b
}

func saveBaseline(file string, b Baseline) error {
	f, err := os.CreateTemp(filepath.Dir(file), ".baseline-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	err = json.NewEncoder(f).Encode(b)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), file)
}

type series struct {
	baseline, candidate  Baseline
	start, missingSince  time.Time
	checked30            bool
	previous, pendingKey string
	alarm                bool
}

func (s *series) observe(r *Report, syncInterval time.Duration, file string) (bool, time.Time, error) {
	now := r.ObservedAt
	var due time.Time
	if r.State == OK && r.SnapshotID != nil && r.Expected != nil && *r.Expected > 0 && len(r.Reasons) == 0 {
		b := Baseline{r.PolicyHash, *r.SnapshotID, *r.Expected}
		if s.candidate != b {
			s.start = now
			s.candidate = b
			s.checked30 = false
		}
		if b != s.baseline {
			switch {
			case !s.checked30:
				due = s.start.Add(30 * time.Second)
				if !now.Before(due) {
					s.checked30 = true
					due = s.start.Add(120 * time.Second)
				}
			case now.Sub(s.start) >= 120*time.Second:
				if err := saveBaseline(file, b); err != nil {
					return false, due, err
				}
				s.baseline = b
			default:
				due = s.start.Add(120 * time.Second)
			}
		}
	} else {
		s.candidate = Baseline{}
	}
	if r.singleMissing() {
		if s.missingSince.IsZero() || s.pendingKey != r.lossKey {
			s.missingSince = now
			s.pendingKey = r.lossKey
		}
		if next := s.missingSince.Add(syncInterval); now.Before(next) {
			return false, next, nil
		}
	} else {
		s.missingSince = time.Time{}
	}
	key := fmt.Sprintf("%s:%s:%s:%s:%s:%s:%s:%s:%s", r.State, strings.Join(r.Reasons, ","), count(r.Expected), count(r.Missing), count(r.Unexpected), count(r.Stale), count(r.Failures), count(r.WithoutChunks), r.lossKey)
	if key == s.previous {
		return false, due, nil
	}
	s.previous = key
	if r.State == Critical || r.State == Warn {
		s.alarm = true
		r.Event = "loss"
	}
	if r.State == OK && len(r.Reasons) == 0 && s.alarm {
		r.Event = "recovered"
		s.alarm = false
	}
	return true, due, nil
}

// Watch schedules one check at a time; the first observation of a generation starts its series.
func Watch(ctx context.Context, cfg Config, interval time.Duration, details bool, emit func(Report) error) error {
	file, err := statePath(cfg.Vault)
	if err != nil {
		return errors.New("state_unavailable")
	}
	s := series{baseline: loadBaseline(file, PolicyHash(cfg))}
	return watch(ctx, interval, time.Now, func(ctx context.Context, d time.Duration) error {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}, func(ctx context.Context, now time.Time) Report { return Measure(ctx, cfg, details, now) }, func(r Report) (time.Time, error) {
		changed, due, err := s.observe(&r, cfg.SyncInterval, file)
		if changed && err == nil {
			err = emit(r)
		}
		return due, err
	})
}

func watch(ctx context.Context, interval time.Duration, now func() time.Time, wait func(context.Context, time.Duration) error, check func(context.Context, time.Time) Report, process func(Report) (time.Time, error)) error {
	for ctx.Err() == nil {
		r := check(ctx, now())
		if ctx.Err() != nil {
			return ctx.Err()
		}
		due, err := process(r)
		if err != nil {
			return err
		}
		delay := interval
		if !due.IsZero() {
			delay = min(delay, max(0, due.Sub(now())))
		}
		if err := wait(ctx, delay); err != nil {
			return err
		}
	}
	return ctx.Err()
}
