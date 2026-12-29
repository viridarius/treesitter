package tree

import (
	"sync/atomic"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/text"
)

// C error costs (error_costs.h).
const (
	// ErrorState is ERROR_STATE (parser state 0); untyped so it compares with
	// both lang.State and the uint16 parse state stored on records.
	ErrorState = 0
	// ErrorCostPerRecovery is ERROR_COST_PER_RECOVERY.
	ErrorCostPerRecovery uint32 = 500
	// ErrorCostPerMissing is ERROR_COST_PER_MISSING_TREE.
	ErrorCostPerMissing uint32 = 110
	// ErrorCostPerSkipTree is ERROR_COST_PER_SKIPPED_TREE.
	ErrorCostPerSkipTree uint32 = 100
	// ErrorCostPerSkipLine is ERROR_COST_PER_SKIPPED_LINE.
	ErrorCostPerSkipLine uint32 = 30
	// ErrorCostPerSkipChar is ERROR_COST_PER_SKIPPED_CHAR.
	ErrorCostPerSkipChar uint32 = 1
)

// TreeStateNone is TS_TREE_STATE_NONE.
const TreeStateNone uint16 = 0xFFFF

// Tree is a parsed syntax tree snapshot owning one arena lease and the
// reference to its root subtree; recycler is the bounded idle cache of the
// parser that created the tree (Copy retains it).
type Tree struct {
	root     Handle
	language *lang.Language
	arena    *Arena
	recycler *Recycler
	released atomic.Bool
}

// Released reports whether Release has started on t (nil is treated as
// released by the facade).
func (t *Tree) Released() bool { return t == nil || t.released.Load() }

// Language returns the language identity t was parsed with.
func (t *Tree) Language() *lang.Language {
	if t == nil {
		return nil
	}
	return t.language
}

// Arena returns t's arena (nil for a zero tree).
func (t *Tree) Arena() *Arena {
	if t == nil {
		return nil
	}
	return t.arena
}

// Root returns the root subtree handle (0 only for an invalid/released tree).
func (t *Tree) Root() Handle {
	if t == nil || t.released.Load() {
		return 0
	}
	return t.root
}

// Sexp returns the raw ts_node_string text (named-only, fields, aliases,
// MISSING/UNEXPECTED markers). A nil or released tree returns "".
func (t *Tree) Sexp() string {
	if t == nil || t.released.Load() {
		return ""
	}
	if t.arena == nil || t.root == 0 {
		return ""
	}
	return SubtreeString(t.arena, t.root, t.language, false)
}

// HasError reports whether the tree contains an error or missing node
// (root error cost > 0, equivalent to ts_node_has_error for this slice).
func (t *Tree) HasError() bool {
	if t == nil || t.released.Load() || t.root == 0 || t.arena == nil {
		return false
	}
	return t.arena.ErrorCostOf(t.root) > 0
}

// NodeCount returns the number of nodes in the tree (all subtrees, including
// hidden ones) — an internal self-check helper, not the C node table count.
func (t *Tree) NodeCount() int {
	if t == nil || t.released.Load() || t.root == 0 || t.arena == nil {
		return 0
	}
	count := 0
	stack := []Handle{t.root}
	for len(stack) > 0 {
		h := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		count++
		kids := t.arena.Children(h)
		for i := len(kids) - 1; i >= 0; i-- {
			stack = append(stack, kids[i])
		}
	}
	return count
}

// NewLeaf mirrors ts_subtree_new_leaf: an inline leaf when canInlineLeaf
// holds (exact C limits), a heap leaf record at every boundary.
func (a *Arena) NewLeaf(
	language *lang.Language,
	symbol lang.Symbol,
	padding, size text.Length,
	lookaheadBytes uint32,
	parseState uint16,
	hasExternalTokens, dependsOnColumn, isKeyword, isMissing bool,
) Handle {
	m := language.SymbolMetadata(symbol)
	extra := symbol == lang.SymbolEnd
	var f uint16
	if m.Visible {
		f |= FlagVisible
	}
	if m.Named {
		f |= FlagNamed
	}
	if extra {
		f |= FlagExtra
	}
	if isMissing {
		f |= FlagFragileLeft | FlagFragileRight | FlagIsMissing
	}
	if hasExternalTokens {
		f |= FlagHasExternalTokens
	}
	if dependsOnColumn {
		f |= FlagDependsOnColumn
	}
	if isKeyword {
		f |= FlagIsKeyword
	}
	if canInlineLeaf(symbol, padding, size, lookaheadBytes, hasExternalTokens, isMissing) {
		a.counters.inlineLeaves++
		return PackInline(symbol, parseState, f, padding, size.Bytes, lookaheadBytes)
	}
	a.counters.heapLeaves++
	idx, r := a.allocRecord()
	*r = nodeRecord{
		refCount:       1,
		lookaheadBytes: lookaheadBytes,
		padding:        padding,
		size:           size,
		flags:          f,
		symbol:         symbol,
		parseState:     parseState,
	}
	return heapHandle(idx)
}

