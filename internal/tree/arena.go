package tree

import (
	"sync"
	"sync/atomic"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/text"
)

// Handle is the packed 8-byte subtree reference replacing *node (C Subtree).
//   - 0 is the null handle (NULL_SUBTREE).
//   - bit 0 == 0: heap record; bits 1..63 hold record index+1:
//     handle = (index+1)<<1 (max index maxChunks*recChunkSize-1 = 33,554,431,
//     fits uint32; slot tokens use index+1 in the high 32 bits).
//   - bit 0 == 1: inline leaf: bits 1..8 symbol (<=255), 9..24 parseState,
//     25..30 leaf flags (visible, named, extra, hasChanges, isKeyword,
//     dependsOnColumn), 31..38 padding.bytes (<255), 39..42 padding.row (<16),
//     43..50 padding.column (<255), 51..58 size.bytes (<255; size.row is 0 and
//     size.column == size.bytes as in C SubtreeInlineData), 59..62
//     lookaheadBytes (<16), bit 63 unused (0).
//
// A handle is arena-local (no generation bits): the same numeric handle in two
// arenas is NOT the same subtree; a heap handle identifies a record only in
// its owning arena.
type Handle uint64

const (
	handleInlineBit      = 1
	inlineSymbolShift    = 1
	inlineStateShift     = 9
	inlineFlagsShift     = 25
	inlineLeafFlagMask   = 0x3F // flags visible..dependsOnColumn
	inlinePadBytesShift  = 31
	inlinePadRowShift    = 39
	inlinePadColShift    = 43
	inlineSizeBytesShift = 51
	inlineLookaheadShift = 59
	// Exact C SubtreeInlineData limits (subtree.c:155-181, subtree.c:22).
	inlineMaxSymbol    lang.Symbol = 255 // UINT8_MAX
	inlineMaxBytes     uint32      = 255 // TS_MAX_INLINE_TREE_LENGTH
	inlineMaxRow       uint32      = 16
	inlineMaxLookahead uint32      = 16
)

// IsInline reports whether h is an inline leaf handle (C subtree in inline
// form); a null handle is not inline.
func (h Handle) IsInline() bool            { return h != 0 && h&handleInlineBit != 0 }
func (h Handle) isInline() bool            { return h&handleInlineBit != 0 }
func (h Handle) heapIndex() uint32         { return uint32(uint64(h)>>1) - 1 } //nolint:gosec // heap handles encode a 32-bit record index shifted left by 1.
func heapHandle(idx uint32) Handle         { return Handle(uint64(idx+1) << 1) }
func (h Handle) inlineSymbol() lang.Symbol { return lang.Symbol(uint64(h) >> inlineSymbolShift & 0xFF) }
func (h Handle) inlineState() uint16       { return uint16(uint64(h) >> inlineStateShift & 0xFFFF) }
func (h Handle) inlineFlags() uint16 {
	return uint16(uint64(h) >> inlineFlagsShift & inlineLeafFlagMask)
}
func (h Handle) inlinePadding() text.Length {
	return text.Length{
		Bytes: uint32(uint64(h) >> inlinePadBytesShift & 0xFF),
		Extent: text.Point{
			Row:    uint32(uint64(h) >> inlinePadRowShift & 0xF),
			Column: uint32(uint64(h) >> inlinePadColShift & 0xFF),
		},
	}
}
func (h Handle) inlineSize() text.Length {
	sb := uint32(uint64(h) >> inlineSizeBytesShift & 0xFF)
	return text.Length{Bytes: sb, Extent: text.Point{Row: 0, Column: sb}}
}
func (h Handle) inlineLookahead() uint32 { return uint32(uint64(h) >> inlineLookaheadShift & 0xF) }

// PackInline packs an inline leaf handle from its fields (C SubtreeInlineData
// encoding). It is exported for white-box tests and harness construction; a
// production leaf is built by NewLeaf, which applies the exact C inline limit
// predicate canInlineLeaf.
func PackInline(symbol lang.Symbol, parseState, flags uint16, padding text.Length, sizeBytes, lookaheadBytes uint32) Handle {
	return handleInlineBit | Handle(symbol)<<inlineSymbolShift | Handle(parseState)<<inlineStateShift |
		Handle(flags&inlineLeafFlagMask)<<inlineFlagsShift | Handle(padding.Bytes&0xFF)<<inlinePadBytesShift |
		Handle(padding.Extent.Row&0xF)<<inlinePadRowShift | Handle(padding.Extent.Column&0xFF)<<inlinePadColShift |
		Handle(sizeBytes&0xFF)<<inlineSizeBytesShift | Handle(lookaheadBytes&0xF)<<inlineLookaheadShift
}

// canInlineLeaf is the M6 inline predicate: C ts_subtree_new_leaf's is_inline
// (subtree.c:176-181) and ts_subtree_can_inline (subtree.c:155-163): symbol
// <= 255 (excludes the heap-only ERROR symbol 0xFFFF and _ERROR), no external
// tokens, not missing (fragile), and the padding/size/lookahead bounds below;
// every boundary falls back to a heap record.
func canInlineLeaf(symbol lang.Symbol, padding, size text.Length, lookaheadBytes uint32, hasExternalTokens, isMissing bool) bool {
	return symbol <= inlineMaxSymbol && !hasExternalTokens && !isMissing &&
		padding.Bytes < inlineMaxBytes && padding.Extent.Row < inlineMaxRow &&
		padding.Extent.Column < inlineMaxBytes && size.Bytes < inlineMaxBytes &&
		size.Extent.Row == 0 && size.Extent.Column < inlineMaxBytes &&
		lookaheadBytes < inlineMaxLookahead
}

