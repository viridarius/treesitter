package treesitter

import "github.com/viridarius/treesitter/internal/tree"

// Tree is one snapshot of a parsed document. Its content changes only through
// Edit and EditAll, and its lifetime ends with Release.
//
// Concurrent read-only use of an unmodified Tree (Node and TreeCursor values,
// traversal) is safe. Edit, EditAll and Release require exclusive access to the
// Tree.
//
// A Tree returned by a parse call or by Copy owns its own lease: every Tree is
// independently releasable, and releasing one never invalidates another live
// Tree (including a snapshot sharing subtrees with it) or its live Nodes.
//
// A nil *Tree and the zero Tree behave as an empty operand: RootNode returns
// the null Node, Copy returns nil, Release is a no-op, and Edit, EditAll and
// ChangedRanges return ErrNilTree.
type Tree struct {
	_ [0]func()

	t *tree.Tree
}

// RootNode returns the root node of the snapshot, or the null Node when t is
// nil, zero or released.
func (t *Tree) RootNode() Node {
	if t == nil || t.t == nil {
		return Node{}
	}
	return Node{n: t.t.RootNode()}
}

// Copy returns an independent snapshot of the tree: a new Tree that shares the
// immutable subtrees copy-on-write with t. Later edits of either tree never
// change the other. Copy returns nil for a nil, zero or released Tree.
func (t *Tree) Copy() *Tree {
	if t == nil || t.t == nil {
		return nil
	}
	c := t.t.Copy()
	if c == nil {
		return nil
	}
	return &Tree{t: c}
}

// Release releases the tree's lease and ends its lifetime. Release is
// idempotent and nil-safe.
//
// After Release the Tree and every Node or TreeCursor obtained from it are
// invalid: operations that return an error return one matching ErrReleasedTree,
// and syntax-only Node accessors that would read the tree's storage panic with
// a value matching ErrReleasedTree. Calling Release concurrently with Edit,
// EditAll, Copy or an incremental parse that borrows the tree is a caller-side
// data race outside the supported contract: those operations require exclusive
// access to the Tree.
func (t *Tree) Release() {
	if t == nil || t.t == nil {
		return
	}
	t.t.Release()
}
