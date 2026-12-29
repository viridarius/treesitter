package tree

import (
	"errors"
	"math"
	"testing"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/text"
)

// makeFixedTree builds a leased tree whose root has total size 3 (three
// 1-byte identifier leaves under a source_file root) and extent
// {Row:0, Column:3}.
func makeFixedTree(t *testing.T, l *lang.Language, rec *Recycler) *Tree {
	t.Helper()
	const sizeBytes = 3
	s := rec.AcquireFresh()
	a := s.Arena()
	sym := l.SymbolForName("identifier", true)
	ln1 := text.Length{Bytes: 1, Extent: text.Point{Row: 0, Column: 1}}
	leaves := make([]Handle, sizeBytes)
	for i := range leaves {
		leaves[i] = a.NewLeaf(l, sym, text.LengthZero(), ln1, 0, 1, false, false, false, false)
	}
	root := a.NewNode(l, l.SymbolForName("source_file", true), leaves, 0)
	return s.FinishSuccess(root, l, nil)
}

func pt(row, col uint32) text.Point { return text.Point{Row: row, Column: col} }

func TestEditSubtreePathCopyAndColumnInvalidation(t *testing.T) {
	a := newArena()
	leaf := func(sym lang.Symbol, size text.Length, col bool) Handle {
		idx, r := a.allocRecord()
		r.refCount = 1
		r.size = size
		r.symbol = sym
		r.flags = FlagVisible
		if col {
			r.flags |= FlagDependsOnColumn
		}
		return heapHandle(idx)
	}
	// Child 1 spans a line, so child 2 starts on row 1 while root padding is
	// on row 0 (the root's depends_on_column only reaches to the line break).
	c0 := leaf(1, text.Length{Bytes: 2, Extent: pt(0, 2)}, false)
	c1 := leaf(2, text.Length{Bytes: 3, Extent: pt(1, 1)}, true)
	c2 := leaf(3, text.Length{Bytes: 1, Extent: pt(0, 1)}, false)
	rootSize := text.LengthAdd(text.LengthAdd(a.TotalSize(c0), a.TotalSize(c1)), a.TotalSize(c2))
	idx, rr := a.allocRecord()
	rr.refCount = 1
	rr.size = rootSize
	rr.symbol = 10
	rr.childCount = 3
	rr.flags = FlagVisible | FlagDependsOnColumn
	rr.arm.childStart = a.allocSegment(3)
	copy(a.childSlice(rr), []Handle{c0, c1, c2})
	oldRoot := heapHandle(idx)
	// A copy retains the root (ts_tree_copy), then edits its own root slot.
	a.Retain(oldRoot)
	copyRoot := oldRoot
	var stats EditStats
	// Insert one byte at the start: column_shifted is true.
	edit := editRange{
		start:  text.Length{Bytes: 0, Extent: pt(0, 0)},
		oldEnd: text.Length{Bytes: 0, Extent: pt(0, 0)},
		newEnd: text.Length{Bytes: 1, Extent: pt(0, 1)},
	}
	editSubtree(a, &copyRoot, edit, &stats)
	if copyRoot == oldRoot {
		t.Fatal("edit mutated the shared root in place instead of path-copying")
	}
	if stats.Cloned != 3 {
		t.Fatalf("stats.Cloned = %d, want 3 (root + child 0 + child 1)", stats.Cloned)
	}
	if !a.HasChanges(copyRoot) {
		t.Fatal("edited root lacks has_changes")
	}
	if a.HasChanges(oldRoot) || a.rec(oldRoot).refCount != 1 {
		t.Fatalf("retained old root hasChanges=%v refCount=%d", a.HasChanges(oldRoot), a.rec(oldRoot).refCount)
	}
	if a.Padding(oldRoot) != (text.Length{}) || a.Size(oldRoot) != rootSize {
		t.Fatalf("retained old root padding/size changed: %+v %+v", a.Padding(oldRoot), a.Size(oldRoot))
	}
	if a.Padding(copyRoot) != (text.Length{Bytes: 1, Extent: pt(0, 1)}) {
		t.Fatalf("edited root padding = %+v", a.Padding(copyRoot))
	}
	kids := a.Children(copyRoot)
	if !a.HasChanges(kids[0]) {
		t.Fatal("child 0 (copy of c0) not marked changed")
	}
	if !a.HasChanges(kids[1]) {
		t.Fatal("child 1 not invalidated by depends_on_column")
	}
	if a.HasChanges(kids[2]) || kids[2] != c2 {
		t.Fatal("child 2 (next row) should stay shared and untouched")
	}
	if a.HasChanges(c0) || a.HasChanges(c1) {
		t.Fatal("old children mutated by path-copied edit")
	}
	a.Release(copyRoot)
	a.Release(oldRoot)
	for _, n := range []Handle{oldRoot, c0, c1, c2} {
		if a.rec(n).refCount != 0 {
			t.Fatalf("node refCount=%d after releasing both trees", a.rec(n).refCount)
		}
	}
}