// Heap record flags, packed in nodeRecord.flags (11 bits). Bits 0..5 are the
// same order as the packed inline leaf flags (visible, named, extra,
// hasChanges, isKeyword, dependsOnColumn); bits 6..10 are heap-only.
const (
	FlagVisible uint16 = 1 << iota
	FlagNamed
	FlagExtra
	FlagHasChanges
	FlagIsKeyword
	FlagDependsOnColumn
	FlagFragileLeft
	FlagFragileRight
	FlagHasExternalTokens
	FlagHasExternalScannerStateChange
	FlagIsMissing
)

// nodeRecord is the pointer-free heap subtree record (target 80 B actual,
// checked by the arena layout test). Fields follow C SubtreeHeapData: packed
// flags plus the non-terminal union arm carrying childStart; for a 0-child
// error leaf, lookaheadChar overlays arm.visibleChildCount.
type nodeRecord struct {
	refCount       uint32
	lookaheadBytes uint32
	errorCost      uint32
	childCount     uint32
	padding        text.Length
	size           text.Length
	flags          uint16
	symbol         lang.Symbol
	parseState     uint16
	arm            nodeArm
}
type nodeArm struct {
	visibleChildCount      uint32 // error leaf: lookaheadChar
	namedChildCount        uint32
	visibleDescendantCount uint32
	dynamicPrecedence      int32
	repeatDepth            uint32
	childStart             uint32 // segment slot index; bit 31 = large chunk
	productionID           uint16
	firstLeafSymbol        lang.Symbol
	firstLeafParseState    uint16
}

const (
	recChunkShift = 12
	recChunkSize  = 1 << recChunkShift
	segChunkShift = 12
	segChunkSlots = 1 << segChunkShift
	segLargeBit   = 1 << 31
	maxSegExp     = 30
	numLargeClass = maxSegExp - segChunkShift // classes 13..30
	dirBlockShift = 7
	dirBlockSize  = 1 << dirBlockShift
	maxDirBlocks  = 64
	maxChunks     = maxDirBlocks * dirBlockSize // 8192
	// Ownership counter: low 32 bits active-operation leases, high 32 bits
	// Tree leases (one atomic uint64 so active->Tree transfer is one step).
	ownerActiveUnit    uint64 = 1
	ownerTreeUnit      uint64 = 1 << 32
	ownerReleaseActive uint64 = ^uint64(0)
	ownerReleaseTree   uint64 = ^ownerTreeUnit + 1
	maxIdleArenas             = 2
)

// chunkDir is a fixed/append-only two-level chunk directory: entries are
// published with atomic pointers before any handle into the chunk can become
// reachable; published chunks are fixed arrays whose contents never move and
// whose pointers are not rewritten until reset (zero owners) or eviction.
type dirBlock[T any] struct {
	entries [dirBlockSize]atomic.Pointer[T]
}
type chunkDir[T any] struct {
	blocks [maxDirBlocks]atomic.Pointer[dirBlock[T]]
}

func (d *chunkDir[T]) get(idx uint32) *T {
	if idx >= maxChunks {
		panic("tree: chunk index out of range")
	}
	b := d.blocks[idx>>dirBlockShift].Load()
	if b == nil {
		return nil
	}
	return b.entries[idx&(dirBlockSize-1)].Load()
}
func (d *chunkDir[T]) set(idx uint32, c *T) {
	if idx >= maxChunks {
		panic("tree: arena chunk capacity exceeded")
	}
	b := d.blocks[idx>>dirBlockShift].Load()
	if b == nil {
		b = &dirBlock[T]{}
		d.blocks[idx>>dirBlockShift].Store(b)
	}
	b.entries[idx&(dirBlockSize-1)].Store(c)
}
func (d *chunkDir[T]) clear() {
	for i := range d.blocks {
		d.blocks[i].Store(nil)
	}
}
func (d *chunkDir[T]) count() int {
	n := 0
	for i := range d.blocks {
		b := d.blocks[i].Load()
		if b == nil {
			continue
		}
		for j := range b.entries {
			if b.entries[j].Load() != nil {
				n++
			}
		}
	}
	return n
}

type recChunk struct{ recs [recChunkSize]nodeRecord }
type segChunk struct {
	slots []Handle
	exp   uint8
}
type arenaCounters struct {
	inlineLeaves, heapLeaves          uint64
	recordsAllocated, recordsReused   uint64
	segmentsAllocated, segmentsReused uint64
	slotsAllocated, slotsReused       uint64
	recordHighWater, chunkHighWater   uint32
}

