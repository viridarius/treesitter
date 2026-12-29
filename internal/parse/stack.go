package parse

import (
	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/text"
	"github.com/viridarius/treesitter/internal/tree"
)

// Stack constants (stack.c:11-13, stack.h:15).
const (
	maxLinkCount     = 8
	maxNodePoolSize  = 50
	maxIteratorCount = 64
	noStackVersion   = ^uint32(0)
)

type stackLink struct {
	node      *stackNode
	subtree   tree.Handle // 0 is NULL_SUBTREE
	isPending bool
}

type stackNode struct {
	state             lang.State
	position          text.Length
	links             [maxLinkCount]stackLink
	linkCount         uint16
	refCount          uint32
	errorCost         uint32
	nodeCount         uint32
	dynamicPrecedence int32
}

type stackSummaryEntry struct {
	position text.Length
	depth    uint32
	state    lang.State
}

type stackStatus uint8

const (
	statusActive stackStatus = iota
	statusPaused
	statusHalted
)

type stackHead struct {
	node                 *stackNode
	summary              []stackSummaryEntry
	nodeCountAtLastError uint32
	lastExternalToken    tree.Handle
	lookaheadWhenPaused  tree.Handle
	status               stackStatus
}

type stackSlice struct {
	subtrees []tree.Handle
	version  uint32
}

type stackIterator struct {
	node         *stackNode
	subtrees     []tree.Handle
	subtreeCount uint32
	isPending    bool
}

// Stack is the GLR parse stack (stack.c): versions, stack nodes, reusable
// slices and the bounded node pool. It is internal to parse and exposed only
// for package tests.
type Stack struct {
	heads     []stackHead
	slices    []stackSlice
	iterators []stackIterator
	nodePool  []*stackNode
	baseNode  *stackNode
	a         *tree.Arena // arena of the current parse call (set by the parser)

	// onVersion is called whenever a stack version is created (addVersion /
	// copyVersion), feeding the work cap. maxVersions tracks the
	// largest simultaneous version count observed by this stack.
	onVersion   func()
	maxVersions uint32
}

func (s *Stack) newStackNode(previous *stackNode, subtree tree.Handle, isPending bool, state lang.State, a *tree.Arena) *stackNode {
	var n *stackNode
	if len(s.nodePool) > 0 {
		last := len(s.nodePool) - 1
		n = s.nodePool[last]
		s.nodePool[last] = nil
		s.nodePool = s.nodePool[:last]
	} else {
		n = &stackNode{}
	}
	// Overwrite the whole node on reuse, as C's compound literal does
	// (stack.c:147-152), so no stale field or link survives.
	*n = stackNode{refCount: 1, state: state}
	if previous != nil {
		n.linkCount = 1
		n.links[0] = stackLink{node: previous, subtree: subtree, isPending: isPending}
		n.position = previous.position
		n.errorCost = previous.errorCost
		n.dynamicPrecedence = previous.dynamicPrecedence
		n.nodeCount = previous.nodeCount
		if subtree != 0 {
			n.errorCost += a.ErrorCostOf(subtree)
			n.position = text.LengthAdd(n.position, a.TotalSize(subtree))
			n.nodeCount += a.StackSubtreeNodeCount(subtree)
			n.dynamicPrecedence += a.DynamicPrecedence(subtree)
		}
	}
	return n
}

func stackNodeRetain(n *stackNode) {
	if n != nil {
		n.refCount++
	}
}

// stackNodeRelease mirrors stack_node_release (stack.c:90-122): tail loop over
// links[0], recursion over links[i>0], and freed nodes go to the bounded pool
// zeroed (design decision 3).
//
//nolint:gocognit // ported M6 stack node release: tail-loop/recursion release kept identical.
func (s *Stack) stackNodeRelease(self *stackNode, a *tree.Arena) {
	if self == nil {
		return
	}
	for n := self; ; {
		if n.refCount == 0 {
			panic("parse: release of freed stack node")
		}
		n.refCount--
		if n.refCount > 0 {
			return
		}
		var firstPredecessor *stackNode
		if n.linkCount > 0 {
			for i := int(n.linkCount) - 1; i > 0; i-- {
				l := n.links[i]
				if l.subtree != 0 {
					a.Release(l.subtree)
				}
				s.stackNodeRelease(l.node, a)
			}
			l0 := n.links[0]
			if l0.subtree != 0 {
				a.Release(l0.subtree)
			}
			firstPredecessor = l0.node
		}
		*n = stackNode{}
		if len(s.nodePool) < maxNodePoolSize {
			s.nodePool = append(s.nodePool, n)
		}
		if firstPredecessor == nil {
			return
		}
		n = firstPredecessor
	}
}

