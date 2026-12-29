package tree

import (
	"math"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/text"
)

// RootNode mirrors ts_tree_root_node: the root subtree positioned at its
// padding (leading whitespace is part of the root's start offset). A nil, zero
// or released tree yields the zero (null) Node.
func (t *Tree) RootNode() Node {
	if t == nil || t.root == 0 || t.released.Load() || t.arena == nil {
		return Node{}
	}
	return Node{tree: t, h: t.root, slot: 0, pos: t.arena.Padding(t.root)}
}

// cursorEntry mirrors TreeCursorEntry (tree_cursor.h:6-12); slot carries the
// occurrence slot identity of the entry.
type cursorEntry struct {
	subtree              Handle
	slot                 uint64
	position             text.Length
	childIndex           uint32
	structuralChildIndex uint32
	descendantIndex      uint32
}

// TreeCursor mirrors TSTreeCursor / TreeCursor (tree_cursor.c). It walks the
// visible tree only (goto_first_child / goto_next_sibling skip invisible
// wrapper nodes, exactly as C); the internal entry stack keeps the hidden
// entries needed by current_status, field ids and inherited-field provenance.
//
//nolint:revive // TreeCursor name is the S2B internal API matching the public facade.
type TreeCursor struct {
	tree            *Tree
	stack           []cursorEntry
	rootAliasSymbol lang.Symbol
}

type cursorStep uint8

const (
	cursorStepNone cursorStep = iota
	cursorStepHidden
	cursorStepVisible
)

// NewTreeCursor mirrors ts_tree_cursor_new and positions the cursor at node.
func NewTreeCursor(node Node) *TreeCursor {
	c := &TreeCursor{}
	c.Reset(node)
	return c
}

// Reset mirrors ts_tree_cursor_reset / ts_tree_cursor_init. It stores the node
// without consulting tree storage.
func (c *TreeCursor) Reset(node Node) {
	c.tree = node.tree
	c.rootAliasSymbol = node.alias
	c.stack = c.stack[:0]
	if node.h != 0 {
		c.stack = append(c.stack, cursorEntry{
			subtree:  node.h,
			slot:     node.slot,
			position: node.pos,
		})
	}
}

// Tree returns the snapshot tree the cursor walks (nil for a cursor reset on
// the zero node).
func (c *TreeCursor) Tree() *Tree { return c.tree }

func (c *TreeCursor) live() bool {
	return c.tree != nil && !c.tree.Released() && c.tree.arena != nil
}

// isEntryVisible mirrors the static ts_tree_cursor_is_entry_visible
// (tree_cursor.c:23-38).
func (c *TreeCursor) isEntryVisible(index int) bool {
	if !c.live() || index < 0 || index >= len(c.stack) {
		return false
	}
	a := c.tree.arena
	entry := &c.stack[index]
	if index == 0 || a.Visible(entry.subtree) {
		return true
	}
	if !a.Extra(entry.subtree) {
		parent := &c.stack[index-1]
		return c.tree.language.AliasAt(uint32(a.ProductionID(parent.subtree)), entry.structuralChildIndex) != 0
	}
	return false
}

// cursorChildIterator mirrors CursorChildIterator (tree_cursor.c:11-19,
// 39-165).
type cursorChildIterator struct {
	tree                 *Tree
	a                    *Arena
	parent               Handle
	parentIdx            uint64
	kids                 []Handle
	position             text.Length
	childIndex           uint32
	structuralChildIndex uint32
	descendantIndex      uint32
	aliasSequence        []lang.Symbol
}

func (c *TreeCursor) iterateChildren() cursorChildIterator {
	if len(c.stack) == 0 || !c.live() {
		return cursorChildIterator{tree: c.tree}
	}
	last := &c.stack[len(c.stack)-1]
	a := c.tree.arena
	if a.ChildCount(last.subtree) == 0 {
		return cursorChildIterator{tree: c.tree, a: a}
	}
	aliasSequence := c.tree.language.AliasSequence(uint32(a.ProductionID(last.subtree)))
	descendantIndex := last.descendantIndex
	if c.isEntryVisible(len(c.stack) - 1) {
		descendantIndex++
	}
	return cursorChildIterator{
		tree:            c.tree,
		a:               a,
		parent:          last.subtree,
		parentIdx:       uint64(last.subtree) >> 1,
		kids:            a.Children(last.subtree),
		position:        last.position,
		descendantIndex: descendantIndex,
		aliasSequence:   aliasSequence,
	}
}