// Arena is one generation: chunked records + child segments + free lists +
// the combined ownership counter; self-contained (no pointer to another arena
// or parser). The writer mutex serializes every writer (parse alloc/COW,
// Tree.Edit, Tree.Copy, Tree.Release, reset); it is never held across a host
// callback (lex.Source.Read or the parser trace callback) and is released
// before any recycler mutex.
type Arena struct {
	owners        atomic.Uint64 // high 32: Tree leases; low 32: active-op leases
	mu            sync.Mutex    // writer mutex
	recDir        chunkDir[recChunk]
	recNext       uint32 // bump high-water of records in this generation
	recFree       uint32 // fixed-record free-list head (index+1)
	segDir        chunkDir[segChunk]
	segChunks     uint32
	segBumpChunk  uint32
	segBumpOff    uint32
	segFreeHead   [segChunkShift + 1]uint32 // size-class free lists (slot+1)
	largeDir      chunkDir[segChunk]
	largeChunks   uint32
	largeFreeHead [numLargeClass]uint32 // dedicated large chunks (chunk+1)
	relStack      []Handle              // release cascade scratch (writer mutex only)
	gen           uint32
	counters      arenaCounters
	reported      arenaCounters
}

func newArena() *Arena { return &Arena{gen: 1} }

// NewArena returns a fresh, unowned arena (generation 1, no writer mutex held)
// for white-box tests and harness construction.
func NewArena() *Arena { return newArena() }

// Lock acquires the arena writer mutex.
func (a *Arena) Lock() { a.mu.Lock() }

// Unlock releases the arena writer mutex.
func (a *Arena) Unlock() { a.mu.Unlock() }

// Gen returns the arena's generation number (incremented by each reset).
func (a *Arena) Gen() uint32 { return a.gen }

// Owners returns the combined ownership counter split into tree leases and
// active-operation leases.
func (a *Arena) Owners() (treeLeases, active uint32) {
	o := a.owners.Load()
	return uint32(o >> 32), uint32(o) //nolint:gosec // ownership counter is split by design: high 32 tree leases, low 32 active leases.
}

// ChunkCounts returns the number of published record, normal child-segment and
// large child-segment chunks (diagnostic; an evicted arena drops them).
func (a *Arena) ChunkCounts() (recChunks, segChunks, largeChunks int) {
	return a.recDir.count(), a.segDir.count(), a.largeDir.count()
}

// resetLocked resets the arena for reuse (caller holds mu, combined ownership
// is 0): bump pointers and free lists cleared, chunks kept and reused.
func (a *Arena) resetLocked() {
	a.recNext, a.recFree = 0, 0
	a.segBumpChunk, a.segBumpOff = 0, 0
	for i := range a.segFreeHead {
		a.segFreeHead[i] = 0
	}
	for i := range a.largeFreeHead {
		a.largeFreeHead[i] = 0
	}
	for ci := uint32(0); ci < a.largeChunks; ci++ {
		c := a.largeDir.get(ci)
		if c == nil {
			continue
		}
		idx := int(c.exp) - segChunkShift - 1
		if idx < 0 || idx >= len(a.largeFreeHead) {
			continue
		}
		c.slots[0] = Handle(a.largeFreeHead[idx])
		a.largeFreeHead[idx] = ci + 1
	}
	a.counters, a.reported = arenaCounters{}, arenaCounters{}
	a.gen++
}
func (a *Arena) dropChunks() {
	a.recDir.clear()
	a.segDir.clear()
	a.largeDir.clear()
	a.recNext, a.recFree, a.segChunks, a.segBumpChunk, a.segBumpOff, a.largeChunks = 0, 0, 0, 0, 0, 0
	a.relStack = nil
}

// Recycler is one parser's bounded idle arena cache (at most maxIdleArenas);
// its mutex serializes every cache operation and is never held while waiting
// for an arena writer mutex.
type Recycler struct {
	mu                                    sync.Mutex
	idle                                  []*Arena
	takes, cacheReturns                   atomic.Uint64
	evictions                             atomic.Uint64
	freshArenas, reusedArenas, resetCount atomic.Uint64
}

// NewRecycler returns an empty bounded arena recycler.
func NewRecycler() *Recycler { return &Recycler{} }

func (r *Recycler) newArena() *Arena {
	r.freshArenas.Add(1)
	return newArena()
}

// take removes an idle arena (owners 0). The taker acquires the active lease
// and resets it under the arena writer mutex after this mutex is released.
func (r *Recycler) take() *Arena {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(r.idle)
	if n == 0 {
		return nil
	}
	a := r.idle[n-1]
	r.idle = r.idle[:n-1]
	r.takes.Add(1)
	r.reusedArenas.Add(1)
	return a
}

// put caches a fully-unowned arena or evicts it (dropping chunks) when full.
func (r *Recycler) put(a *Arena) {
	r.mu.Lock()
	if len(r.idle) >= maxIdleArenas {
		r.evictions.Add(1)
		r.mu.Unlock()
		a.dropChunks()
		return
	}
	r.idle = append(r.idle, a)
	r.cacheReturns.Add(1)
	r.mu.Unlock()
}

// Idle returns a copy of the recycler's idle arena list (diagnostic and test
// support; the arenas themselves are shared).
func (r *Recycler) Idle() []*Arena {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*Arena(nil), r.idle...)
}