//nolint:gocognit,gocyclo,cyclop,nestif // ported M6 stack node add-link: equivalence/merge rules kept identical.
func stackNodeAddLink(a *tree.Arena, self *stackNode, link stackLink) {
	if link.node == self {
		return
	}
	for i := 0; i < int(self.linkCount); i++ {
		existing := &self.links[i]
		if tree.SubtreeIsEquivalent(a, existing.subtree, a, link.subtree) {
			if existing.node == link.node {
				if a.DynamicPrecedence(link.subtree) > a.DynamicPrecedence(existing.subtree) {
					a.Retain(link.subtree)
					a.Release(existing.subtree)
					existing.subtree = link.subtree
					self.dynamicPrecedence = link.node.dynamicPrecedence + a.DynamicPrecedence(link.subtree)
				}
				return
			}
			// External scanner state is always empty for the Go grammar, so
			// the scanner-state guard of stack.c:250-258 always holds.
			if existing.node.state == link.node.state &&
				existing.node.position.Bytes == link.node.position.Bytes &&
				existing.node.errorCost == link.node.errorCost {
				for j := 0; j < int(link.node.linkCount); j++ {
					stackNodeAddLink(a, existing.node, link.node.links[j])
				}
				dp := link.node.dynamicPrecedence
				if link.subtree != 0 {
					dp += a.DynamicPrecedence(link.subtree)
				}
				if dp > self.dynamicPrecedence {
					self.dynamicPrecedence = dp
				}
				return
			}
		}
	}
	if int(self.linkCount) == maxLinkCount {
		return
	}
	stackNodeRetain(link.node)
	self.links[self.linkCount] = link
	self.linkCount++
	nodeCount := link.node.nodeCount
	dp := link.node.dynamicPrecedence
	if link.subtree != 0 {
		a.Retain(link.subtree)
		nodeCount += a.StackSubtreeNodeCount(link.subtree)
		dp += a.DynamicPrecedence(link.subtree)
	}
	if nodeCount > self.nodeCount {
		self.nodeCount = nodeCount
	}
	if dp > self.dynamicPrecedence {
		self.dynamicPrecedence = dp
	}
}

func (s *Stack) stackHeadDelete(self *stackHead, a *tree.Arena) {
	if self.node != nil {
		if self.lastExternalToken != 0 {
			a.Release(self.lastExternalToken)
		}
		if self.lookaheadWhenPaused != 0 {
			a.Release(self.lookaheadWhenPaused)
		}
		self.summary = nil
		s.stackNodeRelease(self.node, a)
	}
}

func newStack() *Stack {
	s := &Stack{}
	s.baseNode = s.newStackNode(nil, 0, false, 1, nil)
	s.clear()
	s.maxVersions = 1
	return s
}

func (s *Stack) versionCreated() {
	if s.onVersion != nil {
		s.onVersion()
	}
	if n := uint32(len(s.heads) + 1); n > s.maxVersions { //nolint:gosec // stack version count is bounded by maxVersionCount.
		s.maxVersions = n
	}
}

func (s *Stack) addVersion(originalVersion uint32, nd *stackNode) uint32 {
	orig := s.heads[originalVersion]
	head := stackHead{
		node:                 nd,
		nodeCountAtLastError: orig.nodeCountAtLastError,
		lastExternalToken:    orig.lastExternalToken,
		status:               statusActive,
	}
	s.versionCreated()
	s.heads = append(s.heads, head)
	stackNodeRetain(nd)
	if head.lastExternalToken != 0 {
		s.a.Retain(head.lastExternalToken)
	}
	return uint32(len(s.heads) - 1) //nolint:gosec // stack version count is bounded by maxVersionCount.
}

func (s *Stack) addSlice(originalVersion uint32, nd *stackNode, subtrees []tree.Handle) {
	for i := len(s.slices) - 1; i >= 0; i-- {
		version := s.slices[i].version
		if s.heads[version].node == nd {
			ns := stackSlice{subtrees: subtrees, version: version}
			s.slices = append(s.slices, stackSlice{})
			copy(s.slices[i+2:], s.slices[i+1:])
			s.slices[i+1] = ns
			return
		}
	}
	version := s.addVersion(originalVersion, nd)
	s.slices = append(s.slices, stackSlice{subtrees: subtrees, version: version})
}

