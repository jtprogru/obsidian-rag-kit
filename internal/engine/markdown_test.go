package engine

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMarkdown(t *testing.T) {
	d, err := parse("a.md", []byte("\ufeff---\r\nalias: имя\r\nup: '[[x|alias]]'\r\n---\r\n# Начало\r\n[[Guide#test|label]] и `[[code]]`\n\n```\n[[fenced]]\n# Not a heading\n```\n## Дальше\n"+strings.Repeat("ю", 3000)))
	if err != nil || len(d.parts) != 4 || d.parts[0].section != "Начало" || d.parts[3].section != "Дальше" || d.aliases != "имя" || len(d.links) != 2 || d.links[1].target != "Guide" {
		t.Fatal(err, len(d.parts), d.links, d.aliases)
	}
	for _, part := range d.parts {
		if !utf8.ValidString(part.body) || utf8.RuneCountInString(part.body) > 1200 {
			t.Fatal("bad split")
		}
	}
	for _, bad := range []string{"---\nfoo", "---\nfoo: [\n---\n", "\xff"} {
		if _, err := parse("a.md", []byte(bad)); err == nil {
			t.Fatal("bad input accepted")
		}
	}
	m := targets([]string{"a/x.md", "b/x.md", "b/y.md"})
	if m["x"] != "" || m["b/x"] != "b/x.md" || m["y"] != "b/y.md" {
		t.Fatal(m)
	}
}
