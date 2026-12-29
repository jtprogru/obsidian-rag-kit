package coverage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jtprogru/obsidian-rag-kit/internal/fixture"
)

func TestStableRecovery(t *testing.T) {
	file := filepath.Join(t.TempDir(), "baseline.json")
	var s series
	var events []string
	for j, state := range []State{OK, Critical, Critical, OK, OK} {
		r := exampleReport(t, state)
		r.ObservedAt = epoch.Add(time.Duration(j) * 30 * time.Second)
		zero := 0
		r.Build.Pending = &zero
		changed, _, err := s.observe(&r, 30*time.Second, file)
		if err != nil {
			t.Fatal(err)
		}
		if changed {
			events = append(events, r.Event)
		}
		if j == 1 && (*r.Missing != 1882 || *r.Scopes[1].Present != 0 || *r.Scopes[2].Present != 0 || r.ObservedAt.IsZero()) {
			t.Fatal("wrong loss report")
		}
	}
	if !slices.Equal(events, []string{"", "loss", "recovered"}) {
		t.Fatalf("events %q", events)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("premature baseline")
	}
	for _, interrupt := range []string{"unknown", "policy", "generation", "none"} {
		t.Run(interrupt, func(t *testing.T) {
			var s series
			r := exampleReport(t, OK)
			id := digest("first")
			r.SnapshotID = &id
			file := filepath.Join(t.TempDir(), "baseline.json")
			for _, sec := range []int{0, 30, 120} {
				x := r
				x.ObservedAt = epoch.Add(time.Duration(sec) * time.Second)
				if sec == 30 {
					switch interrupt {
					case "unknown":
						x.State = Unknown
					case "policy":
						x.PolicyHash = "different"
					case "generation":
						second := digest("second")
						x.SnapshotID = &second
					}
				}
				_, due, err := s.observe(&x, 30*time.Second, file)
				if err != nil {
					t.Fatal(err)
				}
				if interrupt == "none" && (sec == 0 && !due.Equal(epoch.Add(30*time.Second)) || sec == 30 && !due.Equal(epoch.Add(120*time.Second))) {
					t.Fatalf("deadline: %v", due)
				}
				loaded := loadBaseline(file, r.PolicyHash)
				if (loaded.Snapshot == id) != (interrupt == "none" && sec == 120) || loadBaseline(file, "other").Snapshot != "" {
					t.Fatalf("baseline at %d: %+v", sec, loaded)
				}
			}
		})
	}
}

func TestTransientMissing(t *testing.T) {
	var s series
	for i, step := range []struct {
		at    int
		state State
		emit  bool
	}{{0, OK, true}, {1, Warn, false}, {30, OK, false}, {40, Warn, false}, {69, Warn, false}, {70, Warn, true}, {71, Warn, false}, {72, OK, true}} {
		r := exampleReport(t, step.state)
		r.ObservedAt = epoch.Add(time.Duration(step.at) * time.Second)
		got, _, err := s.observe(&r, 30*time.Second, "")
		if err != nil || got != step.emit {
			t.Fatalf("step %d: %v %v", i, got, err)
		}
	}
}

func TestWatchCancel(t *testing.T) {
	for _, during := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		ticks := make(chan time.Time, 2)
		entered := make(chan struct{})
		release := make(chan struct{})
		waiting := make(chan struct{}, 3)
		done := make(chan error, 1)
		var active, reads atomic.Int32
		now := epoch
		go func() {
			done <- watch(ctx, 30*time.Second, func() time.Time { return now }, func(ctx context.Context, d time.Duration) error {
				waiting <- struct{}{}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case now = <-ticks:
					return nil
				}
			}, func(ctx context.Context, at time.Time) Report {
				if active.Add(1) != 1 {
					t.Error("overlap")
				}
				defer active.Add(-1)
				if reads.Add(1) == 1 {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
					}
				}
				return Report{ObservedAt: at}
			}, func(r Report) (time.Time, error) { return time.Time{}, nil })
		}()
		<-entered
		ticks <- epoch.Add(30 * time.Second)
		ticks <- epoch.Add(60 * time.Second)
		if reads.Load() != 1 {
			t.Error("second check during first")
		}
		want := int32(1)
		if !during {
			close(release)
			for range 3 {
				<-waiting
			}
			want = 3
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) || active.Load() != 0 || reads.Load() != want {
			t.Fatalf("reads %d active %d err %v", reads.Load(), active.Load(), err)
		}
	}
}

func TestWatchState(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if _, err := statePath(home); err == nil {
		t.Fatal("state inside vault")
	}
	file, err := statePath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := saveBaseline(file, Baseline{digest("ORK_CANARY_ROOT"), digest("ORK_CANARY_NAME"), 1}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(file)
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("state permissions")
	}
	fixture.AssertNoLeaks(t, contents(t, file))
}
