package tree

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"

	"github.com/viridarius/treesitter/internal/text"
)

// InputEdit mirrors TSInputEdit (api.h): byte offsets and points in the
// coordinate space of the document before the edit.
type InputEdit struct {
	StartByte   uint32
	OldEndByte  uint32
	NewEndByte  uint32
	StartPoint  text.Point
	OldEndPoint text.Point
	NewEndPoint text.Point
}

// Range is a document range in C TSRange field order.
type Range struct {
	StartByte  uint32
	EndByte    uint32
	StartPoint text.Point
	EndPoint   text.Point
}

// EditStats counts what one ts_subtree_edit traversal did. It is diagnostic
// evidence only; the tree result does not depend on it.
type EditStats struct {
	Visited int
	Edited  int
	Cloned  int
}

// Copy mirrors ts_tree_copy: the new tree leases the same arena and shares the
// root subtree; every subtree stays immutable until a holder with a single
// reference edits it. §5 ordering: the arena writer mutex is taken first, the
// released flag is re-read under it, and only then is the tree lease added and
// the root retained. Copy returns nil for a nil, zero or released tree.
func (t *Tree) Copy() *Tree {
	if t == nil || t.arena == nil || t.root == 0 {
		return nil
	}
	a := t.arena
	root := t.root
	yield(YieldBeforeLock)
	a.mu.Lock()
	released := t.released.Load()
	yield(YieldAfterRecheck)
	if released {
		a.mu.Unlock()
		return nil
	}
	a.Retain(root)
	a.owners.Add(ownerTreeUnit)
	yield(YieldAfterAcquire)
	a.mu.Unlock()
	return &Tree{root: root, language: t.language, arena: a, recycler: t.recycler}
}

// Release mirrors ts_tree_delete: drops this tree's lease and root reference,
// cascading through subtrees that no other tree or node still owns. Idempotent
// (a cleared lease flag prevents a second Release). §5 ordering: the released
// flag is set with a CAS exactly once and the arena writer mutex is taken
// afterwards to drop the root reference and the tree lease; the Release
// observing the combined ownership count reach zero returns the arena to this
// Tree's recycler after releasing the arena writer mutex.
func (t *Tree) Release() {
	if t == nil {
		return
	}
	if !t.released.CompareAndSwap(false, true) {
		return
	}
	if t.arena == nil || t.root == 0 {
		return
	}
	a := t.arena
	yield(YieldBeforeReleaseLock)
	a.mu.Lock()
	a.Release(t.root)
	zero := a.owners.Add(ownerReleaseTree) == 0
	a.mu.Unlock()
	if zero && t.recycler != nil {
		t.recycler.put(a)
	}
}

// pointLess reports whether a precedes b in document order (row, then column).
func pointLess(a, b text.Point) bool {
	if a.Row != b.Row {
		return a.Row < b.Row
	}
	return a.Column < b.Column
}

// validateEditOrder checks the edit's internal ordering: start <= old end and
// start <= new end in both bytes and points.
func validateEditOrder(e InputEdit) error {
	if e.StartByte > e.OldEndByte || pointLess(e.OldEndPoint, e.StartPoint) {
		return fmt.Errorf("%w: start after old end", ErrInvalidEdit)
	}
	if e.StartByte > e.NewEndByte || pointLess(e.NewEndPoint, e.StartPoint) {
		return fmt.Errorf("%w: start after new end", ErrInvalidEdit)
	}
	return nil
}

// validateEditBounds checks the edit against the current document byte length
// (post-preceding-edits for EditAll) and returns the new document length,
// rejecting uint32 overflow with ErrRangeOverflow.
func validateEditBounds(e InputEdit, docLen uint32) (uint32, error) {
	if e.OldEndByte > docLen {
		return 0, fmt.Errorf("%w: old end %d beyond tree length %d", ErrInvalidEdit, e.OldEndByte, docLen)
	}
	base, ok := text.SubUint32(docLen, e.OldEndByte)
	if !ok {
		return 0, fmt.Errorf("%w: old end %d beyond tree length %d", ErrRangeOverflow, e.OldEndByte, docLen)
	}
	newLen, ok := text.AddUint32(base, e.NewEndByte)
	if !ok {
		return 0, fmt.Errorf("%w: edit grows document beyond uint32 bytes", ErrRangeOverflow)
	}
	return newLen, nil
}

