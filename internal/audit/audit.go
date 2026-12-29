// Package audit compares explicit, local observations. It never reads process environments.
package audit

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
	"golang.org/x/text/unicode/norm"
)

// Encoder describes a single compatible query/document space.
type Encoder struct {
	Space         string `json:"space"`
	Model         string `json:"model"`
	Revision      string `json:"revision"`
	Dimension     int    `json:"dimension"`
	Document      string `json:"document_template"`
	Query         string `json:"query_template"`
	Pooling       string `json:"pooling"`
	Normalization string `json:"normalization"`
	Metric        string `json:"metric"`
}

// Profile stores only allowlisted settings and non-secret provenance identifiers.
type Profile struct {
	Vault      string   `json:"vault"`
	Database   string   `json:"database"`
	Include    []string `json:"include_patterns"`
	Ignore     []string `json:"ignore_patterns"`
	Git        *bool    `json:"respect_gitignore"`
	Chunk      int      `json:"chunk_tokens"`
	Context    int      `json:"context_length"`
	Schema     string   `json:"schema"`
	Encoder    Encoder  `json:"encoder"`
	Provider   string   `json:"provider"`
	Endpoint   string   `json:"endpoint_id"`
	Runtime    string   `json:"runtime"`
	OHS        string   `json:"ohs"`
	Snapshot   string   `json:"snapshot_id"`
	PolicyHash string   `json:"policy_hash"`
}

// Evidence is supplied for one client; missing layers must stay nil.
type Evidence struct {
	Owner    *Profile `json:"owner"`
	Launch   *Profile `json:"launch"`
	Runtime  *Profile `json:"runtime"`
	Manifest *Profile `json:"manifest"`
}

// Difference uses fingerprints to keep paths, model endpoints and patterns private.
type Difference struct {
	Source   string         `json:"source"`
	Field    string         `json:"field"`
	Owner    string         `json:"owner_fingerprint"`
	Observed string         `json:"observed_fingerprint"`
	Areas    []string       `json:"affected_scopes,omitempty"`
	State    coverage.State `json:"state"`
}

// Report separates path coverage and vector safety. No writer guarantee is implied.
type Report struct {
	Coverage      coverage.Report `json:"index"`
	State         coverage.State  `json:"state"`
	Drift         coverage.State  `json:"configuration_drift"`
	Compatibility coverage.State  `json:"embedding_compatibility"`
	AllowVector   bool            `json:"vector_allowed"`
	Writer        coverage.State  `json:"single_writer"`
	Differences   []Difference    `json:"differences"`
	Next          string          `json:"next"`
}

func fingerprint(value string) string {
	if value == "" {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(value)))
}
func positive(n int) string {
	if n <= 0 {
		return ""
	}
	return strconv.Itoa(n)
}
func rules(values []string) string {
	if values == nil {
		return ""
	}
	v := slices.Clone(values)
	for i, rule := range v {
		v[i] = norm.NFC.String(rule)
	}
	slices.Sort(v)
	data, _ := json.Marshal(slices.Compact(v))
	return string(data)
}
func boolean(value *bool) string {
	if value == nil {
		return ""
	}
	return strconv.FormatBool(*value)
}
func parseRules(value string) []string {
	var rules []string
	if json.Unmarshal([]byte(value), &rules) != nil {
		return nil
	}
	return rules
}
func merge(a, b coverage.State) coverage.State {
	if a == coverage.Critical || b == coverage.Critical {
		return coverage.Critical
	}
	if a == coverage.Unknown || b == coverage.Unknown {
		return coverage.Unknown
	}
	if b != coverage.OK {
		return b
	}
	return a
}

