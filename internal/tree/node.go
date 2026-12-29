package tree

import (
	"iter"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/text"
)

// Node is the Go counterpart of TSNode: a subtree handle, the occurrence slot
// identity (0 = root sentinel; otherwise (parentRecordIdx+1)<<32 | childIndex,
// C TSNode.id), its start position (Length), and the alias symbol applied by
// its parent's production (0 = no alias). The zero value is the null node
// (C ts_node__null). Node holds a strong *Tree, keeping its arena lease alive.
type Node struct {
	tree  *Tree
	h     Handle
	slot  uint64
	pos   text.Length
	alias lang.Symbol
}

// live reports whether the node's tree is usable (not nil and not released).
func (x Node) live() bool {
	return x.tree != nil && !x.tree.Released() && x.tree.arena != nil
}

// Tree returns the snapshot tree the node belongs to (nil for the zero node).
func (x Node) Tree() *Tree { return x.tree }

// IsNull reports whether the node is null (C ts_node_is_null).
func (x Node) IsNull() bool { return x.h == 0 }

// Equal reports whether x and other are the same node occurrence (C ts_node_eq
// parity): both null, or the same tree snapshot and the same occurrence slot.
func (x Node) Equal(other Node) bool {
	if x.IsNull() && other.IsNull() {
		return true
	}
	if x.IsNull() || other.IsNull() {
		return false
	}
	return x.tree == other.tree && x.slot == other.slot
}

// StartByte mirrors ts_node_start_byte.
func (x Node) StartByte() uint32 { return x.pos.Bytes }

// EndByte mirrors ts_node_end_byte (start + subtree size; padding excluded).
func (x Node) EndByte() uint32 {
	if x.h == 0 || !x.live() {
		return x.pos.Bytes
	}
	return x.pos.Bytes + x.tree.arena.Size(x.h).Bytes
}

// StartPoint mirrors ts_node_start_point.
func (x Node) StartPoint() text.Point { return x.pos.Extent }

// EndPoint mirrors ts_node_end_point (point_add(start, size.extent)).
func (x Node) EndPoint() text.Point {
	if x.h == 0 || !x.live() {
		return x.pos.Extent
	}
	return text.LengthAdd(x.pos, x.tree.arena.Size(x.h)).Extent
}

// rawSymbol is the alias if set, else the subtree's grammar symbol.
func (x Node) rawSymbol() lang.Symbol {
	if x.alias != 0 {
		return x.alias
	}
	return x.tree.arena.Symbol(x.h)
}

// Symbol mirrors ts_node_symbol: the public symbol of the alias or subtree
// symbol. The node-table supertypes column is computed from this symbol.
func (x Node) Symbol() lang.Symbol {
	if x.h == 0 || !x.live() {
		return 0
	}
	return x.tree.language.PublicSymbol(x.rawSymbol())
}

// GrammarSymbol mirrors ts_node_grammar_symbol.
func (x Node) GrammarSymbol() lang.Symbol {
	if x.h == 0 || !x.live() {
		return 0
	}
	return x.tree.arena.Symbol(x.h)
}

// Type mirrors ts_node_type: the post-alias symbol name.
func (x Node) Type() string {
	if x.h == 0 || !x.live() {
		return ""
	}
	name, _ := x.tree.language.SymbolName(x.rawSymbol())
	return name
}

// GrammarType mirrors ts_node_grammar_type: the pre-alias symbol name.
func (x Node) GrammarType() string {
	if x.h == 0 || !x.live() {
		return ""
	}
	name, _ := x.tree.language.SymbolName(x.tree.arena.Symbol(x.h))
	return name
}

// Named mirrors ts_node_is_named.
func (x Node) Named() bool {
	if x.h == 0 || !x.live() {
		return false
	}
	if x.alias != 0 {
		return x.tree.language.SymbolMetadata(x.alias).Named
	}
	return x.tree.arena.Named(x.h)
}

// Anonymous reports the inverse of Named.
func (x Node) Anonymous() bool { return !x.Named() }

// IsError mirrors ts_node_is_error (public symbol == ts_builtin_sym_error).
func (x Node) IsError() bool {
	return !x.IsNull() && x.Symbol() == lang.SymbolError
}

// IsMissing mirrors ts_node_is_missing.
func (x Node) IsMissing() bool { return x.h != 0 && x.live() && x.tree.arena.IsMissing(x.h) }