// Edit applies one edit to the tree in place (C ts_tree_edit parity). The edit
// is validated first (ordering of bytes and points, old end within the tree
// length, no uint32 overflow); on failure the tree is unchanged.
func (t *Tree) Edit(input InputEdit) error {
	return t.editAll([]InputEdit{input}, nil)
}

// EditAll applies several sequential edits atomically. All edits are validated
// before any is applied: each edit is checked against the document length
// after the preceding edits (ordering, bounds, no overflow); a zero-edit call
// is a no-op. On any failure the tree is unchanged.
func (t *Tree) EditAll(edits ...InputEdit) error {
	return t.editAll(edits, nil)
}

// editAll validates and applies edits under the §5 acquisition ordering: the
// arena writer mutex is taken first, the released flag is re-read under it,
// validation runs against the live tree length, and only then are the edits
// applied. Validation failures leave the tree untouched.
//
// Arithmetic validation is exact: a read-only checked pass over the edit path
// (validateEditArithmetic) rejects any edit whose application would wrap a
// uint32 length or coordinate before the tree is mutated. A single edit runs
// the dry pass and then edits in place (the unique-tree fast path). Several
// edits retain the original root as an undo anchor so every mutation lands on
// copy-on-write clones; if a later edit overflows, the edited root is released
// and the anchor restored, leaving the tree unchanged.
//
//nolint:gocognit,gocyclo,cyclop // validation, anchor/rollback and apply kept linear for auditability.
func (t *Tree) editAll(edits []InputEdit, stats *EditStats) error {
	if t == nil {
		return ErrNilTree
	}
	if t.released.Load() {
		return ErrReleased
	}
	a := t.arena
	if a == nil || t.root == 0 {
		return ErrNilTree
	}
	// Pure value checks need no arena state.
	for i := range edits {
		if err := validateEditOrder(edits[i]); err != nil {
			return err
		}
	}
	yield(YieldBeforeLock)
	a.mu.Lock()
	released := t.released.Load()
	yield(YieldAfterRecheck)
	if released {
		a.mu.Unlock()
		return ErrReleased
	}
	// Validate all edits against sequential document lengths before mutating.
	curLen := a.TotalSize(t.root).Bytes
	for i := range edits {
		newLen, err := validateEditBounds(edits[i], curLen)
		if err != nil {
			a.mu.Unlock()
			return err
		}
		curLen = newLen
	}
	local := EditStats{}
	if len(edits) == 1 {
		er := editRangeFrom(edits[0])
		if err := validateEditArithmetic(a, t.root, er); err != nil {
			a.mu.Unlock()
			return err
		}
		editSubtree(a, &t.root, er, &local)
	} else if len(edits) > 1 {
		anchor := t.root
		a.Retain(anchor)
		for i := range edits {
			er := editRangeFrom(edits[i])
			if err := validateEditArithmetic(a, t.root, er); err != nil {
				a.Release(t.root)
				t.root = anchor
				a.mu.Unlock()
				return err
			}
			editSubtree(a, &t.root, er, &local)
		}
		a.Release(anchor)
	}
	if stats != nil {
		*stats = local
	}
	yield(YieldAfterAcquire)
	a.mu.Unlock()
	return nil
}

// editRangeFrom converts a validated InputEdit into the internal editRange.
func editRangeFrom(e InputEdit) editRange {
	return editRange{
		start:  text.Length{Bytes: e.StartByte, Extent: e.StartPoint},
		oldEnd: text.Length{Bytes: e.OldEndByte, Extent: e.OldEndPoint},
		newEnd: text.Length{Bytes: e.NewEndByte, Extent: e.NewEndPoint},
	}
}

// editAddChecked adds two lengths for the edit path, reporting ErrRangeOverflow
// instead of wrapping like text.LengthAdd.
func editAddChecked(a, b text.Length) (text.Length, error) {
	sum, ok := text.LengthAddChecked(a, b)
	if !ok {
		return text.Length{}, fmt.Errorf("%w: edit arithmetic overflows uint32", ErrRangeOverflow)
	}
	return sum, nil
}