// Check compares all observations with the owner, never one client with itself.
func Check(cfg coverage.Config, index coverage.Report, s *coverage.Snapshot, e Evidence) Report {
	r := Report{Coverage: index, Drift: coverage.OK, Compatibility: coverage.OK, Writer: coverage.Unknown, Differences: []Difference{}, Next: "Сверьте источники расхождений и права писателя. Не запускайте перестройку автоматически."}
	if e.Owner == nil {
		e.Owner = &Profile{}
	}
	o := e.Owner
	compare := func(source, field, want, got string, vector bool) {
		if want != "" && want == got {
			return
		}
		state := coverage.Critical
		if want == "" || got == "" || field == "query_template" || field == "snapshot_id" {
			state = coverage.Unknown
		}
		d := Difference{Source: source, Field: field, Owner: fingerprint(want), Observed: fingerprint(got), State: state}
		if field == "ignore_patterns" || field == "include_patterns" {
			a, b := parseRules(want), parseRules(got)
			for _, scope := range cfg.Scopes {
				for _, pattern := range []string{scope.Path, scope.Path + "/", scope.Path + "/**"} {
					if slices.Contains(a, pattern) != slices.Contains(b, pattern) {
						d.Areas = append(d.Areas, scope.Name)
						break
					}
				}
			}
		}
		r.Differences = append(r.Differences, d)
		r.Drift = merge(r.Drift, state)
		if vector {
			r.Compatibility = merge(r.Compatibility, state)
		}
	}
	location := func(source, field, want, got string) {
		a, ea := os.Stat(want)
		b, eb := os.Stat(got)
		if ea != nil || eb != nil {
			compare(source, field, want, "", false)
		} else if !os.SameFile(a, b) {
			compare(source, field, want, got, false)
		}
	}
	compare("owner", "policy_hash", coverage.PolicyHash(cfg), o.PolicyHash, false)
	location("owner", "vault", cfg.Vault, o.Vault)
	location("owner", "database", cfg.Database, o.Database)
	compare("owner", "respect_gitignore", strconv.FormatBool(cfg.Git == "respect"), boolean(o.Git), false)
	compare("owner", "schema", "1", o.Schema, false)
	compare("owner", "ohs", "0.17.11", o.OHS, false)
	id := ""
	if index.SnapshotID != nil {
		id = *index.SnapshotID
	}
	for _, layer := range []struct {
		name string
		p    *Profile
	}{{"launch", e.Launch}, {"runtime", e.Runtime}, {"manifest", e.Manifest}} {
		name, p := layer.name, layer.p
		if p == nil {
			compare(name, "layer", "required", "", true)
			continue
		}
		if name != "launch" && (id == "" || p.Snapshot != id) {
			compare(name, "snapshot_id", id, p.Snapshot, true)
			if name == "manifest" {
				continue
			}
		}
		if name == "manifest" {
			compare(name, "policy_hash", o.PolicyHash, p.PolicyHash, false)
		}
		location(name, "vault", cfg.Vault, p.Vault)
		location(name, "database", cfg.Database, p.Database)
		compare(name, "include_patterns", rules(o.Include), rules(p.Include), false)
		compare(name, "ignore_patterns", rules(o.Ignore), rules(p.Ignore), false)
		compare(name, "respect_gitignore", boolean(o.Git), boolean(p.Git), false)
		compare(name, "chunk_tokens", positive(o.Chunk), positive(p.Chunk), false)
		compare(name, "context_length", positive(o.Context), positive(p.Context), false)
		compare(name, "schema", o.Schema, p.Schema, false)
		compare(name, "ohs", o.OHS, p.OHS, false)
		compare(name, "provider", o.Provider, p.Provider, false)
		compare(name, "endpoint_id", o.Endpoint, p.Endpoint, false)
		compare(name, "runtime", o.Runtime, p.Runtime, false)
		x, y := o.Encoder, p.Encoder
		compare(name, "space", x.Space, y.Space, true)
		compare(name, "model", x.Model, y.Model, true)
		if x.Revision != "" || y.Revision != "" {
			compare(name, "revision", x.Revision, y.Revision, true)
		}
		compare(name, "dimension", positive(x.Dimension), positive(y.Dimension), true)
		compare(name, "document_template", x.Document, y.Document, true)
		compare(name, "query_template", x.Query, y.Query, true)
		compare(name, "pooling", x.Pooling, y.Pooling, true)
		compare(name, "normalization", x.Normalization, y.Normalization, true)
		compare(name, "metric", x.Metric, y.Metric, true)
	}
	if s == nil || s.ID == "" || s.ID != id {
		compare("sqlite", "publication", "required", "", true)
	} else {
		m := s.Settings
		location("sqlite", "vault", cfg.Vault, m["vault_path"])
		compare("sqlite", "schema", o.Schema, m["index_schema_version"], false)
		compare("sqlite", "ignore_patterns", rules(o.Ignore), rules(parseRules(m["ignore_patterns"])), false)
		if m["signature_ignore"] != "" && rules(parseRules(m["signature_ignore"])) != rules(parseRules(m["ignore_patterns"])) {
			compare("sqlite.signature", "ignore_patterns", rules(o.Ignore), rules(parseRules(m["signature_ignore"])), false)
		}
		compare("sqlite", "include_patterns", rules(o.Include), rules(parseRules(m["include_patterns"])), false)
		git := map[string]string{"0": "false", "1": "true"}[m["respect_gitignore"]]
		compare("sqlite", "respect_gitignore", boolean(o.Git), git, false)
		compare("sqlite", "chunk_tokens", positive(o.Chunk), m["chunk_tokens"], false)
		compare("sqlite", "context_length", positive(o.Context), m["context_length"], false)
		compare("sqlite", "model", o.Encoder.Model, m["embedding_model"], true)
		compare("sqlite", "dimension", positive(o.Encoder.Dimension), m["embedding_dim"], true)
	}
	r.State = merge(index.State, r.Drift)
	r.AllowVector = r.State == coverage.OK && r.Compatibility == coverage.OK && index.Vectors != nil && index.Vectors.Known > 0 && index.Vectors.Ready == index.Vectors.Known
	return r
}

// ValidTemplate checks a synthetic boundary sample, not the configured model name alone.
func ValidTemplate(model, role, text string) bool {
	if role != "query" && role != "document" {
		return false
	}
	switch model {
	case "nomic":
		prefix := "search_" + role + ": "
		return strings.HasPrefix(text, prefix) && len(text) > len(prefix) && strings.Count(text, "search_query:")+strings.Count(text, "search_document:") == 1
	case "qwen3":
		if role == "document" {
			return text != "" && !strings.Contains(text, "Instruct:") && !strings.Contains(text, "Query:")
		}
		return strings.HasPrefix(text, "Instruct: ") && strings.Count(text, "Instruct:") == 1 && strings.Count(text, "Query:") == 1 && strings.Contains(text, "\nQuery:") && !strings.HasSuffix(text, "Query:")
	}
	return false
}
