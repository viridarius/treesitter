package treesitter

import (
	"fmt"

	"github.com/viridarius/treesitter/internal/text"
	"github.com/viridarius/treesitter/internal/tree"
)

// Point is a position in a document: a zero-based row and a zero-based byte
// column within the row (C TSPoint).
type Point struct {
	Row    uint32
	Column uint32
}

// Range is a document range described by byte offsets and points in document
// coordinates (C TSRange).
type Range struct {
	StartByte  uint32
	EndByte    uint32
	StartPoint Point
	EndPoint   Point
}

// InputEdit describes one change to a document in the coordinates of the text
// before the edit (exactly the fields of C TSInputEdit).
//
// A Tree stores spans, not source text, so exact byte-to-point correspondence
// is an adapter precondition: the caller computes points from its own text or
// line index. Edit validates ordering, bounds and representable arithmetic only.
type InputEdit struct {
	StartByte   uint32
	OldEndByte  uint32
	NewEndByte  uint32
	StartPoint  Point
	OldEndPoint Point
	NewEndPoint Point
}

// FieldID identifies a field of the grammar; zero means no field (C TSFieldId).
type FieldID uint16

// Edit applies one edit to the tree in place (C ts_tree_edit parity). The edit
// is expressed in the coordinates of the document before the edit. Subtrees
// that another snapshot still references are copied on write, so a snapshot
// taken with Copy keeps its pre-edit content.
//
// Edit validates what a spans-only tree can prove — start ≤ old end, start
// point ≤ old end point, start ≤ new end, start point ≤ new end point, old end
// byte within the tree's byte length, the uint32 domain and no overflowing
// arithmetic — and returns ErrInvalidEdit or ErrRangeOverflow, leaving the tree
// unchanged on failure. Edit on a nil or zero Tree returns ErrNilTree; on a
// released Tree ErrReleasedTree.
//
// After Edit, Node and TreeCursor values obtained earlier from the same Tree are
// stale and must be re-fetched (a documented programming error, not checked).
func (t *Tree) Edit(edit InputEdit) error {
	if t == nil || t.t == nil {
		return fmt.Errorf("%w: edit on a nil or zero tree", ErrNilTree)
	}
	if t.t.Released() {
		return fmt.Errorf("%w: edit on a released tree", ErrReleasedTree)
	}
	if err := t.t.Edit(editInput(edit)); err != nil {
		return mapErr(err)
	}
	return nil
}

// EditAll applies several edits atomically. The edits compose sequentially:
// each InputEdit is expressed in the coordinates of the text after the
// preceding edits, so a consumer ChangeSet in original-document coordinates is
// mapped to sequential edits by the adapter.
//
// EditAll validates all edits first — ordering, bounds, points, sequential
// coordinate consistency and cumulative shifts without overflow — and then
// applies them: either every edit is applied or none is. With no edits it is a
// no-op. Errors are those of Edit.
func (t *Tree) EditAll(edits ...InputEdit) error {
	if t == nil || t.t == nil {
		return fmt.Errorf("%w: edits on a nil or zero tree", ErrNilTree)
	}
	if t.t.Released() {
		return fmt.Errorf("%w: edits on a released tree", ErrReleasedTree)
	}
	if len(edits) == 0 {
		return nil
	}
	internal := make([]tree.InputEdit, len(edits))
	for i, e := range edits {
		internal[i] = editInput(e)
	}
	if err := t.t.EditAll(internal...); err != nil {
		return mapErr(err)
	}
	return nil
}

// ChangedRanges returns the ranges that differ between old (the receiver) and
// new, a tree of the same language (C ts_tree_get_changed_ranges).
//
// old must already have been brought to the new text with Edit or EditAll; the
// ranges are reported in the edited-old-tree / new-document coordinate space —
// the coordinates of new and of old after its edits — not in pre-edit
// coordinates. For example, inserting a comment line "// x\n" at byte 10 of
// "package p\nvar a = 1\n" reports the range [10, 14) at points (1,0)-(1,4) —
// the comment without its line break — and prepending the same comment reports
// [0, 5) at (0,0)-(1,0) in the new-document coordinates.
//
// As in the C runtime, the result reflects structural differences between the
// edited old tree and the new tree: an edit that leaves the parse structure
// unchanged — for example renaming an identifier to one of the same length —
// produces no ranges.
//
// ChangedRanges returns (nil, ErrNilTree) if either tree is nil or zero, (nil,
// ErrReleasedTree) if either tree is released, and (nil, ErrLanguageMismatch) if
// the trees do not share one Language identity. A nil slice with a nil error
// means no ranges differ, including when old and new are the same tree.
func (old *Tree) ChangedRanges(new *Tree) ([]Range, error) { //nolint:revive,gocritic // C names old and new (amendment §1.3)
	if old == nil || old.t == nil || new == nil || new.t == nil {
		return nil, fmt.Errorf("%w: changed ranges needs two non-nil trees", ErrNilTree)
	}
	if old.t.Released() || new.t.Released() {
		return nil, fmt.Errorf("%w: changed ranges operand tree was released", ErrReleasedTree)
	}
	if old.t.Language() != new.t.Language() {
		return nil, fmt.Errorf("%w: changed ranges operands have different language identities", ErrLanguageMismatch)
	}
	rs, err := old.t.ChangedRanges(new.t)
	if err != nil {
		return nil, mapErr(err)
	}
	if rs == nil {
		return nil, nil
	}
	out := make([]Range, len(rs))
	for i, r := range rs {
		out[i] = publicRange(r)
	}
	return out, nil
}

// editInput converts a public InputEdit to its internal representation.
func editInput(e InputEdit) tree.InputEdit {
	return tree.InputEdit{
		StartByte:   e.StartByte,
		OldEndByte:  e.OldEndByte,
		NewEndByte:  e.NewEndByte,
		StartPoint:  editPoint(e.StartPoint),
		OldEndPoint: editPoint(e.OldEndPoint),
		NewEndPoint: editPoint(e.NewEndPoint),
	}
}

// editPoint converts a public Point to the internal text.Point.
func editPoint(p Point) text.Point {
	return text.Point{Row: p.Row, Column: p.Column}
}

// publicPoint converts an internal text.Point to the public Point.
func publicPoint(p text.Point) Point {
	return Point{Row: p.Row, Column: p.Column}
}

// publicRange converts an internal tree.Range to the public Range.
func publicRange(r tree.Range) Range {
	return Range{
		StartByte:  r.StartByte,
		EndByte:    r.EndByte,
		StartPoint: publicPoint(r.StartPoint),
		EndPoint:   publicPoint(r.EndPoint),
	}
}
