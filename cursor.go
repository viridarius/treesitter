package treesitter

import (
	"fmt"

	"github.com/viridarius/treesitter/internal/tree"
)

// TreeCursor is a stateful walker over a Tree snapshot (C TSTreeCursor).
//
// A cursor starts at a node (NewTreeCursor or Reset) and moves with the Goto
// methods; CurrentNode and the field accessors describe its position. Depth and
// descendant index are relative to the node the cursor was positioned at.
//
// A TreeCursor is a non-owning handle: it needs no Release, is not safe for
// concurrent use with itself, and shares the lifetime rules of Node. After
// Tree.Edit or Tree.EditAll an earlier position is stale — create a new cursor
// or Reset it.
//
// After Tree.Release the cursor is rejected like a Node: the methods that read
// the tree's storage and cannot return an error — GotoFirstChild, GotoLastChild,
// GotoNextSibling, GotoPreviousSibling, GotoParent, CurrentNode, CurrentDepth —
// panic with a value for which errors.Is(recovered.(error), ErrReleasedTree)
// holds; the field accessors CurrentFieldID and CurrentFieldName return an
// error matching ErrReleasedTree; CurrentDescendantIndex reads no tree storage
// and still returns. Reset and NewTreeCursor store the node without consulting
// tree storage; the rejection applies to the accessors afterwards.
//
// A cursor positioned at a null node stays null: CurrentNode returns the null
// Node, every Goto method returns false, depth and descendant index are 0, and
// the field accessors return zero values with a nil error.
type TreeCursor struct {
	_ [0]func()

	c *tree.TreeCursor
}

// NewTreeCursor returns a cursor positioned at node, usually Tree.RootNode().
func NewTreeCursor(node Node) *TreeCursor {
	return &TreeCursor{c: tree.NewTreeCursor(node.n)}
}

// Reset repositions the cursor at node. It stores the node without consulting
// tree storage; the post-Release rejection applies to the accessors afterwards.
func (c *TreeCursor) Reset(node Node) {
	if c == nil || c.c == nil {
		return
	}
	c.c.Reset(node.n)
}

// GotoFirstChild moves the cursor to its first visible child and reports
// whether it moved (C ts_tree_cursor_goto_first_child).
func (c *TreeCursor) GotoFirstChild() bool {
	if !c.liveStorage("GotoFirstChild") {
		return false
	}
	return c.c.GotoFirstChild()
}

// GotoLastChild moves the cursor to its last visible child and reports whether
// it moved (C ts_tree_cursor_goto_last_child).
func (c *TreeCursor) GotoLastChild() bool {
	if !c.liveStorage("GotoLastChild") {
		return false
	}
	return c.c.GotoLastChild()
}

// GotoNextSibling moves the cursor to its next visible sibling and reports
// whether it moved (C ts_tree_cursor_goto_next_sibling).
func (c *TreeCursor) GotoNextSibling() bool {
	if !c.liveStorage("GotoNextSibling") {
		return false
	}
	return c.c.GotoNextSibling()
}

// GotoPreviousSibling moves the cursor to its previous visible sibling and
// reports whether it moved (C ts_tree_cursor_goto_previous_sibling).
func (c *TreeCursor) GotoPreviousSibling() bool {
	if !c.liveStorage("GotoPreviousSibling") {
		return false
	}
	return c.c.GotoPreviousSibling()
}

// GotoParent moves the cursor to its parent and reports whether it moved; it
// returns false at the node the cursor was positioned at (C
// ts_tree_cursor_goto_parent).
func (c *TreeCursor) GotoParent() bool {
	if !c.liveStorage("GotoParent") {
		return false
	}
	return c.c.GotoParent()
}

// CurrentNode returns the node at the cursor's position (C
// ts_tree_cursor_current_node).
func (c *TreeCursor) CurrentNode() Node {
	if !c.liveStorage("CurrentNode") {
		return Node{}
	}
	return Node{n: c.c.CurrentNode()}
}

// CurrentDepth returns the depth of the current node relative to the node the
// cursor was positioned at (C ts_tree_cursor_current_depth).
func (c *TreeCursor) CurrentDepth() uint32 {
	if !c.liveStorage("CurrentDepth") {
		return 0
	}
	return c.c.CurrentDepth()
}

// CurrentDescendantIndex returns the index of the current node among the
// visible descendants of the node the cursor was positioned at, in depth-first
// order; the starting node itself is index 0 (C
// ts_tree_cursor_current_descendant_index).
func (c *TreeCursor) CurrentDescendantIndex() uint32 {
	if c == nil || c.c == nil {
		return 0
	}
	return c.c.CurrentDescendantIndex()
}

// CurrentFieldID returns the field id of the current node within its parent, or
// FieldID(0) when it has no field (C ts_tree_cursor_current_field_id). It
// returns ErrLanguageMismatch when lang is not the tree's language identity and
// ErrReleasedTree when the tree was released; a cursor on a null node returns
// FieldID(0) with a nil error.
func (c *TreeCursor) CurrentFieldID(lang *Language) (FieldID, error) {
	if c == nil || c.c == nil {
		return 0, nil
	}
	t := c.c.Tree()
	if t == nil {
		return 0, nil
	}
	if t.Released() {
		return 0, fmt.Errorf("%w: cursor CurrentFieldID on a released tree", ErrReleasedTree)
	}
	if err := checkLanguage(t, lang); err != nil {
		return 0, err
	}
	return FieldID(c.c.CurrentFieldID()), nil
}

// CurrentFieldName returns the field name of the current node within its
// parent, or "" when it has no field (C ts_tree_cursor_current_field_name).
// Errors and null-node behavior are those of CurrentFieldID.
func (c *TreeCursor) CurrentFieldName(lang *Language) (string, error) {
	if c == nil || c.c == nil {
		return "", nil
	}
	t := c.c.Tree()
	if t == nil {
		return "", nil
	}
	if t.Released() {
		return "", fmt.Errorf("%w: cursor CurrentFieldName on a released tree", ErrReleasedTree)
	}
	if err := checkLanguage(t, lang); err != nil {
		return "", err
	}
	return c.c.CurrentFieldName(), nil
}

// liveStorage reports whether the cursor has a live tree position to read. A
// nil cursor or a cursor on the null node yields false; a cursor whose tree
// was released panics with an error matching ErrReleasedTree.
func (c *TreeCursor) liveStorage(op string) bool {
	if c == nil || c.c == nil {
		return false
	}
	t := c.c.Tree()
	if t == nil {
		return false
	}
	if t.Released() {
		panic(fmt.Errorf("%w: cursor %s on a released tree", ErrReleasedTree, op))
	}
	return true
}
