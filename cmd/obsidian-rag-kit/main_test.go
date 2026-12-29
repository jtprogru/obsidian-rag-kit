package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestHelp(t *testing.T) {
	var out, diag bytes.Buffer
	if code := run([]string{"--help"}, &out, &diag); code != 0 || !strings.Contains(out.String(), "покрытия") || diag.Len() != 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), diag.String())
	}
	out.Reset()
	if code := run([]string{"not-a-command"}, &out, &diag); code == 0 || out.Len() != 0 || diag.Len() == 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), diag.String())
	}
}
