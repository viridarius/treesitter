package tree

import (
	"testing"

	"github.com/viridarius/treesitter/internal/text"
)

// TestEqualOccurrenceIdentity checks Node.Equal on shared subtrees: two
// occurrences in one tree that share one immutable subtree handle at different
// positions are distinct; an unedited Copy's nodes are never equal to the
// original's; the zero Node is null and equal only to another null node.
func TestEqualOccurrenceIdentity(t *testing.T) {
	l := loadGrammar(t)
	rootSym := l.SymbolForName("source_file", true)
	idSym := l.SymbolForName("identifier", true)
	ln1 := text.Length{Bytes: 1, Extent: text.Point{Row: 0, Column: 1}}

	// Shared inline leaf: two child slots with identical packed handle bits.
	rec := NewRecycler()
	s := rec.AcquireFresh()
	a := s.Arena()
	leaf := a.NewLeaf(l, idSym, text.LengthZero(), ln1, 0, 1, false, false, false, false)
	root := a.NewNode(l, rootSym, []Handle{leaf, leaf}, 0)
	tr := s.FinishSuccess(root, l, nil)
	n0, n1 := tr.RootNode().Child(0), tr.RootNode().Child(1)
	if n0.IsNull() || n1.IsNull() {
		t.Fatal("expected two visible children")
	}
	if n0.Equal(n1) {
		t.Fatal("shared inline leaf at two positions compared Equal")
	}
	if !n0.Equal(n0) || !n1.Equal(n1) { //nolint:gocritic // self-equality is the contract under test.
		t.Fatal("node must equal itself")
	}
	cp := tr.Copy()
	if cp.RootNode().Equal(tr.RootNode()) || cp.RootNode().Child(0).Equal(n0) {
		t.Fatal("Copy node compared Equal to the original tree's node")
	}
	var nullA, nullB Node
	if !nullA.IsNull() || !nullA.Equal(nullB) || nullA.Equal(n0) || n0.Equal(nullA) {
		t.Fatal("null node equality contract violated")
	}
	cp.Release()
	tr.Release()

	// Shared heap occurrence: one ERROR heap leaf in two child slots.
	s2 := rec.AcquireFresh()
	a2 := s2.Arena()
	errLeaf := a2.NewError(l, 'x', text.LengthZero(), ln1, 0, 1)
	a2.Retain(errLeaf)
	root2 := a2.NewNode(l, rootSym, []Handle{errLeaf, errLeaf}, 0)
	tr2 := s2.FinishSuccess(root2, l, nil)
	e0, e1 := tr2.RootNode().Child(0), tr2.RootNode().Child(1)
	if e0.IsNull() || e1.IsNull() || !e0.IsError() || !e1.IsError() {
		t.Fatal("expected two visible ERROR children")
	}
	if e0.Equal(e1) {
		t.Fatal("shared heap subtree at two positions compared Equal")
	}
	if !e0.Equal(e0) || e0.StartByte() != 0 || e0.EndByte() != 1 || e1.StartByte() != 1 || e1.EndByte() != 2 { //nolint:gocritic // self-equality is the contract under test.
		t.Fatalf("shared occurrences lost their own spans: e0=%d..%d e1=%d..%d", e0.StartByte(), e0.EndByte(), e1.StartByte(), e1.EndByte())
	}
	tr2.Release()

	if got := len(rec.Idle()); got != 1 {
		t.Fatalf("idle arenas = %d, want 1 (the second session reused the collected arena)", got)
	}
}
