package parse

import (
	"testing"

	"github.com/viridarius/treesitter/internal/text"
	"github.com/viridarius/treesitter/internal/tree"
)

// TestStackNodePoolBound releases more than maxNodePoolSize distinct nodes
// through a real Stack and checks the pool bound and GC hygiene (I2, I3).
func TestStackNodePoolBound(t *testing.T) {
	s := newStack()
	const pushed = maxNodePoolSize + 10
	for i := 0; i < pushed; i++ {
		s.push(0, 0, false, 1)
	}
	if len(s.heads) != 1 {
		t.Fatalf("heads = %d, want 1", len(s.heads))
	}
	// clear releases the whole chain head -> ... -> base through the pool.
	s.clear()
	if len(s.nodePool) > maxNodePoolSize {
		t.Fatalf("nodePool size = %d, want <= %d", len(s.nodePool), maxNodePoolSize)
	}
	if len(s.nodePool) != maxNodePoolSize {
		t.Fatalf("nodePool size = %d, want %d after releasing %d nodes",
			len(s.nodePool), maxNodePoolSize, pushed)
	}
	for i, n := range s.nodePool {
		if n == nil {
			t.Fatalf("nodePool[%d] = nil", i)
		}
		if *n != (stackNode{}) {
			t.Fatalf("nodePool[%d] = %+v, want zeroed stackNode", i, *n)
		}
	}
}

// TestStackNodePoolReuse checks that released nodes come back from the pool by
// pointer identity and that steady push/clear cycles allocate no new nodes.
//
//nolint:gocognit // stack pool reuse assertions.
func TestStackNodePoolReuse(t *testing.T) {
	s := newStack()
	s.push(0, 0, false, 2)
	first := s.heads[0].node
	s.push(0, 0, false, 3)
	second := s.heads[0].node
	if first == second {
		t.Fatal("two pushes returned the same stack node")
	}
	s.clear()
	if len(s.nodePool) != 2 {
		t.Fatalf("nodePool size = %d, want 2", len(s.nodePool))
	}
	// LIFO: the chain releases head first, so the pool is [second, first] and
	// the next pop returns first.
	s.push(0, 0, false, 4)
	if s.heads[0].node != first {
		t.Fatalf("reused node = %p, want pooled node %p", s.heads[0].node, first)
	}
	if len(s.nodePool) != 1 {
		t.Fatalf("nodePool size after one reuse = %d, want 1", len(s.nodePool))
	}
	s.push(0, 0, false, 5)
	if s.heads[0].node != second {
		t.Fatalf("second reused node = %p, want pooled node %p", s.heads[0].node, second)
	}
	if len(s.nodePool) != 0 {
		t.Fatalf("nodePool size after two reuses = %d, want 0", len(s.nodePool))
	}

	// Steady state: each cycle releases exactly as many nodes as it pushes, so
	// every pushed node must be one of the nodes allocated during warmup.
	const depth = 4
	const cycles = 100
	s2 := newStack()
	for i := 0; i < depth; i++ {
		s2.push(0, 0, false, 1)
	}
	seen := make(map[*stackNode]struct{}, depth)
	for n := s2.heads[0].node; n != nil && n != s2.baseNode; n = n.links[0].node {
		seen[n] = struct{}{}
	}
	if len(seen) != depth {
		t.Fatalf("warmup created %d distinct nodes, want %d", len(seen), depth)
	}
	s2.clear()
	if len(s2.nodePool) != depth {
		t.Fatalf("nodePool size after warmup = %d, want %d", len(s2.nodePool), depth)
	}
	for c := 0; c < cycles; c++ {
		for i := 0; i < depth; i++ {
			s2.push(0, 0, false, 1)
			n := s2.heads[0].node
			if _, ok := seen[n]; !ok {
				t.Fatalf("cycle %d push %d returned new node %p instead of a pooled one", c, i, n)
			}
		}
		if len(s2.nodePool) != 0 {
			t.Fatalf("cycle %d: nodePool size after pushes = %d, want 0", c, len(s2.nodePool))
		}
		s2.clear()
		if len(s2.nodePool) != depth {
			t.Fatalf("cycle %d: nodePool size after clear = %d, want %d", c, len(s2.nodePool), depth)
		}
	}
	allocs := testing.AllocsPerRun(cycles, func() {
		for i := 0; i < depth; i++ {
			s2.push(0, 0, false, 1)
		}
		s2.clear()
	})
	if allocs != 0 {
		t.Fatalf("steady push/clear allocated %v objects per cycle, want 0", allocs)
	}
}