// HasError mirrors ts_node_has_error: error symbol or positive error cost
// (missing nodes carry ERROR_COST_PER_MISSING_TREE + ERROR_COST_PER_RECOVERY).
func (x Node) HasError() bool {
	if x.h == 0 || !x.live() {
		return false
	}
	return x.IsError() || x.tree.arena.ErrorCostOf(x.h) > 0
}

// IsExtra mirrors ts_node_is_extra.
func (x Node) IsExtra() bool { return x.h != 0 && x.live() && x.tree.arena.Extra(x.h) }

// ChildCount mirrors ts_node_child_count (visible children).
func (x Node) ChildCount() uint32 {
	if x.h == 0 || !x.live() {
		return 0
	}
	return x.tree.arena.VisibleChildCount(x.h)
}

// NamedChildCount mirrors ts_node_named_child_count.
func (x Node) NamedChildCount() uint32 {
	if x.h == 0 || !x.live() {
		return 0
	}
	return x.tree.arena.NamedChildCount(x.h)
}

// DescendantCount mirrors ts_node_descendant_count.
func (x Node) DescendantCount() uint32 {
	if x.h == 0 || !x.live() {
		return 0
	}
	return x.tree.arena.VisibleDescendantCount(x.h) + 1
}

// ParseState mirrors ts_node_parse_state.
func (x Node) ParseState() uint16 {
	if x.h == 0 || !x.live() {
		return TreeStateNone
	}
	return x.tree.arena.ParseState(x.h)
}

// SExpr returns the S-expression of x's subtree in the C ts_node_string format
// (named nodes with field names and aliases, MISSING/UNEXPECTED markers).
func (x Node) SExpr() string {
	if x.h == 0 || !x.live() {
		return ""
	}
	return SubtreeString(x.tree.arena, x.h, x.tree.language, false)
}

// nodeChildIterator mirrors NodeChildIterator (node.c:7-14, 57-105).
type nodeChildIterator struct {
	tree                 *Tree
	a                    *Arena
	parent               Handle
	parentIdx            uint64
	kids                 []Handle
	position             text.Length
	childIndex           uint32
	structuralChildIndex uint32
	aliasSequence        []lang.Symbol
}

func (x Node) iterateChildren() nodeChildIterator {
	if x.h == 0 || !x.live() {
		return nodeChildIterator{tree: x.tree}
	}
	a := x.tree.arena
	if a.ChildCount(x.h) == 0 {
		return nodeChildIterator{tree: x.tree, a: a}
	}
	return nodeChildIterator{
		tree:          x.tree,
		a:             a,
		parent:        x.h,
		parentIdx:     uint64(x.h) >> 1,
		kids:          a.Children(x.h),
		position:      x.pos,
		aliasSequence: x.tree.language.AliasSequence(uint32(a.ProductionID(x.h))),
	}
}

func (it *nodeChildIterator) next() (Node, bool) {
	if it.parent == 0 || int(it.childIndex) == len(it.kids) {
		return Node{}, false
	}
	child := it.kids[it.childIndex]
	var aliasSymbol lang.Symbol
	if !it.a.Extra(child) {
		if it.aliasSequence != nil && int(it.structuralChildIndex) < len(it.aliasSequence) {
			aliasSymbol = it.aliasSequence[it.structuralChildIndex]
		}
		it.structuralChildIndex++
	}
	if it.childIndex > 0 {
		it.position = text.LengthAdd(it.position, it.a.Padding(child))
	}
	slot := it.parentIdx<<32 | uint64(it.childIndex)
	result := Node{tree: it.tree, h: child, slot: slot, pos: it.position, alias: aliasSymbol}
	it.position = text.LengthAdd(it.position, it.a.Size(child))
	it.childIndex++
	return result, true
}

// isRelevant mirrors ts_node__is_relevant (node.c:109-121).
func isRelevant(x Node, includeAnonymous bool) bool {
	a := x.tree.arena
	if includeAnonymous {
		return a.Visible(x.h) || x.alias != 0
	}
	if x.alias != 0 {
		return x.tree.language.SymbolMetadata(x.alias).Named
	}
	return a.Visible(x.h) && a.Named(x.h)
}

// relevantChildCount mirrors ts_node__relevant_child_count (node.c:123-137).
func relevantChildCount(x Node, includeAnonymous bool) uint32 {
	if x.h == 0 {
		return 0
	}
	a := x.tree.arena
	if includeAnonymous {
		return a.VisibleChildCount(x.h)
	}
	return a.NamedChildCount(x.h)
}

