package coverage

import (
	"strings"
	"testing"

	"github.com/jtprogru/obsidian-rag-kit/internal/fixture"
)

func TestLeakMarkers(t *testing.T) {
	markers := strings.Fields(string(contents(t, "../../testdata/privacy/markers.txt")))
	if len(markers) != 5 {
		t.Fatal("incomplete marker set")
	}
	fixture.AssertNoLeaks(t, []byte("clean"))
	for _, marker := range markers {
		if !fixture.Leaks(t, []byte("clean"+marker)) {
			t.Fatal("marker not detected")
		}
	}
}
