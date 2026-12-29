// Package pack compacts explicitly scoped local search results. It has no search backend.
package pack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"unicode"

	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
	"go.yaml.in/yaml/v3"
	"golang.org/x/text/unicode/norm"
)

// Request is a normalized, private envelope, not arbitrary tools or shell instructions.
type Request struct {
	Question string   `json:"question"`
	Source   string   `json:"source"`
	Relation string   `json:"relation"`
	Branches []Branch `json:"branches"`
}

// Branch records one ranked route. Scores from different routes are not comparable.
type Branch struct {
	Route   string `json:"route"`
	Results []Hit  `json:"results"`
}

// Hit intentionally discards snippets, scores, bodies and arbitrary backend fields.
type Hit struct {
	Path     string `json:"path"`
	Relation string `json:"relation"`
}

// Origin preserves the one-based rank before merging or filtering.
type Origin struct {
	Route string `json:"route"`
	Rank  int    `json:"rank_in_route"`
}

// Card is a bounded pointer to an original, not an assertion of truth.
type Card struct {
	Path       string   `json:"path"`
	Origins    []Origin `json:"origins"`
	Status     *string  `json:"status"`
	Kind       *string  `json:"abstract_kind"`
	Abstract   *string  `json:"abstract"`
	Generated  *bool    `json:"ai_generated"`
	Confidence *string  `json:"confidence"`
	Warning    string   `json:"warning,omitempty"`
}

// Response carries either five cards or one page of graph paths.
type Response struct {
	Cards      []Card   `json:"cards,omitempty"`
	Paths      []string `json:"paths,omitempty"`
	More       bool     `json:"more"`
	Incomplete bool     `json:"incomplete"`
}

// Run reads one bounded message. Permission comes from the operator, never from hits.
func Run(ctx context.Context, cfg coverage.Config, allowed []string, page int, in io.Reader) (Response, error) {
	invalid := errors.New("invalid or inaccessible pack input")
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(in, limit+1))
	var req Request
	if err != nil || len(data) > limit || json.Unmarshal(data, &req) != nil {
		return Response{}, invalid
	}
	return Build(ctx, cfg, allowed, page, req)
}

// Build compacts candidates from either stdin or the native index.
func Build(ctx context.Context, cfg coverage.Config, allowed []string, page int, req Request) (Response, error) {
	invalid := errors.New("invalid or inaccessible pack input")
	if len(req.Question) > 2048 || len(req.Branches) == 0 || len(req.Branches) > 8 || len(allowed) == 0 || page < 0 {
		return Response{}, invalid
	}
	var scopes []coverage.Scope
	for _, name := range allowed {
		j := slices.IndexFunc(cfg.Scopes, func(s coverage.Scope) bool { return s.Name == name })
		if j < 0 {
			return Response{}, invalid
		}
		scopes = append(scopes, cfg.Scopes[j])
	}
	inv, err := coverage.Scan(ctx, cfg)
	if err != nil {
		return Response{}, invalid
	}
	onDisk := map[string]string{}
	for _, name := range inv.Expected {
		if slices.ContainsFunc(scopes, func(s coverage.Scope) bool { return s.Contains(name) }) {
			onDisk[norm.NFC.String(name)] = name
		}
	}
	source := norm.NFC.String(req.Source)
	if source != "" && onDisk[source] == "" {
		return Response{}, invalid
	}
	var out Response
	type candidate struct {
		path  string
		score int
	}
	origins := map[string][]Origin{}
	lists := make([][]candidate, len(req.Branches))
	routes := map[string]bool{}
	terms := words(req.Question)
	for j, b := range req.Branches {
		if !slices.Contains([]string{"title", "knowledge", "history", "journal", "project", "graph", "policy", "lexical", "semantic", "hybrid"}, b.Route) || routes[b.Route] || b.Results == nil || (b.Route == "graph" && source == "") || (page > 0 && b.Route != "graph") {
			return Response{}, invalid
		}
		routes[b.Route] = true
		seen := map[string]bool{}
		for k, h := range b.Results {
			if b.Route != "graph" && k >= 10 {
				break
			}
			key := norm.NFC.String(h.Path)
			name := onDisk[key]
			if name == "" {
				out.Incomplete = true
				continue
			}
			if key == source || seen[key] {
				continue
			}
			seen[key] = true
			origins[name] = append(origins[name], Origin{b.Route, k + 1})
			score := 0
			if b.Route == "graph" && page == 0 {
				score = matches(terms, name)
				if req.Relation != "" && req.Relation == h.Relation {
					score += len(terms) + 1
				}
			}
			lists[j] = append(lists[j], candidate{name, score})
		}
		slices.SortStableFunc(lists[j], func(a, b candidate) int { return b.score - a.score })
	}
	if page > 0 {
		const size = 10
		if page > max(1, (len(lists[0])+size-1)/size) {
			return Response{}, invalid
		}
		start := (page - 1) * size
		end := min(start+size, len(lists[0]))
		for _, c := range lists[0][start:end] {
			out.Paths = append(out.Paths, c.path)
		}
		out.More = end < len(lists[0])
		return out, nil
	}
	root, err := os.OpenRoot(cfg.Vault)
	if err != nil {
		return Response{}, invalid
	}
	defer func() { _ = root.Close() }()
	used := map[string]bool{}
	for pos := 0; pos < 10 && len(out.Cards) < 5; pos++ {
		for _, list := range lists {
			if pos >= len(list) || len(out.Cards) >= 5 {
				continue
			}
			name := list[pos].path
			if used[name] {
				continue
			}
			used[name] = true
			if ctx.Err() != nil {
				return Response{}, invalid
			}
			c := Card{Path: name, Origins: origins[name]}
			c.load(root, terms)
			if c.Warning != "" {
				out.Incomplete = true
			}
			out.Cards = append(out.Cards, c)
		}
	}
	return out, nil
}