// FillDiag folds the recycler's cache counters and idle depth into d.
func (r *Recycler) FillDiag(d *DiagStats) {
	d.ArenasFresh = r.freshArenas.Load()
	d.ArenasReused = r.reusedArenas.Load()
	d.Resets = r.resetCount.Load()
	d.Evictions = r.evictions.Load()
	d.CacheTakes = r.takes.Load()
	d.CacheReturns = r.cacheReturns.Load()
	r.mu.Lock()
	d.IdleArenas = len(r.idle)
	r.mu.Unlock()
}
func (a *Arena) recAt(idx uint32) *nodeRecord {
	c := a.recDir.get(idx >> recChunkShift)
	if c == nil {
		panic("tree: invalid subtree handle")
	}
	return &c.recs[idx&(recChunkSize-1)]
}
func (a *Arena) rec(h Handle) *nodeRecord { return a.recAt(h.heapIndex()) }

// RefCount returns the heap record reference count of h (0 for inline or null
// handles).
func (a *Arena) RefCount(h Handle) uint32 {
	if h == 0 || h.isInline() {
		return 0
	}
	return a.rec(h).refCount
}

func (a *Arena) allocRecord() (uint32, *nodeRecord) {
	if a.recFree != 0 {
		idx := a.recFree - 1
		r := a.recAt(idx)
		a.recFree = r.arm.childStart
		a.counters.recordsReused++
		return idx, r
	}
	idx := a.recNext
	ci := idx >> recChunkShift
	if ci >= maxChunks {
		panic("tree: arena record capacity exceeded")
	}
	if idx&(recChunkSize-1) == 0 && a.recDir.get(ci) == nil {
		a.recDir.set(ci, &recChunk{})
	}
	a.recNext++
	if a.recNext > a.counters.recordHighWater {
		a.counters.recordHighWater = a.recNext
	}
	a.counters.recordsAllocated++
	return idx, a.recAt(idx)
}
func (a *Arena) freeRecord(idx uint32) {
	r := a.recAt(idx)
	r.refCount = 0
	r.arm.childStart = a.recFree
	a.recFree = idx + 1
}
func ceilClassExp(n uint32) uint32 {
	exp := uint32(0)
	for uint32(1)<<exp < n {
		exp++
	}
	return exp
}

// allocSegment allocates a contiguous run of count handle slots inside one
// chunk (normal chunks: 4096 slots, power-of-two size classes; class > 4096:
// a dedicated large chunk). Checked offsets never cross a chunk boundary.
//
//nolint:nestif // ported M6 child segment allocator: size-class branch kept identical.
func (a *Arena) allocSegment(count uint32) uint32 {
	if count == 0 {
		return 0
	}
	if count > 1<<maxSegExp {
		panic("tree: child segment too large")
	}
	exp := ceilClassExp(count)
	if exp <= segChunkShift {
		if head := a.segFreeHead[exp]; head != 0 {
			start := head - 1
			c := a.segDir.get(start >> segChunkShift)
			a.segFreeHead[exp] = uint32(c.slots[start&(segChunkSlots-1)]) //nolint:gosec // free-list link is a 32-bit segment slot offset stored in a handle slot.
			a.counters.segmentsReused++
			a.counters.slotsReused += uint64(1) << exp
			return start
		}
		size := uint32(1) << exp
		if a.segBumpOff+size > segChunkSlots {
			a.segBumpChunk++
			a.segBumpOff = 0
		}
		if a.segBumpChunk >= a.segChunks {
			a.segDir.set(a.segBumpChunk, &segChunk{slots: make([]Handle, segChunkSlots)})
			a.segChunks = a.segBumpChunk + 1
		}
		start := a.segBumpChunk<<segChunkShift | a.segBumpOff
		a.segBumpOff += size
		a.counters.segmentsAllocated++
		a.counters.slotsAllocated += uint64(size)
		if hw := a.segChunks + a.largeChunks; hw > a.counters.chunkHighWater {
			a.counters.chunkHighWater = hw
		}
		return start
	}
	slot := exp - segChunkShift - 1
	if head := a.largeFreeHead[slot]; head != 0 {
		ci := head - 1
		c := a.largeDir.get(ci)
		a.largeFreeHead[slot] = uint32(c.slots[0]) //nolint:gosec // free-list link is a 32-bit large-chunk index stored in a handle slot.
		a.counters.segmentsReused++
		a.counters.slotsReused += uint64(1) << exp
		return segLargeBit | ci
	}
	if a.largeChunks >= maxChunks {
		panic("tree: arena chunk capacity exceeded")
	}
	ci := a.largeChunks
	a.largeDir.set(ci, &segChunk{slots: make([]Handle, 1<<exp), exp: uint8(exp)}) //nolint:gosec // exp is bounded by maxSegExp (small class exponent).
	a.largeChunks++
	a.counters.segmentsAllocated++
	a.counters.slotsAllocated += uint64(1) << exp
	if hw := a.segChunks + a.largeChunks; hw > a.counters.chunkHighWater {
		a.counters.chunkHighWater = hw
	}
	return segLargeBit | ci
}

// freeSegment returns a segment to its size-class free list (links live in
// the freed slots, no Go allocation).
func (a *Arena) freeSegment(start, count uint32) {
	if count == 0 {
		return
	}
	exp := ceilClassExp(count)
	if exp <= segChunkShift {
		c := a.segDir.get(start >> segChunkShift)
		c.slots[start&(segChunkSlots-1)] = Handle(a.segFreeHead[exp])
		a.segFreeHead[exp] = start + 1
		return
	}
	ci := start &^ segLargeBit
	slot := exp - segChunkShift - 1
	c := a.largeDir.get(ci)
	c.slots[0] = Handle(a.largeFreeHead[slot])
	a.largeFreeHead[slot] = ci + 1
}

