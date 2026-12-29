package coverage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"
)

// State is the exit code of a single measurement, not severity order.
type State string

const (
	OK       State = "OK"
	Warn     State = "WARN"
	Critical State = "CRITICAL"
	Unknown  State = "UNKNOWN"
	Building State = "BUILDING"
)

// Code returns the CLI status code.
func (s State) Code() int {
	switch s {
	case OK:
		return 0
	case Warn:
		return 1
	case Critical:
		return 2
	case Building:
		return 4
	default:
		return 3
	}
}

// Metrics preserves null for measurements that were not possible.
type Metrics struct {
	Expected   *int     `json:"expected"`
	Present    *int     `json:"present"`
	Missing    *int     `json:"missing"`
	Unexpected *int     `json:"unexpected"`
	Coverage   *float64 `json:"coverage"`
}

func metrics(c Counts) Metrics {
	return Metrics{&c.Expected, &c.Present, &c.Missing, &c.Unexpected, c.Coverage()}
}

// Area reports a policy alias, never a directory name inferred from the vault.
type Area struct {
	Name string `json:"name"`
	Metrics
}

// Report is the public coverage v1 contract. Only MissingPaths is opt-in.
type Report struct {
	SchemaVersion int       `json:"schema_version"`
	ObservedAt    time.Time `json:"observed_at"`
	State         State     `json:"state"`
	Reasons       []string  `json:"reasons"`
	SnapshotID    *string   `json:"snapshot_id"`
	PolicyHash    string    `json:"policy_hash"`
	Metrics
	Stale         *int     `json:"stale"`
	Failures      *int     `json:"index_failures"`
	WithoutChunks *int     `json:"without_chunks"`
	Vectors       *Vectors `json:"vector_readiness"`
	Scopes        []Area   `json:"scopes"`
	Build         *Build   `json:"build"`
	MissingPaths  []string `json:"missing_paths,omitempty"`
	Event         string   `json:"event,omitempty"`
	lossKey       string
}