//nolint:gocognit // validation matrix keeps all cases in one table for readability.
func TestEditValidationMatrix(t *testing.T) {
	l := loadGrammar(t)
	rec := NewRecycler()
	checkInvalid := func(t *testing.T, edit InputEdit, want error) {
		t.Helper()
		tr := makeFixedTree(t, l, rec)
		before := tr.Digest()
		if err := tr.Edit(edit); !errors.Is(err, want) {
			t.Errorf("Edit(%+v) error = %v, want %v", edit, err, want)
		}
		if got := tr.Digest(); got != before {
			t.Errorf("invalid edit changed the tree")
		}
		if err := tr.EditAll(edit); !errors.Is(err, want) {
			t.Errorf("EditAll(%+v) error = %v, want %v", edit, err, want)
		}
		if got := tr.Digest(); got != before {
			t.Errorf("invalid EditAll changed the tree")
		}
		tr.Release()
	}

	t.Run("start-after-old-end-byte", func(t *testing.T) {
		checkInvalid(t, InputEdit{
			StartByte: 2, OldEndByte: 1, NewEndByte: 2,
			StartPoint: pt(0, 1), OldEndPoint: pt(0, 2), NewEndPoint: pt(0, 2),
		}, ErrInvalidEdit)
	})
	t.Run("start-point-after-old-end-point", func(t *testing.T) {
		checkInvalid(t, InputEdit{
			StartByte: 1, OldEndByte: 2, NewEndByte: 2,
			StartPoint: pt(0, 2), OldEndPoint: pt(0, 1), NewEndPoint: pt(0, 2),
		}, ErrInvalidEdit)
	})
	t.Run("start-after-new-end-byte", func(t *testing.T) {
		checkInvalid(t, InputEdit{
			StartByte: 2, OldEndByte: 2, NewEndByte: 1,
			StartPoint: pt(0, 1), OldEndPoint: pt(0, 1), NewEndPoint: pt(0, 2),
		}, ErrInvalidEdit)
	})
	t.Run("start-point-after-new-end-point", func(t *testing.T) {
		checkInvalid(t, InputEdit{
			StartByte: 1, OldEndByte: 1, NewEndByte: 2,
			StartPoint: pt(0, 2), OldEndPoint: pt(0, 2), NewEndPoint: pt(0, 1),
		}, ErrInvalidEdit)
	})
	t.Run("old-end-beyond-tree-length", func(t *testing.T) {
		checkInvalid(t, InputEdit{
			StartByte: 1, OldEndByte: 4, NewEndByte: 2,
			StartPoint: pt(0, 1), OldEndPoint: pt(0, 4), NewEndPoint: pt(0, 2),
		}, ErrInvalidEdit)
	})
	t.Run("range-overflow", func(t *testing.T) {
		checkInvalid(t, InputEdit{
			StartByte: 0, OldEndByte: 0, NewEndByte: math.MaxUint32,
			StartPoint: pt(0, 0), OldEndPoint: pt(0, 0), NewEndPoint: pt(0, math.MaxUint32),
		}, ErrRangeOverflow)
	})

	t.Run("valid-boundary-delete", func(t *testing.T) {
		tr := makeFixedTree(t, l, rec)
		before := tr.Digest()
		err := tr.Edit(InputEdit{
			StartByte: 2, OldEndByte: 3, NewEndByte: 3,
			StartPoint: pt(0, 2), OldEndPoint: pt(0, 3), NewEndPoint: pt(0, 2),
		})
		if err != nil {
			t.Fatalf("valid Edit: %v", err)
		}
		if tr.Digest() == before {
			t.Fatal("valid edit did not change the tree")
		}
		tr.Release()
	})
	t.Run("nil-and-zero-tree", func(t *testing.T) {
		var nilTree *Tree
		if err := nilTree.Edit(InputEdit{}); !errors.Is(err, ErrNilTree) {
			t.Errorf("nil Edit error = %v, want ErrNilTree", err)
		}
		if err := nilTree.EditAll(); !errors.Is(err, ErrNilTree) {
			t.Errorf("nil EditAll error = %v, want ErrNilTree", err)
		}
		zero := &Tree{}
		if err := zero.Edit(InputEdit{}); !errors.Is(err, ErrNilTree) {
			t.Errorf("zero Edit error = %v, want ErrNilTree", err)
		}
		if err := zero.EditAll(); !errors.Is(err, ErrNilTree) {
			t.Errorf("zero EditAll error = %v, want ErrNilTree", err)
		}
	})
	t.Run("zero-edits-noop", func(t *testing.T) {
		tr := makeFixedTree(t, l, rec)
		before := tr.Digest()
		if err := tr.EditAll(); err != nil {
			t.Fatalf("EditAll(): %v", err)
		}
		if tr.Digest() != before {
			t.Fatal("zero-edit EditAll changed the tree")
		}
		tr.Release()
	})
}

