package engine

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
	"github.com/jtprogru/obsidian-rag-kit/internal/embedding"
	"golang.org/x/text/unicode/norm"
)

var ErrQuery = errors.New("проверьте запрос, режим, область и лимит")

type Query struct {
	Queries []string `json:"queries" jsonschema:"От одного до восьми вариантов вопроса"`
	Mode    string   `json:"mode,omitempty" jsonschema:"auto, lexical, semantic или hybrid"`
	Status  string   `json:"status,omitempty" jsonschema:"Точное значение status в YAML"`
	Limit   int      `json:"limit,omitempty" jsonschema:"От 1 до 50, по умолчанию 10"`
}

type Hit struct {
	Path      string  `json:"path"`
	Section   string  `json:"section,omitempty"`
	Text      string  `json:"excerpt,omitempty"`
	Score     float64 `json:"score,omitempty"`
	Relation  string  `json:"relation,omitempty"`
	Direction string  `json:"direction,omitempty"`
	row       int64
}

type Result struct {
	Mode       string `json:"mode"`
	Warning    string `json:"warning,omitempty"`
	Generation int    `json:"generation"`
	Results    []Hit  `json:"results"`
}

func (q Query) Valid() bool {
	if len(q.Queries) == 0 || len(q.Queries) > 8 || q.Limit < 0 || q.Limit > 50 || len(q.Status) > 256 || !slices.Contains([]string{"", "auto", "lexical", "semantic", "hybrid"}, q.Mode) {
		return false
	}
	for _, s := range q.Queries {
		if len(s) > 2048 || strings.TrimSpace(s) == "" || !utf8.ValidString(s) {
			return false
		}
	}
	return true
}

// A reader cannot widen the CLI's allowlist, even if an old snapshot contains more paths.
func allowed(ctx context.Context, c coverage.Config, scope string) (map[string]bool, error) {
	var area *coverage.Scope
	if scope != "" {
		for i := range c.Scopes {
			if c.Scopes[i].Name == scope {
				area = &c.Scopes[i]
				break
			}
		}
		if area == nil {
			return nil, ErrQuery
		}
	}
	inv, err := coverage.Scan(ctx, c)
	if err != nil {
		return nil, ErrScan
	}
	out := make(map[string]bool, len(inv.Expected))
	for _, name := range inv.Expected {
		if area == nil || area.Contains(name) {
			out[name] = true
		}
	}
	return out, nil
}

func read(ctx context.Context, c coverage.Config, fn func(*sql.Tx, manifest) error) error {
	file, err := location(c, false)
	if err != nil || !verified(file) {
		return ErrStorage
	}
	db, err := open(ctx, file, false)
	if err != nil {
		return err
	}
	defer closeHandle(db)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	m, err := readManifest(ctx, tx, c)
	if err != nil {
		return err
	}
	if m.policy != policyHash(c) {
		return ErrPolicy
	}
	return fn(tx, m)
}

func policyHash(c coverage.Config) string {
	// File identity is checked separately; relative/absolute CLI spellings are equivalent.
	return coverage.PolicyHash(coverage.Config{Include: c.Include, Exclude: c.Exclude, Git: c.Git, Scopes: c.Scopes})
}

// Check verifies the published local manifest without contacting a model.
func Check(ctx context.Context, c coverage.Config) error {
	return CheckSnapshot(ctx, c, nil)
}

// CheckSnapshot also rejects a publication change between coverage and doctor.
func CheckSnapshot(ctx context.Context, c coverage.Config, s *coverage.Snapshot) error {
	return read(ctx, c, func(_ *sql.Tx, m manifest) error {
		if s != nil && !s.Matches(c.Database, strconv.Itoa(m.generation)) {
			return ErrChanged
		}
		if m.space != space(c) {
			return ErrSpace
		}
		return nil
	})
}

