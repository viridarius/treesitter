package tree

import (
	"fmt"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/text"
)

// ChangedRanges returns the ranges that differ between old (the receiver) and
// newTree (C ts_tree_get_changed_ranges, lib/src/get_changed_ranges.c), in the
// edited-old-tree / new-document coordinate space. The runtimes' S2 slice has
// a single unchanging default included range, so the included-range difference
// terms of the C algorithm are constant (empty) and omitted; S4a hardens the
// differential coverage.
//
// Check order (ADR-001 amendment §1.3): a nil or zero operand returns
// ErrNilTree; a released operand returns ErrReleased; different language
// identities return ErrLanguageMismatch; the same tree or no changed ranges
// return a nil slice and nil error.
func (old *Tree) ChangedRanges(newTree *Tree) ([]Range, error) {
	if old == nil || newTree == nil {
		return nil, ErrNilTree
	}
	if old.released.Load() || newTree.released.Load() {
		return nil, ErrReleased
	}
	if old.arena == nil || old.root == 0 || newTree.arena == nil || newTree.root == 0 {
		return nil, ErrNilTree
	}
	if old.language != newTree.language {
		return nil, fmt.Errorf("%w: changed ranges operands have different language identities", ErrLanguageMismatch)
	}
	if old == newTree {
		return nil, nil
	}
	return changedRanges(old, newTree), nil
}

// changedEntry is one TreeCursorEntry of the C changed-ranges Iterator.
type changedEntry struct {
	subtree              Handle
	position             text.Length
	childIndex           uint32
	structuralChildIndex uint32
}

// changedIterator is the changed-ranges Iterator (get_changed_ranges.c:140-337)
// with its own arena so old and new trees may live in different arenas (a
// full parse of the new text next to an edited old tree).
type changedIterator struct {
	a                 *Arena
	language          *lang.Language
	stack             []changedEntry
	visibleDepth      uint32
	inPadding         bool
	prevExternalToken Handle
}

func newChangedIterator(a *Arena, language *lang.Language, root Handle) *changedIterator {
	return &changedIterator{
		a:            a,
		language:     language,
		stack:        []changedEntry{{subtree: root, position: text.LengthZero()}},
		visibleDepth: 1,
	}
}

func (it *changedIterator) done() bool { return len(it.stack) == 0 }

func (it *changedIterator) last() *changedEntry { return &it.stack[len(it.stack)-1] }

func (it *changedIterator) startPosition() text.Length {
	entry := it.last()
	if it.inPadding {
		return entry.position
	}
	return text.LengthAdd(entry.position, it.a.Padding(entry.subtree))
}

func (it *changedIterator) endPosition() text.Length {
	entry := it.last()
	result := text.LengthAdd(entry.position, it.a.Padding(entry.subtree))
	if it.inPadding {
		return result
	}
	return text.LengthAdd(result, it.a.Size(entry.subtree))
}

func (it *changedIterator) treeIsVisible() bool {
	entry := it.last()
	if it.a.Visible(entry.subtree) {
		return true
	}
	if len(it.stack) > 1 {
		parent := it.stack[len(it.stack)-2].subtree
		return it.language.AliasAt(uint32(it.a.ProductionID(parent)), entry.structuralChildIndex) != 0
	}
	return false
}

// getVisibleState mirrors iterator_get_visible_state.
func (it *changedIterator) getVisibleState() (sub Handle, alias lang.Symbol, start uint32) {
	i := len(it.stack) - 1
	if it.inPadding {
		i--
	}
	for ; i >= 0; i-- {
		entry := &it.stack[i]
		if i > 0 {
			parent := it.stack[i-1].subtree
			alias = it.language.AliasAt(uint32(it.a.ProductionID(parent)), entry.structuralChildIndex)
		}
		if it.a.Visible(entry.subtree) || alias != 0 {
			sub = entry.subtree
			start = entry.position.Bytes
			break
		}
	}
	return sub, alias, start
}

func (it *changedIterator) ascend() {
	if it.done() {
		return
	}
	if it.treeIsVisible() && !it.inPadding {
		it.visibleDepth--
	}
	if it.last().childIndex > 0 {
		it.inPadding = false
	}
	it.stack = it.stack[:len(it.stack)-1]
}

