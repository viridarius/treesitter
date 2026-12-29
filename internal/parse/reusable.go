package parse

import (
	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/tree"
)

// ParseStats counts incremental-reuse events of one parse call. It is
// diagnostic evidence only and does not affect the parse result.
//
//nolint:revive // ParseStats name is the S2B internal diagnostic API used by tests and the report.
type ParseStats struct {
	ReusedNodes         int
	BreakdownTopOfStack int
	BreakdownLookahead  int
	LexedTokens         int
	CachedTokenHits     int

	// Cap counters.
	WorkOps          uint64
	NodesCreated     uint64
	WorkLimit        uint64
	NodeLimit        uint64
	MaxStackVersions uint32
}

// reusableEntry mirrors StackEntry in reusable_node.h.
type reusableEntry struct {
	tree       tree.Handle
	childIndex uint32
	byteOffset uint32
}

// reusableNode mirrors ReusableNode (reusable_node.h): a depth-first cursor
// over the old tree's subtrees, held as arena handles because the parser
// retains the old tree root for the whole parse call (C parser_reset releases it).
type reusableNode struct {
	a                 *tree.Arena
	stack             []reusableEntry
	lastExternalToken tree.Handle
}

func (r *reusableNode) clear() {
	r.stack = r.stack[:0]
	r.lastExternalToken = 0
}

func (r *reusableNode) tree() tree.Handle {
	if len(r.stack) == 0 {
		return 0
	}
	return r.stack[len(r.stack)-1].tree
}

func (r *reusableNode) byteOffset() uint32 {
	if len(r.stack) == 0 {
		return ^uint32(0)
	}
	return r.stack[len(r.stack)-1].byteOffset
}

// advance mirrors reusable_node_advance (reusable_node.h:39-60).
func (r *reusableNode) advance() {
	if len(r.stack) == 0 {
		return
	}
	lastEntry := r.stack[len(r.stack)-1]
	byteOffset := lastEntry.byteOffset + r.a.TotalBytes(lastEntry.tree)
	// C: if (ts_subtree_has_external_tokens(last_entry.tree)) self->last_external_token =
	// ts_subtree_last_external_token(last_entry.tree). The Go grammar has no
	// external tokens, so the flag is always false.

	var tr tree.Handle
	var nextIndex uint32
	for {
		poppedEntry := r.stack[len(r.stack)-1]
		r.stack = r.stack[:len(r.stack)-1]
		nextIndex = poppedEntry.childIndex + 1
		if len(r.stack) == 0 {
			return
		}
		tr = r.stack[len(r.stack)-1].tree
		if r.a.ChildCount(tr) > nextIndex {
			break
		}
	}
	r.stack = append(r.stack, reusableEntry{
		tree:       r.a.Children(tr)[nextIndex],
		childIndex: nextIndex,
		byteOffset: byteOffset,
	})
}

// descend mirrors reusable_node_descend (reusable_node.h:62-74).
func (r *reusableNode) descend() bool {
	if len(r.stack) == 0 {
		return false
	}
	lastEntry := r.stack[len(r.stack)-1]
	if r.a.ChildCount(lastEntry.tree) > 0 {
		r.stack = append(r.stack, reusableEntry{
			tree:       r.a.Children(lastEntry.tree)[0],
			childIndex: 0,
			byteOffset: lastEntry.byteOffset,
		})
		return true
	}
	return false
}

// advancePastLeaf mirrors reusable_node_advance_past_leaf.
func (r *reusableNode) advancePastLeaf() {
	for r.descend() {
	}
	r.advance()
}

// reset mirrors reusable_node_reset. The root is never reused: it has a
// non-standard internal structure after accept (EOF and extra children), so
// the cursor starts at the first child or stays empty.
func (r *reusableNode) reset(a *tree.Arena, root tree.Handle) {
	r.clear()
	r.a = a
	if root == 0 {
		return
	}
	r.stack = append(r.stack, reusableEntry{
		tree:       root,
		childIndex: 0,
		byteOffset: 0,
	})
	if !r.descend() {
		r.clear()
	}
}

// isEmptyNode mirrors ts_parser__is_empty_node (parser.c:178-182): a leaf
// whose symbol is a non-terminal (not a token), i.e. a rule that matches
// nothing (only rule with eof() at end of input). Only the empty token itself
// is derived again where it appears.
func (p *Parser) isEmptyNode(tr tree.Handle) bool {
	a := p.arena
	if a.ChildCount(tr) > 0 {
		return false
	}
	sym := uint32(a.Symbol(tr))
	return sym >= p.language.TokenCount && sym < p.language.SymbolCount
}