// validateEditArithmetic reports ErrRangeOverflow when applying input to the
// tree rooted at root would wrap any uint32 length or coordinate. It mirrors
// editSubtree's traversal read-only — same visited nodes, branch decisions,
// child ordering and transformed edits — and checks the three additions that
// can overflow once the caller-supplied points meet existing spans: the two
// padding/size updates and the node's resulting total extent. editSubtree's
// traversal never depends on the shape mutations it performs (MakeMut copies
// the child list unchanged and EditShape rewrites only padding/size), so the
// dry pass predicts the exact arithmetic of the real edit. The caller holds
// the arena writer mutex; the tree is not modified.
//
//nolint:gocognit,gocyclo,cyclop // dry-run mirror of editSubtree's ported traversal, kept parallel for auditability.
func validateEditArithmetic(a *Arena, root Handle, input editRange) error {
	type checkEntry struct {
		h    Handle
		edit editRange
	}
	stack := []checkEntry{{h: root, edit: input}}
	for len(stack) > 0 {
		entry := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		edit := entry.edit
		tree := entry.h
		if tree == 0 {
			continue
		}

		isNoop := edit.oldEnd.Bytes == edit.start.Bytes &&
			edit.newEnd.Bytes == edit.start.Bytes
		isPureInsertion := edit.oldEnd.Bytes == edit.start.Bytes
		parentDependsOnColumn := a.DependsOnColumn(tree)
		columnShifted := edit.newEnd.Extent.Column != edit.oldEnd.Extent.Column

		size := a.Size(tree)
		padding := a.Padding(tree)
		totalSize := text.LengthAdd(padding, size)
		lookaheadBytes := a.LookaheadBytes(tree)
		endByte := totalSize.Bytes + lookaheadBytes
		if edit.start.Bytes > endByte || (isNoop && edit.start.Bytes == endByte) {
			continue
		}

		// Same branch chain as editSubtree; the edit-dependent adds are checked
		// and the node's resulting total extent must be representable.
		//nolint:gocritic,nestif // ported M6 edit-shape branch chain kept parallel to editSubtree for auditability.
		if edit.oldEnd.Bytes <= padding.Bytes {
			next, err := editAddChecked(edit.newEnd, text.LengthSub(padding, edit.oldEnd))
			if err != nil {
				return err
			}
			padding = next
		} else if edit.start.Bytes < padding.Bytes {
			size = lengthSaturatingSub(size, text.LengthSub(edit.oldEnd, padding))
			padding = edit.newEnd
		} else if edit.start.Bytes < totalSize.Bytes ||
			(edit.start.Bytes == totalSize.Bytes && isPureInsertion) {
			next, err := editAddChecked(
				text.LengthSub(edit.newEnd, padding),
				lengthSaturatingSub(totalSize, edit.oldEnd),
			)
			if err != nil {
				return err
			}
			size = next
		}
		if _, ok := text.LengthAddChecked(padding, size); !ok {
			return fmt.Errorf("%w: edit produces a node extent beyond uint32", ErrRangeOverflow)
		}

		kids := a.Children(tree)
		if len(kids) == 0 {
			continue
		}
		childLeft := text.LengthZero()
		childRight := text.LengthZero()
		for i := 0; i < len(kids); i++ {
			child := kids[i]
			childSize := a.TotalSize(child)
			childLeft = childRight
			childRight = text.LengthAdd(childLeft, childSize)
			if childRight.Bytes+a.LookaheadBytes(child) < edit.start.Bytes {
				continue
			}
			if (childLeft.Bytes > edit.oldEnd.Bytes ||
				(childLeft.Bytes == edit.oldEnd.Bytes && childSize.Bytes > 0 && i > 0)) &&
				(!parentDependsOnColumn || childLeft.Extent.Row > padding.Extent.Row) &&
				(!a.DependsOnColumn(child) || !columnShifted ||
					childLeft.Extent.Row > edit.oldEnd.Extent.Row) {
				break
			}
			childEdit := editRange{
				start:  lengthSaturatingSub(edit.start, childLeft),
				oldEnd: lengthSaturatingSub(edit.oldEnd, childLeft),
				newEnd: lengthSaturatingSub(edit.newEnd, childLeft),
			}
			if childRight.Bytes > edit.start.Bytes ||
				(childRight.Bytes == edit.start.Bytes && isPureInsertion) {
				edit.newEnd = edit.start
			} else {
				childEdit.oldEnd = childEdit.start
				childEdit.newEnd = childEdit.start
			}
			stack = append(stack, checkEntry{h: child, edit: childEdit})
		}
	}
	return nil
}

// editRange is the C Edit struct {Length start, old_end, new_end}.
type editRange struct {
	start  text.Length
	oldEnd text.Length
	newEnd text.Length
}

