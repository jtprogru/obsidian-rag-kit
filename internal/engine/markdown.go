package engine

import (
	"bytes"
	"errors"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
	"go.yaml.in/yaml/v3"
	"golang.org/x/text/unicode/norm"
)

type fragment struct{ section, body string }
type link struct{ target, kind string }
type document struct {
	title, aliases, status string
	parts                  []fragment
	links                  []link
}

var wiki = regexp.MustCompile(`\[\[([^\[\]\n#|]+)(?:[#|][^\]\n]*)?\]\]`)
var md = goldmark.New()
var errMarkdown = errors.New("не удалось разобрать Markdown или YAML")

func values(raw any) []string {
	var out []string
	switch v := raw.(type) {
	case string:
		out = append(out, v)
	case []any:
		for _, entry := range v {
			if s, ok := entry.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func parse(name string, data []byte) (document, error) {
	var d document
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return d, errMarkdown
	}
	src := strings.ReplaceAll(strings.TrimPrefix(string(data), "\ufeff"), "\r\n", "\n")
	stem := strings.TrimSuffix(path.Base(name), path.Ext(name))
	d.title = stem
	if strings.HasPrefix(src, "---\n") {
		header, rest, found := strings.Cut(src[3:]+"\n", "\n---\n")
		var meta map[string]any
		if !found || len(header) > 256<<10 || yaml.Unmarshal([]byte(header), &meta) != nil {
			return d, errMarkdown
		}
		src = rest
		if title, ok := meta["title"].(string); ok && title != "" {
			d.title = title
		}
		d.status, _ = meta["status"].(string)
		aliases := append(values(meta["aliases"]), values(meta["alias"])...)
		if d.title != stem {
			aliases = append(aliases, stem)
		}
		d.aliases = strings.Join(aliases, " ")
		for _, kind := range []string{"sources", "contradicts", "depends_on", "related", "up"} {
			for _, s := range values(meta[kind]) {
				if m := wiki.FindStringSubmatch(s); m != nil {
					s = m[1]
				}
				d.links = append(d.links, link{s, kind})
			}
		}
	}
	if len(d.title) > 4096 || len(d.aliases) > 32768 {
		return d, errMarkdown
	}
	source := []byte(src)
	root := md.Parser().Parse(text.NewReader(source))
	section := ""
	start := 0
	for node := root.FirstChild(); node != nil; node = node.NextSibling() {
		if h, ok := node.(*ast.Heading); ok && h.Lines().Len() > 0 {
			seg := h.Lines().At(0)
			pos := bytes.LastIndexByte(source[:seg.Start], '\n') + 1
			d.add(section, src[start:pos])
			section = strings.TrimSpace(string(seg.Value(source)))
			start = pos
		}
	}
	d.add(section, src[start:])
	if len(d.parts) == 0 {
		d.add("", d.title)
	}
	// Inline code is a separate subtree; don't turn examples into graph edges.
	var buf strings.Builder
	flush := func() {
		for _, m := range wiki.FindAllStringSubmatch(buf.String(), -1) {
			d.links = append(d.links, link{m[1], "wikilink"})
		}
		buf.Reset()
	}
	err := ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if n.Kind() == ast.KindCodeSpan {
			flush()
			return ast.WalkSkipChildren, nil
		}
		if n.Type() == ast.TypeBlock {
			flush()
		}
		if t, ok := n.(*ast.Text); ok && entering {
			buf.Write(t.Segment.Value(source))
			if t.SoftLineBreak() || t.HardLineBreak() {
				flush()
			}
		}
		return ast.WalkContinue, nil
	})
	flush()
	return d, err
}

func (d *document) add(section, body string) {
	const size = 1200
	r := []rune(strings.TrimSpace(body))
	for len(r) > 0 {
		end := min(len(r), size)
		if end < len(r) {
			for i := end - 1; i >= size/2; i-- {
				if r[i] == '\n' {
					end = i + 1
					break
				}
			}
		}
		if s := strings.TrimSpace(string(r[:end])); s != "" {
			d.parts = append(d.parts, fragment{section, s})
		}
		r = r[end:]
	}
}

// Bare wikilinks resolve only if unambiguous. Never guess between duplicate stems.
func targets(paths []string) map[string]string {
	out := make(map[string]string)
	for _, name := range paths {
		key := norm.NFC.String(strings.TrimSuffix(name, path.Ext(name)))
		for _, k := range []string{key, path.Base(key)} {
			if prev, ok := out[k]; ok && prev != name {
				out[k] = ""
			} else {
				out[k] = name
			}
		}
	}
	return out
}
