package parse

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/viridarius/treesitter/internal/parity"
	"github.com/viridarius/treesitter/internal/text"
	"github.com/viridarius/treesitter/internal/tree"
)

func pointAt(b []byte, off int) text.Point {
	var row, col uint32
	for i := 0; i < off && i < len(b); i++ {
		if b[i] == '\n' {
			row++
			col = 0
		} else {
			col++
		}
	}
	return text.Point{Row: row, Column: col}
}

func applyTextEdit(b []byte, start, oldEnd int, insert string) []byte {
	out := make([]byte, 0, len(b)-(oldEnd-start)+len(insert))
	out = append(out, b[:start]...)
	out = append(out, insert...)
	out = append(out, b[oldEnd:]...)
	return out
}

func makeEdit(b []byte, start, oldEnd int, insert string) (tree.InputEdit, []byte) {
	newEnd := start + len(insert)
	newText := applyTextEdit(b, start, oldEnd, insert)
	return tree.InputEdit{
		StartByte:   uint32(start),
		OldEndByte:  uint32(oldEnd),
		NewEndByte:  uint32(newEnd),
		StartPoint:  pointAt(b, start),
		OldEndPoint: pointAt(b, oldEnd),
		// NewEndPoint is a point in the edited document: derive it from the
		// inserted text so inserts containing newlines get the right row/column.
		NewEndPoint: pointAt(newText, newEnd),
	}, newText
}

// collectNodeRows walks the full visible node table of tree, every column the
// package exposes (kind/alias/grammarKind, named, spans and byte+point
// coordinates, error/missing/hasError, field, extras, supertypes, depth/index).
func collectNodeRows(t *testing.T, tr *tree.Tree) []parity.NodeTableRow {
	t.Helper()
	var rows []parity.NodeTableRow
	n, err := parity.WalkNodeTable(tr, "case", func(row parity.NodeTableRow) error {
		rows = append(rows, row)
		return nil
	})
	if err != nil {
		t.Fatalf("WalkNodeTable: %v", err)
	}
	if n != len(rows) {
		t.Fatalf("WalkNodeTable count=%d emitted=%d", n, len(rows))
	}
	return rows
}