// NewError mirrors ts_subtree_new_error (the ERROR symbol is 0xFFFF, so the
// leaf is always a heap record; lookahead_char overlays arm.visibleChildCount).
func (a *Arena) NewError(language *lang.Language, lookaheadChar int32, padding, size text.Length, bytesScanned uint32, parseState uint16) Handle {
	h := a.NewLeaf(language, lang.SymbolError, padding, size, bytesScanned, parseState,
		false, false, false, false)
	r := a.rec(h)
	r.flags |= FlagFragileLeft | FlagFragileRight
	r.arm.visibleChildCount = uint32(lookaheadChar) //nolint:gosec // ported M6 error lookahead char stored via arm overlay.
	return h
}

// NewMissingLeaf mirrors ts_subtree_new_missing_leaf (always heap: missing
// leaves are fragile and can never be inline).
func (a *Arena) NewMissingLeaf(language *lang.Language, symbol lang.Symbol, state uint16, padding text.Length, lookaheadBytes uint32) Handle {
	return a.NewLeaf(language, symbol, padding, text.LengthZero(), lookaheadBytes, state,
		false, false, false, true)
}

// errorExtentCost is ts_subtree__error_extent_cost (subtree.c:343-348).
func errorExtentCost(size text.Length) uint32 {
	return ErrorCostPerRecovery + ErrorCostPerSkipChar*size.Bytes + ErrorCostPerSkipLine*size.Extent.Row
}