func (it *cursorChildIterator) next() (cursorEntry, bool, bool) {
	if it.parent == 0 || int(it.childIndex) == len(it.kids) {
		return cursorEntry{}, false, false
	}
	child := it.kids[it.childIndex]
	result := cursorEntry{
		subtree:              child,
		slot:                 it.parentIdx<<32 | uint64(it.childIndex),
		position:             it.position,
		childIndex:           it.childIndex,
		structuralChildIndex: it.structuralChildIndex,
		descendantIndex:      it.descendantIndex,
	}
	visible := it.a.Visible(child)
	extra := it.a.Extra(child)
	if !extra {
		if it.aliasSequence != nil && int(it.structuralChildIndex) < len(it.aliasSequence) &&
			it.aliasSequence[it.structuralChildIndex] != 0 {
			visible = true
		}
		it.structuralChildIndex++
	}
	it.descendantIndex += it.a.VisibleDescendantCount(child)
	if visible {
		it.descendantIndex++
	}
	it.position = text.LengthAdd(it.position, it.a.Size(child))
	it.childIndex++
	if int(it.childIndex) < len(it.kids) {
		nextChild := it.kids[it.childIndex]
		it.position = text.LengthAdd(it.position, it.a.Padding(nextChild))
	}
	return result, visible, true
}

// lengthBacktrack mirrors tree_cursor.c:108-118.
func lengthBacktrack(a, b text.Length) text.Length {
	if a.Undefined() || b.Extent.Row != 0 {
		return text.LengthUndefined()
	}
	return text.Length{
		Bytes: a.Bytes - b.Bytes,
		Extent: text.Point{
			Row:    a.Extent.Row,
			Column: a.Extent.Column - b.Extent.Column,
		},
	}
}

func (it *cursorChildIterator) previous() (cursorEntry, bool, bool) {
	if it.parent == 0 || it.childIndex == math.MaxUint32 {
		return cursorEntry{}, false, false
	}
	child := it.a.child(it.parent, it.childIndex)
	result := cursorEntry{
		subtree:              child,
		slot:                 it.parentIdx<<32 | uint64(it.childIndex),
		position:             it.position,
		childIndex:           it.childIndex,
		structuralChildIndex: it.structuralChildIndex,
		descendantIndex:      it.descendantIndex,
	}
	visible := it.a.Visible(child)
	extra := it.a.Extra(child)

	it.position = lengthBacktrack(it.position, it.a.Padding(child))
	it.childIndex--

	if !extra && it.aliasSequence != nil {
		if int(it.structuralChildIndex) < len(it.aliasSequence) &&
			it.aliasSequence[it.structuralChildIndex] != 0 {
			visible = true
		}
		if it.structuralChildIndex > 0 {
			it.structuralChildIndex--
		}
	}

	if it.childIndex < uint32(len(it.kids)) { //nolint:gosec // cursor child index and child slice length are bounded by the node's child count.
		previousChild := it.kids[it.childIndex]
		previousVisible := it.a.Visible(previousChild)
		if !it.a.Extra(previousChild) && it.aliasSequence != nil &&
			int(it.structuralChildIndex) < len(it.aliasSequence) &&
			it.aliasSequence[it.structuralChildIndex] != 0 {
			previousVisible = true
		}
		it.descendantIndex -= it.a.VisibleDescendantCount(previousChild)
		if previousVisible {
			it.descendantIndex--
		}
		it.position = lengthBacktrack(it.position, it.a.Size(previousChild))
	}
	return result, visible, true
}

// gotoFirstChildInternal mirrors ts_tree_cursor_goto_first_child_internal.
func (c *TreeCursor) gotoFirstChildInternal() cursorStep {
	it := c.iterateChildren()
	for {
		entry, visible, ok := it.next()
		if !ok {
			return cursorStepNone
		}
		if visible {
			c.stack = append(c.stack, entry)
			return cursorStepVisible
		}
		if it.a.VisibleChildCount(entry.subtree) > 0 {
			c.stack = append(c.stack, entry)
			return cursorStepHidden
		}
	}
}