// breakdownTopOfStack mirrors ts_parser__breakdown_top_of_stack
// (parser.c:184-233): pop the pending composite reused subtree(s) from the
// stack and push their children one level down, updating the state along the
// way, repeating while a pushed child is itself composite (pending).
//
//nolint:gocognit // ported M6 reusable breakdown (parser.c): spike-verified logic kept identical.
func (p *Parser) breakdownTopOfStack(version uint32) bool {
	a := p.arena
	didBreakDown := false
	pending := false

	for {
		pop := p.stack.popPending(version)
		if len(pop) == 0 {
			break
		}
		didBreakDown = true
		pending = false
		for i := range pop {
			slice := &pop[i]
			state := p.stack.state(slice.version)
			parent := slice.subtrees[0]

			kids := a.Children(parent)
			for j := 0; j < len(kids); j++ {
				child := kids[j]
				// An empty node is at the end of input, and so is everything
				// after it. Pushed, it would end the breakdown before the
				// child that the next token may continue.
				if p.isEmptyNode(child) {
					break
				}
				pending = a.ChildCount(child) > 0

				if a.IsError(child) {
					state = tree.ErrorState
				} else if !a.Extra(child) {
					state = p.language.NextState(state, a.Symbol(child))
				}

				a.Retain(child)
				p.stack.push(slice.version, child, pending, state)
			}

			for j := 1; j < len(slice.subtrees); j++ {
				p.stack.push(slice.version, slice.subtrees[j], false, state)
			}

			a.Release(parent)
		}
		if !pending {
			break
		}
	}
	if didBreakDown {
		p.stats.BreakdownTopOfStack++
	}
	return didBreakDown
}

// breakdownLookahead mirrors ts_parser__breakdown_lookahead (parser.c:235-255):
// descend the reusable-node cursor through a reused composite lookahead until
// reaching a subtree whose parse state matches state (or a leaf), replacing
// *lookahead with that subtree.
func (p *Parser) breakdownLookahead(lookahead *tree.Handle, state lang.State) {
	a := p.arena
	didDescend := false
	tr := p.reusable.tree()
	for tr != 0 && a.ChildCount(tr) > 0 && a.ParseState(tr) != uint16(state) {
		p.reusable.descend()
		tr = p.reusable.tree()
		didDescend = true
	}
	if didDescend {
		a.Release(*lookahead)
		*lookahead = tr
		a.Retain(tr)
		p.stats.BreakdownLookahead++
	}
}

// reuseNode mirrors ts_parser__reuse_node (parser.c:774-879): walk the old
// tree's reusable-node cursor at the current byte position and return a
// subtree that may be reused in state, or nil. External scanner state
// equality and included-range differences are constants for the S2 slice
// (no external tokens, one unchanging default included range).
//
//nolint:gocognit,gocyclo,cyclop // ported M6 reusable node cursor (parser.c): spike-verified logic kept identical.
func (p *Parser) reuseNode(
	version uint32,
	state *lang.State,
	position uint32,
	tableEntry *lang.TableEntry,
) tree.Handle {
	a := p.arena
	for {
		result := p.reusable.tree()
		if result == 0 {
			break
		}
		byteOffset := p.reusable.byteOffset()
		endByteOffset := byteOffset + a.TotalBytes(result)

		// Do not reuse an EOF node if the included ranges array has changes
		// later on in the file (C sets end_byte_offset = UINT32_MAX).
		if a.IsEOF(result) {
			endByteOffset = ^uint32(0)
		}

		if byteOffset > position {
			break
		}

		if byteOffset < position {
			if endByteOffset <= position || !p.reusable.descend() {
				p.reusable.advance()
			}
			continue
		}

		var reason string
		switch {
		case a.HasChanges(result):
			reason = "has_changes"
		case a.IsError(result):
			reason = "is_error"
		case a.IsMissing(result):
			reason = "is_missing"
		case a.IsFragile(result):
			reason = "is_fragile"
		}

		if reason != "" {
			if !p.reusable.descend() {
				p.reusable.advance()
				p.breakdownTopOfStack(version)
				*state = p.stack.state(version)
			} else if a.Extra(result) {
				// Inside a non-terminal extra, a breakdown can't reach a
				// reused node before the extra, so break that node down now:
				// where it ends depended on the token after the extra.
				p.breakdownTopOfStack(version)
				*state = p.stack.state(version)
			}
			continue
		}

		leafSymbol := a.FirstLeafSymbol(result)

		// A node that matches nothing has no first token, only itself, and so
		// does a node that starts with one. Only a rule with eof() matches
		// nothing, at the end of input, where the parser derives it again.
		if uint32(leafSymbol) >= p.language.TokenCount &&
			uint32(leafSymbol) < p.language.SymbolCount {
			p.reusable.advance()
			continue
		}

		*tableEntry = p.language.TableEntry(*state, leafSymbol)
		if !p.canReuseFirstLeaf(*state, result, *tableEntry) {
			if a.Extra(result) {
				// A fresh parse lexes this extra before reducing a reused node
				// before it, and lexing it in this later state can give a
				// different token. Inside a non-terminal extra, a breakdown
				// couldn't reach that node either. Break it down now.
				p.breakdownTopOfStack(version)
				*state = p.stack.state(version)
			}
			p.reusable.advancePastLeaf()
			break
		}

		a.Retain(result)
		p.stats.ReusedNodes++
		return result
	}
	return 0
}