//nolint:gocognit // atomicity/sequential-coordinate matrix keeps cases together.
func TestEditAllAtomicityAndSequentialCoordinates(t *testing.T) {
	l := loadGrammar(t)
	rec := NewRecycler()

	insertAtOne := InputEdit{
		StartByte: 1, OldEndByte: 1, NewEndByte: 2,
		StartPoint: pt(0, 1), OldEndPoint: pt(0, 1), NewEndPoint: pt(0, 2),
	}
	// Sequential second edit addressed in post-preceding-edit coordinates:
	// after insertAtOne the document is 4 bytes, so appending at byte 4 is
	// valid (it would be beyond the original 3-byte tree).
	appendAtFour := InputEdit{
		StartByte: 4, OldEndByte: 4, NewEndByte: 5,
		StartPoint: pt(0, 4), OldEndPoint: pt(0, 4), NewEndPoint: pt(0, 5),
	}
	appendPastEnd := InputEdit{
		StartByte: 5, OldEndByte: 5, NewEndByte: 5,
		StartPoint: pt(0, 5), OldEndPoint: pt(0, 5), NewEndPoint: pt(0, 5),
	}

	t.Run("sequential-valid", func(t *testing.T) {
		all := makeFixedTree(t, l, rec)
		seq := makeFixedTree(t, l, rec)
		if err := all.EditAll(insertAtOne, appendAtFour); err != nil {
			t.Fatalf("EditAll(sequential): %v", err)
		}
		if err := seq.Edit(insertAtOne); err != nil {
			t.Fatalf("Edit(1): %v", err)
		}
		if err := seq.Edit(appendAtFour); err != nil {
			t.Fatalf("Edit(2): %v", err)
		}
		if all.Digest() != seq.Digest() {
			t.Fatal("EditAll of sequential edits differs from sequential Edit calls")
		}
		all.Release()
		seq.Release()
	})

	t.Run("later-invalid-leaves-tree-unchanged", func(t *testing.T) {
		tr := makeFixedTree(t, l, rec)
		before := tr.Digest()
		// appendPastEnd is invalid against the 4-byte post-edit document.
		if err := tr.EditAll(insertAtOne, appendPastEnd); !errors.Is(err, ErrInvalidEdit) {
			t.Fatalf("EditAll(valid, invalid) error = %v, want ErrInvalidEdit", err)
		}
		if tr.Digest() != before {
			t.Fatal("failed EditAll half-applied the first edit")
		}
		// The same edit alone is valid against the original 3-byte tree? No:
		// old end 5 exceeds 3; insertAtOne alone is valid and must still work.
		if err := tr.Edit(insertAtOne); err != nil {
			t.Fatalf("Edit after failed EditAll: %v", err)
		}
		tr.Release()
	})

	t.Run("cumulative-overflow", func(t *testing.T) {
		huge1 := InputEdit{
			StartByte: 0, OldEndByte: 0, NewEndByte: 1 << 31,
			StartPoint: pt(0, 0), OldEndPoint: pt(0, 0), NewEndPoint: pt(1, 0),
		}
		huge2 := InputEdit{
			StartByte: 0, OldEndByte: 0, NewEndByte: 1<<31 + 100,
			StartPoint: pt(0, 0), OldEndPoint: pt(0, 0), NewEndPoint: pt(2, 0),
		}
		// Each edit alone fits the uint32 document length (3 + 2^31 and
		// 3 + 2^31 + 100), but their sequential combination overflows.
		for _, e := range []InputEdit{huge1, huge2} {
			probe := makeFixedTree(t, l, rec)
			if err := probe.Edit(e); err != nil {
				t.Fatalf("single edit %+v should fit: %v", e, err)
			}
			probe.Release()
		}
		tr := makeFixedTree(t, l, rec)
		before := tr.Digest()
		if err := tr.EditAll(huge1, huge2); !errors.Is(err, ErrRangeOverflow) {
			t.Fatalf("EditAll(cumulative overflow) error = %v, want ErrRangeOverflow", err)
		}
		if tr.Digest() != before {
			t.Fatal("overflowing EditAll half-applied an edit")
		}
		tr.Release()
	})
}