// childSlice returns the published child segment view (checked offsets).
func (a *Arena) childSlice(r *nodeRecord) []Handle {
	cnt := r.childCount
	if cnt == 0 {
		return nil
	}
	start := r.arm.childStart
	var c *segChunk
	var off uint32
	if start&segLargeBit != 0 {
		c = a.largeDir.get(start &^ segLargeBit)
	} else {
		c = a.segDir.get(start >> segChunkShift)
		off = start & (segChunkSlots - 1)
	}
	if c == nil || uint64(off)+uint64(cnt) > uint64(len(c.slots)) {
		panic("tree: child segment out of range")
	}
	return c.slots[off : off+cnt]
}

// Children returns the child handles of h (nil for a leaf or null handle).
func (a *Arena) Children(h Handle) []Handle {
	if h == 0 || h.isInline() {
		return nil
	}
	return a.childSlice(a.rec(h))
}
func (a *Arena) child(h Handle, i uint32) Handle {
	if h == 0 || h.isInline() {
		return 0
	}
	r := a.rec(h)
	if i >= r.childCount {
		panic("tree: child index out of range")
	}
	return a.childSlice(r)[i]
}

// --- accessors (inline leaf or heap record; C subtree.h getters) -----------
func (a *Arena) flag(h Handle, f uint16) bool {
	if h == 0 {
		return false
	}
	if h.isInline() {
		return f <= inlineLeafFlagMask && uint64(h)>>inlineFlagsShift&uint64(f) != 0
	}
	return a.rec(h).flags&f != 0
}

// Visible reports C ts_subtree_visible.
func (a *Arena) Visible(h Handle) bool { return a.flag(h, FlagVisible) }

// Named reports C ts_subtree_named.
func (a *Arena) Named(h Handle) bool { return a.flag(h, FlagNamed) }

// Extra reports C ts_subtree_extra.
func (a *Arena) Extra(h Handle) bool { return a.flag(h, FlagExtra) }

// HasChanges reports C ts_subtree_has_changes.
func (a *Arena) HasChanges(h Handle) bool { return a.flag(h, FlagHasChanges) }

// IsKeyword reports C ts_subtree_is_keyword.
func (a *Arena) IsKeyword(h Handle) bool { return a.flag(h, FlagIsKeyword) }

// DependsOnColumn reports C ts_subtree_depends_on_column.
func (a *Arena) DependsOnColumn(h Handle) bool { return a.flag(h, FlagDependsOnColumn) }

// FragileLeft reports C ts_subtree_fragile_left.
func (a *Arena) FragileLeft(h Handle) bool { return a.flag(h, FlagFragileLeft) }

// FragileRight reports C ts_subtree_fragile_right.
func (a *Arena) FragileRight(h Handle) bool { return a.flag(h, FlagFragileRight) }

// HasExternalTokens reports C ts_subtree_has_external_tokens.
func (a *Arena) HasExternalTokens(h Handle) bool { return a.flag(h, FlagHasExternalTokens) }

// HasExternalScannerStateChange reports
// C ts_subtree_has_external_scanner_state_change.
func (a *Arena) HasExternalScannerStateChange(h Handle) bool {
	return a.flag(h, FlagHasExternalScannerStateChange)
}

// IsMissing reports C ts_subtree_missing.
func (a *Arena) IsMissing(h Handle) bool { return a.flag(h, FlagIsMissing) }

// IsFragile reports C ts_subtree_fragile (left or right).
func (a *Arena) IsFragile(h Handle) bool { return a.FragileLeft(h) || a.FragileRight(h) }

func (a *Arena) hrec(h Handle) *nodeRecord {
	if h == 0 || h.isInline() {
		return nil
	}
	return a.rec(h)
}

// hval reads a value from an inline leaf (inl) or a heap record (get); zero is zero T.
func hval[T any](a *Arena, h Handle, inl T, get func(*nodeRecord) T) T {
	if h.isInline() {
		return inl
	}
	if h == 0 {
		var z T
		return z
	}
	return get(a.rec(h))
}

// hchild reads a non-terminal-only (childCount > 0) arm field; 0 otherwise.
func hchild[T any](a *Arena, h Handle, get func(*nodeRecord) T) T {
	if r := a.hrec(h); r != nil && r.childCount > 0 {
		return get(r)
	}
	var z T
	return z
}

// Symbol returns the subtree's grammar symbol (C ts_subtree_symbol).
func (a *Arena) Symbol(h Handle) lang.Symbol {
	return lang.Symbol(hval(a, h, uint32(h.inlineSymbol()), func(r *nodeRecord) uint32 { return uint32(r.symbol) })) //nolint:gosec // symbols are 16-bit grammar ids (ERROR 0xFFFF) stored in uint32 fields.
}

// ParseState returns the subtree's parse state (C ts_subtree_parse_state).
func (a *Arena) ParseState(h Handle) uint16 {
	return uint16(hval(a, h, uint32(h.inlineState()), func(r *nodeRecord) uint32 { return uint32(r.parseState) })) //nolint:gosec // parse states are 16-bit values stored in uint32 fields for C parity.
}

// Padding returns the subtree's leading padding (C ts_subtree_padding).
func (a *Arena) Padding(h Handle) text.Length {
	return hval(a, h, h.inlinePadding(), func(r *nodeRecord) text.Length { return r.padding })
}