// GotoFirstChild mirrors ts_tree_cursor_goto_first_child.
func (c *TreeCursor) GotoFirstChild() bool {
	if !c.live() {
		return false
	}
	for {
		switch c.gotoFirstChildInternal() {
		case cursorStepHidden:
			continue
		case cursorStepVisible:
			return true
		default:
			return false
		}
	}
}

// gotoLastChildInternal mirrors ts_tree_cursor_goto_last_child_internal.
func (c *TreeCursor) gotoLastChildInternal() cursorStep {
	it := c.iterateChildren()
	if it.parent == 0 || len(it.kids) == 0 {
		return cursorStepNone
	}
	var lastEntry cursorEntry
	lastStep := cursorStepNone
	for {
		entry, visible, ok := it.next()
		if !ok {
			break
		}
		if visible {
			lastEntry = entry
			lastStep = cursorStepVisible
		} else if it.a.VisibleChildCount(entry.subtree) > 0 {
			lastEntry = entry
			lastStep = cursorStepHidden
		}
	}
	if lastEntry.subtree != 0 {
		c.stack = append(c.stack, lastEntry)
		return lastStep
	}
	return cursorStepNone
}

// GotoLastChild mirrors ts_tree_cursor_goto_last_child.
func (c *TreeCursor) GotoLastChild() bool {
	if !c.live() {
		return false
	}
	for {
		switch c.gotoLastChildInternal() {
		case cursorStepHidden:
			continue
		case cursorStepVisible:
			return true
		default:
			return false
		}
	}
}

type cursorAdvanceFunc func(*cursorChildIterator) (cursorEntry, bool, bool)

// gotoSiblingInternal mirrors ts_tree_cursor_goto_sibling_internal.
func (c *TreeCursor) gotoSiblingInternal(advance cursorAdvanceFunc) cursorStep {
	initialSize := len(c.stack)
	for len(c.stack) > 1 {
		entry := c.stack[len(c.stack)-1]
		c.stack = c.stack[:len(c.stack)-1]
		it := c.iterateChildren()
		it.childIndex = entry.childIndex
		it.structuralChildIndex = entry.structuralChildIndex
		it.position = entry.position
		it.descendantIndex = entry.descendantIndex

		var visible bool
		if e, vis, ok := advance(&it); ok {
			entry = e
			visible = vis
		}
		if visible && len(c.stack)+1 < initialSize {
			break
		}
		for {
			e, vis, ok := advance(&it)
			if !ok {
				break
			}
			entry = e
			if vis {
				c.stack = append(c.stack, entry)
				return cursorStepVisible
			}
			if it.a.VisibleChildCount(entry.subtree) > 0 {
				c.stack = append(c.stack, entry)
				return cursorStepHidden
			}
		}
	}
	c.stack = c.stack[:initialSize]
	return cursorStepNone
}

// GotoNextSibling mirrors ts_tree_cursor_goto_next_sibling.
func (c *TreeCursor) GotoNextSibling() bool {
	if !c.live() {
		return false
	}
	switch c.gotoSiblingInternal((*cursorChildIterator).next) {
	case cursorStepHidden:
		c.GotoFirstChild()
		return true
	case cursorStepVisible:
		return true
	default:
		return false
	}
}

// gotoPreviousSiblingInternal mirrors ts_tree_cursor_goto_previous_sibling_internal.
func (c *TreeCursor) gotoPreviousSiblingInternal() cursorStep {
	step := c.gotoSiblingInternal((*cursorChildIterator).previous)
	if step == cursorStepNone {
		return step
	}
	last := &c.stack[len(c.stack)-1]
	if !last.position.Undefined() {
		return step
	}
	parent := &c.stack[len(c.stack)-2]
	position := parent.position
	childIndex := last.childIndex
	a := c.tree.arena
	children := a.Children(parent.subtree)
	if childIndex > 0 {
		position = text.LengthAdd(position, a.Size(children[0]))
		for i := uint32(1); i < childIndex; i++ {
			position = text.LengthAdd(position, a.TotalSize(children[i]))
		}
		position = text.LengthAdd(position, a.Padding(children[childIndex]))
	}
	last.position = position
	return step
}