// TestStackNodeReleaseChain checks the release tail-loop over links[0], the
// shared-predecessor refcount path and the double-release panic.
//
//nolint:gocognit // stack release chain assertions.
func TestStackNodeReleaseChain(t *testing.T) {
	s := newStack()
	a := s.newStackNode(nil, 0, false, 1, nil)
	b := s.newStackNode(a, 0, false, 2, nil)
	c := s.newStackNode(b, 0, false, 3, nil)
	if len(s.nodePool) != 0 {
		t.Fatalf("nodePool size before release = %d, want 0", len(s.nodePool))
	}
	s.stackNodeRelease(c, nil)
	if a.refCount != 0 || b.refCount != 0 || c.refCount != 0 {
		t.Fatalf("refCounts after release: a=%d b=%d c=%d, want 0", a.refCount, b.refCount, c.refCount)
	}
	wantPool := []*stackNode{c, b, a}
	if len(s.nodePool) != len(wantPool) {
		t.Fatalf("nodePool size = %d, want %d", len(s.nodePool), len(wantPool))
	}
	for i, want := range wantPool {
		if s.nodePool[i] != want {
			t.Fatalf("nodePool[%d] = %p, want %p (release order c, b, a)", i, s.nodePool[i], want)
		}
		if *s.nodePool[i] != (stackNode{}) {
			t.Fatalf("nodePool[%d] = %+v, want zeroed stackNode", i, *s.nodePool[i])
		}
	}

	func() {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("double release did not panic")
			}
			msg, ok := r.(string)
			if !ok || msg != "parse: release of freed stack node" {
				t.Fatalf("double release panic = %v, want %q", r, "parse: release of freed stack node")
			}
		}()
		s.stackNodeRelease(a, nil)
	}()

	// Shared predecessor: refCount 2 survives one release and is pooled only
	// when its last reference drops.
	s2 := newStack()
	shared := s2.newStackNode(nil, 0, false, 1, nil)
	stackNodeRetain(shared) // two owners before the child link takes one
	child := s2.newStackNode(shared, 0, false, 2, nil)
	s2.stackNodeRelease(child, nil)
	if shared.refCount != 1 {
		t.Fatalf("shared predecessor refCount = %d, want 1 after one release", shared.refCount)
	}
	if len(s2.nodePool) != 1 || s2.nodePool[0] != child {
		t.Fatalf("nodePool = %v, want only the released child %p", s2.nodePool, child)
	}
	if *shared == (stackNode{}) {
		t.Fatal("shared predecessor was zeroed while still referenced")
	}
	s2.stackNodeRelease(shared, nil)
	if shared.refCount != 0 {
		t.Fatalf("shared predecessor refCount = %d, want 0 after last release", shared.refCount)
	}
	if len(s2.nodePool) != 2 || s2.nodePool[0] != child || s2.nodePool[1] != shared {
		t.Fatalf("nodePool = %v, want [%p %p]", s2.nodePool, child, shared)
	}
}

func stackTestHandlesEqual(got, want []tree.Handle) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// TestStackIterReserve checks popCount/popAll results and the goal-capacity
// reserve of the initial iterator's subtree slice (design decision 5).
func TestStackIterReserve(t *testing.T) {
	h1 := tree.PackInline(1, 1, 0, text.Length{}, 1, 0)
	h2 := tree.PackInline(2, 1, 0, text.Length{}, 1, 0)
	h3 := tree.PackInline(3, 1, 0, text.Length{}, 1, 0)
	want := []tree.Handle{h1, h2, h3}

	s := newStack()
	s.a = tree.NewArena()
	s.push(0, h1, false, 11)
	s.push(0, h2, false, 12)
	s.push(0, h3, false, 13)
	pop := s.popCount(0, 3)
	if len(pop) != 1 {
		t.Fatalf("popCount returned %d slices, want 1", len(pop))
	}
	if !stackTestHandlesEqual(pop[0].subtrees, want) {
		t.Fatalf("popCount subtrees = %v, want %v", pop[0].subtrees, want)
	}
	if cap(pop[0].subtrees) != 3 {
		t.Fatalf("popCount subtrees capacity = %d, want 3 (goal reserved)", cap(pop[0].subtrees))
	}
	if got := s.state(pop[0].version); got != 1 {
		t.Fatalf("popCount version state = %d, want base state 1", got)
	}
	if len(s.heads) != 2 {
		t.Fatalf("heads after popCount = %d, want 2", len(s.heads))
	}

	s2 := newStack()
	s2.a = tree.NewArena()
	s2.push(0, h1, false, 11)
	s2.push(0, h2, false, 12)
	s2.push(0, h3, false, 13)
	popAll := s2.popAll(0)
	if len(popAll) != 1 {
		t.Fatalf("popAll returned %d slices, want 1", len(popAll))
	}
	if !stackTestHandlesEqual(popAll[0].subtrees, want) {
		t.Fatalf("popAll subtrees = %v, want %v", popAll[0].subtrees, want)
	}
	if got := s2.state(popAll[0].version); got != 1 {
		t.Fatalf("popAll version state = %d, want base state 1", got)
	}
}