func nodeTableRowsDigest(t *testing.T, rows []parity.NodeTableRow) string {
	t.Helper()
	var buf bytes.Buffer
	w := parity.NewNodeTableJSONLWriter(&buf)
	for i := range rows {
		if err := w.WriteRow(rows[i]); err != nil {
			t.Fatalf("WriteRow(%d): %v", i, err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatalf("node table flush: %v", err)
	}
	return sha256Hex(buf.String())
}

// compareFullNodeRows requires every column of every node-table row of the
// incremental tree to equal a fresh full parse of the same text, so point-only
// (row/column) regressions cannot pass behind an equal S-expression.
func compareFullNodeRows(t *testing.T, incTree, fullTree *tree.Tree) {
	t.Helper()
	incRows := collectNodeRows(t, incTree)
	fullRows := collectNodeRows(t, fullTree)
	if len(incRows) != len(fullRows) {
		t.Fatalf("node row count inc=%d full=%d", len(incRows), len(fullRows))
	}
	incDigest := nodeTableRowsDigest(t, incRows)
	fullDigest := nodeTableRowsDigest(t, fullRows)
	if incDigest != fullDigest {
		t.Errorf("node-table digest inc=%s full=%s", incDigest, fullDigest)
	}
	for i := range fullRows {
		if !reflect.DeepEqual(incRows[i], fullRows[i]) {
			t.Fatalf("node row %d differs:\n inc : %+v\n full: %+v", i, incRows[i], fullRows[i])
		}
	}
}

func collectHandles(a *tree.Arena, root tree.Handle) []tree.Handle {
	if root == 0 {
		return nil
	}
	var out []tree.Handle
	stack := []tree.Handle{root}
	for len(stack) > 0 {
		h := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		out = append(out, h)
		kids := a.Children(h)
		for i := len(kids) - 1; i >= 0; i-- {
			stack = append(stack, kids[i])
		}
	}
	return out
}

func TestFreshTreeReleaseLeavesNoRefs(t *testing.T) {
	l := loadGrammar(t)
	src := []byte("package main\n\nfunc main() {\n\tx := 1\n\t_ = x\n}\n")
	tr := parseText(t, l, string(src))
	a := tr.Arena()
	if !tr.Root().IsInline() && a.RefCount(tr.Root()) != 1 {
		t.Fatalf("fresh root refCount = %d, want 1", a.RefCount(tr.Root()))
	}
	nodes := collectHandles(a, tr.Root())
	tr.Release()
	nonzero := 0
	for _, n := range nodes {
		if !n.IsInline() && a.RefCount(n) != 0 {
			nonzero++
		}
	}
	if nonzero != 0 {
		t.Fatalf("%d of %d subtree nodes still have refCount > 0 after Tree.Release", nonzero, len(nodes))
	}
	if tl, ac := a.Owners(); tl != 0 || ac != 0 {
		t.Fatalf("arena owners after release = %d/%d, want 0/0", tl, ac)
	}
}

//nolint:gocognit // incremental edit corpus matrix.
func TestIncrementalEditsEqualFullParse(t *testing.T) {
	l := loadGrammar(t)
	base := []byte("package mine\n\n// doc\nfunc add(a, b int) int {\n\treturn a + b // sum\n}\n\nvar s = \"hello\"\n")
	type editCase struct {
		name   string
		start  int
		oldEnd int
		insert string
	}
	cases := []editCase{
		{"insert-at-zero", 0, 0, "// header\n"},
		{"insert-in-identifier", bytes.Index(base, []byte("add")), bytes.Index(base, []byte("add")), "X"},
		{"delete-comment-line", bytes.Index(base, []byte("// doc\n")), bytes.Index(base, []byte("// doc\n")) + len("// doc\n"), ""},
		{"replace-string-body", bytes.Index(base, []byte("hello")), bytes.Index(base, []byte("hello")) + 5, "world!"},
		{"append-eof", len(base), len(base), "\n// tail\n"},
		{"delete-all", 0, len(base), ""},
		{"replace-all", 0, len(base), "package p\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			oldTree := parseText(t, l, string(base))
			oldDigest := oldTree.Digest()
			edit, newText := makeEdit(base, c.start, c.oldEnd, c.insert)
			cp := oldTree.Copy()
			if err := cp.Edit(edit); err != nil {
				t.Fatalf("Edit: %v", err)
			}
			if got := oldTree.Digest(); got != oldDigest {
				t.Fatalf("old snapshot changed by copy edit: %s -> %s", oldDigest, got)
			}
			if cp.Digest() == oldDigest {
				t.Fatalf("edited copy digest unchanged")
			}
			var istats ParseStats
			incTree, err := New(l, nil).ParseWithStats(context.Background(), bytesSource(newText), cp, &istats)
			if err != nil {
				t.Fatalf("ParseIncremental: %v", err)
			}
			if got := oldTree.Digest(); got != oldDigest {
				t.Fatalf("old snapshot changed by incremental parse: %s -> %s", oldDigest, got)
			}
			fullTree := parseText(t, l, string(newText))
			if incTree.Sexp() != fullTree.Sexp() {
				t.Fatalf("incremental sexp != full sexp\ninc:  %s\nfull: %s", incTree.Sexp(), fullTree.Sexp())
			}
			if incTree.HasError() != fullTree.HasError() {
				t.Fatalf("hasError inc=%v full=%v", incTree.HasError(), fullTree.HasError())
			}
			incN, err := parity.WalkNodeTable(incTree, "inc", nil)
			if err != nil {
				t.Fatal(err)
			}
			fullN, err := parity.WalkNodeTable(fullTree, "full", nil)
			if err != nil {
				t.Fatal(err)
			}
			if incN != fullN {
				t.Fatalf("node table count inc=%d full=%d", incN, fullN)
			}
			compareFullNodeRows(t, incTree, fullTree)
			if !incTree.Root().IsInline() && incTree.Arena().RefCount(incTree.Root()) != 1 {
				t.Fatalf("incremental root refCount = %d, want 1", incTree.Arena().RefCount(incTree.Root()))
			}
			all := map[*tree.Arena]map[tree.Handle]bool{}
			for _, tr := range []*tree.Tree{oldTree, cp, incTree, fullTree} {
				m := all[tr.Arena()]
				if m == nil {
					m = map[tree.Handle]bool{}
					all[tr.Arena()] = m
				}
				for _, h := range collectHandles(tr.Arena(), tr.Root()) {
					m[h] = true
				}
			}
			cp.Release()
			incTree.Release()
			fullTree.Release()
			oldTree.Release()
			leaked := 0
			for a, hs := range all {
				for h := range hs {
					if !h.IsInline() && a.RefCount(h) != 0 {
						leaked++
					}
				}
				if tl, ac := a.Owners(); tl != 0 || ac != 0 {
					t.Fatalf("arena owners after releasing all trees = %d/%d, want 0/0", tl, ac)
				}
			}
			if leaked != 0 {
				t.Fatalf("%d subtree nodes leaked a reference after releasing all trees", leaked)
			}
		})
	}
}

//nolint:gocognit // multiline edit case matrix.
func TestIncrementalMultilineInsertFullNodeRows(t *testing.T) {
	l := loadGrammar(t)
	mainSrc := "package main\n\nfunc main() {\n\tx := 1\n\tprintln(x)\n}\n"
	repeated := "package main\n\n" + strings.Repeat("func f(x int) int {\n\treturn x + 1\n}\n\n", 10)
	mainStart := strings.Index(mainSrc, "\tx := 1")
	mainOldEnd := mainStart + len("\tx := 1\n\tprintln(x)\n")

	cases := []struct {
		name          string
		base          string
		start, oldEnd int
		insert        string
	}{
		{
			name:   "insert-statements-mid-function-body",
			base:   mainSrc,
			start:  strings.Index(mainSrc, "println"),
			oldEnd: strings.Index(mainSrc, "println"),
			insert: "line1\nline2\n",
		},
		{
			name:   "insert-comments-before-functions",
			base:   repeated,
			start:  strings.Index(repeated, "func f"),
			oldEnd: strings.Index(repeated, "func f"),
			insert: "// line1\n// line2\n",
		},
		{
			name:   "replace-multiline-block-with-multiline-text",
			base:   mainSrc,
			start:  mainStart,
			oldEnd: mainOldEnd,
			insert: "\ta := 1\n\tb := 2\n\tprintln(a + b)\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.start < 0 || tc.oldEnd < tc.start {
				t.Fatalf("bad edit indices start=%d oldEnd=%d", tc.start, tc.oldEnd)
			}
			base := []byte(tc.base)
			edit, newText := makeEdit(base, tc.start, tc.oldEnd, tc.insert)
			wantEnd := pointAt(newText, int(edit.NewEndByte))
			if edit.NewEndPoint != wantEnd {
				t.Fatalf("InputEdit.NewEndPoint = %+v, want %+v (point in edited text at NewEndByte=%d; insert=%q)",
					edit.NewEndPoint, wantEnd, edit.NewEndByte, tc.insert)
			}
			startPt := pointAt(base, tc.start)
			if tc.insert != "" && strings.Contains(tc.insert, "\n") &&
				edit.NewEndPoint.Row == startPt.Row && edit.NewEndPoint.Column > startPt.Column {
				t.Fatalf("multi-line insert point stayed on start row: start=%+v end=%+v", startPt, edit.NewEndPoint)
			}

			oldTree := parseText(t, l, string(base))
			defer oldTree.Release()
			cp := oldTree.Copy()
			oldDigest := oldTree.Digest()
			if err := cp.Edit(edit); err != nil {
				cp.Release()
				t.Fatalf("Edit: %v", err)
			}
			if cp.Digest() == oldDigest {
				cp.Release()
				t.Fatal("Edit did not change the copy")
			}
			var istats ParseStats
			incTree, err := New(l, nil).ParseWithStats(context.Background(), bytesSource(newText), cp, &istats)
			if err != nil {
				cp.Release()
				t.Fatalf("ParseWithStats: %v", err)
			}
			defer incTree.Release()
			cp.Release()

			fullTree := parseText(t, l, string(newText))
			defer fullTree.Release()

			if incTree.Sexp() != fullTree.Sexp() {
				t.Fatalf("incremental sexp != full sexp\ninc:  %s\nfull: %s", incTree.Sexp(), fullTree.Sexp())
			}
			if incTree.HasError() != fullTree.HasError() {
				t.Fatalf("hasError inc=%v full=%v", incTree.HasError(), fullTree.HasError())
			}
			compareFullNodeRows(t, incTree, fullTree)
		})
	}
}