// child mirrors ts_node__child (node.c:139-174).
func (x Node) child(childIndex uint32, includeAnonymous bool) Node {
	if !x.live() {
		return Node{}
	}
	result := x
	didDescend := true
	for didDescend {
		didDescend = false
		index := uint32(0)
		it := result.iterateChildren()
		for {
			child, ok := it.next()
			if !ok {
				break
			}
			if isRelevant(child, includeAnonymous) {
				if index == childIndex {
					return child
				}
				index++
			} else {
				grandchildIndex := childIndex - index
				grandchildCount := relevantChildCount(child, includeAnonymous)
				if grandchildIndex < grandchildCount {
					didDescend = true
					result = child
					childIndex = grandchildIndex
					break
				}
				index += grandchildCount
			}
		}
	}
	return Node{}
}

// Child mirrors ts_node_child.
func (x Node) Child(childIndex uint32) Node { return x.child(childIndex, true) }

// NamedChild mirrors ts_node_named_child.
func (x Node) NamedChild(childIndex uint32) Node { return x.child(childIndex, false) }

// Children returns an iterator over the visible children in order (C
// ts_node_children); it yields nothing for a null, released or childless node.
func (x Node) Children() iter.Seq[Node] { return x.childrenSeq(true) }

// NamedChildren returns an iterator over the visible named children in order
// (C ts_node_named_children).
func (x Node) NamedChildren() iter.Seq[Node] { return x.childrenSeq(false) }

func (x Node) childrenSeq(includeAnonymous bool) iter.Seq[Node] {
	return func(yield func(Node) bool) {
		if x.h == 0 || !x.live() {
			return
		}
		frames := []nodeChildIterator{x.iterateChildren()}
		for len(frames) > 0 {
			top := &frames[len(frames)-1]
			child, ok := top.next()
			if !ok {
				frames = frames[:len(frames)-1]
				continue
			}
			if isRelevant(child, includeAnonymous) {
				if !yield(child) {
					return
				}
			} else if relevantChildCount(child, includeAnonymous) > 0 {
				frames = append(frames, child.iterateChildren())
			}
		}
	}
}

// subtreeHasTrailingEmptyDescendant mirrors
// ts_subtree_has_trailing_empty_descendant (node.c:176-188): subtree-handle
// equality (C child.ptr == other.ptr), not occurrence identity.
func subtreeHasTrailingEmptyDescendant(a *Arena, self, other Handle) bool {
	for i := int(a.ChildCount(self)) - 1; i >= 0; i-- {
		child := a.Children(self)[i]
		if a.TotalBytes(child) > 0 {
			break
		}
		if child == other || subtreeHasTrailingEmptyDescendant(a, child, other) {
			return true
		}
	}
	return false
}

// prevSibling mirrors ts_node__prev_sibling (node.c:190-249).
//
//nolint:gocognit,gocyclo,cyclop,nestif,gocritic // ported M6 node navigation: spike-verified sibling search kept identical.
func (x Node) prevSibling(includeAnonymous bool) Node {
	if !x.live() {
		return Node{}
	}
	a := x.tree.arena
	selfSubtree := x.h
	selfIsEmpty := a.TotalBytes(selfSubtree) == 0
	targetEndByte := x.EndByte()

	node := x.Parent()
	earlierNode := Node{}
	earlierNodeIsRelevant := false

	for !node.IsNull() {
		earlierChild := Node{}
		earlierChildIsRelevant := false
		foundChildContainingTarget := false
		child := Node{}

		it := node.iterateChildren()
		for {
			c, ok := it.next()
			if !ok {
				break
			}
			child = c
			if sameOccurrence(child, x) {
				break
			}
			if it.position.Bytes > targetEndByte {
				foundChildContainingTarget = true
				break
			}
			if it.position.Bytes == targetEndByte &&
				(!selfIsEmpty || subtreeHasTrailingEmptyDescendant(it.a, child.h, selfSubtree)) {
				foundChildContainingTarget = true
				break
			}
			if isRelevant(child, includeAnonymous) {
				earlierChild = child
				earlierChildIsRelevant = true
			} else if relevantChildCount(child, includeAnonymous) > 0 {
				earlierChild = child
				earlierChildIsRelevant = false
			}
		}

		if foundChildContainingTarget {
			if !earlierChild.IsNull() {
				earlierNode = earlierChild
				earlierNodeIsRelevant = earlierChildIsRelevant
			}
			node = child
		} else if earlierChildIsRelevant {
			return earlierChild
		} else if !earlierChild.IsNull() {
			node = earlierChild
		} else if earlierNodeIsRelevant {
			return earlierNode
		} else {
			node = earlierNode
			earlierNode = Node{}
			earlierNodeIsRelevant = false
		}
	}
	return Node{}
}