func TestEditCOWParsesAndRejectsReleased(t *testing.T) {
	l := loadGrammar(t)
	rec := NewRecycler()
	base := makeFixedTree(t, l, rec)
	cp := base.Copy()
	if cp == nil {
		t.Fatal("Copy returned nil for a live tree")
	}
	beforeBase := base.Digest()
	beforeCopy := cp.Digest()
	if beforeBase != beforeCopy {
		t.Fatal("copy digest differs before edit")
	}
	edit := InputEdit{
		StartByte: 1, OldEndByte: 1, NewEndByte: 2,
		StartPoint: pt(0, 1), OldEndPoint: pt(0, 1), NewEndPoint: pt(0, 2),
	}
	if err := base.Edit(edit); err != nil {
		t.Fatalf("Edit: %v", err)
	}
	if base.Digest() == beforeBase {
		t.Fatal("edit did not change the edited tree")
	}
	if cp.Digest() != beforeCopy {
		t.Fatal("snapshot changed by editing the other tree")
	}
	base.Release()
	// Released tree: Copy nil, Edit/EditAll ErrReleased, RootNode null.
	if base.Copy() != nil {
		t.Fatal("Copy on released tree returned non-nil")
	}
	if err := base.Edit(edit); !errors.Is(err, ErrReleased) {
		t.Fatalf("Edit on released tree = %v, want ErrReleased", err)
	}
	if err := base.EditAll(); !errors.Is(err, ErrReleased) {
		t.Fatalf("EditAll on released tree = %v, want ErrReleased", err)
	}
	cp.Release()
}