// PolicyHash includes only fields in the typed local profile.
func PolicyHash(cfg Config) string {
	canonical := func(paths []string) []string {
		out := slices.Clone(paths)
		for i, path := range out {
			out[i] = norm.NFC.String(path)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	cfg.Include, cfg.Exclude = canonical(cfg.Include), canonical(cfg.Exclude)
	data, _ := json.Marshal(cfg)
	return digest(string(data))
}

// Measure never starts the indexer, opens note bodies, or calls a model.
func Measure(ctx context.Context, cfg Config, details bool, at time.Time) Report {
	r, _ := Inspect(ctx, cfg, details, at)
	return r
}

// Inspect returns the same publication used for the report, for local drift checks.
func Inspect(ctx context.Context, cfg Config, details bool, at time.Time) (Report, *Snapshot) {
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	r := Report{SchemaVersion: 1, ObservedAt: at.UTC(), State: Unknown, Reasons: []string{}, Scopes: []Area{}, PolicyHash: PolicyHash(cfg)}
	inv, err := Scan(ctx, cfg)
	if err != nil {
		var collision *Collision
		if errors.As(err, &collision) {
			r.Reasons = append(r.Reasons, "path_collision")
		}
		for _, reason := range []string{"directory_unreadable", "metadata_unavailable", "not_downloaded", "symlink_skipped", "git_rules_unavailable"} {
			if strings.Contains(err.Error(), reason) {
				r.Reasons = append(r.Reasons, reason)
			}
		}
		if len(r.Reasons) == 0 {
			r.Reasons = append(r.Reasons, "vault_unavailable")
		}
		if ctx.Err() != nil {
			r.Reasons = append(r.Reasons, "timeout")
		}
		return r, nil
	}
	n := len(inv.Expected)
	r.Expected = &n
	s, err := ReadSnapshot(ctx, cfg.Database)
	if err != nil {
		reason := err.Error()
		if ctx.Err() != nil {
			reason = "timeout"
		}
		r.Reasons = append(r.Reasons, reason)
		return r, nil
	}
	if (cfg.Engine == "native") != (s.Settings["index_schema_version"] == "ork-1") {
		r.Reasons = append(r.Reasons, "engine_mismatch")
		return r, nil
	}
	if cfg.Engine == "native" {
		if id, e := cfg.VaultID(); e != nil || id != s.Settings["vault_id"] {
			r.Reasons = append(r.Reasons, "vault_mismatch")
			return r, nil
		}
	}
	return assess(ctx, cfg, details, inv, s, r), s
}

func assess(ctx context.Context, cfg Config, details bool, inv *Inventory, s *Snapshot, r Report) Report {
	r.Build = &s.Build
	if s.ID == "" {
		r.State = Building
		r.Reasons = []string{"first_build"}
		return r
	}
	r.SnapshotID = &s.ID
	result, err := Compare(inv.Expected, s.Paths, cfg.Scopes)
	if err != nil {
		r.Reasons = append(r.Reasons, "invalid_or_ambiguous_path")
		return r
	}
	r.Metrics = metrics(result.Counts)
	if result.Missing > 0 || result.Unexpected > 0 {
		r.lossKey = digest(strings.Join(result.MissingPaths, "\x00") + "\x00\x00" + strings.Join(result.UnexpectedPaths, "\x00"))
	}
	if details {
		r.MissingPaths = result.MissingPaths
	}
	r.Failures, r.WithoutChunks, r.Vectors = s.Failures, s.WithoutChunks, s.Vectors
	critical, unknown, warn := false, false, false
	for _, scope := range result.Scopes {
		r.Scopes = append(r.Scopes, Area{scope.Name, metrics(scope.Counts)})
		if scope.Required && scope.Expected > 0 && scope.Present == 0 {
			critical = true
		}
	}
	if critical {
		r.Reasons = append(r.Reasons, "scope_lost")
	}
	if result.Missing > 0 {
		r.Reasons = append(r.Reasons, "missing")
		warn = result.Missing >= cfg.WarnMissing
	}
	if result.Unexpected > 0 {
		root, e := os.OpenRoot(cfg.Vault)
		kinds := map[string]bool{}
		if e != nil {
			kinds["unknown"] = true
		} else {
			for _, kind := range inv.ClassifyUnexpected(root, result.UnexpectedPaths) {
				kinds[kind] = true
			}
			if root.Close() != nil {
				kinds["unknown"] = true
			}
		}
		for _, kind := range []string{"forbidden", "deleted", "unknown"} {
			if kinds[kind] {
				r.Reasons = append(r.Reasons, "unexpected_"+kind)
			}
		}
		critical = critical || kinds["forbidden"]
		unknown = kinds["unknown"]
		warn = warn || kinds["deleted"]
	}
	stale := 0
	if len(s.Modified) > 0 && result.Present > 0 {
		r.Stale = &stale
		for _, name := range s.Paths {
			key := norm.NFC.String(name)
			if disk, ok := inv.Modified[key]; ok {
				indexed, known := s.Modified[key]
				if !known {
					r.Stale = nil
				} else if disk > indexed+0.001 {
					stale++
				}
			}
		}
	}
	if stale > 0 {
		r.Reasons = append(r.Reasons, "stale")
		warn = warn || stale >= cfg.WarnStale
	}
	if r.Failures != nil && *r.Failures > 0 {
		r.Reasons = append(r.Reasons, "index_failures")
		warn = true
	}
	if r.WithoutChunks != nil && *r.WithoutChunks > 0 {
		r.Reasons = append(r.Reasons, "without_chunks")
		warn = true
	}
	if r.Vectors != nil && r.Vectors.Ready < r.Vectors.Known {
		r.Reasons = append(r.Reasons, "vectors_incomplete")
		warn = true
	}
	if s.Build.Active {
		r.Reasons = append(r.Reasons, "rebuilding")
	}
	if ctx.Err() != nil {
		r.Reasons = append(r.Reasons, "timeout")
		unknown = true
	}
	switch {
	case critical:
		r.State = Critical
	case unknown:
		r.State = Unknown
	case warn:
		r.State = Warn
	case s.Build.Active:
		r.State = Building
	default:
		r.State = OK
	}
	return r
}

func count(n *int) string {
	if n == nil {
		return "N/A"
	}
	return fmt.Sprint(*n)
}
func percent(p *float64) string {
	if p == nil {
		return "N/A"
	}
	return fmt.Sprintf("%.2f%%", (*p)*100)
}

// Render returns one complete record, including the final newline.
func (r Report) Render(format string) ([]byte, error) {
	if format == "json" {
		data, err := json.Marshal(r)
		return append(data, '\n'), err
	}
	if format != "text" {
		return nil, errors.New("unsupported format")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s", r.ObservedAt.Format(time.RFC3339Nano), r.State)
	if r.Event != "" {
		fmt.Fprintf(&b, " event=%s", r.Event)
	}
	fmt.Fprintf(&b, " expected=%s present=%s missing=%s unexpected=%s stale=%s coverage=%s\n", count(r.Expected), count(r.Present), count(r.Missing), count(r.Unexpected), count(r.Stale), percent(r.Coverage))
	for _, a := range r.Scopes {
		fmt.Fprintf(&b, "%s %s/%s %s missing=%s unexpected=%s\n", a.Name, count(a.Present), count(a.Expected), percent(a.Coverage), count(a.Missing), count(a.Unexpected))
	}
	if r.Build != nil && r.Build.Active {
		fmt.Fprintf(&b, "staged=%d pending=%s\n", r.Build.Staged, count(r.Build.Pending))
	}
	if r.Vectors != nil {
		fmt.Fprintf(&b, "vectors=%d/%d\n", r.Vectors.Ready, r.Vectors.Known)
	}
	fmt.Fprintf(&b, "index_failures=%s without_chunks=%s\n", count(r.Failures), count(r.WithoutChunks))
	if len(r.Reasons) > 0 {
		fmt.Fprintf(&b, "Причины: %s\n", strings.Join(r.Reasons, ", "))
	}
	for _, path := range r.MissingPaths {
		fmt.Fprintf(&b, "Пропуск: %q\n", path)
	}
	next := map[State]string{OK: "Проверка завершена.", Warn: "Повторите проверку после синхронизации.", Critical: "Сверьте политику и владельца индекса до использования поиска.", Unknown: "Проверьте доступ, схему и наличие WAL.", Building: "Дождитесь публикации и повторите проверку."}
	fmt.Fprintln(&b, next[r.State])
	return []byte(b.String()), nil
}

func (r Report) singleMissing() bool {
	return r.State == Warn && r.Missing != nil && *r.Missing == 1 && slices.Equal(r.Reasons, []string{"missing"})
}