//nolint:gocognit,nestif // ported M6 iterator_descend: spike-verified descent kept identical.
func (it *changedIterator) descend(goalPosition uint32) bool {
	if it.inPadding {
		return false
	}
	didDescend := false
	for {
		didDescend = false
		entry := *it.last()
		position := entry.position
		structuralChildIndex := uint32(0)
		kids := it.a.Children(entry.subtree)
		for i := 0; i < len(kids); i++ {
			child := kids[i]
			childLeft := text.LengthAdd(position, it.a.Padding(child))
			childRight := text.LengthAdd(childLeft, it.a.Size(child))

			if childRight.Bytes > goalPosition {
				it.stack = append(it.stack, changedEntry{
					subtree:              child,
					position:             position,
					childIndex:           uint32(i),
					structuralChildIndex: structuralChildIndex,
				})
				if it.treeIsVisible() {
					if childLeft.Bytes > goalPosition {
						it.inPadding = true
					} else {
						it.visibleDepth++
					}
					return true
				}
				didDescend = true
				break
			}

			position = childRight
			if !it.a.Extra(child) {
				structuralChildIndex++
			}
			// The S2 slice stores no external scanner state (no external
			// tokens), so prev_external_token is always NULL_SUBTREE.
		}
		if !didDescend {
			return false
		}
	}
}

//nolint:gocognit,nestif // ported M6 iterator_advance: spike-verified advancement kept identical.
func (it *changedIterator) advance() {
	if it.inPadding {
		it.inPadding = false
		if it.treeIsVisible() {
			it.visibleDepth++
		} else {
			it.descend(0)
		}
		return
	}
	for {
		if it.treeIsVisible() {
			it.visibleDepth--
		}
		entry := *it.last()
		it.stack = it.stack[:len(it.stack)-1]
		if it.done() {
			return
		}
		parent := it.last().subtree
		childIndex := entry.childIndex + 1
		if it.a.ChildCount(parent) > childIndex {
			position := text.LengthAdd(entry.position, it.a.TotalSize(entry.subtree))
			structuralChildIndex := entry.structuralChildIndex
			if !it.a.Extra(entry.subtree) {
				structuralChildIndex++
			}
			nextChild := it.a.Children(parent)[childIndex]
			it.stack = append(it.stack, changedEntry{
				subtree:              nextChild,
				position:             position,
				childIndex:           childIndex,
				structuralChildIndex: structuralChildIndex,
			})
			if it.treeIsVisible() {
				if it.a.Padding(nextChild).Bytes > 0 {
					it.inPadding = true
				} else {
					it.visibleDepth++
				}
			} else {
				it.descend(0)
			}
			return
		}
	}
}

type iteratorComparison uint8

const (
	iteratorDiffers iteratorComparison = iota
	iteratorMayDiffer
	iteratorMatches
)

// externalScannerStateEq mirrors ts_subtree_external_scanner_state_eq. The
// S2 slice stores no external scanner state (the supported grammars declare no
// external tokens), so two null tokens are equal; S4b extends this with
// scanner-state storage.
func externalScannerStateEq(oldToken, newToken Handle) bool {
	return oldToken == 0 && newToken == 0
}

// sameSubtree mirrors C's raw Subtree pointer equality: two handles are the
// same subtree only inside one arena.
func sameSubtree(al *Arena, left Handle, ar *Arena, right Handle) bool {
	return al == ar && left == right
}

//nolint:gocyclo,cyclop // ported M6 iterator_compare: spike-verified summary comparison kept identical.
func iteratorCompare(oldIter, newIter *changedIterator) iteratorComparison {
	oldSub, oldAlias, oldStart := oldIter.getVisibleState()
	newSub, newAlias, newStart := newIter.getVisibleState()

	if oldSub == 0 && newSub == 0 {
		return iteratorMatches
	}
	if oldSub == 0 || newSub == 0 {
		return iteratorDiffers
	}
	oldArena, newArena := oldIter.a, newIter.a
	oldSymbol := oldArena.Symbol(oldSub)
	newSymbol := newArena.Symbol(newSub)
	if oldAlias != newAlias || oldSymbol != newSymbol {
		return iteratorDiffers
	}

	oldSize := oldArena.Size(oldSub).Bytes
	newSize := newArena.Size(newSub).Bytes
	oldState := oldArena.ParseState(oldSub)
	newState := newArena.ParseState(newSub)
	oldHasExternalTokens := oldArena.HasExternalTokens(oldSub)
	newHasExternalTokens := newArena.HasExternalTokens(newSub)
	oldErrorCost := oldArena.ErrorCostOf(oldSub)
	newErrorCost := newArena.ErrorCostOf(newSub)

	if oldStart != newStart ||
		oldSymbol == lang.SymbolError ||
		oldSize != newSize ||
		oldState == TreeStateNone ||
		newState == TreeStateNone ||
		(oldState == ErrorState) != (newState == ErrorState) ||
		oldErrorCost != newErrorCost ||
		// Error recovery isn't local, so a rebuilt subtree containing an error
		// can differ inside even when its summary matches.
		(oldErrorCost > 0 && !sameSubtree(oldArena, oldSub, newArena, newSub)) ||
		oldHasExternalTokens != newHasExternalTokens ||
		oldArena.HasChanges(oldSub) ||
		(oldHasExternalTokens && !externalScannerStateEq(oldIter.prevExternalToken, newIter.prevExternalToken)) {
		return iteratorMayDiffer
	}
	return iteratorMatches
}

