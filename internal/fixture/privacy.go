package fixture

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// Leaks reports any marker from the shared synthetic privacy fixture.
func Leaks(t *testing.T, data []byte) bool {
	t.Helper()
	markers, err := os.ReadFile("../../testdata/privacy/markers.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range strings.Fields(string(markers)) {
		if bytes.Contains(data, []byte(marker)) {
			return true
		}
	}
	return false
}

// AssertNoLeaks checks an output channel without copying its contents to logs.
func AssertNoLeaks(t *testing.T, data []byte) {
	t.Helper()
	if Leaks(t, data) {
		t.Fatal("privacy marker in output")
	}
}