// GotoPreviousSibling mirrors ts_tree_cursor_goto_previous_sibling.
func (c *TreeCursor) GotoPreviousSibling() bool {
	if !c.live() {
		return false
	}
	switch c.gotoPreviousSiblingInternal() {
	case cursorStepHidden:
		c.GotoLastChild()
		return true
	case cursorStepVisible:
		return true
	default:
		return false
	}
}

// GotoParent mirrors ts_tree_cursor_goto_parent.
func (c *TreeCursor) GotoParent() bool {
	if !c.live() {
		return false
	}
	for i := len(c.stack) - 2; i >= 0; i-- {
		if c.isEntryVisible(i) {
			c.stack = c.stack[:i+1]
			return true
		}
	}
	return false
}

// CurrentDescendantIndex mirrors ts_tree_cursor_current_descendant_index. It
// reads no tree storage and still returns after the tree is released.
func (c *TreeCursor) CurrentDescendantIndex() uint32 {
	if len(c.stack) == 0 {
		return 0
	}
	return c.stack[len(c.stack)-1].descendantIndex
}

// CurrentDepth mirrors ts_tree_cursor_current_depth.
func (c *TreeCursor) CurrentDepth() uint32 {
	if !c.live() {
		return 0
	}
	var depth uint32
	for i := 1; i < len(c.stack); i++ {
		if c.isEntryVisible(i) {
			depth++
		}
	}
	return depth
}

// CurrentNode mirrors ts_tree_cursor_current_node (tree_cursor.c:492-511).
func (c *TreeCursor) CurrentNode() Node {
	if len(c.stack) == 0 || !c.live() {
		return Node{}
	}
	last := &c.stack[len(c.stack)-1]
	a := c.tree.arena
	isExtra := a.Extra(last.subtree)
	var aliasSymbol lang.Symbol
	if !isExtra {
		aliasSymbol = c.rootAliasSymbol
		if len(c.stack) > 1 {
			parent := &c.stack[len(c.stack)-2]
			aliasSymbol = c.tree.language.AliasAt(uint32(a.ProductionID(parent.subtree)), last.structuralChildIndex)
		}
	}
	return Node{tree: c.tree, h: last.subtree, slot: last.slot, pos: last.position, alias: aliasSymbol}
}

// subtreeSymbol mirrors the subtree_symbol macro in
// ts_tree_cursor_current_status (tree_cursor.c:543-550).
func subtreeSymbol(a *Arena, sub Handle, structuralChildIndex uint32, aliasSequence []lang.Symbol) lang.Symbol {
	if !a.Extra(sub) && aliasSequence != nil &&
		int(structuralChildIndex) < len(aliasSequence) &&
		aliasSequence[structuralChildIndex] != 0 {
		return aliasSequence[structuralChildIndex]
	}
	return a.Symbol(sub)
}

// CursorStatus is the result of ts_tree_cursor_current_status.
type CursorStatus struct {
	FieldID                           lang.FieldID
	HasLaterSiblings                  bool
	HasLaterNamedSiblings             bool
	CanHaveLaterSiblingsWithThisField bool
	Supertypes                        []lang.Symbol
}

