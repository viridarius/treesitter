package parse

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/viridarius/treesitter/internal/parity"
)

func TestDefaultLimitsFormula(t *testing.T) {
	for _, n := range []int{0, 1, 7, 1024, 1048576} {
		got := DefaultLimits(n)
		wantWork := uint64(1_000_000) + 512*uint64(n)
		wantNodes := uint64(65_536) + 64*uint64(n)
		if got.MaxWorkOps != wantWork || got.MaxNodes != wantNodes {
			t.Fatalf("DefaultLimits(%d) = %+v, want work=%d nodes=%d", n, got, wantWork, wantNodes)
		}
	}
	if DefaultLimits(-5) != DefaultLimits(0) {
		t.Fatalf("DefaultLimits(-5) = %+v, want DefaultLimits(0)", DefaultLimits(-5))
	}
	if maxVersionCount != 6 || maxVersionCountOverflow != 4 {
		t.Fatalf("C version limits = %d + %d, want 6 + 4 (parser.c:77-78)", maxVersionCount, maxVersionCountOverflow)
	}
}

func syntheticCapInput(n int) []byte {
	var b strings.Builder
	b.WriteString("package p\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "var v%d = %d\n", i, i)
	}
	return []byte(b.String())
}

func TestSyntheticWorkCapReturnsBoundedError(t *testing.T) {
	l := loadGrammar(t)
	input := syntheticCapInput(200)
	var base ParseStats
	tr, err := New(l, nil).ParseWithStats(context.Background(), bytesSource(input), nil, &base)
	if err != nil {
		t.Fatalf("default parse: %v", err)
	}
	tr.Release()
	if base.WorkOps == 0 || base.WorkOps > base.WorkLimit {
		t.Fatalf("baseline work ops = %d, limit = %d", base.WorkOps, base.WorkLimit)
	}
	if base.NodesCreated == 0 || base.NodesCreated > base.NodeLimit {
		t.Fatalf("baseline nodes created = %d, limit = %d", base.NodesCreated, base.NodeLimit)
	}

	lim := DefaultLimits(len(input))
	lim.MaxWorkOps = base.WorkOps / 2
	var st ParseStats
	tr, err = New(l, &lim).ParseWithStats(context.Background(), bytesSource(input), nil, &st)
	if tr != nil {
		t.Fatalf("tree returned on work-cap exhaustion")
	}
	if !errors.Is(err, ErrWorkLimit) {
		t.Fatalf("error = %v, want ErrWorkLimit", err)
	}
	if !strings.Contains(err.Error(), "work limit exceeded") || !strings.Contains(err.Error(), "parser ops") {
		t.Fatalf("unexpected error message: %v", err)
	}
	if st.WorkOps != lim.MaxWorkOps+1 {
		t.Fatalf("work ops at abort = %d, want limit+1 (%d)", st.WorkOps, lim.MaxWorkOps+1)
	}
	if st.WorkLimit != lim.MaxWorkOps || st.NodeLimit != lim.MaxNodes {
		t.Fatalf("stats limits = %+v, want %+v", st, lim)
	}
}

func TestSyntheticNodeCapReturnsBoundedError(t *testing.T) {
	l := loadGrammar(t)
	input := syntheticCapInput(100)
	var base ParseStats
	tr, err := New(l, nil).ParseWithStats(context.Background(), bytesSource(input), nil, &base)
	if err != nil {
		t.Fatalf("default parse: %v", err)
	}
	tr.Release()
	if base.NodesCreated < 4 {
		t.Fatalf("synthetic input created only %d nodes", base.NodesCreated)
	}

	lim := DefaultLimits(len(input))
	lim.MaxNodes = base.NodesCreated / 2
	var st ParseStats
	tr, err = New(l, &lim).ParseWithStats(context.Background(), bytesSource(input), nil, &st)
	if tr != nil {
		t.Fatalf("tree returned on node-cap exhaustion")
	}
	if !errors.Is(err, ErrNodeLimit) {
		t.Fatalf("error = %v, want ErrNodeLimit", err)
	}
	if !strings.Contains(err.Error(), "node limit exceeded") || !strings.Contains(err.Error(), "nodes created") {
		t.Fatalf("unexpected error message: %v", err)
	}
	if st.NodesCreated != lim.MaxNodes {
		t.Fatalf("nodes created at abort = %d, want exactly limit %d", st.NodesCreated, lim.MaxNodes)
	}
}

