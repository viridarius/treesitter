// Package tree owns the runtime's subtree storage, snapshots and navigation:
// packed 8-byte subtree handles with inline leaves (exact C limits), pointer-free
// chunked arena records and child segments, reference counts and combined
// ownership leases, the per-parser bounded arena recycler, copy-on-write
// snapshots (Tree), occurrence-identity nodes (Node), the tree cursor
// (TreeCursor), the C ts_subtree_string S-expression format, edit validation
// and ChangedRanges (C lib/src/get_changed_ranges.c).
//
// The package is internal: its exported names are module-internal API for the
// parser engine (internal/parse), the public facade and the harness, not public
// API.
package tree

import "errors"

// Sentinel errors of the tree layer. The public facade maps them to the
// package-level sentinels of the root package (ErrReleasedTree, ErrNilTree,
// ErrInvalidEdit, ErrRangeOverflow, ErrLanguageMismatch).
var (
	// ErrReleased reports an operation on a tree whose Release already ran.
	ErrReleased = errors.New("tree: released")

	// ErrNilTree reports a nil or zero tree operand.
	ErrNilTree = errors.New("tree: nil tree")

	// ErrInvalidEdit reports an edit that violates the edit preconditions
	// (ordering of bytes or points, or an old end beyond the tree length).
	ErrInvalidEdit = errors.New("tree: invalid edit")

	// ErrRangeOverflow reports checked arithmetic overflow in an edit or span.
	ErrRangeOverflow = errors.New("tree: range overflow")

	// ErrLanguageMismatch reports operands whose recorded language identities
	// differ.
	ErrLanguageMismatch = errors.New("tree: language mismatch")
)