func TestReusableNodeCursor(t *testing.T) {
	l := loadGrammar(t)
	a := tree.NewArena()
	ln1 := text.Length{Bytes: 1, Extent: text.Point{Row: 0, Column: 1}}
	idSym := l.SymbolForName("identifier", true)
	rootSym := l.SymbolForName("source_file", true)
	mkLeaf := func() tree.Handle {
		return a.NewLeaf(l, idSym, text.LengthZero(), ln1, 0, 1, false, false, false, false)
	}
	mkNode := func(kids ...tree.Handle) tree.Handle {
		return a.NewNode(l, rootSym, kids, 0)
	}
	a1, a2 := mkLeaf(), mkLeaf()
	an := mkNode(a1, a2)
	b := mkLeaf()
	rootNode := mkNode(an, b)

	var r reusableNode
	r.reset(a, rootNode)
	if r.tree() != an || r.byteOffset() != 0 {
		t.Fatalf("reset = tree %v off %d, want a@0", r.tree(), r.byteOffset())
	}
	if !r.descend() || r.tree() != a1 || r.byteOffset() != 0 {
		t.Fatalf("descend to first leaf failed: tree=%v off=%d", r.tree(), r.byteOffset())
	}
	r.advance()
	if r.tree() != a2 || r.byteOffset() != 1 {
		t.Fatalf("advance to a2 failed: tree=%v off=%d", r.tree(), r.byteOffset())
	}
	r.advance()
	if r.tree() != b || r.byteOffset() != 2 {
		t.Fatalf("advance to b failed: tree=%v off=%d", r.tree(), r.byteOffset())
	}
	r.advance()
	if r.tree() != 0 {
		t.Fatalf("advance past end = %v, want 0", r.tree())
	}
	r.reset(a, rootNode)
	r.advancePastLeaf()
	if r.tree() != a2 || r.byteOffset() != 1 {
		t.Fatalf("advancePastLeaf = %v off=%d, want a2@1", r.tree(), r.byteOffset())
	}
}

func TestDigestChangesWithSoleOwnerEdit(t *testing.T) {
	l := loadGrammar(t)
	src := []byte("package p\nvar x = 1\n")
	tr := parseText(t, l, string(src))
	before := tr.Digest()
	edit, _ := makeEdit(src, len(src), len(src), "\n")
	if err := tr.Edit(edit); err != nil {
		t.Fatalf("Edit: %v", err)
	}
	if tr.Digest() == before {
		t.Fatal("digest did not change after in-place sole-owner edit")
	}
	tr.Release()
}