//nolint:gocognit // released-state matrix keeps all accessors together.
func TestTreeReleasedStateInternal(t *testing.T) {
	l := loadGrammar(t)
	rec := NewRecycler()
	tr := makeTestTree(t, l, rec)
	arena := tr.Arena()
	root := tr.RootNode()
	if root.IsNull() || root.Type() != "source_file" {
		t.Fatalf("root = %q null=%v", root.Type(), root.IsNull())
	}
	child := root.Child(0)
	if child.IsNull() || child.Type() != "identifier" {
		t.Fatalf("child = %q", child.Type())
	}
	cp := tr.Copy()
	if cp == nil {
		t.Fatal("Copy returned nil")
	}
	if tl, ac := arena.Owners(); tl != 2 || ac != 0 {
		t.Fatalf("owners after Copy = %d/%d, want 2/0", tl, ac)
	}
	cursor := NewTreeCursor(root)
	if !cursor.GotoFirstChild() || cursor.CurrentNode().Type() != "identifier" {
		t.Fatal("cursor does not walk a live tree")
	}
	descendantIndexBefore := cursor.CurrentDescendantIndex()

	tr.Release()
	if !tr.Released() {
		t.Fatal("Released() false after Release")
	}
	tr.Release() // idempotent
	if tl, ac := arena.Owners(); tl != 1 || ac != 0 {
		t.Fatalf("owners after releasing one of two trees = %d/%d, want 1/0", tl, ac)
	}
	if tr.Root() != 0 || !tr.RootNode().IsNull() || tr.Copy() != nil || tr.Sexp() != "" || tr.HasError() || tr.NodeCount() != 0 {
		t.Fatal("released tree accessors not zeroed")
	}
	if rec.Idle() != nil {
		t.Fatal("arena with a live copy was recycled")
	}
	if _, err := tr.AcquireIncremental(rec); !errors.Is(err, ErrReleased) {
		t.Fatalf("AcquireIncremental on released tree = %v, want ErrReleased", err)
	}
	if _, err := cp.ChangedRanges(tr); !errors.Is(err, ErrReleased) {
		t.Fatalf("ChangedRanges with released operand = %v, want ErrReleased", err)
	}
	if _, err := tr.ChangedRanges(cp); !errors.Is(err, ErrReleased) {
		t.Fatalf("ChangedRanges on released receiver = %v, want ErrReleased", err)
	}
	// Internal accessors are defensively zero for a released tree (the public
	// facade rejects the call before reaching them).
	if root.Type() != "" || root.EndByte() != root.StartByte() || root.Named() || root.ChildCount() != 0 {
		t.Fatal("released node accessors not zeroed")
	}
	if !root.Parent().IsNull() || !root.Child(0).IsNull() || !root.NextSibling().IsNull() || !root.PrevSibling().IsNull() {
		t.Fatal("released node navigation not null")
	}
	if root.HasError() || root.IsError() || root.IsMissing() || root.IsExtra() {
		t.Fatal("released node flags not false")
	}
	if cursor.GotoFirstChild() || cursor.GotoLastChild() || cursor.GotoNextSibling() || cursor.GotoPreviousSibling() || cursor.GotoParent() {
		t.Fatal("released cursor moved")
	}
	if !cursor.CurrentNode().IsNull() || cursor.CurrentDepth() != 0 || cursor.CurrentFieldID() != 0 || cursor.CurrentFieldName() != "" {
		t.Fatal("released cursor accessors not zeroed")
	}
	if cursor.CurrentDescendantIndex() != descendantIndexBefore {
		t.Fatal("CurrentDescendantIndex changed after release (it reads no tree storage)")
	}

	// The live copy is intact; releasing it returns the arena to the recycler.
	if cp.RootNode().Type() != "source_file" {
		t.Fatal("live copy broke when the original was released")
	}
	cp.Release()
	if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
		t.Fatalf("owners after releasing all trees = %d/%d, want 0/0", tl, ac)
	}
	idle := rec.Idle()
	if len(idle) != 1 || idle[0] != arena {
		t.Fatalf("arena not returned to the recycler: idle=%v", idle)
	}
}