func copySubtreeSlice(a *tree.Arena, src []tree.Handle) []tree.Handle {
	if len(src) == 0 {
		return nil
	}
	dst := make([]tree.Handle, len(src))
	copy(dst, src)
	for _, n := range dst {
		a.Retain(n)
	}
	return dst
}

func deleteSubtreeSlice(a *tree.Arena, sl []tree.Handle) {
	for _, n := range sl {
		a.Release(n)
	}
}

func reverseNodes(sl []tree.Handle) {
	for i, j := 0, len(sl)-1; i < j; i, j = i+1, j-1 {
		sl[i], sl[j] = sl[j], sl[i]
	}
}

const (
	actionNone = 0
	actionStop = 1
	actionPop  = 2
)

type sliceCallback func(iter *stackIterator) int

// iter mirrors stack__iter (stack.c:350-445).
//
//nolint:gocognit,gocyclo,cyclop,nestif // ported M6 stack iterator: spike-verified traversal kept identical.
func (s *Stack) iter(version uint32, callback sliceCallback, goalSubtreeCount int32) []stackSlice {
	s.slices = s.slices[:0]
	s.iterators = s.iterators[:0]

	head := &s.heads[version]
	includeSubtrees := goalSubtreeCount >= 0
	var initialSubtrees []tree.Handle
	if includeSubtrees {
		// Reserve to the goal capacity, as array_reserve does (stack.c:371).
		initialSubtrees = make([]tree.Handle, 0, goalSubtreeCount)
	}
	s.iterators = append(s.iterators, stackIterator{
		node:      head.node,
		subtrees:  initialSubtrees,
		isPending: true,
	})

	for len(s.iterators) > 0 {
		size := len(s.iterators)
		for i := 0; i < size; i++ {
			nd := s.iterators[i].node
			action := callback(&s.iterators[i])
			shouldPop := action&actionPop != 0
			shouldStop := action&actionStop != 0 || int(nd.linkCount) == 0

			if shouldPop {
				subtrees := s.iterators[i].subtrees
				if !shouldStop {
					subtrees = copySubtreeSlice(s.a, subtrees)
				}
				reverseNodes(subtrees)
				s.addSlice(version, nd, subtrees)
			}

			if shouldStop {
				if !shouldPop {
					deleteSubtreeSlice(s.a, s.iterators[i].subtrees)
				}
				copy(s.iterators[i:], s.iterators[i+1:])
				s.iterators = s.iterators[:len(s.iterators)-1]
				i--
				size--
				continue
			}

			linkCount := int(nd.linkCount)
			for j := 1; j <= linkCount; j++ {
				var link stackLink
				var nextIdx int
				if j == linkCount {
					link = nd.links[0]
					nextIdx = i
				} else {
					if len(s.iterators) >= maxIteratorCount {
						continue
					}
					link = nd.links[j]
					cur := s.iterators[i]
					s.iterators = append(s.iterators, cur)
					nextIdx = len(s.iterators) - 1
					s.iterators[nextIdx].subtrees = copySubtreeSlice(s.a, s.iterators[nextIdx].subtrees)
				}
				s.iterators[nextIdx].node = link.node
				if link.subtree != 0 {
					if includeSubtrees {
						s.iterators[nextIdx].subtrees = append(s.iterators[nextIdx].subtrees, link.subtree)
						s.a.Retain(link.subtree)
					}
					if !s.a.Extra(link.subtree) {
						s.iterators[nextIdx].subtreeCount++
						if !link.isPending {
							s.iterators[nextIdx].isPending = false
						}
					}
				} else {
					s.iterators[nextIdx].subtreeCount++
					s.iterators[nextIdx].isPending = false
				}
			}
		}
	}
	return s.slices
}

func (s *Stack) versionCount() uint32 {
	return uint32(len(s.heads)) //nolint:gosec // stack version count is bounded by maxVersionCount.
}

func (s *Stack) haltedVersionCount() uint32 {
	var count uint32
	for i := range s.heads {
		if s.heads[i].status == statusHalted {
			count++
		}
	}
	return count
}

