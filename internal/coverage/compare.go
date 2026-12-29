// Package coverage compares vault-relative paths with published index entries.
package coverage

import (
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Scope selects one or more directory trees. A dot selects root files only.
type Scope struct {
	Name     string   `json:"name"`
	Path     string   `json:"path,omitempty"`
	Paths    []string `json:"paths,omitempty"`
	Required bool     `json:"required"`
}

// Contains matches the whole relative directory, not a neighboring prefix.
func (s Scope) Contains(key string) bool {
	key = norm.NFC.String(key)
	contains := func(dir string) bool {
		if dir == "." {
			return !strings.Contains(key, "/")
		}
		return strings.HasPrefix(key, norm.NFC.String(dir)+"/")
	}
	if s.Path != "" {
		return contains(s.Path)
	}
	return slices.ContainsFunc(s.Paths, contains)
}

// Counts describes unique paths, not rows or chunks.
type Counts struct {
	Expected, Present, Missing, Unexpected int
}

// Coverage returns the fraction present, or nil for an empty denominator.
func (c Counts) Coverage() *float64 {
	if c.Expected == 0 {
		return nil
	}
	value := float64(c.Present) / float64(c.Expected)
	return &value
}

// ScopeCounts keeps the configured order, including empty scopes.
type ScopeCounts struct {
	Scope
	Counts
}

// Result keeps original spellings for local diagnostics only.
type Result struct {
	Counts
	Scopes                        []ScopeCounts
	MissingPaths, UnexpectedPaths []string `json:"-"`
}

// Collision identifies ambiguous spellings without printing paths in errors.
type Collision struct {
	Source, First, Second string
}

func (c *Collision) Error() string { return c.Source + ": Unicode path collision" }

func validRelative(path string) bool {
	return fs.ValidPath(path) && !strings.ContainsAny(path, "\\\x00")
}

func pathSet(source string, paths []string) (map[string]string, error) {
	set := make(map[string]string, len(paths))
	for _, path := range paths {
		if !validRelative(path) || path == "." {
			return nil, fmt.Errorf("%s: invalid relative path", source)
		}
		key := norm.NFC.String(path)
		if first, ok := set[key]; ok && first != path {
			return nil, &Collision{source, first, path}
		}
		set[key] = path
	}
	return set, nil
}

// Compare counts each key once overall, even when scopes overlap.
func Compare(expected, published []string, scopes []Scope) (Result, error) {
	e, err := pathSet("expected", expected)
	if err != nil {
		return Result{}, err
	}
	i, err := pathSet("published", published)
	if err != nil {
		return Result{}, err
	}
	r := Result{Scopes: make([]ScopeCounts, len(scopes))}
	for j, scope := range scopes {
		r.Scopes[j].Scope = scope
	}
	for key, path := range e {
		_, present := i[key]
		if !present {
			r.MissingPaths = append(r.MissingPaths, path)
		}
		r.count(key, true, present)
	}
	for key, path := range i {
		if _, ok := e[key]; !ok {
			r.UnexpectedPaths = append(r.UnexpectedPaths, path)
			r.count(key, false, true)
		}
	}
	slices.Sort(r.MissingPaths)
	slices.Sort(r.UnexpectedPaths)
	return r, nil
}

func (r *Result) count(key string, expected, published bool) {
	r.add(expected, published)
	for j := range r.Scopes {
		if r.Scopes[j].Contains(key) {
			r.Scopes[j].add(expected, published)
		}
	}
}

func (c *Counts) add(expected, published bool) {
	if !expected {
		c.Unexpected++
		return
	}
	c.Expected++
	if published {
		c.Present++
	} else {
		c.Missing++
	}
}