// Size returns the subtree's size without padding (C ts_subtree_size).
func (a *Arena) Size(h Handle) text.Length {
	return hval(a, h, h.inlineSize(), func(r *nodeRecord) text.Length { return r.size })
}

// LookaheadBytes returns the subtree's lookahead bytes (C ts_subtree_lookahead_bytes).
func (a *Arena) LookaheadBytes(h Handle) uint32 {
	return hval(a, h, h.inlineLookahead(), func(r *nodeRecord) uint32 { return r.lookaheadBytes })
}

// ErrorCostField returns the raw stored error cost (C ts_subtree_error_cost's
// record arm, without the missing-node cost).
func (a *Arena) ErrorCostField(h Handle) uint32 {
	return hval(a, h, uint32(0), func(r *nodeRecord) uint32 { return r.errorCost })
}

// ErrorCostOf mirrors C ts_subtree_error_cost: a missing node costs
// ERROR_COST_PER_MISSING_TREE + ERROR_COST_PER_RECOVERY, otherwise the stored
// error cost (0 for inline leaves).
func (a *Arena) ErrorCostOf(h Handle) uint32 {
	if h != 0 && a.IsMissing(h) {
		return ErrorCostPerMissing + ErrorCostPerRecovery
	}
	return a.ErrorCostField(h)
}

// ChildCount returns the number of direct children (C ts_subtree_child_count).
func (a *Arena) ChildCount(h Handle) uint32 {
	return hval(a, h, uint32(0), func(r *nodeRecord) uint32 { return r.childCount })
}

// VisibleChildCount returns the subtree's visible child count.
func (a *Arena) VisibleChildCount(h Handle) uint32 {
	return hchild(a, h, func(r *nodeRecord) uint32 { return r.arm.visibleChildCount })
}

// NamedChildCount returns the subtree's named child count.
func (a *Arena) NamedChildCount(h Handle) uint32 {
	return hchild(a, h, func(r *nodeRecord) uint32 { return r.arm.namedChildCount })
}

// VisibleDescendantCount returns the subtree's visible descendant count.
func (a *Arena) VisibleDescendantCount(h Handle) uint32 {
	return hchild(a, h, func(r *nodeRecord) uint32 { return r.arm.visibleDescendantCount })
}

// DynamicPrecedence returns the subtree's dynamic precedence.
func (a *Arena) DynamicPrecedence(h Handle) int32 {
	return hchild(a, h, func(r *nodeRecord) int32 { return r.arm.dynamicPrecedence })
}

// RepeatDepth returns the subtree's repeat depth.
func (a *Arena) RepeatDepth(h Handle) uint32 {
	return hchild(a, h, func(r *nodeRecord) uint32 { return r.arm.repeatDepth })
}

// ProductionID returns the subtree's production id (0 for leaves).
func (a *Arena) ProductionID(h Handle) uint16 {
	return hval(a, h, uint16(0), func(r *nodeRecord) uint16 { return r.arm.productionID })
}

// FirstLeafSymbol returns the symbol of the subtree's first leaf.
func (a *Arena) FirstLeafSymbol(h Handle) lang.Symbol {
	if h.isInline() {
		return h.inlineSymbol()
	}
	if r := a.hrec(h); r != nil {
		if r.childCount == 0 {
			return r.symbol
		}
		return r.arm.firstLeafSymbol
	}
	return 0
}

// FirstLeafParseState returns the parse state of the subtree's first leaf.
func (a *Arena) FirstLeafParseState(h Handle) uint16 {
	if h.isInline() {
		return h.inlineState()
	}
	if r := a.hrec(h); r != nil {
		if r.childCount == 0 {
			return r.parseState
		}
		return r.arm.firstLeafParseState
	}
	return 0
}

// LookaheadChar returns the lookahead char stored on an error leaf (0
// otherwise).
func (a *Arena) LookaheadChar(h Handle) int32 {
	if r := a.hrec(h); r != nil && r.childCount == 0 {
		return int32(r.arm.visibleChildCount) //nolint:gosec // error lookahead char stored via arm overlay for C parity.
	}
	return 0
}

// TotalSize returns padding plus size (C ts_subtree_total_size).
func (a *Arena) TotalSize(h Handle) text.Length {
	if h == 0 {
		return text.LengthZero()
	}
	return text.LengthAdd(a.Padding(h), a.Size(h))
}

// TotalBytes returns TotalSize(h).Bytes (C ts_subtree_total_bytes).
func (a *Arena) TotalBytes(h Handle) uint32 { return a.TotalSize(h).Bytes }

// IsError reports whether h is an ERROR subtree (C ts_subtree_is_error).
func (a *Arena) IsError(h Handle) bool { return h != 0 && a.Symbol(h) == lang.SymbolError }

// IsEOF reports whether h is the EOF token (C ts_subtree_is_eof).
func (a *Arena) IsEOF(h Handle) bool { return h != 0 && a.Symbol(h) == lang.SymbolEnd }

// --- ownership primitives (writer mutex held) -------------------------------

// SetFlag sets or clears one heap flag on h (no-op for null or inline leaves:
// inline mutations go through SetExtra, SetSymbol and EditShape).
func (a *Arena) SetFlag(h Handle, f uint16, on bool) {
	if on {
		a.rec(h).flags |= f
	} else {
		a.rec(h).flags &^= f
	}
}