// lengthSaturatingSub mirrors length_saturating_sub (length.h): strictly
// greater bytes subtract, otherwise zero (a zero Length, not a zero-extent sub).
func lengthSaturatingSub(a, b text.Length) text.Length {
	if a.Bytes > b.Bytes {
		return text.LengthSub(a, b)
	}
	return text.LengthZero()
}

type editEntry struct {
	slot *Handle
	edit editRange
}

// editSubtree mirrors ts_subtree_edit. The stack slots mirror C's
// `Subtree *tree` pointers into the root variable and into the children arrays
// of the (possibly freshly cloned) nodes on the edited path.
//
//nolint:gocognit,gocyclo,cyclop // ported M6 ts_subtree_edit traversal: spike-verified COW edit kept identical for parity.
func editSubtree(a *Arena, rootSlot *Handle, input editRange, stats *EditStats) {
	stack := []editEntry{{slot: rootSlot, edit: input}}
	for len(stack) > 0 {
		entry := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		edit := entry.edit
		tree := *entry.slot
		if tree == 0 {
			continue
		}
		stats.Visited++

		isNoop := edit.oldEnd.Bytes == edit.start.Bytes &&
			edit.newEnd.Bytes == edit.start.Bytes
		isPureInsertion := edit.oldEnd.Bytes == edit.start.Bytes
		parentDependsOnColumn := a.DependsOnColumn(tree)
		columnShifted := edit.newEnd.Extent.Column != edit.oldEnd.Extent.Column

		size := a.Size(tree)
		padding := a.Padding(tree)
		totalSize := text.LengthAdd(padding, size)
		lookaheadBytes := a.LookaheadBytes(tree)
		endByte := totalSize.Bytes + lookaheadBytes
		if edit.start.Bytes > endByte || (isNoop && edit.start.Bytes == endByte) {
			continue
		}

		// Edit entirely in the space before this subtree: shift it over.
		//nolint:gocritic // ported M6 edit-shape branch chain kept as if/else for parity.
		if edit.oldEnd.Bytes <= padding.Bytes {
			padding = text.LengthAdd(edit.newEnd, text.LengthSub(padding, edit.oldEnd))
		} else if edit.start.Bytes < padding.Bytes {
			// The edit starts before the subtree and extends into it: shrink
			// the subtree content to compensate for the space before it.
			size = lengthSaturatingSub(size, text.LengthSub(edit.oldEnd, padding))
			padding = edit.newEnd
		} else if edit.start.Bytes < totalSize.Bytes ||
			(edit.start.Bytes == totalSize.Bytes && isPureInsertion) {
			// The edit is within this subtree: resize it.
			size = text.LengthAdd(
				text.LengthSub(edit.newEnd, padding),
				lengthSaturatingSub(totalSize, edit.oldEnd),
			)
		}

		if !tree.isInline() && a.rec(tree).refCount > 1 {
			stats.Cloned++
		}
		result := a.MakeMut(tree)
		result = a.EditShape(result, padding, size)
		*entry.slot = result
		stats.Edited++

		// Queue affected children, mirroring C's loop exactly. The stack is
		// LIFO, so children are processed in reverse index order as in C.
		childLeft := text.LengthZero()
		childRight := text.LengthZero()
		kids := a.Children(result)
		if len(kids) == 0 {
			continue
		}
		// Only the (possibly cloned) record's own segment is rewritten below;
		// the segment is published and never moves, so &kids[i] stays valid.
		for i := 0; i < len(kids); i++ {
			childSlot := &kids[i]
			child := *childSlot
			childSize := a.TotalSize(child)
			childLeft = childRight
			childRight = text.LengthAdd(childLeft, childSize)

			// If this child ends before the edit, it is not affected.
			if childRight.Bytes+a.LookaheadBytes(child) < edit.start.Bytes {
				continue
			}

			// Keep editing child nodes until a node is reached that starts
			// after the edit. Also, if this node's validity depends on its
			// column position, keep invalidating children until a line break.
			if (childLeft.Bytes > edit.oldEnd.Bytes ||
				(childLeft.Bytes == edit.oldEnd.Bytes && childSize.Bytes > 0 && i > 0)) &&
				(!parentDependsOnColumn || childLeft.Extent.Row > padding.Extent.Row) &&
				(!a.DependsOnColumn(child) || !columnShifted ||
					childLeft.Extent.Row > edit.oldEnd.Extent.Row) {
				break
			}

			// Transform the edit into the child's coordinate space.
			childEdit := editRange{
				start:  lengthSaturatingSub(edit.start, childLeft),
				oldEnd: lengthSaturatingSub(edit.oldEnd, childLeft),
				newEnd: lengthSaturatingSub(edit.newEnd, childLeft),
			}

			// Interpret all inserted text as applying to the first child that
			// touches the edit. Subsequent children are only shrunk.
			if childRight.Bytes > edit.start.Bytes ||
				(childRight.Bytes == edit.start.Bytes && isPureInsertion) {
				edit.newEnd = edit.start
			} else {
				childEdit.oldEnd = childEdit.start
				childEdit.newEnd = childEdit.start
			}

			stack = append(stack, editEntry{slot: childSlot, edit: childEdit})
		}
	}
}