// CurrentStatus mirrors ts_tree_cursor_current_status
// (tree_cursor.c:515-633). supertypes receives at most maxSupertypes
// symbols, inner to outer, in the order C records them.
//
//nolint:gocognit,gocyclo,cyclop,nestif // ported M6 cursor status: spike-verified ancestor scan kept identical.
func (c *TreeCursor) CurrentStatus(maxSupertypes int) CursorStatus {
	var st CursorStatus
	if maxSupertypes < 0 {
		maxSupertypes = 0
	}
	if !c.live() {
		return st
	}
	l := c.tree.language
	a := c.tree.arena
	for i := len(c.stack) - 1; i > 0; i-- {
		entry := &c.stack[i]
		parentEntry := &c.stack[i-1]
		aliasSequence := l.AliasSequence(uint32(a.ProductionID(parentEntry.subtree)))

		entrySymbol := subtreeSymbol(a, entry.subtree, entry.structuralChildIndex, aliasSequence)
		entryMetadata := l.SymbolMetadata(entrySymbol)
		if i != len(c.stack)-1 && entryMetadata.Visible {
			break
		}
		if entryMetadata.Supertype && len(st.Supertypes) < maxSupertypes {
			st.Supertypes = append(st.Supertypes, entrySymbol)
		}
		if !st.HasLaterNamedSiblings {
			siblings := a.Children(parentEntry.subtree)
			structuralChildIndex := entry.structuralChildIndex
			if !a.Extra(entry.subtree) {
				structuralChildIndex++
			}
			for j := entry.childIndex + 1; j < uint32(len(siblings)); j++ { //nolint:gosec // child index and sibling length are bounded by the node's child count.
				sibling := siblings[j]
				siblingMetadata := l.SymbolMetadata(subtreeSymbol(a, sibling, structuralChildIndex, aliasSequence))
				if siblingMetadata.Visible {
					st.HasLaterSiblings = true
					if siblingMetadata.Named {
						st.HasLaterNamedSiblings = true
						break
					}
				} else if a.VisibleChildCount(sibling) > 0 {
					st.HasLaterSiblings = true
					if a.NamedChildCount(sibling) > 0 {
						st.HasLaterNamedSiblings = true
						break
					}
				}
				if !a.Extra(sibling) {
					structuralChildIndex++
				}
			}
		}
		if !a.Extra(entry.subtree) {
			fieldMap := l.FieldMap(uint32(a.ProductionID(parentEntry.subtree)))
			if st.FieldID == 0 {
				for _, m := range fieldMap {
					if !m.Inherited && uint32(m.ChildIndex) == entry.structuralChildIndex {
						st.FieldID = m.FieldID
						break
					}
				}
			}
			if st.FieldID != 0 {
				for _, m := range fieldMap {
					if m.FieldID == st.FieldID && uint32(m.ChildIndex) > entry.structuralChildIndex {
						st.CanHaveLaterSiblingsWithThisField = true
						break
					}
				}
			}
		}
	}
	return st
}

// CurrentFieldID mirrors ts_tree_cursor_current_field_id
// (tree_cursor.c:673-702). This is the algorithm behind the node-table
// fieldName column (current_field_name calls it).
func (c *TreeCursor) CurrentFieldID() lang.FieldID {
	if !c.live() {
		return 0
	}
	l := c.tree.language
	a := c.tree.arena
	for i := len(c.stack) - 1; i > 0; i-- {
		entry := &c.stack[i]
		parentEntry := &c.stack[i-1]
		if i != len(c.stack)-1 && c.isEntryVisible(i) {
			break
		}
		if a.Extra(entry.subtree) {
			break
		}
		fieldMap := l.FieldMap(uint32(a.ProductionID(parentEntry.subtree)))
		for _, m := range fieldMap {
			if !m.Inherited && uint32(m.ChildIndex) == entry.structuralChildIndex {
				return m.FieldID
			}
		}
	}
	return 0
}

// CurrentFieldName mirrors ts_tree_cursor_current_field_name.
func (c *TreeCursor) CurrentFieldName() string {
	if !c.live() {
		return ""
	}
	id := c.CurrentFieldID()
	if id == 0 {
		return ""
	}
	name, _ := c.tree.language.FieldNameForID(id)
	return name
}

// CurrentFieldInherited mirrors the harness helper cursor_field_inherited: a
// non-zero field id reached through at least one hidden (invisible) cursor
// entry between the current node and its nearest visible ancestor.
func (c *TreeCursor) CurrentFieldInherited(fieldID lang.FieldID) bool {
	if fieldID == 0 || len(c.stack) < 2 || !c.live() {
		return false
	}
	hidden := 0
	for i := len(c.stack) - 2; i >= 0; i-- {
		if c.isEntryVisible(i) {
			break
		}
		hidden++
	}
	return hidden > 0
}
