package treesitter

import (
	"fmt"
	"iter"

	internallang "github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/tree"
)

// Node is a handle to one node occurrence in a Tree snapshot (C TSNode).
//
// A Node is a small value type. The zero Node is the null node: IsNull reports
// it, and navigation that finds nothing returns the zero Node.
//
// Node is intentionally not comparable — n1 == n2 does not compile. Use Equal,
// whose contract is occurrence identity: the same tree snapshot and the same
// position in its structure. Two occurrences that share one immutable subtree at
// different positions are different nodes, and a node of Tree.Copy() is not
// equal to the corresponding node of the original.
//
// A Node is a non-owning handle: it needs no Release and stays valid while its
// Tree is live and unmodified. Tree.Edit and Tree.EditAll invalidate earlier
// Node values (a documented programming error). After Tree.Release the Node is
// rejected deterministically:
//
//   - pure value accessors that read no tree storage — IsNull, StartByte,
//     StartPoint, Equal — still return;
//   - syntax-only accessors that read tree storage and cannot return an error —
//     EndByte, EndPoint, Named, Anonymous, IsError, IsMissing, IsExtra,
//     HasError, ChildCount, NamedChildCount, DescendantCount, Child,
//     NamedChild, Parent, NextSibling, NextNamedSibling, PrevSibling,
//     PrevNamedSibling, Children, NamedChildren — panic with a value for which
//     errors.Is(recovered.(error), ErrReleasedTree) holds;
//   - the language-dependent accessors — Type, GrammarType, FieldNameForChild,
//     FieldNameForNamedChild, ChildByFieldName, ChildByFieldID, SExpr — return
//     an error matching ErrReleasedTree.
//
// Language-dependent accessors take the Language explicitly and return an error
// matching ErrLanguageMismatch when lang is nil or is not the tree's language
// identity. On the null node they return zero values and a nil error.
type Node struct {
	_ [0]func() // intentionally non-comparable: use Equal

	n tree.Node
}

// IsNull reports whether n is the null node (C ts_node_is_null).
func (n Node) IsNull() bool {
	return n.n.IsNull()
}

// Equal reports whether n and other are the same node occurrence (C ts_node_eq
// parity): both null, or the same tree snapshot and the same occurrence
// position. Two occurrences sharing an immutable subtree are not equal; a node
// of a Copy is not equal to the corresponding node of the original.
func (n Node) Equal(other Node) bool {
	return n.n.Equal(other.n)
}

// StartByte returns the node's start byte offset.
func (n Node) StartByte() uint32 {
	return n.n.StartByte()
}

// EndByte returns the node's end byte offset: start plus subtree size, padding
// excluded.
func (n Node) EndByte() uint32 {
	if n.n.IsNull() {
		return 0
	}
	n.checkStorage("EndByte")
	return n.n.EndByte()
}

// StartPoint returns the node's start position.
func (n Node) StartPoint() Point {
	return publicPoint(n.n.StartPoint())
}

// EndPoint returns the node's end position.
func (n Node) EndPoint() Point {
	if n.n.IsNull() {
		return Point{}
	}
	n.checkStorage("EndPoint")
	return publicPoint(n.n.EndPoint())
}

// Named reports whether the node is a named node — a named rule of the grammar
// or an alias to one — rather than an anonymous token (C ts_node_is_named).
func (n Node) Named() bool {
	if n.n.IsNull() {
		return false
	}
	n.checkStorage("Named")
	return n.n.Named()
}

// Anonymous reports the inverse of Named.
func (n Node) Anonymous() bool {
	if n.n.IsNull() {
		return false
	}
	n.checkStorage("Anonymous")
	return n.n.Anonymous()
}

// IsError reports whether the node itself is an ERROR node (C ts_node_is_error).
func (n Node) IsError() bool {
	if n.n.IsNull() {
		return false
	}
	n.checkStorage("IsError")
	return n.n.IsError()
}

// IsMissing reports whether the node is a MISSING node inserted by error
// recovery (C ts_node_is_missing).
func (n Node) IsMissing() bool {
	if n.n.IsNull() {
		return false
	}
	n.checkStorage("IsMissing")
	return n.n.IsMissing()
}

// IsExtra reports whether the node is an extra token such as a comment (C
// ts_node_is_extra).
func (n Node) IsExtra() bool {
	if n.n.IsNull() {
		return false
	}
	n.checkStorage("IsExtra")
	return n.n.IsExtra()
}