// SetParseState overwrites the stored parse state of a heap record.
func (a *Arena) SetParseState(h Handle, state uint16) {
	a.rec(h).parseState = state
}

// AddDynamicPrecedence adds dp to a record's arm dynamic precedence.
func (a *Arena) AddDynamicPrecedence(h Handle, dp int32) {
	a.rec(h).arm.dynamicPrecedence += dp
}

// Retain increments the heap record reference count of h (no-op for inline and
// null handles).
func (a *Arena) Retain(h Handle) {
	if r := a.hrec(h); r != nil {
		r.refCount++
		if r.refCount == 0 {
			panic("tree: subtree refcount overflow")
		}
	}
}

// Release mirrors ts_subtree_release: iterative cascade; a zero-refcount
// record frees its child segment once and returns to the record free list
// (freed records keep refCount 0; the free-list link lives in arm.childStart).
//
//nolint:gocognit,nestif,gocritic // ported M6 subtree release: spike-verified iterative cascade kept identical.
func (a *Arena) Release(h Handle) {
	if h == 0 || h.isInline() {
		return
	}
	idx := h.heapIndex()
	r := a.recAt(idx)
	if r.refCount == 0 {
		panic("tree: release of freed subtree")
	}
	r.refCount--
	if r.refCount != 0 {
		return
	}
	stack := append(a.relStack[:0], h)
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		ci := cur.heapIndex()
		cr := a.recAt(ci)
		if cr.childCount > 0 {
			for _, c := range a.childSlice(cr) {
				if ch := a.hrec(c); ch != nil {
					if ch.refCount == 0 {
						panic("tree: release of freed child subtree")
					}
					ch.refCount--
					if ch.refCount == 0 {
						stack = append(stack, c)
					}
				}
			}
			a.freeSegment(cr.arm.childStart, cr.childCount)
		}
		a.freeRecord(ci)
	}
	a.relStack = stack[:0]
}

// Clone copies a heap record with a fresh child segment and retained children.
func (a *Arena) Clone(h Handle) Handle {
	old := a.rec(h)
	idx, r := a.allocRecord()
	*r = *old
	r.refCount = 1
	if old.childCount > 0 {
		r.arm.childStart = a.allocSegment(old.childCount)
		dst := a.childSlice(r)
		copy(dst, a.childSlice(old))
		for _, c := range dst {
			a.Retain(c)
		}
	}
	return heapHandle(idx)
}

// MakeMut mirrors ts_subtree_make_mut (inline values are immutable copies).
func (a *Arena) MakeMut(h Handle) Handle {
	if h == 0 || h.isInline() || a.rec(h).refCount == 1 {
		return h
	}
	c := a.Clone(h)
	a.Release(h)
	return c
}

// DiscardScratch frees the selectChildren scratch node without releasing its
// borrowed children.
func (a *Arena) DiscardScratch(h Handle) {
	if h == 0 || h.isInline() {
		return
	}
	idx := h.heapIndex()
	r := a.recAt(idx)
	if r.childCount > 0 {
		a.freeSegment(r.arm.childStart, r.childCount)
	}
	a.freeRecord(idx)
}

// ConvertInlineToHeap converts an inline leaf to a heap leaf record keeping
// symbol, parseState, flags, lookahead and the given padding/size.
func (a *Arena) ConvertInlineToHeap(h Handle, padding, size text.Length) Handle {
	idx, r := a.allocRecord()
	*r = nodeRecord{
		refCount:       1,
		lookaheadBytes: h.inlineLookahead(),
		padding:        padding,
		size:           size,
		flags:          h.inlineFlags(),
		symbol:         h.inlineSymbol(),
		parseState:     h.inlineState(),
	}
	return heapHandle(idx)
}

// SetExtra mirrors ts_subtree_set_extra (inline leaves are packed values).
func (a *Arena) SetExtra(h Handle, extra bool) Handle {
	if h == 0 {
		return 0
	}
	if h.isInline() {
		if extra {
			return h | Handle(uint64(FlagExtra)<<inlineFlagsShift)
		}
		return h &^ Handle(uint64(FlagExtra)<<inlineFlagsShift)
	}
	a.SetFlag(h, FlagExtra, extra)
	return h
}

// SetSymbol mirrors ts_subtree_set_symbol.
//
//nolint:nestif // ported M6 set_symbol inline/heap branches kept identical.
func (a *Arena) SetSymbol(h Handle, symbol lang.Symbol, language *lang.Language) Handle {
	if h == 0 {
		return 0
	}
	m := language.SymbolMetadata(symbol)
	if h.isInline() {
		if symbol > inlineMaxSymbol {
			h = a.ConvertInlineToHeap(h, h.inlinePadding(), h.inlineSize())
		} else {
			v := uint64(h) &^ ((0xFF << inlineSymbolShift) | (uint64(FlagVisible|FlagNamed) << inlineFlagsShift))
			v |= uint64(symbol) << inlineSymbolShift
			if m.Visible {
				v |= uint64(FlagVisible) << inlineFlagsShift
			}
			if m.Named {
				v |= uint64(FlagNamed) << inlineFlagsShift
			}
			return Handle(v)
		}
	}
	r := a.rec(h)
	r.symbol = symbol
	if m.Visible {
		r.flags |= FlagVisible
	} else {
		r.flags &^= FlagVisible
	}
	if m.Named {
		r.flags |= FlagNamed
	} else {
		r.flags &^= FlagNamed
	}
	return h
}

