package tree

import (
	"reflect"
	"testing"
	"unsafe"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/text"
)

func assertPointerFree(t *testing.T, typ reflect.Type) {
	t.Helper()
	switch typ.Kind() {
	case reflect.Pointer, reflect.UnsafePointer, reflect.Slice, reflect.Map, reflect.Func, reflect.Chan, reflect.Interface, reflect.String:
		t.Fatalf("type %v has pointer-bearing kind %v", typ, typ.Kind())
	case reflect.Array:
		assertPointerFree(t, typ.Elem())
	case reflect.Struct:
		for i := 0; i < typ.NumField(); i++ {
			assertPointerFree(t, typ.Field(i).Type)
		}
	default:
	}
}

// TestHandleBoundariesAndLayout ports the M6 handle/node-record layout checks:
// exact 8-byte handles, 80-byte pointer-free records, inline/heap fallback at
// every exact C boundary, record/segment chunk boundaries and free-list reuse.
//
//nolint:gocognit,staticcheck // C boundary/layout assertions kept as direct negated conjunction checks.
func TestHandleBoundariesAndLayout(t *testing.T) {
	if unsafe.Sizeof(Handle(0)) != 8 || unsafe.Sizeof(nodeRecord{}) != 80 {
		t.Fatalf("Handle=%d nodeRecord=%d", unsafe.Sizeof(Handle(0)), unsafe.Sizeof(nodeRecord{}))
	}
	assertPointerFree(t, reflect.TypeOf(nodeRecord{}))
	assertPointerFree(t, reflect.TypeOf(recChunk{}))
	assertPointerFree(t, reflect.TypeOf(Handle(0)))
	assertPointerFree(t, reflect.TypeOf(segChunk{}).Field(0).Type.Elem())
	t.Logf("sizes: nodeRecord=%d Node=%d TreeCursor=%d Tree=%d arena=%d",
		unsafe.Sizeof(nodeRecord{}), unsafe.Sizeof(Node{}), unsafe.Sizeof(TreeCursor{}), unsafe.Sizeof(Tree{}), unsafe.Sizeof(Arena{}))
	if heapHandle(0).isInline() || heapHandle(0) == 0 || heapHandle(0).heapIndex() != 0 || heapHandle(0) != 2 {
		t.Fatal("heap index 0 encoding invalid")
	}
	if !(uint64(maxChunks)*recChunkSize < 1<<32 && uint64(heapHandle(maxChunks*recChunkSize-1)>>1) == uint64(maxChunks*recChunkSize)) {
		t.Fatal("max record index encoding")
	}
	if !(uint64(maxChunks-1)<<segChunkShift < uint64(segLargeBit)) {
		t.Fatal("normal childStart collides with large marker")
	}
	aNull := newArena()
	if !(aNull.Symbol(0) == 0 && aNull.ChildCount(0) == 0 && aNull.TotalBytes(0) == 0 && !aNull.IsEOF(0) && !aNull.IsError(0)) {
		t.Fatal("null handle accessors")
	}
	// inline/heap fallback at every exact C boundary
	l := loadGrammar(t)
	ln1 := text.Length{Bytes: 1, Extent: text.Point{Row: 0, Column: 1}}
	pad := func(b, r, c uint32) text.Length {
		return text.Length{Bytes: b, Extent: text.Point{Row: r, Column: c}}
	}
	bounds := []struct {
		sym           lang.Symbol
		padding, size text.Length
		look          uint32
		ext, miss, in bool
	}{
		{5, pad(0, 0, 0), ln1, 0, false, false, true},
		{255, pad(254, 15, 254), pad(254, 0, 254), 15, false, false, true},
		{256, pad(0, 0, 0), ln1, 0, false, false, false},
		{lang.SymbolError, pad(0, 0, 0), ln1, 0, false, false, false},
		{lang.SymbolErrorRepeat, pad(0, 0, 0), ln1, 0, false, false, false},
		{5, pad(255, 0, 1), ln1, 0, false, false, false},
		{5, pad(1, 16, 1), ln1, 0, false, false, false},
		{5, pad(1, 0, 255), ln1, 0, false, false, false},
		{5, pad(0, 0, 0), pad(255, 0, 255), 0, false, false, false},
		{5, pad(0, 0, 0), pad(2, 1, 0), 0, false, false, false},
		{5, pad(0, 0, 0), pad(1, 0, 255), 0, false, false, false},
		{5, pad(0, 0, 0), ln1, 16, false, false, false},
		{5, pad(0, 0, 0), ln1, 0, true, false, false},
		{5, pad(0, 0, 0), ln1, 0, false, true, false},
	}
	for i, b := range bounds {
		ar := newArena()
		h := ar.NewLeaf(l, b.sym, b.padding, b.size, b.look, 7, b.ext, false, false, b.miss)
		if h.isInline() != b.in {
			t.Fatalf("bound %d: inline=%v want %v", i, h.isInline(), b.in)
		}
		if !(ar.Symbol(h) == b.sym && ar.ParseState(h) == 7 && ar.LookaheadBytes(h) == b.look &&
			ar.Padding(h) == b.padding && ar.HasExternalTokens(h) == b.ext && ar.IsMissing(h) == b.miss) {
			t.Fatalf("bound %d field mismatch", i)
		}
		if b.in {
			if ar.Size(h) != (text.Length{Bytes: b.size.Bytes, Extent: text.Point{Row: 0, Column: b.size.Bytes}}) {
				t.Fatalf("bound %d inline size", i)
			}
		} else if !(ar.Size(h) == b.size && ar.rec(h).refCount == 1) {
			t.Fatalf("bound %d heap size/refCount", i)
		}
	}
	ar := newArena()
	eh := ar.NewError(l, 'x', text.LengthZero(), ln1, 0, 7)
	mh := ar.NewMissingLeaf(l, l.SymbolForName("identifier", true), 7, text.LengthZero(), 0)
	if !(!eh.isInline() && ar.FragileLeft(eh) && ar.FragileRight(eh) && ar.LookaheadChar(eh) == 'x') {
		t.Fatal("newError leaf")
	}
	if !(!mh.isInline() && ar.IsMissing(mh) && ar.ErrorCostOf(mh) == ErrorCostPerMissing+ErrorCostPerRecovery) {
		t.Fatal("newMissingLeaf")
	}
	// records across the 4096-record chunk boundary + free-list reuse
	ar2 := newArena()
	for i := 0; i < recChunkSize+4; i++ {
		idx, r := ar2.allocRecord()
		if idx != uint32(i) {
			t.Fatalf("allocRecord index=%d want %d", idx, i)
		}
		r.refCount, r.symbol, r.arm.visibleChildCount = 1, lang.Symbol(i%1000), uint32(i)
	}
	for i := 0; i < recChunkSize+4; i++ {
		r := ar2.rec(heapHandle(uint32(i)))
		if !(r.symbol == lang.Symbol(i%1000) && r.arm.visibleChildCount == uint32(i)) {
			t.Fatalf("record %d corrupted across chunk boundary", i)
		}
	}
	reusedBefore := ar2.counters.recordsReused
	ar2.freeRecord(5)
	idx, _ := ar2.allocRecord()
	if !(idx == 5 && ar2.counters.recordsReused == reusedBefore+1) {
		t.Fatal("record free-list reuse failed")
	}
	// child segments: contiguous in one chunk, large dedicated, class free lists
	ar3 := newArena()
	leaf := ar3.NewLeaf(l, l.SymbolForName("identifier", true), text.LengthZero(), ln1, 0, 1, false, false, false, false)
	bigKids := make([]Handle, segChunkSlots+1)
	for i := range bigKids {
		bigKids[i] = leaf
	}
	sym := l.SymbolForName("source_file", true)
	big := ar3.NewNode(l, sym, bigKids, 0)
	bigStart := ar3.rec(big).arm.childStart
	if !(bigStart&segLargeBit != 0 && len(ar3.Children(big)) == len(bigKids) &&
		ar3.Children(big)[0] == leaf && ar3.Children(big)[len(bigKids)-1] == leaf) {
		t.Fatal("large segment")
	}
	ar3.Release(big)
	segReused := ar3.counters.segmentsReused
	big2 := ar3.NewNode(l, sym, bigKids, 0)
	if !(ar3.rec(big2).arm.childStart == bigStart && ar3.counters.segmentsReused == segReused+1) {
		t.Fatal("large segment free-list reuse")
	}
	ar3.Release(big2)
	live := make([]Handle, 0, 600)
	for i := 0; i < 600; i++ {
		h := ar3.NewNode(l, sym, []Handle{leaf, leaf, leaf}, 0)
		off := (ar3.rec(h).arm.childStart) & (segChunkSlots - 1)
		if !(ar3.rec(h).arm.childStart&segLargeBit == 0 && off+4 <= segChunkSlots && len(ar3.Children(h)) == 3) {
			t.Fatalf("segment crosses chunk boundary off=%d", off)
		}
		live = append(live, h)
	}
	for _, h := range live {
		ar3.Release(h)
	}
	if ar3.recFree == 0 {
		t.Fatal("released records not on free list")
	}
}