func TestChangedRangesNilAndLanguageChecks(t *testing.T) {
	l1 := loadGrammar(t)
	l2 := loadGrammar(t)
	if l1 == l2 {
		t.Fatal("two decodes must be distinct language identities")
	}
	rec := NewRecycler()
	t1 := makeTestTree(t, l1, rec)
	t2 := makeTestTree(t, l2, rec)
	var nilTree *Tree
	if _, err := nilTree.ChangedRanges(t1); !errors.Is(err, ErrNilTree) {
		t.Fatalf("nil receiver = %v, want ErrNilTree", err)
	}
	if _, err := t1.ChangedRanges(nil); !errors.Is(err, ErrNilTree) {
		t.Fatalf("nil operand = %v, want ErrNilTree", err)
	}
	zero := &Tree{}
	if _, err := zero.ChangedRanges(t1); !errors.Is(err, ErrNilTree) {
		t.Fatalf("zero receiver = %v, want ErrNilTree", err)
	}
	if _, err := t1.ChangedRanges(t2); !errors.Is(err, ErrLanguageMismatch) {
		t.Fatalf("different language identities = %v, want ErrLanguageMismatch", err)
	}
	if ranges, err := t1.ChangedRanges(t1); err != nil || ranges != nil {
		t.Fatalf("same tree = %v, %v; want nil, nil", ranges, err)
	}
	t1.Release()
	t2.Release()
}

// makeSpanTree builds a leased tree whose root holds one identifier leaf per
// span; for example {9,{0,9}} plus {1,{1,0}} gives a root extent {10,{1,0}}
// that crosses a line break.
func makeSpanTree(t *testing.T, l *lang.Language, rec *Recycler, spans ...text.Length) *Tree {
	t.Helper()
	s := rec.AcquireFresh()
	a := s.Arena()
	sym := l.SymbolForName("identifier", true)
	leaves := make([]Handle, len(spans))
	for i, sp := range spans {
		leaves[i] = a.NewLeaf(l, sym, text.LengthZero(), sp, 0, 1, false, false, false, false)
	}
	root := a.NewNode(l, l.SymbolForName("source_file", true), leaves, 0)
	return s.FinishSuccess(root, l, nil)
}