func (s *Stack) state(version uint32) lang.State { return s.heads[version].node.state }
func (s *Stack) position(version uint32) text.Length {
	return s.heads[version].node.position
}

//nolint:unused // ported M6 external-scanner accessor retained for S4b.
func (s *Stack) lastExternalToken(version uint32) tree.Handle {
	return s.heads[version].lastExternalToken
}

func (s *Stack) errorCost(version uint32) uint32 {
	head := &s.heads[version]
	result := head.node.errorCost
	if head.status == statusPaused ||
		(head.node.state == tree.ErrorState && int(head.node.linkCount) > 0 && head.node.links[0].subtree == 0) {
		result += tree.ErrorCostPerRecovery
	}
	return result
}

func (s *Stack) nodeCountSinceError(version uint32) uint32 {
	head := &s.heads[version]
	if head.node.nodeCount < head.nodeCountAtLastError {
		head.nodeCountAtLastError = head.node.nodeCount
	}
	return head.node.nodeCount - head.nodeCountAtLastError
}

// push transfers ownership of subtree to the stack.
func (s *Stack) push(version uint32, subtree tree.Handle, pending bool, state lang.State) {
	head := &s.heads[version]
	newNode := s.newStackNode(head.node, subtree, pending, state, s.a)
	if subtree == 0 {
		head.nodeCountAtLastError = newNode.nodeCount
	}
	head.node = newNode
}

func (s *Stack) popCount(version, count uint32) []stackSlice {
	cb := func(iter *stackIterator) int {
		if iter.subtreeCount == count {
			return actionPop | actionStop
		}
		return actionNone
	}
	return s.iter(version, cb, int32(count)) //nolint:gosec // ported M6: count is bounded by the stack depth.
}

func (s *Stack) popPending(version uint32) []stackSlice {
	cb := func(iter *stackIterator) int {
		if iter.subtreeCount >= 1 {
			if iter.isPending {
				return actionPop | actionStop
			}
			return actionStop
		}
		return actionNone
	}
	pop := s.iter(version, cb, 0)
	if len(pop) > 0 {
		s.renumberVersion(pop[0].version, version)
		pop[0].version = version
	}
	return pop
}

func (s *Stack) popError(version uint32) []tree.Handle {
	nd := s.heads[version].node
	for i := 0; i < int(nd.linkCount); i++ {
		if nd.links[i].subtree == 0 || !s.a.IsError(nd.links[i].subtree) {
			continue
		}
		foundError := false
		cb := func(iter *stackIterator) int {
			if len(iter.subtrees) > 0 {
				if !foundError && s.a.IsError(iter.subtrees[0]) {
					foundError = true
					return actionPop | actionStop
				}
				return actionStop
			}
			return actionNone
		}
		pop := s.iter(version, cb, 1)
		if len(pop) > 0 {
			if len(pop) != 1 {
				panic("parse: popError expected one slice")
			}
			s.renumberVersion(pop[0].version, version)
			return pop[0].subtrees
		}
		break
	}
	return nil
}

func (s *Stack) popAll(version uint32) []stackSlice {
	cb := func(iter *stackIterator) int {
		if iter.node.numLinks() == 0 {
			return actionPop
		}
		return actionNone
	}
	return s.iter(version, cb, 0)
}

func (n *stackNode) numLinks() int { return int(n.linkCount) }

func (s *Stack) recordSummary(version, maxDepth uint32) {
	var summary []stackSummaryEntry
	cb := func(iter *stackIterator) int {
		state := iter.node.state
		depth := iter.subtreeCount
		if depth > maxDepth {
			return actionStop
		}
		for i := len(summary) - 1; i >= 0; i-- {
			entry := summary[i]
			if entry.depth < depth {
				break
			}
			if entry.depth == depth && entry.state == state {
				return actionNone
			}
		}
		summary = append(summary, stackSummaryEntry{
			position: iter.node.position,
			depth:    depth,
			state:    state,
		})
		return actionNone
	}
	s.iter(version, cb, -1)
	s.heads[version].summary = summary
}

func (s *Stack) getSummary(version uint32) []stackSummaryEntry {
	return s.heads[version].summary
}

func (s *Stack) dynamicPrecedence(version uint32) int32 {
	return s.heads[version].node.dynamicPrecedence
}