// EditShape writes new padding/size and has_changes on a (possibly inline)
// leaf or non-terminal (C ts_subtree_edit shape update; inline leaves convert
// to heap when the new padding/size no longer fit the inline limits).
func (a *Arena) EditShape(h Handle, padding, size text.Length) Handle {
	if h.isInline() {
		if canInlineLeaf(h.inlineSymbol(), padding, size, h.inlineLookahead(), false, false) {
			v := uint64(h) &^ ((0xFF << inlinePadBytesShift) | (0xF << inlinePadRowShift) |
				(0xFF << inlinePadColShift) | (0xFF << inlineSizeBytesShift))
			v |= uint64(padding.Bytes)<<inlinePadBytesShift | uint64(padding.Extent.Row)<<inlinePadRowShift |
				uint64(padding.Extent.Column)<<inlinePadColShift | uint64(size.Bytes)<<inlineSizeBytesShift |
				uint64(FlagHasChanges)<<inlineFlagsShift
			return Handle(v)
		}
		h = a.ConvertInlineToHeap(h, padding, size)
		a.SetFlag(h, FlagHasChanges, true)
		return h
	}
	r := a.rec(h)
	r.padding = padding
	r.size = size
	r.flags |= FlagHasChanges
	return h
}

// --- arena diagnostics (non-gate counters) ----------------------------------

// DiagStats holds non-gate diagnostic counters exposed per memory run.
type DiagStats struct {
	InlineLeaves        uint64 `json:"inlineLeaves"`
	HeapLeaves          uint64 `json:"heapLeaves"`
	RecordsAllocated    uint64 `json:"recordsAllocated"`
	RecordsReused       uint64 `json:"recordsReused"`
	SegmentsAllocated   uint64 `json:"segmentsAllocated"`
	SegmentsReused      uint64 `json:"segmentsReused"`
	ChildSlotsAllocated uint64 `json:"childSlotsAllocated"`
	ChildSlotsReused    uint64 `json:"childSlotsReused"`
	RecordHighWater     uint32 `json:"recordHighWater"`
	ChunkHighWater      uint32 `json:"chunkHighWater"`
	ArenasFresh         uint64 `json:"arenasFresh"`
	ArenasReused        uint64 `json:"arenasReused"`
	Resets              uint64 `json:"resets"`
	Evictions           uint64 `json:"evictions"`
	CacheTakes          uint64 `json:"cacheTakes"`
	CacheReturns        uint64 `json:"cacheReturns"`
	IdleArenas          int    `json:"idleArenas"`
	TreeLeases          uint32 `json:"treeLeases"`
	ActiveOps           uint32 `json:"activeOps"`
}

// addDiag folds the current generation's unreported counter deltas into d.
func (a *Arena) addDiag(d *DiagStats) {
	c, p := &a.counters, &a.reported
	d.InlineLeaves += c.inlineLeaves - p.inlineLeaves
	d.HeapLeaves += c.heapLeaves - p.heapLeaves
	d.RecordsAllocated += c.recordsAllocated - p.recordsAllocated
	d.RecordsReused += c.recordsReused - p.recordsReused
	d.SegmentsAllocated += c.segmentsAllocated - p.segmentsAllocated
	d.SegmentsReused += c.segmentsReused - p.segmentsReused
	d.ChildSlotsAllocated += c.slotsAllocated - p.slotsAllocated
	d.ChildSlotsReused += c.slotsReused - p.slotsReused
	if c.recordHighWater > d.RecordHighWater {
		d.RecordHighWater = c.recordHighWater
	}
	if c.chunkHighWater > d.ChunkHighWater {
		d.ChunkHighWater = c.chunkHighWater
	}
	*p = *c
	o := a.owners.Load()
	d.TreeLeases, d.ActiveOps = uint32(o>>32), uint32(o) //nolint:gosec // ownership counter high/low halves by design.
}

// TreeCounts are the final reachable counts of a tree's arena (diagnostic).
//
//nolint:revive // TreeCounts name is the S2B internal diagnostic API.
type TreeCounts struct {
	ReachableRecords      uint64 `json:"reachableRecords"`
	ReachableChildSlots   uint64 `json:"reachableChildSlots"`
	ReachableInlineLeaves uint64 `json:"reachableInlineLeaves"`
}

// ReachableCounts scans the tree's arena for live (refcount > 0) records and
// child slots; allocation-free, no tree walk.
func (t *Tree) ReachableCounts() TreeCounts {
	var c TreeCounts
	if t == nil || t.arena == nil || t.released.Load() {
		return c
	}
	a := t.arena
	a.mu.Lock()
	defer a.mu.Unlock()
	if t.root.isInline() {
		c.ReachableInlineLeaves++
	}
	for idx := uint32(0); idx < a.recNext; idx++ {
		r := a.recAt(idx)
		if r.refCount == 0 {
			continue
		}
		c.ReachableRecords++
		c.ReachableChildSlots += uint64(r.childCount)
		for _, ch := range a.childSlice(r) {
			if ch.isInline() {
				c.ReachableInlineLeaves++
			}
		}
	}
	return c
}