// TestEditExtentOverflowRejected pins REVIEW-006 P2-1: an edit whose
// caller-supplied points make an edited extent wrap uint32 is rejected with
// ErrRangeOverflow before any mutation (Edit and atomic EditAll), including a
// later edit that overflows only after an earlier valid edit grew the document.
//
//nolint:gocognit // overflow matrix keeps all sites and atomic cases together.
func TestEditExtentOverflowRejected(t *testing.T) {
	l := loadGrammar(t)
	rec := NewRecycler()
	// On the 3-byte fixture: padding becomes {1,{0,MaxUint32}}; padding+size wraps.
	colOverflow := InputEdit{
		StartByte: 0, OldEndByte: 0, NewEndByte: 1,
		StartPoint: pt(0, 0), OldEndPoint: pt(0, 0), NewEndPoint: pt(0, math.MaxUint32),
	}
	// Branch 3 size update: newEnd {0,MaxUint32} + remaining {0,2} wraps.
	middleInsertOverflow := InputEdit{
		StartByte: 1, OldEndByte: 1, NewEndByte: 2,
		StartPoint: pt(0, 1), OldEndPoint: pt(0, 1), NewEndPoint: pt(0, math.MaxUint32),
	}
	appendOne := InputEdit{
		StartByte: 3, OldEndByte: 3, NewEndByte: 4,
		StartPoint: pt(0, 3), OldEndPoint: pt(0, 3), NewEndPoint: pt(0, 4),
	}

	t.Run("column-total-overflow", func(t *testing.T) {
		tr := makeFixedTree(t, l, rec)
		before := tr.Digest()
		if err := tr.Edit(colOverflow); !errors.Is(err, ErrRangeOverflow) {
			t.Errorf("Edit error = %v, want ErrRangeOverflow", err)
		}
		if tr.Digest() != before {
			t.Error("Edit column overflow changed the tree")
		}
		if err := tr.EditAll(colOverflow); !errors.Is(err, ErrRangeOverflow) {
			t.Errorf("EditAll error = %v, want ErrRangeOverflow", err)
		}
		if tr.Digest() != before {
			t.Error("EditAll column overflow changed the tree")
		}
		tr.Release()
	})

	t.Run("row-total-overflow", func(t *testing.T) {
		rowOverflow := InputEdit{
			StartByte: 0, OldEndByte: 0, NewEndByte: 1,
			StartPoint: pt(0, 0), OldEndPoint: pt(0, 0), NewEndPoint: pt(math.MaxUint32, 0),
		}
		tr := makeSpanTree(t, l, rec, text.Length{Bytes: 9, Extent: pt(0, 9)}, text.Length{Bytes: 1, Extent: pt(1, 0)})
		before := tr.Digest()
		if err := tr.Edit(rowOverflow); !errors.Is(err, ErrRangeOverflow) {
			t.Errorf("Edit error = %v, want ErrRangeOverflow", err)
		}
		if tr.Digest() != before {
			t.Error("Edit row overflow changed the tree")
		}
		if err := tr.EditAll(rowOverflow); !errors.Is(err, ErrRangeOverflow) {
			t.Errorf("EditAll error = %v, want ErrRangeOverflow", err)
		}
		if tr.Digest() != before {
			t.Error("EditAll row overflow changed the tree")
		}
		tr.Release()
	})

	t.Run("size-update-overflow", func(t *testing.T) {
		tr := makeFixedTree(t, l, rec)
		before := tr.Digest()
		if err := tr.Edit(middleInsertOverflow); !errors.Is(err, ErrRangeOverflow) {
			t.Errorf("Edit error = %v, want ErrRangeOverflow", err)
		}
		if tr.Digest() != before {
			t.Error("size update overflow changed the tree")
		}
		tr.Release()
	})

	t.Run("later-edit-overflows-after-valid-edit", func(t *testing.T) {
		// afterGrowthOverflow alone fits the 3-byte tree exactly (padding
		// column MaxUint32-3 plus size column 3 = MaxUint32) but overflows once
		// appendOne has grown the document to 4 bytes.
		afterGrowthOverflow := InputEdit{
			StartByte: 0, OldEndByte: 0, NewEndByte: 1,
			StartPoint: pt(0, 0), OldEndPoint: pt(0, 0), NewEndPoint: pt(0, math.MaxUint32-3),
		}
		probe := makeFixedTree(t, l, rec)
		if err := probe.Edit(afterGrowthOverflow); err != nil {
			t.Fatalf("second edit alone should be representable on the 3-byte tree: %v", err)
		}
		probe.Release()

		tr := makeFixedTree(t, l, rec)
		before := tr.Digest()
		if err := tr.EditAll(appendOne, afterGrowthOverflow); !errors.Is(err, ErrRangeOverflow) {
			t.Fatalf("EditAll(valid, overflow) error = %v, want ErrRangeOverflow", err)
		}
		if tr.Digest() != before {
			t.Fatal("failed EditAll left the tree changed")
		}
		if err := tr.Edit(appendOne); err != nil {
			t.Fatalf("valid Edit after failed EditAll: %v", err)
		}
		if tr.Digest() == before {
			t.Fatal("valid edit after failed EditAll had no effect")
		}
		tr.Release()
	})

	t.Run("first-edit-overflow-atomic", func(t *testing.T) {
		tr := makeFixedTree(t, l, rec)
		before := tr.Digest()
		if err := tr.EditAll(colOverflow, appendOne); !errors.Is(err, ErrRangeOverflow) {
			t.Fatalf("EditAll(overflow, valid) error = %v, want ErrRangeOverflow", err)
		}
		if tr.Digest() != before {
			t.Fatal("failed EditAll changed the tree")
		}
		tr.Release()
	})
}