// nextSibling mirrors ts_node__next_sibling (node.c:251-308).
//
//nolint:gocognit,gocyclo,cyclop,nestif,gocritic // ported M6 node navigation: spike-verified sibling search kept identical.
func (x Node) nextSibling(includeAnonymous bool) Node {
	if !x.live() {
		return Node{}
	}
	targetEndByte := x.EndByte()

	node := x.Parent()
	laterNode := Node{}
	laterNodeIsRelevant := false

	for !node.IsNull() {
		laterChild := Node{}
		laterChildIsRelevant := false
		childContainingTarget := Node{}

		it := node.iterateChildren()
		for {
			child, ok := it.next()
			if !ok {
				break
			}
			if it.position.Bytes <= targetEndByte {
				continue
			}
			startByte := x.StartByte()
			childStartByte := child.StartByte()
			isEmpty := startByte == targetEndByte
			containsTarget := childStartByte <= startByte
			if isEmpty {
				containsTarget = childStartByte < startByte
			}
			if containsTarget {
				if child.h != x.h {
					childContainingTarget = child
				}
			} else if isRelevant(child, includeAnonymous) {
				laterChild = child
				laterChildIsRelevant = true
				break
			} else if relevantChildCount(child, includeAnonymous) > 0 {
				laterChild = child
				laterChildIsRelevant = false
				break
			}
		}

		if !childContainingTarget.IsNull() {
			if !laterChild.IsNull() {
				laterNode = laterChild
				laterNodeIsRelevant = laterChildIsRelevant
			}
			node = childContainingTarget
		} else if laterChildIsRelevant {
			return laterChild
		} else if !laterChild.IsNull() {
			node = laterChild
		} else if laterNodeIsRelevant {
			return laterNode
		} else {
			node = laterNode
		}
	}
	return Node{}
}

// NextSibling mirrors ts_node_next_sibling.
func (x Node) NextSibling() Node { return x.nextSibling(true) }

// NextNamedSibling mirrors ts_node_next_named_sibling.
func (x Node) NextNamedSibling() Node { return x.nextSibling(false) }

// PrevSibling mirrors ts_node_prev_sibling.
func (x Node) PrevSibling() Node { return x.prevSibling(true) }

// PrevNamedSibling mirrors ts_node_prev_named_sibling.
func (x Node) PrevNamedSibling() Node { return x.prevSibling(false) }

// childWithDescendant mirrors ts_node_child_with_descendant (node.c:561-592).
//
//nolint:gocognit // ported M6 descendant search: spike-verified navigation kept identical.
func childWithDescendant(self, descendant Node) Node {
	startByte := descendant.StartByte()
	endByte := descendant.EndByte()
	isEmpty := startByte == endByte

	cur := self
	for {
		it := cur.iterateChildren()
		for {
			child, ok := it.next()
			if !ok {
				return Node{}
			}
			cur = child
			if cur.StartByte() > startByte {
				return Node{}
			}
			if sameOccurrence(cur, descendant) {
				return cur
			}
			if isEmpty && it.position.Bytes >= endByte && cur.ChildCount() > 0 {
				kid := childWithDescendant(cur, descendant)
				if !kid.IsNull() {
					if isRelevant(cur, true) {
						return cur
					}
					return kid
				}
			}
			var cont bool
			if isEmpty {
				cont = it.position.Bytes <= endByte
			} else {
				cont = it.position.Bytes < endByte
			}
			if !cont && cur.ChildCount() != 0 {
				break
			}
		}
		if isRelevant(cur, true) {
			break
		}
	}
	return cur
}

// sameOccurrence compares node occurrence identity: tree identity plus slot
// identity (C ts_node_eq node.c:493-495). It is NOT subtree-handle equality.
func sameOccurrence(a, b Node) bool {
	return a.h != 0 && b.h != 0 && a.tree == b.tree && a.slot == b.slot
}

// Parent mirrors ts_node_parent.
func (x Node) Parent() Node {
	if x.h == 0 || !x.live() {
		return Node{}
	}
	node := x.tree.RootNode()
	if sameOccurrence(node, x) {
		return Node{}
	}
	for {
		next := childWithDescendant(node, x)
		if sameOccurrence(next, x) || next.IsNull() {
			break
		}
		node = next
	}
	return node
}