// SummarizeChildren mirrors ts_subtree_summarize_children (subtree.c:351-489).
//
//nolint:gocognit,gocyclo,cyclop,funlen,nestif,gocritic // ported M6 child summarization: spike-verified summary/cost logic kept identical.
func (a *Arena) SummarizeChildren(self Handle, language *lang.Language) {
	r := a.rec(self)
	kids := a.childSlice(r)
	count := r.childCount
	var padding, size text.Length
	var namedChildCount, visibleChildCount, errorCost, repeatDepth, visibleDescendantCount uint32
	var dynamicPrecedence int32
	var firstLeafSymbol lang.Symbol
	var firstLeafParseState uint16
	dependsOnColumn := false
	hasExternalTokens := false
	hasExternalScannerStateChange := false
	fragileLeft := r.flags&FlagFragileLeft != 0
	fragileRight := r.flags&FlagFragileRight != 0
	parseState := r.parseState
	symbol := r.symbol
	structuralIndex := uint32(0)
	aliasSeq := language.AliasSequence(uint32(r.arm.productionID))
	lookaheadEndByte := uint32(0)

	for i := uint32(0); i < count; i++ {
		child := kids[i]
		if (i == 0 || size.Extent.Row == 0) && a.DependsOnColumn(child) {
			dependsOnColumn = true
		}
		if a.HasExternalScannerStateChange(child) {
			hasExternalScannerStateChange = true
		}
		if i == 0 {
			padding = a.Padding(child)
			size = a.Size(child)
		} else {
			size = text.LengthAdd(size, a.TotalSize(child))
		}
		childLookaheadEndByte := padding.Bytes + size.Bytes + a.LookaheadBytes(child)
		if childLookaheadEndByte > lookaheadEndByte {
			lookaheadEndByte = childLookaheadEndByte
		}
		grandchildCount := a.ChildCount(child)
		if a.Symbol(child) == lang.SymbolErrorRepeat {
			extentCost := errorExtentCost(a.Size(child))
			if a.ErrorCostOf(child) < extentCost {
				panic("tree: _ERROR child error cost below extent cost")
			}
			errorCost += a.ErrorCostOf(child) - extentCost
		} else {
			errorCost += a.ErrorCostOf(child)
			if symbol == lang.SymbolError || symbol == lang.SymbolErrorRepeat {
				if !a.Extra(child) {
					if a.Visible(child) {
						errorCost += ErrorCostPerSkipTree
					} else if grandchildCount > 0 {
						errorCost += ErrorCostPerSkipTree * a.VisibleChildCount(child)
					}
				}
			}
		}
		dynamicPrecedence += a.DynamicPrecedence(child)
		visibleDescendantCount += a.VisibleDescendantCount(child)
		if !a.Extra(child) && a.Symbol(child) != 0 && aliasSeq != nil &&
			int(structuralIndex) < len(aliasSeq) && aliasSeq[structuralIndex] != 0 {
			alias := aliasSeq[structuralIndex]
			visibleDescendantCount++
			visibleChildCount++
			if language.SymbolMetadata(alias).Named {
				namedChildCount++
			}
		} else if a.Visible(child) {
			visibleDescendantCount++
			visibleChildCount++
			if a.Named(child) {
				namedChildCount++
			}
		} else if grandchildCount > 0 {
			visibleChildCount += a.VisibleChildCount(child)
			namedChildCount += a.NamedChildCount(child)
		}
		if a.HasExternalTokens(child) {
			hasExternalTokens = true
		}
		if a.IsError(child) {
			fragileLeft = true
			fragileRight = true
			parseState = TreeStateNone
		}
		if !a.Extra(child) {
			structuralIndex++
		}
	}

	lookaheadBytes := lookaheadEndByte - size.Bytes - padding.Bytes
	if symbol == lang.SymbolError || symbol == lang.SymbolErrorRepeat {
		errorCost += errorExtentCost(size)
	}
	if count > 0 {
		first := kids[0]
		last := kids[count-1]
		firstLeafSymbol = a.FirstLeafSymbol(first)
		firstLeafParseState = a.FirstLeafParseState(first)
		if a.FragileLeft(first) {
			fragileLeft = true
		}
		if a.FragileRight(last) {
			fragileRight = true
		}
		if count >= 2 && !a.Visible(self) && !a.Named(self) && a.Symbol(first) == symbol {
			if a.RepeatDepth(first) > a.RepeatDepth(last) {
				repeatDepth = a.RepeatDepth(first) + 1
			} else {
				repeatDepth = a.RepeatDepth(last) + 1
			}
		}
	}

	r.padding = padding
	r.size = size
	r.lookaheadBytes = lookaheadBytes
	r.errorCost = errorCost
	r.parseState = parseState
	r.arm.visibleChildCount = visibleChildCount
	r.arm.namedChildCount = namedChildCount
	r.arm.visibleDescendantCount = visibleDescendantCount
	r.arm.dynamicPrecedence = dynamicPrecedence
	r.arm.repeatDepth = repeatDepth
	r.arm.firstLeafSymbol = firstLeafSymbol
	r.arm.firstLeafParseState = firstLeafParseState
	f := r.flags &^ (FlagFragileLeft | FlagFragileRight | FlagHasExternalTokens |
		FlagDependsOnColumn | FlagHasExternalScannerStateChange)
	if fragileLeft {
		f |= FlagFragileLeft
	}
	if fragileRight {
		f |= FlagFragileRight
	}
	if hasExternalTokens {
		f |= FlagHasExternalTokens
	}
	if dependsOnColumn {
		f |= FlagDependsOnColumn
	}
	if hasExternalScannerStateChange {
		f |= FlagHasExternalScannerStateChange
	}
	r.flags = f
}

// NewNode mirrors ts_subtree_new_node (always a heap record; takes ownership
// of the child references stored in children).
func (a *Arena) NewNode(language *lang.Language, symbol lang.Symbol, children []Handle, productionID uint16) Handle {
	m := language.SymbolMetadata(symbol)
	fragile := symbol == lang.SymbolError || symbol == lang.SymbolErrorRepeat
	idx, r := a.allocRecord()
	var f uint16
	if m.Visible {
		f |= FlagVisible
	}
	if m.Named {
		f |= FlagNamed
	}
	if fragile {
		f |= FlagFragileLeft | FlagFragileRight
	}
	*r = nodeRecord{
		refCount:   1,
		childCount: uint32(len(children)), //nolint:gosec // child slice length is bounded by the parse node cap.
		flags:      f,
		symbol:     symbol,
		arm:        nodeArm{productionID: productionID},
	}
	if len(children) > 0 {
		r.arm.childStart = a.allocSegment(uint32(len(children))) //nolint:gosec // child slice length is bounded by the parse node cap.
		copy(a.childSlice(r), children)
	}
	h := heapHandle(idx)
	a.SummarizeChildren(h, language)
	return h
}

// NewErrorNode mirrors ts_subtree_new_error_node.
func (a *Arena) NewErrorNode(language *lang.Language, children []Handle, extra bool) Handle {
	h := a.NewNode(language, lang.SymbolError, children, 0)
	if extra {
		a.rec(h).flags |= FlagExtra
	}
	return h
}