//nolint:unused,nestif // ported M6 recovery helper retained for S4b; nested link scan matches C.
func (s *Stack) hasAdvancedSinceError(version uint32) bool {
	head := &s.heads[version]
	nd := head.node
	if nd.errorCost == 0 {
		return true
	}
	for nd != nil {
		if int(nd.linkCount) > 0 {
			sub := nd.links[0].subtree
			if sub != 0 {
				if s.a.TotalBytes(sub) > 0 {
					return true
				}
				if nd.nodeCount > head.nodeCountAtLastError && s.a.ErrorCostOf(sub) == 0 {
					nd = nd.links[0].node
					continue
				}
			}
		}
		break
	}
	return false
}

func (s *Stack) removeVersion(version uint32) {
	s.stackHeadDelete(&s.heads[version], s.a)
	copy(s.heads[version:], s.heads[version+1:])
	s.heads = s.heads[:len(s.heads)-1]
}

func (s *Stack) renumberVersion(v1, v2 uint32) {
	if v1 == v2 {
		return
	}
	if v2 >= v1 || int(v1) >= len(s.heads) {
		panic("parse: renumberVersion bad indices")
	}
	source := s.heads[v1]
	target := &s.heads[v2]
	if target.summary != nil && source.summary == nil {
		source.summary = target.summary
	}
	s.stackHeadDelete(target, s.a)
	*target = source
	copy(s.heads[v1:], s.heads[v1+1:])
	s.heads = s.heads[:len(s.heads)-1]
}

func (s *Stack) swapVersions(v1, v2 uint32) {
	s.heads[v1], s.heads[v2] = s.heads[v2], s.heads[v1]
}

func (s *Stack) copyVersion(version uint32) uint32 {
	head := s.heads[version]
	s.versionCreated()
	s.heads = append(s.heads, head)
	stackNodeRetain(head.node)
	if head.lastExternalToken != 0 {
		s.a.Retain(head.lastExternalToken)
	}
	s.heads[len(s.heads)-1].summary = nil
	return uint32(len(s.heads) - 1) //nolint:gosec // stack version count is bounded by maxVersionCount.
}

func (s *Stack) merge(version1, version2 uint32) bool {
	if !s.canMerge(version1, version2) {
		return false
	}
	n1 := s.heads[version1].node
	n2 := s.heads[version2].node
	for i := 0; i < int(n2.linkCount); i++ {
		stackNodeAddLink(s.a, n1, n2.links[i])
	}
	if n1.state == tree.ErrorState {
		s.heads[version1].nodeCountAtLastError = n1.nodeCount
	}
	s.removeVersion(version2)
	return true
}

func (s *Stack) canMerge(version1, version2 uint32) bool {
	h1 := &s.heads[version1]
	h2 := &s.heads[version2]
	return h1.status == statusActive &&
		h2.status == statusActive &&
		h1.node.state == h2.node.state &&
		h1.node.position.Bytes == h2.node.position.Bytes &&
		h1.node.errorCost == h2.node.errorCost &&
		tree.SubtreeIsEquivalent(s.a, h1.lastExternalToken, s.a, h2.lastExternalToken)
}

func (s *Stack) halt(version uint32) { s.heads[version].status = statusHalted }

func (s *Stack) pause(version uint32, lookahead tree.Handle) {
	head := &s.heads[version]
	head.status = statusPaused
	head.lookaheadWhenPaused = lookahead
	head.nodeCountAtLastError = head.node.nodeCount
}

func (s *Stack) isActive(version uint32) bool { return s.heads[version].status == statusActive }
func (s *Stack) isHalted(version uint32) bool { return s.heads[version].status == statusHalted }
func (s *Stack) isPaused(version uint32) bool { return s.heads[version].status == statusPaused }

func (s *Stack) resume(version uint32) tree.Handle {
	head := &s.heads[version]
	if head.status != statusPaused {
		panic("parse: resume of non-paused version")
	}
	result := head.lookaheadWhenPaused
	head.status = statusActive
	head.lookaheadWhenPaused = 0
	return result
}

func (s *Stack) clear() {
	stackNodeRetain(s.baseNode)
	for i := range s.heads {
		s.stackHeadDelete(&s.heads[i], s.a)
	}
	s.heads = s.heads[:0]
	s.heads = append(s.heads, stackHead{
		node:   s.baseNode,
		status: statusActive,
	})
	s.slices = s.slices[:0]
	s.iterators = s.iterators[:0]
}