// fieldNameFromLanguage mirrors ts_node__field_name_from_language
// (node.c:674-688).
func fieldNameFromLanguage(self Node, structuralChildIndex uint32) (string, bool) {
	if !self.live() {
		return "", false
	}
	for _, m := range self.tree.language.FieldMap(uint32(self.tree.arena.ProductionID(self.h))) {
		if !m.Inherited && uint32(m.ChildIndex) == structuralChildIndex {
			return self.tree.language.FieldNameForID(m.FieldID)
		}
	}
	return "", false
}

// FieldNameForChild mirrors ts_node_field_name_for_child.
func (x Node) FieldNameForChild(childIndex uint32) (string, bool) {
	return x.fieldNameForChildIndex(childIndex, true)
}

// FieldNameForNamedChild mirrors ts_node_field_name_for_named_child.
func (x Node) FieldNameForNamedChild(namedChildIndex uint32) (string, bool) {
	return x.fieldNameForChildIndex(namedChildIndex, false)
}

//nolint:gocognit,nestif // ported M6 field name lookup: spike-verified descent kept identical.
func (x Node) fieldNameForChildIndex(childIndex uint32, includeAnonymous bool) (string, bool) {
	if !x.live() {
		return "", false
	}
	result := x
	didDescend := true
	inheritedName := ""
	hasInherited := false
	for didDescend {
		didDescend = false
		index := uint32(0)
		it := result.iterateChildren()
		for {
			child, ok := it.next()
			if !ok {
				break
			}
			if isRelevant(child, includeAnonymous) {
				if index == childIndex {
					if child.IsExtra() {
						return "", false
					}
					if name, ok := fieldNameFromLanguage(result, it.structuralChildIndex-1); ok {
						return name, true
					}
					if hasInherited {
						return inheritedName, true
					}
					return "", false
				}
				index++
			} else {
				grandchildIndex := childIndex - index
				grandchildCount := relevantChildCount(child, includeAnonymous)
				if grandchildIndex < grandchildCount {
					if name, ok := fieldNameFromLanguage(result, it.structuralChildIndex-1); ok {
						inheritedName = name
						hasInherited = true
					}
					didDescend = true
					result = child
					childIndex = grandchildIndex
					break
				}
				index += grandchildCount
			}
		}
	}
	return "", false
}

// ChildByFieldID mirrors ts_node_child_by_field_id (node.c:602-672).
//
//nolint:gocognit,gocyclo,cyclop,nestif,gocritic // ported M6 field-id child lookup: spike-verified search kept identical.
func (x Node) ChildByFieldID(fieldID lang.FieldID) Node {
	if !x.live() {
		return Node{}
	}
	self := x
recur:
	if fieldID == 0 || self.ChildCount() == 0 {
		return Node{}
	}
	fieldMap := self.tree.language.FieldMap(uint32(self.tree.arena.ProductionID(self.h)))
	if len(fieldMap) == 0 {
		return Node{}
	}
	// The field map entries are sorted by field id; narrow to the entries for
	// this field id exactly as C does.
	start, end := 0, len(fieldMap)
	for start < end && fieldMap[start].FieldID < fieldID {
		start++
	}
	for end > start && fieldMap[end-1].FieldID > fieldID {
		end--
	}
	if start == end {
		return Node{}
	}
	it := self.iterateChildren()
	for {
		child, ok := it.next()
		if !ok {
			break
		}
		if !child.tree.arena.Extra(child.h) {
			index := it.structuralChildIndex - 1
			if index < uint32(fieldMap[start].ChildIndex) {
				continue
			}
			if fieldMap[start].Inherited {
				if start+1 == end {
					self = child
					goto recur
				}
				result := child.ChildByFieldID(fieldID)
				if !result.IsNull() {
					return result
				}
				start++
				if start == end {
					return Node{}
				}
			} else if isRelevant(child, true) {
				return child
			} else if child.ChildCount() > 0 {
				return child.Child(0)
			} else {
				start++
				if start == end {
					return Node{}
				}
			}
		}
	}
	return Node{}
}

// ChildByFieldName mirrors ts_node_child_by_field_name.
func (x Node) ChildByFieldName(name string) Node {
	if x.IsNull() || !x.live() {
		return Node{}
	}
	id := x.tree.language.FieldIDForName(name)
	return x.ChildByFieldID(id)
}