func words(question string) []string {
	return strings.FieldsFunc(strings.ToLower(question), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}
func matches(terms []string, text string) int {
	text = strings.ToLower(text)
	n := 0
	for _, term := range terms {
		if len([]rune(term)) > 2 && strings.Contains(text, term) {
			n++
		}
	}
	return n
}
func clip(s string) string { r := []rune(strings.TrimSpace(s)); return string(r[:min(len(r), 200)]) }

func (c *Card) load(root *os.Root, terms []string) {
	c.Warning = "source_unavailable"
	before, err := root.Lstat(c.Path)
	if err != nil || !before.Mode().IsRegular() {
		return
	}
	f, err := root.Open(c.Path)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) {
		return
	}
	const maxBytes = 32 << 10
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return
	}
	truncated := len(data) > maxBytes
	body := strings.ReplaceAll(string(bytes.TrimPrefix(data[:min(len(data), maxBytes)], []byte{0xef, 0xbb, 0xbf})), "\r\n", "\n")
	var meta struct {
		Status      *string `yaml:"status"`
		Generated   *bool   `yaml:"ai_generated"`
		Confidence  *string `yaml:"confidence"`
		Summary     string  `yaml:"summary"`
		Description string  `yaml:"description"`
	}
	if strings.HasPrefix(body, "---\n") {
		fm, rest, found := strings.Cut(body[3:]+"\n", "\n---\n")
		if !found || yaml.Unmarshal([]byte(fm), &meta) != nil {
			c.Warning = "verify_frontmatter"
			return
		}
		body = rest
	}
	c.Warning = ""
	if meta.Status != nil {
		*meta.Status = clip(*meta.Status)
	}
	if meta.Confidence != nil {
		*meta.Confidence = clip(*meta.Confidence)
	}
	c.Status, c.Generated, c.Confidence = meta.Status, meta.Generated, meta.Confidence
	kind, text := "summary", meta.Summary
	has := func(route string) bool {
		return slices.ContainsFunc(c.Origins, func(o Origin) bool { return o.Route == route })
	}
	switch {
	case has("journal"):
		kind, text = "episode", ""
		best := 0
		for _, p := range strings.Split(body, "\n\n") {
			if n := matches(terms, p); n > best {
				best = n
				text = p
			}
		}
		if text == "" && truncated {
			c.Warning = "verify_original"
		}
	case has("project") || has("history"):
		kind, text = "description", meta.Description
	}
	text = clip(text)
	if text != "" {
		c.Kind, c.Abstract = &kind, &text
	}
}