func Search(ctx context.Context, c coverage.Config, scope string, q Query) (Result, error) {
	if !q.Valid() {
		return Result{}, ErrQuery
	}
	if q.Limit == 0 {
		q.Limit = 10
	}
	permit, err := allowed(ctx, c, scope)
	if err != nil {
		return Result{}, err
	}
	r := Result{Mode: q.Mode, Results: []Hit{}}
	if q.Mode == "auto" || q.Mode == "" {
		r.Mode = "lexical"
		if c.Embedding != nil {
			r.Mode = "hybrid"
		}
	}
	var vectors [][]float32
	if r.Mode != "lexical" {
		// Don't pin the read transaction while the model runs.
		if c.Embedding == nil {
			return Result{}, ErrNoModel
		}
		if err = Check(ctx, c); err != nil {
			return Result{}, err
		}
		client, e := embedding.New(ctx, *c.Embedding, c.Timeout)
		if e == nil {
			vectors, e = client.Embed(ctx, embedding.Query, q.Queries)
		}
		if e != nil {
			if r.Mode != "hybrid" || !errors.Is(e, embedding.ErrUnavailable) {
				return Result{}, e
			}
			r.Mode = "lexical"
			r.Warning = "Модель недоступна, выполнен только лексический поиск."
		}
	}
	err = read(ctx, c, func(tx *sql.Tx, m manifest) error {
		if vectors != nil && m.space != space(c) {
			return ErrSpace
		}
		r.Generation = m.generation
		combined := map[string]Hit{}
		merge := func(hits []Hit) {
			for i, h := range hits {
				prev, seen := combined[h.Path]
				if !seen {
					prev = h
					prev.Score = 0
				}
				prev.Score += 1 / float64(61+i)
				combined[h.Path] = prev
			}
		}
		if r.Mode != "semantic" {
			for _, query := range q.Queries {
				hits, err := lexical(ctx, tx, permit, q.Status, query)
				if err != nil {
					return err
				}
				merge(hits)
			}
		}
		if vectors != nil {
			lists, err := semantic(ctx, tx, permit, q.Status, vectors)
			if err != nil {
				return err
			}
			for _, hits := range lists {
				merge(hits)
			}
		}
		r.Results = rank(combined, q.Limit)
		for i, h := range r.Results {
			var section, body string
			if err := tx.QueryRowContext(ctx, "SELECT section,body FROM chunks JOIN terms ON terms.rowid=chunks.id WHERE chunks.id=?", h.row).Scan(&section, &body); err != nil {
				return err
			}
			r.Results[i].Section = clip(section, 160)
			r.Results[i].Text = clip(body, 360)
		}
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	return r, nil
}

func clip(s string, n int) string { r := []rune(s); return string(r[:min(len(r), n)]) }

func rank(best map[string]Hit, n int) []Hit {
	hits := make([]Hit, 0, len(best))
	for _, h := range best {
		hits = append(hits, h)
	}
	slices.SortFunc(hits, func(a, b Hit) int {
		if a.Score == b.Score {
			return cmp.Compare(a.Path, b.Path)
		}
		return cmp.Compare(b.Score, a.Score)
	})
	return hits[:min(n, len(hits))]
}

var token = regexp.MustCompile(`[\pL\pN\pM]+`)

func lexical(ctx context.Context, tx *sql.Tx, permit map[string]bool, status, query string) ([]Hit, error) {
	words := token.FindAllString(norm.NFC.String(query), 64)
	if len(words) == 0 {
		return nil, nil
	}
	for i, w := range words {
		words[i] = `"` + w + `"`
	}
	rows, err := tx.QueryContext(ctx, `SELECT n.path,c.id FROM terms JOIN chunks c ON c.id=terms.rowid JOIN notes n ON n.id=c.note_id WHERE terms MATCH ? AND (?='' OR n.status=?) ORDER BY bm25(terms,8,5,1),n.path,c.id`, strings.Join(words, " OR "), status, status)
	if err != nil {
		return nil, err
	}
	defer closeHandle(rows)
	seen := map[string]bool{}
	var hits []Hit
	for rows.Next() {
		var h Hit
		if err := rows.Scan(&h.Path, &h.row); err != nil {
			return nil, err
		}
		if permit[h.Path] && !seen[h.Path] {
			seen[h.Path] = true
			hits = append(hits, h)
			if len(hits) == 100 {
				break
			}
		}
	}
	return hits, rows.Err()
}

func semantic(ctx context.Context, tx *sql.Tx, permit map[string]bool, status string, queries [][]float32) ([][]Hit, error) {
	rows, err := tx.QueryContext(ctx, `SELECT n.path,c.id,c.vector FROM chunks c JOIN notes n ON n.id=c.note_id WHERE (?='' OR n.status=?) ORDER BY c.id`, status, status)
	if err != nil {
		return nil, err
	}
	defer closeHandle(rows)
	best := make([]map[string]Hit, len(queries))
	for i := range best {
		best[i] = map[string]Hit{}
	}
	for rows.Next() {
		var name string
		var row int64
		var b sql.RawBytes
		if err := rows.Scan(&name, &row, &b); err != nil {
			return nil, err
		}
		if !permit[name] {
			continue
		}
		if len(b) != 4*len(queries[0]) {
			return nil, ErrVectors
		}
		for i, q := range queries {
			var score, norm2 float64
			for j, x := range q {
				v := float64(math.Float32frombits(binary.LittleEndian.Uint32(b[j*4:])))
				score += float64(x) * v
				norm2 += v * v
			}
			if math.IsNaN(norm2) || math.Abs(norm2-1) > 0.001 {
				return nil, ErrVectors
			}
			if h, ok := best[i][name]; !ok || h.Score < score {
				best[i][name] = Hit{Path: name, row: row, Score: score}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	lists := make([][]Hit, len(best))
	for i, b := range best {
		lists[i] = rank(b, 100)
	}
	return lists, nil
}

func Related(ctx context.Context, c coverage.Config, scope, source string, limit int) (Result, error) {
	if limit < 1 || limit > 50 {
		return Result{}, ErrQuery
	}
	permit, err := allowed(ctx, c, scope)
	if err != nil {
		return Result{}, err
	}
	if !permit[source] {
		return Result{}, ErrQuery
	}
	r := Result{Mode: "graph", Results: []Hit{}}
	err = read(ctx, c, func(tx *sql.Tx, m manifest) error {
		r.Generation = m.generation
		rows, err := tx.QueryContext(ctx, "SELECT path FROM notes ORDER BY path")
		if err != nil {
			return err
		}
		defer closeHandle(rows)
		var paths []string
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				return err
			}
			paths = append(paths, p)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if !slices.Contains(paths, source) {
			return ErrQuery
		}
		lookup := targets(paths)
		edges, err := tx.QueryContext(ctx, `SELECT path,target,kind FROM links JOIN notes ON note_id=notes.id ORDER BY path,target,kind`)
		if err != nil {
			return err
		}
		defer closeHandle(edges)
		for edges.Next() {
			var from, key, kind string
			if err := edges.Scan(&from, &key, &kind); err != nil {
				return err
			}
			to := lookup[key]
			if !permit[from] || !permit[to] || from == to {
				continue
			}
			switch source {
			case from:
				r.Results = append(r.Results, Hit{Path: to, Relation: kind, Direction: "out"})
			case to:
				r.Results = append(r.Results, Hit{Path: from, Relation: kind, Direction: "in"})
			}
			if len(r.Results) >= limit {
				break
			}
		}
		return edges.Err()
	})
	if err != nil {
		return Result{}, err
	}
	return r, nil
}