// HasError reports whether the node's subtree contains an error, a missing node
// or an error cost (C ts_node_has_error). It is true for an ERROR node and is
// distinct from IsError, which describes the node itself.
func (n Node) HasError() bool {
	if n.n.IsNull() {
		return false
	}
	n.checkStorage("HasError")
	return n.n.HasError()
}

// ChildCount returns the number of visible children (C ts_node_child_count).
func (n Node) ChildCount() uint32 {
	if n.n.IsNull() {
		return 0
	}
	n.checkStorage("ChildCount")
	return n.n.ChildCount()
}

// NamedChildCount returns the number of visible named children (C
// ts_node_named_child_count).
func (n Node) NamedChildCount() uint32 {
	if n.n.IsNull() {
		return 0
	}
	n.checkStorage("NamedChildCount")
	return n.n.NamedChildCount()
}

// DescendantCount returns the number of visible descendants including the node
// itself (C ts_node_descendant_count).
func (n Node) DescendantCount() uint32 {
	if n.n.IsNull() {
		return 0
	}
	n.checkStorage("DescendantCount")
	return n.n.DescendantCount()
}

// Child returns the visible child at index (zero-based), or the null Node when
// index is out of range (C ts_node_child).
func (n Node) Child(index uint32) Node {
	if n.n.IsNull() {
		return Node{}
	}
	n.checkStorage("Child")
	return Node{n: n.n.Child(index)}
}

// NamedChild returns the visible named child at index, or the null Node when
// index is out of range (C ts_node_named_child).
func (n Node) NamedChild(index uint32) Node {
	if n.n.IsNull() {
		return Node{}
	}
	n.checkStorage("NamedChild")
	return Node{n: n.n.NamedChild(index)}
}

// Parent returns the parent node, or the null Node for a root or null node (C
// ts_node_parent).
func (n Node) Parent() Node {
	if n.n.IsNull() {
		return Node{}
	}
	n.checkStorage("Parent")
	return Node{n: n.n.Parent()}
}

// NextSibling returns the next visible sibling, anonymous tokens included, or
// the null Node (C ts_node_next_sibling).
func (n Node) NextSibling() Node {
	if n.n.IsNull() {
		return Node{}
	}
	n.checkStorage("NextSibling")
	return Node{n: n.n.NextSibling()}
}

// NextNamedSibling returns the next visible named sibling, or the null Node (C
// ts_node_next_named_sibling).
func (n Node) NextNamedSibling() Node {
	if n.n.IsNull() {
		return Node{}
	}
	n.checkStorage("NextNamedSibling")
	return Node{n: n.n.NextNamedSibling()}
}

// PrevSibling returns the previous visible sibling, anonymous tokens included,
// or the null Node (C ts_node_prev_sibling).
func (n Node) PrevSibling() Node {
	if n.n.IsNull() {
		return Node{}
	}
	n.checkStorage("PrevSibling")
	return Node{n: n.n.PrevSibling()}
}

// PrevNamedSibling returns the previous visible named sibling, or the null
// Node (C ts_node_prev_named_sibling).
func (n Node) PrevNamedSibling() Node {
	if n.n.IsNull() {
		return Node{}
	}
	n.checkStorage("PrevNamedSibling")
	return Node{n: n.n.PrevNamedSibling()}
}

// Children returns an iterator over the visible children in order. It yields
// nothing for a null node.
func (n Node) Children() iter.Seq[Node] {
	if !n.n.IsNull() {
		n.checkStorage("Children")
	}
	seq := n.n.Children()
	return func(yield func(Node) bool) {
		for child := range seq {
			if !yield(Node{n: child}) {
				return
			}
		}
	}
}

// NamedChildren returns an iterator over the visible named children in order.
// It yields nothing for a null node.
func (n Node) NamedChildren() iter.Seq[Node] {
	if !n.n.IsNull() {
		n.checkStorage("NamedChildren")
	}
	seq := n.n.NamedChildren()
	return func(yield func(Node) bool) {
		for child := range seq {
			if !yield(Node{n: child}) {
				return
			}
		}
	}
}

