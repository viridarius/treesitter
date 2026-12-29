package parse

import (
	"errors"
	"fmt"
	"math"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/text"
	"github.com/viridarius/treesitter/internal/tree"
)

// Work and node cap defaults (ADR-001 amendment §9.2): the operational
// safeguards are checked during every parse (fresh or incremental) and abort
// with a bounded error instead of allowing unbounded work or allocation on
// hostile input.
const (
	WorkCapBase    uint64 = 1_000_000
	WorkCapPerByte uint64 = 512
	NodeCapBase    uint64 = 65_536
	NodeCapPerByte uint64 = 64
)

// Bounded parse errors returned when a cap is exceeded or a parse entry
// re-enters a busy parser.
var (
	// ErrWorkLimit reports that a parse exceeded Limits.MaxWorkOps.
	ErrWorkLimit = errors.New("parse: work limit exceeded")
	// ErrNodeLimit reports that a parse exceeded Limits.MaxNodes.
	ErrNodeLimit = errors.New("parse: node limit exceeded")
	// ErrBusy reports a parse entry on a Parser already inside a parse call.
	ErrBusy = errors.New("parse: parser is busy")
)

// Limits are per-parse operational caps. A zero field selects the default
// safeguard formula for that field (1,000,000 + 512*N work operations and
// 65,536 + 64*N node constructions for N input bytes); a non-zero value is the
// exact cap. Counters are per parse call.
type Limits struct {
	MaxWorkOps uint64
	MaxNodes   uint64
}

// DefaultLimits returns the default caps for an input of inputBytes bytes:
//
//	work:  1,000,000 + 512 * input bytes parser operations
//	nodes: 65,536 + 64 * input bytes node constructions
func DefaultLimits(inputBytes int) Limits {
	return defaultLimitsFor(inputBytes)
}

func defaultLimitsFor(inputBytes int) Limits {
	return defaultLimitsForBytes(int64(inputBytes))
}

func defaultLimitsForBytes(inputBytes int64) Limits {
	n := inputBytes
	if n < 0 {
		n = 0
	}
	un := uint64(n)
	work := uint64(math.MaxUint64)
	if un <= (math.MaxUint64-WorkCapBase)/WorkCapPerByte {
		work = WorkCapBase + WorkCapPerByte*un
	}
	nodes := uint64(math.MaxUint64)
	if un <= (math.MaxUint64-NodeCapBase)/NodeCapPerByte {
		nodes = NodeCapBase + NodeCapPerByte*un
	}
	return Limits{MaxWorkOps: work, MaxNodes: nodes}
}

// limitsForInput merges the parser's configured limits with the per-field
// defaults derived from the input length n.
func (p *Parser) limitsForInput(n int64) Limits {
	lim := defaultLimitsForBytes(n)
	if p.limits != nil {
		if p.limits.MaxWorkOps != 0 {
			lim.MaxWorkOps = p.limits.MaxWorkOps
		}
		if p.limits.MaxNodes != 0 {
			lim.MaxNodes = p.limits.MaxNodes
		}
	}
	return lim
}

// parseAbort unwinds a parse immediately when a cap is reached, the context
// is canceled or the source failed; runParse recovers it and returns the
// wrapped error. This makes the caps exact (no further work or nodes are
// created after the limit is reached) and gives every failure the same cleanup
// path.
type parseAbort struct {
	err error
}

func (p *Parser) abortParse(err error) {
	panic(parseAbort{err: err})
}

// contextError wraps a done context's error so errors.Is reaches ctx.Err().
func contextError(err error) error {
	return fmt.Errorf("parse: context: %w", err)
}

// checkCtxAbort aborts the parse when the context is done.
func (p *Parser) checkCtxAbort() {
	if err := p.ctx.Err(); err != nil {
		p.abortParse(contextError(err))
	}
}

// chargeWork counts one parser operation (advance, lex, reduce, shift or
// stack version creation) against the work cap, observing context
// cancellation between parse steps.
func (p *Parser) chargeWork() {
	p.checkCtxAbort()
	p.workOps++
	if p.workOps > p.workLimit {
		p.abortParse(fmt.Errorf("%w: parser ops %d > limit %d", ErrWorkLimit, p.workOps, p.workLimit))
	}
}

// chargeNode reserves one node allocation against the node cap before
// allocating it.
func (p *Parser) chargeNode() {
	if p.nodesCreated >= p.nodeLimit {
		p.abortParse(fmt.Errorf("%w: nodes created %d >= limit %d", ErrNodeLimit, p.nodesCreated, p.nodeLimit))
	}
	p.nodesCreated++
}

func (p *Parser) newLeaf(
	language *lang.Language,
	symbol lang.Symbol,
	padding, size text.Length,
	lookaheadBytes uint32,
	parseState uint16,
	hasExternalTokens, dependsOnColumn, isKeyword, isMissing bool,
) tree.Handle {
	p.chargeNode()
	return p.arena.NewLeaf(language, symbol, padding, size, lookaheadBytes, parseState,
		hasExternalTokens, dependsOnColumn, isKeyword, isMissing)
}

func (p *Parser) newError(language *lang.Language, lookaheadChar int32, padding, size text.Length, bytesScanned uint32, parseState uint16) tree.Handle {
	p.chargeNode()
	return p.arena.NewError(language, lookaheadChar, padding, size, bytesScanned, parseState)
}

func (p *Parser) newMissingLeaf(language *lang.Language, symbol lang.Symbol, state uint16, padding text.Length, lookaheadBytes uint32) tree.Handle {
	p.chargeNode()
	return p.arena.NewMissingLeaf(language, symbol, state, padding, lookaheadBytes)
}

func (p *Parser) newNode(language *lang.Language, symbol lang.Symbol, children []tree.Handle, productionID uint16) tree.Handle {
	p.chargeNode()
	return p.arena.NewNode(language, symbol, children, productionID)
}

func (p *Parser) newErrorNode(language *lang.Language, children []tree.Handle, extra bool) tree.Handle {
	p.chargeNode()
	return p.arena.NewErrorNode(language, children, extra)
}

// makeMut counts a clone only when makeMut will actually allocate one
// (heap record refCount > 1); a sole-owner or inline mutation creates no node.
func (p *Parser) makeMut(h tree.Handle) tree.Handle {
	if h != 0 && !h.IsInline() && p.arena.RefCount(h) > 1 {
		p.chargeNode()
	}
	return p.arena.MakeMut(h)
}