// StackSubtreeNodeCount mirrors stack__subtree_node_count (stack.c:126-136).
func (a *Arena) StackSubtreeNodeCount(h Handle) uint32 {
	count := a.VisibleDescendantCount(h)
	if a.Visible(h) {
		count++
	}
	if a.Symbol(h) == lang.SymbolErrorRepeat {
		count++
	}
	return count
}

type cmpItem struct {
	a *Arena
	h Handle
}

// SubtreeCompare mirrors ts_subtree_compare (subtree.c:605-632), iterative.
// The left == right fast path is slice/record equality and holds only within
// one arena, or for inline leaves (whose content is fully determined by their
// bits); across arenas the comparison is structural.
//
//nolint:gocyclo,cyclop,gocritic // ported M6 subtree_compare: spike-verified ordered comparison kept identical.
func SubtreeCompare(al *Arena, left Handle, ar *Arena, right Handle) int32 {
	if left == right && (al == ar || left.isInline() || left == 0) {
		return 0
	}
	var buf [8]cmpItem
	stack := buf[:0]
	stack = append(stack, cmpItem{al, left}, cmpItem{ar, right})
	for len(stack) >= 2 {
		r := stack[len(stack)-1]
		l := stack[len(stack)-2]
		stack = stack[:len(stack)-2]
		if l.h == r.h && (l.a == r.a || l.h.isInline() || l.h == 0) {
			continue
		}
		ls, rs := l.a.Symbol(l.h), r.a.Symbol(r.h)
		lc, rc := l.a.ChildCount(l.h), r.a.ChildCount(r.h)
		var result int32
		if ls < rs {
			result = -1
		} else if rs < ls {
			result = 1
		} else if lc < rc {
			result = -1
		} else if rc < lc {
			result = 1
		}
		if result != 0 {
			return result
		}
		lkids := l.a.Children(l.h)
		rkids := r.a.Children(r.h)
		for i := len(lkids) - 1; i >= 0; i-- {
			stack = append(stack, cmpItem{l.a, lkids[i]}, cmpItem{r.a, rkids[i]})
		}
	}
	return 0
}

// SubtreeIsEquivalent mirrors stack__subtree_is_equivalent (stack.c:181-198).
// The left == right fast path is ownership/record equality (same-arena
// precondition, or inline value equality); across arenas it is structural.
func SubtreeIsEquivalent(al *Arena, left Handle, ar *Arena, right Handle) bool {
	if left == right && (al == ar || left.isInline() || left == 0) {
		return true
	}
	if left == 0 || right == 0 {
		return false
	}
	if al.Symbol(left) != ar.Symbol(right) {
		return false
	}
	if al.ErrorCostOf(left) > 0 && ar.ErrorCostOf(right) > 0 {
		return true
	}
	return al.Padding(left).Bytes == ar.Padding(right).Bytes &&
		al.Size(left).Bytes == ar.Size(right).Bytes &&
		al.ChildCount(left) == ar.ChildCount(right) &&
		al.Extra(left) == ar.Extra(right)
}

// CompressNode mirrors ts_subtree_compress (subtree.c:295-339): rotates the
// tree in place, pushes affected ancestors on treeStack, re-summarizes bottom
// up (treeStack is restored to its initial length).
func CompressNode(a *Arena, self Handle, count uint32, language *lang.Language, treeStack *[]Handle) {
	initialStackSize := len(*treeStack)
	tree := self
	symbol := a.Symbol(tree)
	for i := uint32(0); i < count; i++ {
		if a.rec(tree).refCount > 1 || a.ChildCount(tree) < 2 {
			break
		}
		child := a.Children(tree)[0]
		if a.ChildCount(child) < 2 || a.rec(child).refCount > 1 || a.Symbol(child) != symbol {
			break
		}
		grandchild := a.Children(child)[0]
		if a.ChildCount(grandchild) < 2 || a.rec(grandchild).refCount > 1 || a.Symbol(grandchild) != symbol {
			break
		}
		treeKids := a.Children(tree)
		childKids := a.Children(child)
		gcKids := a.Children(grandchild)
		treeKids[0] = grandchild
		childKids[0] = gcKids[len(gcKids)-1]
		gcKids[len(gcKids)-1] = child
		*treeStack = append(*treeStack, tree)
		tree = grandchild
	}
	for len(*treeStack) > initialStackSize {
		t := (*treeStack)[len(*treeStack)-1]
		*treeStack = (*treeStack)[:len(*treeStack)-1]
		child := a.Children(t)[0]
		grandchild := a.Children(child)[a.ChildCount(child)-1]
		a.SummarizeChildren(grandchild, language)
		a.SummarizeChildren(child, language)
		a.SummarizeChildren(t, language)
	}
}