func minLength(a, b text.Length) text.Length {
	if a.Bytes < b.Bytes {
		return a
	}
	return b
}

// addRange mirrors ts_range_array_add: merge into the previous range when the
// start overlaps or touches its end, otherwise append when start < end.
func addRange(ranges *[]Range, start, end text.Length) {
	if n := len(*ranges); n > 0 {
		last := &(*ranges)[n-1]
		if start.Bytes <= last.EndByte {
			last.EndByte = end.Bytes
			last.EndPoint = end.Extent
			return
		}
	}
	if start.Bytes < end.Bytes {
		*ranges = append(*ranges, Range{
			StartByte:  start.Bytes,
			EndByte:    end.Bytes,
			StartPoint: start.Extent,
			EndPoint:   end.Extent,
		})
	}
}

// changedRanges is ts_subtree_get_changed_ranges for two trees of one
// language (no included-range differences in the S2 slice).
//
//nolint:gocognit,gocyclo,cyclop,gocritic // ported M6 get_changed_ranges: spike-verified algorithm kept identical.
func changedRanges(old, newTree *Tree) []Range {
	oldIter := newChangedIterator(old.arena, old.language, old.root)
	newIter := newChangedIterator(newTree.arena, newTree.language, newTree.root)

	var results []Range

	position := oldIter.startPosition()
	nextPosition := newIter.startPosition()
	if position.Bytes < nextPosition.Bytes {
		addRange(&results, position, nextPosition)
		position = nextPosition
	} else if position.Bytes > nextPosition.Bytes {
		addRange(&results, nextPosition, position)
		nextPosition = position
	}

	for {
		comparison := iteratorCompare(oldIter, newIter)

		// A match only shows that a whole subtree is unchanged. Partway through
		// one, after ascending past a change inside it, its remaining children
		// can still differ.
		if comparison == iteratorMatches &&
			((!oldIter.inPadding && oldIter.startPosition().Bytes < position.Bytes) ||
				(!newIter.inPadding && newIter.startPosition().Bytes < position.Bytes)) {
			comparison = iteratorMayDiffer
		}

		isChanged := false
		switch comparison {
		// If the subtrees are definitely identical, move to the end of both.
		case iteratorMatches:
			nextPosition = oldIter.endPosition()

		// If the subtrees might differ internally, descend into both
		// subtrees, finding the first child that spans the current position.
		case iteratorMayDiffer:
			if oldIter.descend(position.Bytes) {
				if !newIter.descend(position.Bytes) {
					isChanged = true
					nextPosition = oldIter.endPosition()
				}
			} else if newIter.descend(position.Bytes) {
				isChanged = true
				nextPosition = newIter.endPosition()
			} else {
				nextPosition = minLength(oldIter.endPosition(), newIter.endPosition())
			}

		// If the subtrees are different, record a change and then move to the
		// end of both subtrees.
		case iteratorDiffers:
			isChanged = true
			nextPosition = minLength(oldIter.endPosition(), newIter.endPosition())
		}

		// Ensure that both iterators are caught up to the current position.
		for !oldIter.done() && oldIter.endPosition().Bytes <= nextPosition.Bytes {
			oldIter.advance()
		}
		for !newIter.done() && newIter.endPosition().Bytes <= nextPosition.Bytes {
			newIter.advance()
		}

		// Ensure that both iterators are at the same depth in the tree.
		for oldIter.visibleDepth > newIter.visibleDepth {
			oldIter.ascend()
		}
		for newIter.visibleDepth > oldIter.visibleDepth {
			newIter.ascend()
		}

		if isChanged {
			addRange(&results, position, nextPosition)
		}

		position = nextPosition
		if oldIter.done() || newIter.done() {
			break
		}
	}

	oldSize := old.arena.TotalSize(old.root)
	newSize := newTree.arena.TotalSize(newTree.root)
	if oldSize.Bytes < newSize.Bytes {
		addRange(&results, oldSize, newSize)
	} else if newSize.Bytes < oldSize.Bytes {
		addRange(&results, newSize, oldSize)
	}
	return results
}
