// Command treesitter-grammar compiles a tree-sitter generated parser.c (Go
// grammar, ABI 15) into a versioned grammar artifact decoded by the treesitter
// runtime.
//
// Usage:
//
//	treesitter-grammar -in <parser.c> -out <artifact> -upstream-sha <commit>
//
// The output is deterministic: the same parser.c and provenance always produce
// byte-identical artifacts.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/viridarius/treesitter/cmd/treesitter-grammar/internal/extract"
	"github.com/viridarius/treesitter/internal/lang/codec"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("treesitter-grammar", flag.ContinueOnError)
	fs.SetOutput(stderr)
	in := fs.String("in", "", "path to the generated parser.c")
	out := fs.String("out", "", "path of the grammar artifact to write")
	upstream := fs.String("upstream-sha", "", "upstream grammar commit recorded as provenance")
	gen := fs.String("generator-version", codec.GeneratorVersion, "generator version recorded in the artifact")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *in == "" || *out == "" || *upstream == "" || fs.NArg() != 0 {
		return fail(stderr, 2, "usage: treesitter-grammar -in <parser.c> -out <artifact> -upstream-sha <commit> [-generator-version <version>]\n")
	}
	src, err := os.ReadFile(*in)
	if err != nil {
		return fail(stderr, 1, "treesitter-grammar: %v\n", err)
	}
	res, err := extract.Extract(src)
	if err != nil {
		return fail(stderr, 1, "treesitter-grammar: %v\n", err)
	}
	artifact, err := codec.Encode(res.Language, codec.Provenance{
		UpstreamSHA:      *upstream,
		GeneratorVersion: *gen,
	})
	if err != nil {
		return fail(stderr, 1, "treesitter-grammar: %v\n", err)
	}
	//nolint:gosec // generated grammar artifact: not secret data, conventionally world-readable like the testdata copy.
	if err := os.WriteFile(*out, artifact, 0o644); err != nil {
		return fail(stderr, 1, "treesitter-grammar: %v\n", err)
	}
	summary := summarize(*in, len(src), *out, len(artifact), res)
	if _, err := io.WriteString(stdout, summary); err != nil {
		return fail(stderr, 1, "treesitter-grammar: write summary: %v\n", err)
	}
	return 0
}

// fail writes a diagnostic to w and returns code, or 1 when the diagnostic
// itself cannot be written.
func fail(w io.Writer, code int, format string, args ...any) int {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		return 1
	}
	return code
}

func summarize(inPath string, inBytes int, outPath string, outBytes int, res *extract.Result) string {
	l := res.Language
	var b strings.Builder
	fmt.Fprintf(&b, "input: %s (%d bytes)\n", inPath, inBytes)
	fmt.Fprintf(&b, "output: %s (%d bytes)\n", outPath, outBytes)
	fmt.Fprintf(&b, "grammar: %s %d.%d.%d, ABI %d, symbols %d (+%d aliases), tokens %d, states %d (large %d), fields %d, productions %d, supertypes %d\n",
		l.Name, l.Metadata.Major, l.Metadata.Minor, l.Metadata.Patch,
		l.ABIVersion, l.SymbolCount, l.AliasCount, l.TokenCount,
		l.StateCount, l.LargeStateCount, l.FieldCount,
		l.ProductionIDCount, l.SupertypeCount)
	for _, c := range res.Checks {
		fmt.Fprintf(&b, "check: %s\n", c)
	}
	b.WriteString("extract: ok\n")
	return b.String()
}