func TestLimitsZeroFieldDefaultsAndReset(t *testing.T) {
	l := loadGrammar(t)
	input := syntheticCapInput(20)

	var defaultStats ParseStats
	tr, err := New(l, nil).ParseWithStats(context.Background(), bytesSource(input), nil, &defaultStats)
	if err != nil {
		t.Fatal(err)
	}
	tr.Release()

	// Zero MaxNodes selects the default node cap; non-zero MaxWorkOps is exact.
	onlyWork := Limits{MaxWorkOps: defaultStats.WorkOps}
	var st ParseStats
	tr, err = New(l, &onlyWork).ParseWithStats(context.Background(), bytesSource(input), nil, &st)
	if err != nil {
		t.Fatal(err)
	}
	tr.Release()
	if st.WorkLimit != onlyWork.MaxWorkOps {
		t.Fatalf("work limit = %d, want exact %d", st.WorkLimit, onlyWork.MaxWorkOps)
	}
	if st.NodeLimit != DefaultLimits(len(input)).MaxNodes {
		t.Fatalf("zero node cap = %d, want default %d", st.NodeLimit, DefaultLimits(len(input)).MaxNodes)
	}

	// Zero MaxWorkOps selects the default work cap; non-zero MaxNodes is exact.
	onlyNodes := Limits{MaxNodes: defaultStats.NodesCreated}
	tr, err = New(l, &onlyNodes).ParseWithStats(context.Background(), bytesSource(input), nil, &st)
	if err != nil {
		t.Fatal(err)
	}
	tr.Release()
	if st.NodeLimit != onlyNodes.MaxNodes {
		t.Fatalf("node limit = %d, want exact %d", st.NodeLimit, onlyNodes.MaxNodes)
	}
	if st.WorkLimit != DefaultLimits(len(input)).MaxWorkOps {
		t.Fatalf("zero work cap = %d, want default %d", st.WorkLimit, DefaultLimits(len(input)).MaxWorkOps)
	}

	// Counters reset between calls on one parser: the same input parses twice
	// with identical counters, and a cap-aborted call leaves the parser usable.
	p := New(l, &Limits{MaxWorkOps: defaultStats.WorkOps, MaxNodes: defaultStats.NodesCreated})
	var s1, s2 ParseStats
	tr1, err := p.ParseWithStats(context.Background(), bytesSource(input), nil, &s1)
	if err != nil {
		t.Fatalf("first capped parse: %v", err)
	}
	tr1.Release()
	tr2, err := p.ParseWithStats(context.Background(), bytesSource(input), nil, &s2)
	if err != nil {
		t.Fatalf("second capped parse: %v", err)
	}
	tr2.Release()
	if s1.WorkOps != s2.WorkOps || s1.NodesCreated != s2.NodesCreated {
		t.Fatalf("counters did not reset: %+v vs %+v", s1, s2)
	}

	tiny := []byte("package p\n")
	var tinyStats ParseStats
	trTiny, err := New(l, nil).ParseWithStats(context.Background(), bytesSource(tiny), nil, &tinyStats)
	if err != nil {
		t.Fatal(err)
	}
	trTiny.Release()
	pFail := New(l, &Limits{MaxWorkOps: tinyStats.WorkOps, MaxNodes: 1 << 20})
	if tr, err := pFail.Parse(context.Background(), bytesSource(input), nil); tr != nil || !errors.Is(err, ErrWorkLimit) {
		t.Fatalf("capped parse = %v, %v; want ErrWorkLimit", tr, err)
	}
	tr3, err := pFail.Parse(context.Background(), bytesSource(tiny), nil)
	if err != nil {
		t.Fatalf("parse after aborted call: %v", err)
	}
	tr3.Release()
}

func TestRobustnessDeepNestingAndLongLineUnderDefaultCaps(t *testing.T) {
	l := loadGrammar(t)
	for _, id := range []string{
		"go/robustness/robust-05-deep-nesting.go",
		"go/robustness/robust-06-long-line.go",
	} {
		input := readCorpus(t, id)
		var st ParseStats
		tr, err := New(l, nil).ParseWithStats(context.Background(), bytesSource(input), nil, &st)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if st.WorkOps > st.WorkLimit || st.NodesCreated > st.NodeLimit {
			t.Fatalf("%s: over cap: work %d/%d nodes %d/%d", id, st.WorkOps, st.WorkLimit, st.NodesCreated, st.NodeLimit)
		}
		if st.WorkLimit != DefaultLimits(len(input)).MaxWorkOps || st.NodeLimit != DefaultLimits(len(input)).MaxNodes {
			t.Fatalf("%s: limits %d/%d not from DefaultLimits(%d)", id, st.WorkLimit, st.NodeLimit, len(input))
		}
		n, werr := parity.WalkNodeTable(tr, id, nil)
		if werr != nil {
			t.Fatalf("%s: WalkNodeTable: %v", id, werr)
		}
		if n <= 0 {
			t.Fatalf("%s: node table walk returned %d rows", id, n)
		}
		t.Logf("%s: bytes=%d work=%d/%d nodes=%d/%d maxVersions=%d rows=%d hasError=%v",
			id, len(input), st.WorkOps, st.WorkLimit, st.NodesCreated, st.NodeLimit, st.MaxStackVersions, n, tr.HasError())
		tr.Release()
	}
}