// TestCOWAndArenaReuse ports the arena-level copy-on-write and free-list reuse
// checks: makeMut clones a shared record with a fresh child segment and
// retained children; freed records/segments are reused without aliasing live
// ones.
//
//nolint:gocognit,staticcheck // COW/free-list assertions kept as direct negated conjunction checks.
func TestCOWAndArenaReuse(t *testing.T) {
	l := loadGrammar(t)
	// Build a shared tree through a leased arena so makeMut sees refCount 2.
	rec := NewRecycler()
	tr := makeTestTree(t, l, rec)
	a := tr.Arena()
	root := tr.Root()
	oldStart := a.rec(root).arm.childStart
	oldKids := append([]Handle(nil), a.Children(root)...)
	before := map[Handle]uint32{}
	for _, c := range oldKids {
		if !c.isInline() {
			before[c] = a.rec(c).refCount
		}
	}
	a.Lock()
	a.Retain(root)
	cloned := a.MakeMut(root)
	if !(cloned != root && a.rec(cloned).arm.childStart != oldStart && a.rec(root).refCount == 1) {
		t.Fatal("makeMut clone/segment/refCount wrong")
	}
	newKids := a.Children(cloned)
	if len(newKids) != len(oldKids) {
		t.Fatal("clone child count")
	}
	for i := range oldKids {
		if newKids[i] != oldKids[i] {
			t.Fatalf("clone child %d changed", i)
		}
		if !oldKids[i].isInline() {
			if a.rec(oldKids[i]).refCount != before[oldKids[i]]+1 {
				t.Fatalf("clone did not retain child %d", i)
			}
		}
	}
	a.Release(cloned)
	for i := range oldKids {
		if !oldKids[i].isInline() {
			if a.rec(oldKids[i]).refCount != before[oldKids[i]] {
				t.Fatalf("clone release did not drop child %d", i)
			}
		}
	}
	a.Unlock()
	tr.Release()

	// freed records/segments reused without aliasing live ones
	a2 := newArena()
	ln1 := text.Length{Bytes: 1, Extent: text.Point{Row: 0, Column: 1}}
	idSym, rootSym := l.SymbolForName("identifier", true), l.SymbolForName("source_file", true)
	h1 := a2.NewLeaf(l, idSym, text.LengthZero(), ln1, 0, 1, false, false, false, false)
	h2 := a2.NewLeaf(l, l.SymbolForName("int_literal", true), text.LengthZero(), ln1, 0, 1, false, false, false, false)
	mk := func(child Handle) Handle { return a2.NewNode(l, rootSym, []Handle{child, child, child}, 0) }
	n1, n2 := mk(h1), mk(h1)
	s1, s2 := a2.rec(n1).arm.childStart, a2.rec(n2).arm.childStart
	if s1 == s2 {
		t.Fatal("live records share a child segment")
	}
	a2.Release(n1)
	segReused := a2.counters.segmentsReused
	n3 := mk(h2)
	if !(n3 != n2 && a2.rec(n3).arm.childStart == s1 && a2.counters.segmentsReused == segReused+1) {
		t.Fatal("freed record/segment not reused")
	}
	if !(a2.Children(n2)[0] == h1 && a2.Children(n3)[0] == h2) {
		t.Fatal("reused segment aliases live children")
	}
	a2.Release(n2)
	a2.Release(n3)
}
