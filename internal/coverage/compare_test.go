package coverage

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
)

func TestEqualCountSwap(t *testing.T) {
	for _, tc := range []struct {
		name string
		e, i []string
	}{
		{"swap", []string{"a.md", "b.md"}, []string{"b.md", "c.md"}},
		{"duplicate", []string{"b.md", "b.md", "a.md"}, []string{"c.md", "b.md", "b.md"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Compare(tc.e, tc.i, nil)
			if err != nil || got.Counts != (Counts{2, 1, 1, 1}) || *got.Coverage() != 0.5 ||
				!slices.Equal(got.MissingPaths, []string{"a.md"}) || !slices.Equal(got.UnexpectedPaths, []string{"c.md"}) {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}

func TestEmptyExpected(t *testing.T) {
	got, err := Compare(nil, []string{"c.md"}, []Scope{{Name: "root", Path: "."}})
	if err != nil || got.Counts != (Counts{Unexpected: 1}) || got.Coverage() != nil || got.Scopes[0].Counts != got.Counts {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestScopeLoss(t *testing.T) {
	var expected, published []string
	var scopes []Scope
	want := []Counts{{4790, 4790, 0, 0}, {304, 0, 304, 0}, {1578, 0, 1578, 0}, {2, 2, 0, 0}}
	for j, name := range []string{"knowledge", "archive", "journal", "root"} {
		scope := Scope{Name: name, Path: name, Required: true}
		prefix := name + "/"
		if name == "root" {
			scope.Path, prefix = ".", ""
		}
		scopes = append(scopes, scope)
		for k := range want[j].Expected {
			path := fmt.Sprintf("%s%d.md", prefix, k)
			expected = append(expected, path)
			if k < want[j].Present {
				published = append(published, path)
			}
		}
	}
	got, err := Compare(expected, published, scopes)
	if err != nil || got.Counts != (Counts{6674, 4792, 1882, 0}) || fmt.Sprintf("%.2f", 100**got.Coverage()) != "71.80" {
		t.Fatalf("got %+v, %v", got.Counts, err)
	}
	for j, scope := range scopes {
		if !reflect.DeepEqual(got.Scopes[j], ScopeCounts{scope, want[j]}) {
			t.Errorf("%s: got %+v, want %+v", scope.Name, got.Scopes[j], want[j])
		}
	}
}

func TestCorpusChange(t *testing.T) {
	paths := []string{"a/b/one.md", "a/two.md"}
	scopes := []Scope{{Name: "all", Path: "a"}, {Name: "nested", Path: "a/b"}}
	for _, size := range []int{2, 1} {
		got, err := Compare(paths[:size], paths[:size], scopes)
		if err != nil || got.Counts != (Counts{Expected: size, Present: size}) || got.Scopes[1].Present != 1 {
			t.Fatalf("size %d: %+v, %v", size, got, err)
		}
	}
}

func TestPathIdentity(t *testing.T) {
	const nfc, nfd = "a/й.md", "a/и\u0306.md"
	got, err := Compare([]string{nfc, "b/и\u0306.md"}, []string{nfd, "c/и\u0306.md"}, nil)
	if err != nil || got.Counts != (Counts{2, 1, 1, 1}) || got.MissingPaths[0] != "b/и\u0306.md" || got.UnexpectedPaths[0] != "c/и\u0306.md" {
		t.Fatalf("got %+v, %v", got, err)
	}
	both := []string{nfc, nfd}
	for _, tc := range []struct {
		source string
		e, i   []string
	}{{"expected", both, nil}, {"published", nil, both}} {
		_, err := Compare(tc.e, tc.i, nil)
		var collision *Collision
		if !errors.As(err, &collision) || *collision != (Collision{tc.source, nfc, nfd}) {
			t.Errorf("%s collision: %v", tc.source, err)
		}
	}
	for _, bad := range []string{"", ".", "/x.md", "../x.md", "a/../x.md", "a\\x.md", "a\x00.md"} {
		if _, err := Compare(nil, []string{bad}, nil); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