func TestRobustnessCorpusWithinDefaultCaps(t *testing.T) {
	l := loadGrammar(t)
	dir := corpusPath("go/robustness")
	ids, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) == 0 {
		t.Skipf("private spike corpus unavailable at %s", dir)
	}
	ids = append(ids, corpusPath("go/utf8/utf8_fixture.go"))
	if len(ids) != 10 {
		t.Fatalf("robustness/utf8 file count = %d, want 10", len(ids))
	}
	for _, path := range ids {
		input, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		var st ParseStats
		tr, err := New(l, nil).ParseWithStats(context.Background(), bytesSource(input), nil, &st)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if st.WorkOps > st.WorkLimit || st.NodesCreated > st.NodeLimit {
			t.Fatalf("%s: over cap work %d/%d nodes %d/%d", path, st.WorkOps, st.WorkLimit, st.NodesCreated, st.NodeLimit)
		}
		if st.MaxStackVersions > maxVersionCount+maxVersionCountOverflow {
			t.Fatalf("%s: max stack versions %d > C cap %d", path, st.MaxStackVersions, maxVersionCount+maxVersionCountOverflow)
		}
		rows, werr := parity.WalkNodeTable(tr, filepath.Base(path), nil)
		if werr != nil {
			t.Fatalf("%s: WalkNodeTable: %v", path, werr)
		}
		t.Logf("%s: bytes=%d work=%d/%d nodes=%d/%d maxVersions=%d rows=%d hasError=%v",
			filepath.Base(path), len(input), st.WorkOps, st.WorkLimit, st.NodesCreated, st.NodeLimit,
			st.MaxStackVersions, rows, tr.HasError())
		tr.Release()
	}
}

func TestIncrementalCapAbortIsBounded(t *testing.T) {
	l := loadGrammar(t)
	src := syntheticCapInput(50)
	old := parseText(t, l, string(src))
	defer old.Release()
	edit, newText := makeEdit(src, len(src), len(src), "var extra = 1\n")
	cp := old.Copy()
	if err := cp.Edit(edit); err != nil {
		defer cp.Release()
		t.Fatalf("Edit: %v", err)
	}
	defer cp.Release()
	lim := DefaultLimits(len(newText))
	lim.MaxWorkOps = 10
	var st ParseStats
	tr, err := New(l, &lim).ParseWithStats(context.Background(), bytesSource(newText), cp, &st)
	if tr != nil {
		t.Fatalf("tree returned on incremental work-cap exhaustion")
	}
	if !errors.Is(err, ErrWorkLimit) {
		t.Fatalf("incremental cap error = %v, want ErrWorkLimit", err)
	}
	if st.WorkOps != lim.MaxWorkOps+1 {
		t.Fatalf("incremental work ops at abort = %d, want %d", st.WorkOps, lim.MaxWorkOps+1)
	}
}

func TestVersionLimitsOnGLRProbes(t *testing.T) {
	l := loadGrammar(t)
	for _, id := range []string{
		"go/glr/glr-01-conversion-vs-call.go",
		"go/glr/glr-02-generic-call.go",
		"go/glr/glr-05-parameter-declaration.go",
		"go/glr/glr-09-dynamic-precedence-map-type.go",
		"go/glr/glr-10-dynamic-precedence-index-generic.go",
		"go/glr/glr-11-dynamic-precedence-conversion.go",
	} {
		input := readCorpus(t, id)
		var st ParseStats
		tr, err := New(l, nil).ParseWithStats(context.Background(), bytesSource(input), nil, &st)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		tr.Release()
		if st.MaxStackVersions < 2 {
			t.Errorf("%s: MaxStackVersions = %d, GLR probe never forked", id, st.MaxStackVersions)
		}
		if st.MaxStackVersions > maxVersionCount+maxVersionCountOverflow {
			t.Errorf("%s: MaxStackVersions = %d > C version cap %d", id, st.MaxStackVersions, maxVersionCount+maxVersionCountOverflow)
		}
		t.Logf("%s: work=%d nodes=%d maxVersions=%d", id, st.WorkOps, st.NodesCreated, st.MaxStackVersions)
	}
}