// Digest returns a SHA-256 over a deterministic pre-order serialization of
// every node field that defines the tree's content (child pointers and
// reference counts are ownership, not content; hasChanges is included). It is
// the old-snapshot immutability evidence: an edit that mutated a node shared
// with a retained snapshot would change the snapshot's digest.
//
//nolint:funlen // digest field serialization is kept as one linear layout table for reviewability.
func (t *Tree) Digest() string {
	h := sha256.New()
	const magic = "ownslice-tree-digest-v1"
	h.Write([]byte(magic))
	if t == nil || t.root == 0 || t.released.Load() || t.arena == nil {
		h.Write([]byte{0})
		return hex.EncodeToString(h.Sum(nil))
	}
	a := t.arena
	var buf [144]byte
	putU32 := func(off int, v uint32) { binary.LittleEndian.PutUint32(buf[off:off+4], v) }
	putLength := func(off int, l text.Length) int {
		putU32(off, l.Bytes)
		putU32(off+4, l.Extent.Row)
		putU32(off+8, l.Extent.Column)
		return off + 12
	}
	b8 := func(b bool, bit uint) uint8 {
		if b {
			return 1 << bit
		}
		return 0
	}
	for stack := []Handle{t.root}; len(stack) > 0; {
		hd := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if hd == 0 {
			h.Write([]byte{0xFF})
			continue
		}
		symbol, parseState := a.Symbol(hd), a.ParseState(hd)
		padding, size := a.Padding(hd), a.Size(hd)
		lookaheadBytes, errorCost := a.LookaheadBytes(hd), a.ErrorCostField(hd)
		childCount := a.ChildCount(hd)
		flags := b8(a.Visible(hd), 0) | b8(a.Named(hd), 1) | b8(a.Extra(hd), 2) |
			b8(a.FragileLeft(hd), 3) | b8(a.FragileRight(hd), 4) | b8(a.HasChanges(hd), 5) |
			b8(a.HasExternalTokens(hd), 6) | b8(a.DependsOnColumn(hd), 7)
		flags2 := b8(a.HasExternalScannerStateChange(hd), 0) | b8(a.IsMissing(hd), 1) | b8(a.IsKeyword(hd), 2)
		var vcc, ncc, vdc, rd, prod, fls, flps uint32
		var dp, lc int32
		if r := a.hrec(hd); r != nil {
			vcc, ncc, vdc = r.arm.visibleChildCount, r.arm.namedChildCount, r.arm.visibleDescendantCount
			dp, rd, prod = r.arm.dynamicPrecedence, r.arm.repeatDepth, uint32(r.arm.productionID)
			if r.childCount == 0 {
				lc, vcc = int32(r.arm.visibleChildCount), 0 //nolint:gosec // ported M6 error lookahead char stored via arm overlay.
			} else {
				fls, flps = uint32(r.arm.firstLeafSymbol), uint32(r.arm.firstLeafParseState)
			}
		}
		putU32(0, uint32(symbol))
		putU32(4, uint32(parseState))
		off := putLength(8, padding)
		off = putLength(off, size)
		putU32(off, lookaheadBytes)
		putU32(off+4, errorCost)
		putU32(off+8, childCount)
		putU32(off+12, vcc)
		putU32(off+16, ncc)
		putU32(off+20, vdc)
		putU32(off+24, uint32(dp))
		putU32(off+28, rd)
		putU32(off+32, prod)
		putU32(off+36, fls)
		putU32(off+40, flps)
		putU32(off+44, uint32(lc))
		off += 48
		buf[off], buf[off+1] = flags, flags2
		off += 2
		h.Write(buf[:off])
		kids := a.Children(hd)
		for i := len(kids) - 1; i >= 0; i-- {
			stack = append(stack, kids[i])
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}
