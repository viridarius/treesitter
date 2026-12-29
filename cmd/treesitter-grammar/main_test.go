package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/viridarius/treesitter/internal/lang/codec"
)

const (
	testUpstreamSHA = "1547678a9da59885853f5f5cc8a99cc203fa2e2c"
	parserCPath     = "../../testdata/grammar/tree-sitter-go/parser.c"
	artifactPath    = "../../testdata/grammar/go.tsgrammar"
)

func TestRegenerationMatchesCommittedArtifact(t *testing.T) {
	committed, err := os.ReadFile(artifactPath)
	if err != nil {
		t.Fatalf("read committed artifact: %v", err)
	}
	dir := t.TempDir()
	first := filepath.Join(dir, "first.tsgrammar")
	second := filepath.Join(dir, "second.tsgrammar")
	for _, out := range []string{first, second} {
		var stdout, stderr bytes.Buffer
		code := run([]string{"-in", parserCPath, "-out", out, "-upstream-sha", testUpstreamSHA}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("run(%s) exited %d: %s", out, code, stderr.String())
		}
		if !strings.Contains(stdout.String(), "extract: ok") {
			t.Errorf("run(%s) stdout missing ok line:\n%s", out, stdout.String())
		}
	}
	a, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(second)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("two runs produced different artifact bytes")
	}
	if !bytes.Equal(a, committed) {
		t.Fatalf("regenerated artifact (%d bytes) differs from committed testdata artifact (%d bytes)", len(a), len(committed))
	}
}

func TestGeneratorVersionOverride(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "custom.tsgrammar")
	var stdout, stderr bytes.Buffer
	code := run([]string{"-in", parserCPath, "-out", out, "-upstream-sha", testUpstreamSHA, "-generator-version", "9.9.9"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("run exited %d: %s", code, stderr.String())
	}
	custom, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := os.ReadFile(artifactPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(custom, committed) {
		t.Fatal("artifact with a custom -generator-version should differ from the default artifact")
	}
	if _, err := codec.Decode(custom); err != nil {
		t.Fatalf("Decode(custom artifact): %v", err)
	}
}

func TestRunUsageErrors(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out.tsgrammar")
	cases := []struct {
		name string
		args []string
		want int
	}{
		{"no-args", nil, 2},
		{"missing-out", []string{"-in", parserCPath, "-upstream-sha", testUpstreamSHA}, 2},
		{"missing-sha", []string{"-in", parserCPath, "-out", out}, 2},
		{"missing-in", []string{"-out", out, "-upstream-sha", testUpstreamSHA}, 2},
		{"extra-arg", []string{"-in", parserCPath, "-out", out, "-upstream-sha", testUpstreamSHA, "extra"}, 2},
		{"unknown-flag", []string{"-bogus"}, 2},
		{"help", []string{"-h"}, 0},
		{"missing-file", []string{"-in", filepath.Join(dir, "nope.c"), "-out", out, "-upstream-sha", testUpstreamSHA}, 1},
	}
	for _, c := range cases {
		var stdout, stderr bytes.Buffer
		if got := run(c.args, &stdout, &stderr); got != c.want {
			t.Errorf("%s: exit = %d, want %d (stderr: %s)", c.name, got, c.want, stderr.String())
		}
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("usage errors should not create the output file")
	}
}