// Type returns the node's type name: the symbol name after alias resolution (C
// ts_node_type). It returns ErrLanguageMismatch when lang is not the tree's
// language identity and ErrReleasedTree when the tree was released; a null node
// returns "" with a nil error.
func (n Node) Type(lang *Language) (string, error) {
	if n.n.IsNull() {
		return "", nil
	}
	if err := n.checkLanguageAccess(lang); err != nil {
		return "", err
	}
	return n.n.Type(), nil
}

// GrammarType returns the node's pre-alias grammar symbol name (C
// ts_node_grammar_type). Errors and null-node behavior are those of Type.
func (n Node) GrammarType(lang *Language) (string, error) {
	if n.n.IsNull() {
		return "", nil
	}
	if err := n.checkLanguageAccess(lang); err != nil {
		return "", err
	}
	return n.n.GrammarType(), nil
}

// FieldNameForChild returns the field name of the visible child at childIndex,
// or "" when that child has no field or the index is out of range (C
// ts_node_field_name_for_child). Errors and null-node behavior are those of
// Type.
func (n Node) FieldNameForChild(lang *Language, childIndex uint32) (string, error) {
	if n.n.IsNull() {
		return "", nil
	}
	if err := n.checkLanguageAccess(lang); err != nil {
		return "", err
	}
	name, ok := n.n.FieldNameForChild(childIndex)
	if !ok {
		return "", nil
	}
	return name, nil
}

// FieldNameForNamedChild returns the field name of the visible named child at
// namedChildIndex, or "" when it has no field or the index is out of range (C
// ts_node_field_name_for_named_child). Errors and null-node behavior are those
// of Type.
func (n Node) FieldNameForNamedChild(lang *Language, namedChildIndex uint32) (string, error) {
	if n.n.IsNull() {
		return "", nil
	}
	if err := n.checkLanguageAccess(lang); err != nil {
		return "", err
	}
	name, ok := n.n.FieldNameForNamedChild(namedChildIndex)
	if !ok {
		return "", nil
	}
	return name, nil
}

// ChildByFieldName returns the first child that belongs to the named field, or
// the null Node when the node has no such field or child (C
// ts_node_child_by_field_name). Errors and null-node behavior are those of
// Type.
func (n Node) ChildByFieldName(lang *Language, name string) (Node, error) {
	if n.n.IsNull() {
		return Node{}, nil
	}
	if err := n.checkLanguageAccess(lang); err != nil {
		return Node{}, err
	}
	return Node{n: n.n.ChildByFieldName(name)}, nil
}

// ChildByFieldID returns the first child that belongs to the field id, or the
// null Node when there is none; FieldID(0) means no field and yields the null
// Node (C ts_node_child_by_field_id). Errors and null-node behavior are those
// of Type.
func (n Node) ChildByFieldID(lang *Language, id FieldID) (Node, error) {
	if n.n.IsNull() {
		return Node{}, nil
	}
	if err := n.checkLanguageAccess(lang); err != nil {
		return Node{}, err
	}
	return Node{n: n.n.ChildByFieldID(internallang.FieldID(id))}, nil
}

// SExpr returns the S-expression of the node's subtree in the C ts_node_string
// format: named nodes with field names and aliases, and MISSING or UNEXPECTED
// markers. Errors and null-node behavior are those of Type.
func (n Node) SExpr(lang *Language) (string, error) {
	if n.n.IsNull() {
		return "", nil
	}
	if err := n.checkLanguageAccess(lang); err != nil {
		return "", err
	}
	return n.n.SExpr(), nil
}

// checkStorage enforces the released-tree rule for a non-null node: the
// syntax-only storage-reading accessors panic with an error matching
// ErrReleasedTree instead of reading a recycled arena. Null nodes are handled
// by their accessors before this check.
func (n Node) checkStorage(op string) {
	if t := n.n.Tree(); t == nil || t.Released() {
		panic(fmt.Errorf("%w: node %s on a released tree", ErrReleasedTree, op))
	}
}

// checkLanguageAccess enforces the released-tree and language identity rules
// for a non-null node: a released tree is reported first (ErrReleasedTree);
// then lang must be non-nil, loaded and the node tree's recorded identity.
func (n Node) checkLanguageAccess(lang *Language) error {
	t := n.n.Tree()
	if t == nil || t.Released() {
		return fmt.Errorf("%w: node accessor on a released tree", ErrReleasedTree)
	}
	return checkLanguage(t, lang)
}