// TestEditArithmeticExactRepresentablePoints pins the exactness of the
// arithmetic check: an edit is rejected only when the edited arithmetic
// actually wraps, every overflow site is checked (padding update, size update,
// resulting total extent), and representable caller points are still accepted
// even when inconsistent with the byte offsets (the contract leaves byte/point
// correspondence to the adapter).
func TestEditArithmeticExactRepresentablePoints(t *testing.T) {
	l := loadGrammar(t)
	rec := NewRecycler()

	t.Run("boundary-total-fits-exactly", func(t *testing.T) {
		// padding {1,{0,MaxUint32-3}} + size {3,{0,3}} = column MaxUint32.
		tr := makeFixedTree(t, l, rec)
		edit := InputEdit{
			StartByte: 0, OldEndByte: 0, NewEndByte: 1,
			StartPoint: pt(0, 0), OldEndPoint: pt(0, 0), NewEndPoint: pt(0, math.MaxUint32-3),
		}
		if err := tr.Edit(edit); err != nil {
			t.Fatalf("Edit at representable boundary: %v", err)
		}
		total := tr.Arena().TotalSize(tr.Root())
		want := text.Length{Bytes: 4, Extent: pt(0, math.MaxUint32)}
		if total != want {
			t.Fatalf("root total = %+v, want %+v", total, want)
		}
		tr.Release()
	})

	t.Run("inconsistent-later-row-point-fits", func(t *testing.T) {
		// Three-byte two-line document (leaves {2,{1,0}} and {1,{0,1}}). Inserting
		// at row 1 with a column near MaxUint32 fits: the root's remaining column
		// is 1 and the row-0 leaf keeps its own total small, so a conservative
		// "column + document length" guard would wrongly reject.
		tr := makeSpanTree(t, l, rec, text.Length{Bytes: 2, Extent: pt(1, 0)}, text.Length{Bytes: 1, Extent: pt(0, 1)})
		if got, want := tr.Arena().TotalSize(tr.Root()), (text.Length{Bytes: 3, Extent: pt(1, 1)}); got != want {
			t.Fatalf("fixture root total = %+v, want %+v", got, want)
		}
		edit := InputEdit{
			StartByte: 2, OldEndByte: 2, NewEndByte: 3,
			StartPoint: pt(1, 0), OldEndPoint: pt(1, 0), NewEndPoint: pt(1, math.MaxUint32-1),
		}
		if err := tr.Edit(edit); err != nil {
			t.Fatalf("Edit with representable row-1 column: %v", err)
		}
		tr.Release()
	})

	t.Run("padding-update-overflow", func(t *testing.T) {
		// Direct dry-pass probe for the padding update (branch 1): a child with
		// padding {2,{0,2}} under a multi-row root. The root total stays
		// representable because its size operand carries a row, so the huge
		// column is not added at the root; the child's padding update wraps.
		a := newArena()
		lidx, lr := a.allocRecord()
		lr.refCount = 1
		lr.padding = text.Length{Bytes: 2, Extent: pt(0, 2)}
		lr.size = text.Length{Bytes: 1, Extent: pt(0, 1)}
		lr.symbol = 1
		lr.flags = FlagVisible
		leaf := heapHandle(lidx)
		ridx, rr := a.allocRecord()
		rr.refCount = 1
		rr.size = text.Length{Bytes: 5, Extent: pt(1, 0)}
		rr.symbol = 2
		rr.flags = FlagVisible
		rr.childCount = 1
		rr.arm.childStart = a.allocSegment(1)
		copy(a.childSlice(rr), []Handle{leaf})
		root := heapHandle(ridx)
		edit := editRange{
			start:  text.Length{Bytes: 0, Extent: pt(0, 0)},
			oldEnd: text.Length{Bytes: 0, Extent: pt(0, 0)},
			newEnd: text.Length{Bytes: 1, Extent: pt(0, math.MaxUint32)},
		}
		if err := validateEditArithmetic(a, root, edit); !errors.Is(err, ErrRangeOverflow) {
			t.Fatalf("validateEditArithmetic error = %v, want ErrRangeOverflow", err)
		}
	})
}
