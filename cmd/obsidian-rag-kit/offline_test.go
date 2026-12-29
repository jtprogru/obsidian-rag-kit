package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jtprogru/obsidian-rag-kit/internal/audit"
	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
	"github.com/jtprogru/obsidian-rag-kit/internal/fixture"
	"github.com/jtprogru/obsidian-rag-kit/internal/pack"
)

func TestOfflineCLI(t *testing.T) {
	const config = "../../examples/obsidian-rag-kit.json"
	var out, diag bytes.Buffer
	args := []string{"--config", config, "--scope", "manuals"}
	if code := runPack(args, bytes.NewReader(read(t, "../../examples/candidates.json")), &out, &diag); code != 0 || diag.Len() != 0 {
		t.Fatalf("pack: %d %s", code, diag.String())
	}
	var cards pack.Response
	if json.Unmarshal(out.Bytes(), &cards) != nil || len(cards.Cards) != 1 || len(cards.Cards[0].Origins) != 2 || cards.Cards[0].Generated == nil || *cards.Cards[0].Generated {
		t.Fatal("wrong cards")
	}
	out.Reset()
	if code := runPack(args, strings.NewReader("{ORK_CANARY_BODY"), &out, &diag); code != 3 || out.Len() != 0 {
		t.Fatal("accepted broken pack")
	}
	fixture.AssertNoLeaks(t, diag.Bytes())
	diag.Reset()
	if code := run([]string{"coverage", "--config", config, "--watch", "0s"}, &out, &diag); code != 64 {
		t.Fatal("accepted bad watch")
	}
	diag.Reset()
	// Never point a test at a user's local copy of the example index.
	file := t.TempDir() + "/profile.json"
	write(t, file, read(t, config))
	if code := run([]string{"doctor", "--config", file, "--evidence", "../../examples/evidence.json"}, &out, &diag); code != 3 || diag.Len() != 0 {
		t.Fatal("incomplete evidence accepted")
	}
	var report audit.Report
	if json.Unmarshal(out.Bytes(), &report) != nil || report.Drift != coverage.Unknown || report.Writer != coverage.Unknown || report.AllowVector {
		t.Fatal("unsafe audit")
	}
}
