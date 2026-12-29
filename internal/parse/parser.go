// Package parse is the runtime's GLR parser engine: a port of the upstream C
// runtime's lib/src/{parser.c,stack.c,subtree.c,tree.c,reusable_node.h} at
// v0.27.3 for the S2 slice (Go grammar ABI 15, no external scanner, default
// included range). It owns the parse session, the GLR stack and its pool
// proofs, incremental node reuse, the lexer driver, error recovery, the
// work/node caps, the reentrancy guard and the host-callback unlock protocol;
// subtree storage and snapshots live in internal/tree.
package parse

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/lex"
	"github.com/viridarius/treesitter/internal/text"
	"github.com/viridarius/treesitter/internal/tree"
)

// Parser limits (parser.c:77-81).
const (
	maxVersionCount         = 6
	maxVersionCountOverflow = 4
	maxSummaryDepth         = 16
	maxCostDifference       = 18 * tree.ErrorCostPerSkipTree
)

// DiagStats is the non-gate diagnostic counter set of internal/tree.
type DiagStats = tree.DiagStats

type tokenCache struct {
	token     tree.Handle
	byteIndex uint32
}

type reduceAction struct {
	count             uint32
	symbol            lang.Symbol
	dynamicPrecedence int32
	productionID      uint16
}

type errorStatus struct {
	cost              uint32
	nodeCount         uint32
	dynamicPrecedence int32
	isInError         bool
}

const (
	cmpTakeLeft uint8 = iota
	cmpPreferLeft
	cmpNone
	cmpPreferRight
	cmpTakeRight
)

// TokenInfo describes one token produced or skipped by ts_parser__lex. It is
// recorded only when a trace callback is installed (lexer self-checks).
type TokenInfo struct {
	ParseState     lang.State
	StartByte      uint32
	TokenStartByte uint32
	TokenEndByte   uint32
	PaddingBytes   uint32
	SizeBytes      uint32
	LookaheadBytes uint32
	Symbol         lang.Symbol
	SkippedError   bool
	Keyword        bool
}

// Parser is a reusable parser state: it owns the bounded idle arena cache
// (the per-parser recycler), the parse stack and the lexer buffers, all reset
// and reused across calls. A Parser executes at most one parse call at a time
// (a re-entrant or concurrent entry returns ErrBusy without touching state)
// and is not safe for concurrent use by two calls. Distinct Parsers may run
// concurrently (an incremental parse on another parser's old tree is
// serialized by the old arena's writer mutex).
type Parser struct {
	language *lang.Language
	limits   *Limits // configured caps; nil or zero fields select the defaults
	ctx      context.Context
	busy     atomic.Bool
	lexer    *lex.Lexer
	stack    *Stack
	rec      *tree.Recycler // this parser's bounded idle arena cache
	arena    *tree.Arena    // arena of the current parse call (writer mutex held)

	// Work and node caps: parser operations (advance/lex/reduce/shift/version
	// creation) and node allocations. chargeWork/chargeNode abort with a
	// bounded error when a cap is exceeded.
	workOps      uint64
	workLimit    uint64
	nodesCreated uint64
	nodeLimit    uint64

	finishedTree    tree.Handle
	trailingExtras  []tree.Handle
	trailingExtras2 []tree.Handle
	treeStack       []tree.Handle
	tokenCache      tokenCache
	acceptCount     uint32
	hasError        bool
	reduceActions   []reduceAction

	// Incremental state: the retained old tree root (C parser.old_tree) and
	// the depth-first reuse cursor into it. Both are cleared by finish()
	// mirroring ts_parser_reset.
	oldTree  tree.Handle
	reusable reusableNode
	stats    ParseStats
	diag     DiagStats // non-gate diagnostics aggregated across this parser's parses

	trace func(TokenInfo)
}

// New returns a reusable parser bound to language whose per-call caps come
// from limits. The language must be non-nil and loaded: the public facade
// validates nil, zero and unloaded languages before calling New. A nil limits
// or a zero field selects the default safeguard for that field.
func New(language *lang.Language, limits *Limits) *Parser {
	p := &Parser{language: language, rec: tree.NewRecycler()}
	if limits != nil {
		lim := *limits
		p.limits = &lim
	}
	return p
}

// Parse parses the source served by src, reusing old when old is non-nil (a
// full parse when old is nil). old is borrowed: it is never consumed or
// released and stays unchanged on every return path. Parse returns (nil, err)
// on operational failures (caps, cancellation, source errors, a released old
// tree); malformed source is not an error and yields a tree with HasError.
func (p *Parser) Parse(ctx context.Context, src lex.Source, old *tree.Tree) (*tree.Tree, error) {
	return p.parseInternal(ctx, src, old, nil, nil)
}

// ParseWithStats is Parse that also records the diagnostic parse counters in
// stats (internal diagnostics for the regression harness).
func (p *Parser) ParseWithStats(ctx context.Context, src lex.Source, old *tree.Tree, stats *ParseStats) (*tree.Tree, error) {
	return p.parseInternal(ctx, src, old, nil, stats)
}

// ParseWithTrace is Parse with a token trace callback. The callback runs with
// the arena writer mutex released; it may read a snapshot tree but must not
// write the arena.
func (p *Parser) ParseWithTrace(ctx context.Context, src lex.Source, old *tree.Tree, trace func(TokenInfo)) (*tree.Tree, error) {
	return p.parseInternal(ctx, src, old, trace, nil)
}

// DiagStats returns the non-gate diagnostic counters for this parser's parses
// so far plus its recycler's cache state.
func (p *Parser) DiagStats() DiagStats {
	d := p.diag
	if p.rec != nil {
		p.rec.FillDiag(&d)
	}
	return d
}

// dropLexerSource releases the parser's reference to the wrapped host source
// so no host Input is retained after the parse call returns.
func (p *Parser) dropLexerSource() {
	if p.lexer != nil {
		p.lexer.SetInput(nil)
	}
}

// parseInternal is the single parse driver: it enforces the reentrancy guard,
// observes the context, acquires an arena session (fresh or an incremental
// borrow) before any allocation, old-root retention or host callback, runs the
// parse, and ends the session on every exit path. A non-abort panic (a host
// callback panic) propagates after finish() drained the transient handles,
// FinishError dropped the active lease and unlocked the arena, and the busy
// flag was cleared.
//
//nolint:funlen // parse driver: setup, session acquisition, run, and cleanup kept linear for auditability.
func (p *Parser) parseInternal(
	ctx context.Context,
	src lex.Source,
	old *tree.Tree,
	trace func(TokenInfo),
	stats *ParseStats,
) (*tree.Tree, error) {
	if !p.busy.CompareAndSwap(false, true) {
		return nil, ErrBusy
	}
	defer p.busy.Store(false)
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, contextError(err)
	}
	var inputBytes int64
	if src != nil {
		inputBytes = src.TotalBytes()
	}
	lim := p.limitsForInput(inputBytes)
	p.ctx = ctx
	defer func() { p.ctx = nil }()
	p.trace = trace
	p.workOps = 0
	p.nodesCreated = 0
	p.workLimit = lim.MaxWorkOps
	p.nodeLimit = lim.MaxNodes
	p.finishedTree = 0
	p.trailingExtras = p.trailingExtras[:0]
	p.trailingExtras2 = p.trailingExtras2[:0]
	p.treeStack = p.treeStack[:0]
	p.tokenCache = tokenCache{}
	p.acceptCount = 0
	p.hasError = false
	p.reduceActions = p.reduceActions[:0]
	p.oldTree = 0
	p.stats = ParseStats{}
	p.arena = nil
	if p.rec == nil {
		p.rec = tree.NewRecycler()
	}
	if p.stack == nil {
		p.stack = newStack()
	} else {
		p.stack.clear()
		p.stack.maxVersions = 1
	}
	p.stack.onVersion = func() { p.chargeWork() }
	p.reusable.clear()

	// Acquire the arena session (ADR-001 §5 ordering) BEFORE any allocation,
	// old-root retention or host callback.
	sess, err := p.acquireSession(old)
	if err != nil {
		return nil, err
	}
	a := sess.Arena()
	p.arena = a
	p.stack.a = a
	p.reusable.a = a

	var lexSrc lex.Source
	if src != nil {
		lexSrc = &unlockedSource{a: a, ctx: ctx, inner: src, total: inputBytes}
	}
	if p.lexer == nil {
		p.lexer = lex.New(lexSrc)
	} else {
		p.lexer.SetInput(lexSrc)
	}

	root, panicVal, perr := p.runParse()
	p.dropLexerSource()

	p.stats.WorkOps = p.workOps
	p.stats.NodesCreated = p.nodesCreated
	p.stats.WorkLimit = p.workLimit
	p.stats.NodeLimit = p.nodeLimit
	p.stats.MaxStackVersions = p.stack.maxVersions
	if stats != nil {
		*stats = p.stats
	}
	if perr == nil && panicVal == nil {
		// Transfer the active lease to the result Tree atomically
		// (active -1, tree +1): the combined count never passes through zero.
		t := sess.FinishSuccess(root, p.language, &p.diag)
		p.arena = nil
		return t, nil
	}
	// Error or panic: finish() already drained every transient handle.
	sess.FinishError(&p.diag)
	p.arena = nil
	if panicVal != nil {
		panic(panicVal)
	}
	return nil, perr
}

// testAcquireOldHook, when non-nil, runs in acquireSession after the optimistic
// released check and before the root/arena classification. Tests install it to
// place a Release deterministically between those two reads (the parse-side
// counterpart of the tree package's §5 yield hooks); production code never sets
// it.
var testAcquireOldHook func()

// acquireSession validates old (nil = full parse) and acquires the arena
// session for the parse: a borrowed old tree (ADR-001 §1.4/§5) or a fresh
// arena from the parser's recycler. On error no arena is held or modified.
func (p *Parser) acquireSession(old *tree.Tree) (*tree.Session, error) {
	if old == nil {
		return p.rec.AcquireFresh(), nil
	}
	if old.Released() {
		return nil, tree.ErrReleased
	}
	if testAcquireOldHook != nil {
		testAcquireOldHook()
	}
	if old.Root() == 0 || old.Arena() == nil {
		// A concurrent Release may set the flag between the optimistic check
		// above and the Root() read, which reports 0 for a released tree:
		// re-check so the racing outcome stays ErrReleased (ADR-001 amendment
		// §5 exact outcomes), never ErrNilTree. A zero tree keeps released
		// false and is still classified ErrNilTree.
		if old.Released() {
			return nil, tree.ErrReleased
		}
		return nil, tree.ErrNilTree
	}
	if old.Language() != p.language {
		return nil, fmt.Errorf("%w: old tree language differs from parser language", tree.ErrLanguageMismatch)
	}
	s, err := old.AcquireIncremental(p.rec)
	if err != nil {
		return nil, err
	}
	p.oldTree = s.BorrowedRoot()
	p.reusable.reset(s.Arena(), p.oldTree)
	return s, nil
}

// finish mirrors ts_parser_reset: release the old-tree reference, clear the
// reusable-node cursor and token cache, and drop the stack's subtree refs, so
// the returned tree owns exactly its own root reference. Runs with the arena
// writer mutex held (also from the panic-unwind path).
func (p *Parser) finish() {
	a := p.arena
	if p.finishedTree != 0 {
		a.Release(p.finishedTree)
		p.finishedTree = 0
	}
	p.stack.clear()
	p.setCachedToken(0, 0)
	if p.oldTree != 0 {
		a.Release(p.oldTree)
		p.oldTree = 0
	}
	p.reusable.clear()
	for _, h := range p.trailingExtras {
		if h != 0 {
			a.Release(h)
		}
	}
	for _, h := range p.trailingExtras2 {
		if h != 0 {
			a.Release(h)
		}
	}
	p.trailingExtras = p.trailingExtras[:0]
	p.trailingExtras2 = p.trailingExtras2[:0]
}

// runParse runs parseLoop and recovers both parseAbort (limit, context or
// source failure) and arbitrary callback panics after finish() drained the
// transient handles; a non-abort panic is returned in panicVal and
// re-panicked by parseInternal after lease disposal.
func (p *Parser) runParse() (root tree.Handle, panicVal any, err error) {
	func() {
		defer func() {
			if r := recover(); r != nil {
				root = 0
				if ab, ok := r.(parseAbort); ok {
					err = ab.err
				} else {
					panicVal = r
				}
				p.finish()
			}
		}()
		root, err = p.parseLoop()
		p.finish()
	}()
	return root, panicVal, err
}

//nolint:gocognit // ported M6 parse loop (parser.c): spike-verified GLR step loop.
func (p *Parser) parseLoop() (tree.Handle, error) {
	var position, lastPosition uint32
	var versionCount uint32
	for {
		p.checkCtxAbort()
		versionCount = 0
		for version := uint32(0); ; version++ {
			versionCount = p.stack.versionCount()
			if version >= versionCount {
				break
			}
			allowNodeReuse := versionCount == 1
			for p.stack.isActive(version) {
				posBefore := p.stack.position(version).Bytes
				p.advance(version, allowNodeReuse)
				position = p.stack.position(version).Bytes
				if position > lastPosition ||
					(version > 0 && position == lastPosition && position > posBefore) {
					lastPosition = position
					break
				}
			}
		}
		minErrorCost := p.condenseStack()
		if p.finishedTree != 0 && p.arena.ErrorCostOf(p.finishedTree) < minErrorCost {
			p.stack.clear()
			break
		}
		_ = position
		if versionCount == 0 {
			break
		}
	}
	if p.finishedTree == 0 {
		return 0, errors.New("parse: no finished tree")
	}
	p.balanceSubtree()
	root := p.finishedTree
	p.finishedTree = 0
	return root, nil
}

// --- token cache -----------------------------------------------------------

func (p *Parser) canReuseFirstLeaf(state lang.State, tr tree.Handle, tableEntry lang.TableEntry) bool {
	a := p.arena
	leafSymbol := a.FirstLeafSymbol(tr)
	leafState := a.FirstLeafParseState(tr)
	currentMode := p.language.LexModeForState(state)
	leafMode := p.language.LexModeForState(lang.State(leafState))

	if currentMode.LexState == 0xFFFF {
		return false
	}
	if len(tableEntry.Actions) > 0 &&
		leafMode.LexState == currentMode.LexState &&
		leafMode.ExternalLexState == currentMode.ExternalLexState &&
		leafMode.ReservedWordSetID == currentMode.ReservedWordSetID &&
		(leafSymbol != p.language.KeywordCaptureToken ||
			(!a.IsKeyword(tr) && a.ParseState(tr) == uint16(state))) {
		return true
	}
	if a.Size(tr).Bytes == 0 && leafSymbol != lang.SymbolEnd {
		return false
	}
	return currentMode.ExternalLexState == 0 &&
		tableEntry.Reusable &&
		(leafSymbol != p.language.KeywordCaptureToken ||
			leafMode.ReservedWordSetID == currentMode.ReservedWordSetID)
}

func (p *Parser) getCachedToken(state lang.State, position uint32) (tree.Handle, lang.TableEntry, bool) {
	cache := &p.tokenCache
	if cache.token != 0 && cache.byteIndex == position {
		entry := p.language.TableEntry(state, p.arena.Symbol(cache.token))
		if p.canReuseFirstLeaf(state, cache.token, entry) {
			p.arena.Retain(cache.token)
			p.stats.CachedTokenHits++
			return cache.token, entry, true
		}
	}
	return 0, lang.TableEntry{}, false
}

func (p *Parser) setCachedToken(byteIndex uint32, token tree.Handle) {
	cache := &p.tokenCache
	if token != 0 {
		p.arena.Retain(token)
	}
	if cache.token != 0 {
		p.arena.Release(cache.token)
	}
	cache.token = token
	cache.byteIndex = byteIndex
}

// checkSource aborts the parse when the lexer recorded a sticky source error
// or contract violation (context errors take precedence when both are
// observed).
func (p *Parser) checkSource() {
	err := p.lexer.Err()
	if err == nil {
		return
	}
	if cerr := p.ctx.Err(); cerr != nil {
		p.abortParse(contextError(cerr))
	}
	p.abortParse(fmt.Errorf("parse: %w", err))
}

// --- lexer driver (ts_parser__lex) ----------------------------------------

//nolint:gocognit,gocyclo,cyclop,funlen // ported M6 lex (parser.c): spike-verified lexing loop.
func (p *Parser) lex(version uint32, parseState lang.State) tree.Handle {
	lexMode := p.language.LexModeForState(parseState)
	if lexMode.LexState == 0xFFFF {
		return 0
	}
	p.chargeWork()
	p.stats.LexedTokens++
	startPosition := p.stack.position(version)
	// The Go grammar has no external scanner (external_token_count 0 and all
	// lex modes external_lex_state 0); the external-scanner branch of
	// ts_parser__lex is out of this subset.
	if lexMode.ExternalLexState != 0 {
		return 0
	}

	errorMode := parseState == tree.ErrorState
	skippedError := false
	var firstErrorCharacter int32
	errorStartPosition := text.LengthZero()
	errorEndPosition := text.LengthZero()
	var lookaheadEndByte uint32

	p.lexer.Reset(startPosition)

	var resultSymbol lang.Symbol
	for {
		p.lexer.Start()
		foundToken := lex.Run(p.lexer, p.language.Lex, lexMode.LexState)
		p.lexer.Finish(&lookaheadEndByte)
		p.checkSource()
		if foundToken {
			resultSymbol = p.lexer.ResultSymbol()
			break
		}
		if !errorMode {
			errorMode = true
			lexMode = p.language.LexModeForState(tree.ErrorState)
			p.lexer.Reset(startPosition)
			continue
		}
		if !skippedError {
			skippedError = true
			errorStartPosition = p.lexer.TokenStartPosition()
			errorEndPosition = p.lexer.TokenStartPosition()
			firstErrorCharacter = p.lexer.Lookahead()
		}
		if p.lexer.CurrentPosition().Bytes == errorEndPosition.Bytes {
			if p.lexer.EOF() {
				p.lexer.SetResultSymbol(lang.SymbolError)
				break
			}
			p.lexer.Advance(false)
			p.checkSource()
		}
		errorEndPosition = p.lexer.CurrentPosition()
	}

	var result tree.Handle
	if skippedError {
		padding := text.LengthSub(errorStartPosition, startPosition)
		size := text.LengthSub(errorEndPosition, errorStartPosition)
		lookaheadBytes := lookaheadEndByte - errorEndPosition.Bytes
		result = p.newError(p.language, firstErrorCharacter, padding, size, lookaheadBytes, uint16(parseState))
		if p.trace != nil {
			p.traceToken(TokenInfo{
				ParseState:     parseState,
				StartByte:      startPosition.Bytes,
				TokenStartByte: errorStartPosition.Bytes,
				TokenEndByte:   errorEndPosition.Bytes,
				PaddingBytes:   padding.Bytes,
				SizeBytes:      size.Bytes,
				LookaheadBytes: lookaheadBytes,
				Symbol:         lang.SymbolError,
				SkippedError:   true,
			})
		}
		return result
	}

	isKeyword := false
	symbol := resultSymbol
	padding := text.LengthSub(p.lexer.TokenStartPosition(), startPosition)
	size := text.LengthSub(p.lexer.TokenEndPosition(), p.lexer.TokenStartPosition())
	lookaheadBytes := lookaheadEndByte - p.lexer.TokenEndPosition().Bytes
	tokenStartByte := startPosition.Bytes + padding.Bytes
	tokenEndByte := tokenStartByte + size.Bytes

	if symbol == p.language.KeywordCaptureToken && symbol != 0 {
		endByte := p.lexer.TokenEndPosition().Bytes
		p.lexer.Reset(p.lexer.TokenStartPosition())
		p.lexer.Start()
		isKeyword = lex.Run(p.lexer, p.language.Keywords, 0)
		p.checkSource()
		if isKeyword &&
			p.lexer.TokenEndPosition().Bytes == endByte &&
			(p.language.HasActions(parseState, p.lexer.ResultSymbol()) ||
				p.language.IsReservedWord(parseState, p.lexer.ResultSymbol())) {
			symbol = p.lexer.ResultSymbol()
		}
	}

	result = p.newLeaf(p.language, symbol, padding, size, lookaheadBytes, uint16(parseState),
		false, false, isKeyword, false)
	if p.trace != nil {
		p.traceToken(TokenInfo{
			ParseState:     parseState,
			StartByte:      startPosition.Bytes,
			TokenStartByte: tokenStartByte,
			TokenEndByte:   tokenEndByte,
			PaddingBytes:   padding.Bytes,
			SizeBytes:      size.Bytes,
			LookaheadBytes: lookaheadBytes,
			Symbol:         symbol,
			Keyword:        isKeyword,
		})
	}
	return result
}

// traceToken runs the host trace callback with the arena writer mutex
// released (and re-locks it on return, also when the callback panics): the
// mutex is never held across host callbacks; a callback may read a snapshot
// Tree (readers take no lock) and must not recursively write the same arena.
func (p *Parser) traceToken(info TokenInfo) {
	a := p.arena
	a.Unlock()
	defer a.Lock()
	p.trace(info)
}

// --- advance, shift, accept -------------------------------------------------

func (p *Parser) shift(version uint32, state lang.State, lookahead tree.Handle, extra bool) {
	p.chargeWork()
	a := p.arena
	isLeaf := a.ChildCount(lookahead) == 0
	subtreeToPush := lookahead
	if extra != a.Extra(lookahead) && isLeaf {
		result := p.makeMut(lookahead)
		subtreeToPush = a.SetExtra(result, extra)
	}
	p.stack.push(version, subtreeToPush, !isLeaf, state)
}

//nolint:gocognit // ported M6 accept: kept identical for parity.
func (p *Parser) accept(version uint32, lookahead tree.Handle) {
	a := p.arena
	if lookahead == 0 || !a.IsEOF(lookahead) {
		panic("parse: accept without EOF lookahead")
	}
	p.stack.push(version, lookahead, false, 1)
	pop := p.stack.popAll(version)
	for si := range pop {
		trees := pop[si].subtrees
		var root tree.Handle
		for j := len(trees) - 1; j >= 0; j-- {
			tr := trees[j]
			if !a.Extra(tr) {
				treeKids := a.Children(tr)
				kids := make([]tree.Handle, len(treeKids))
				copy(kids, treeKids)
				for _, k := range kids {
					a.Retain(k)
				}
				newTrees := make([]tree.Handle, 0, len(trees)-1+len(kids))
				newTrees = append(newTrees, trees[:j]...)
				newTrees = append(newTrees, kids...)
				newTrees = append(newTrees, trees[j+1:]...)
				sym := a.Symbol(tr)
				prod := a.ProductionID(tr)
				root = p.newNode(p.language, sym, newTrees, prod)
				a.Release(tr)
				break
			}
		}
		if root == 0 {
			panic("parse: accept found no non-extra root")
		}
		p.acceptCount++
		if p.finishedTree != 0 {
			if p.selectTree(p.finishedTree, root) {
				a.Release(p.finishedTree)
				p.finishedTree = root
			} else {
				a.Release(root)
			}
		} else {
			p.finishedTree = root
		}
	}
	if len(pop) == 0 {
		panic("parse: accept popAll returned no slices")
	}
	p.stack.removeVersion(pop[0].version)
	p.stack.halt(version)
}

// --- tree selection ---------------------------------------------------------

func (p *Parser) selectTree(left, right tree.Handle) bool {
	a := p.arena
	if left == 0 {
		return true
	}
	if right == 0 {
		return false
	}
	if a.ErrorCostOf(right) < a.ErrorCostOf(left) {
		return true
	}
	if a.ErrorCostOf(left) < a.ErrorCostOf(right) {
		return false
	}
	if a.DynamicPrecedence(right) > a.DynamicPrecedence(left) {
		return true
	}
	if a.DynamicPrecedence(left) > a.DynamicPrecedence(right) {
		return false
	}
	if a.ErrorCostOf(left) > 0 {
		return true
	}
	switch tree.SubtreeCompare(a, left, a, right) {
	case -1:
		return false
	case 1:
		return true
	default:
		return false
	}
}

func (p *Parser) selectChildren(left tree.Handle, children []tree.Handle) bool {
	// The scratch node borrows the child handles without retaining them and is
	// discarded without releasing them, mirroring ts_parser__select_children
	// (parser.c:932-955) and its never-released scratch tree.
	scratch := p.newNode(p.language, p.arena.Symbol(left), children, 0)
	better := p.selectTree(left, scratch)
	p.arena.DiscardScratch(scratch)
	return better
}

// --- reduce -----------------------------------------------------------------

func removeTrailingExtras(a *tree.Arena, src []tree.Handle, dest *[]tree.Handle) []tree.Handle {
	*dest = (*dest)[:0]
	end := len(src)
	for end > 0 && a.Extra(src[end-1]) {
		end--
		*dest = append(*dest, src[end])
	}
	reverseNodes(*dest)
	return src[:end]
}

func releaseAll(a *tree.Arena, sl []tree.Handle) {
	for _, n := range sl {
		a.Release(n)
	}
}

//nolint:gocognit,gocyclo,cyclop // ported M6 reduce (parser.c:958-1150): spike-verified GLR logic kept identical for parity.
func (p *Parser) reduce(
	version uint32,
	symbol lang.Symbol,
	count uint32,
	dynamicPrecedence int32,
	productionID uint16,
	isFragile bool,
	endOfNonTerminalExtra bool,
) uint32 {
	p.chargeWork()
	initialVersionCount := p.stack.versionCount()
	hasCompetitors := initialVersionCount > 1 || p.finishedTree != 0

	pop := p.stack.popCount(version, count)
	removedVersionCount := uint32(0)
	haltedVersionCount := p.stack.haltedVersionCount()

	a := p.arena
	for i := 0; i < len(pop); i++ {
		slice := pop[i]
		sliceVersion := slice.version - removedVersionCount

		if sliceVersion > maxVersionCount+maxVersionCountOverflow+haltedVersionCount {
			p.stack.removeVersion(sliceVersion)
			deleteSubtreeSlice(a, slice.subtrees)
			removedVersionCount++
			for i+1 < len(pop) {
				next := pop[i+1]
				if next.version != slice.version {
					break
				}
				deleteSubtreeSlice(a, next.subtrees)
				i++
			}
			continue
		}

		p.trailingExtras = p.trailingExtras[:0]
		children := removeTrailingExtras(a, slice.subtrees, &p.trailingExtras)

		parent := p.newNode(p.language, symbol, children, productionID)

		for i+1 < len(pop) {
			next := pop[i+1]
			if next.version != slice.version {
				break
			}
			i++
			p.trailingExtras2 = p.trailingExtras2[:0]
			nextChildren := removeTrailingExtras(a, next.subtrees, &p.trailingExtras2)
			if p.selectChildren(parent, nextChildren) {
				releaseAll(a, p.trailingExtras)
				a.Release(parent)
				p.trailingExtras, p.trailingExtras2 = p.trailingExtras2, p.trailingExtras
				p.trailingExtras2 = p.trailingExtras2[:0]
				parent = p.newNode(p.language, symbol, nextChildren, productionID)
			} else {
				p.trailingExtras2 = p.trailingExtras2[:0]
				deleteSubtreeSlice(a, next.subtrees)
			}
		}

		state := p.stack.state(sliceVersion)
		nextState := p.language.NextState(state, symbol)
		if endOfNonTerminalExtra && nextState == state {
			a.SetFlag(parent, tree.FlagExtra, true)
		}
		if isFragile || len(pop) > 1 || hasCompetitors {
			a.SetFlag(parent, tree.FlagFragileLeft, true)
			a.SetFlag(parent, tree.FlagFragileRight, true)
			a.SetParseState(parent, tree.TreeStateNone)
		} else {
			a.SetParseState(parent, uint16(state))
		}
		a.AddDynamicPrecedence(parent, dynamicPrecedence)

		p.stack.push(sliceVersion, parent, false, nextState)
		for _, tr := range p.trailingExtras {
			p.stack.push(sliceVersion, tr, false, nextState)
		}
		p.trailingExtras = p.trailingExtras[:0]

		for j := uint32(0); j < sliceVersion; j++ {
			if j == version {
				continue
			}
			if p.stack.merge(j, sliceVersion) {
				removedVersionCount++
				break
			}
		}
	}

	if p.stack.versionCount() > initialVersionCount {
		return initialVersionCount
	}
	return noStackVersion
}

// --- error recovery (parser.c:1152-1620) -----------------------------------

func (p *Parser) processCandidateRecoveryActions(actions []lang.Action) bool {
	hasShiftAction := false
	for _, action := range actions {
		switch action.Type {
		case lang.ActionShift, lang.ActionRecover:
			if !action.Extra && !action.Repetition {
				hasShiftAction = true
			}
		case lang.ActionReduce:
			if action.ChildCount > 0 {
				p.addReduceAction(reduceAction{
					count:             uint32(action.ChildCount),
					symbol:            action.Symbol,
					dynamicPrecedence: int32(action.DynamicPrecedence),
					productionID:      action.ProductionID,
				})
			}
		default:
			// ActionAccept has no candidate recovery contribution.
		}
	}
	return hasShiftAction
}

func (p *Parser) addReduceAction(a reduceAction) {
	for _, ex := range p.reduceActions {
		if ex.symbol == a.symbol && ex.count == a.count {
			return
		}
	}
	p.reduceActions = append(p.reduceActions, a)
}

//nolint:gocognit,gocyclo,cyclop // ported M6 potential reductions: spike-verified GLR logic kept identical for parity.
func (p *Parser) doAllPotentialReductions(startingVersion uint32, lookaheadSymbol lang.Symbol) bool {
	initialVersionCount := p.stack.versionCount()
	canShiftLookahead := false
	version := startingVersion
	for i := 0; ; i++ {
		versionCount := p.stack.versionCount()
		if version >= versionCount {
			break
		}
		merged := false
		for j := initialVersionCount; j < version; j++ {
			if p.stack.merge(j, version) {
				merged = true
				break
			}
		}
		if merged {
			continue
		}
		state := p.stack.state(version)
		hasShiftAction := false
		p.reduceActions = p.reduceActions[:0]
		if lookaheadSymbol != 0 {
			entry := p.language.TableEntry(state, lookaheadSymbol)
			hasShiftAction = p.processCandidateRecoveryActions(entry.Actions)
		} else {
			it := newLookaheadIterator(p.language, state)
			for it.next() {
				if it.symbol == 0 || uint32(it.symbol) >= p.language.TokenCount {
					continue
				}
				if p.processCandidateRecoveryActions(it.actions) {
					hasShiftAction = true
				}
			}
			// Sort reduce actions by symbol descending (insertion sort as in C).
			for j := 1; j < len(p.reduceActions); j++ {
				key := p.reduceActions[j]
				k := j - 1
				for k >= 0 && p.reduceActions[k].symbol < key.symbol {
					p.reduceActions[k+1] = p.reduceActions[k]
					k--
				}
				p.reduceActions[k+1] = key
			}
		}
		reductionVersion := noStackVersion
		for _, action := range p.reduceActions {
			reductionVersion = p.reduce(version, action.symbol, action.count,
				action.dynamicPrecedence, action.productionID, true, false)
		}
		//nolint:gocritic // ported M6 recover branching kept as an if/else chain for parity.
		if hasShiftAction {
			canShiftLookahead = true
		} else if reductionVersion != noStackVersion && i < maxVersionCount {
			p.stack.renumberVersion(reductionVersion, version)
			continue
		} else if lookaheadSymbol != 0 {
			p.stack.removeVersion(version)
			continue
		}
		if version == startingVersion {
			version = versionCount
		} else {
			version++
		}
	}
	return canShiftLookahead
}

//nolint:gocognit // ported M6 recoverToState: spike-verified recovery kept identical for parity.
func (p *Parser) recoverToState(version, depth uint32, goalState lang.State) bool {
	a := p.arena
	pop := p.stack.popCount(version, depth)
	previousVersion := noStackVersion
	for i := 0; i < len(pop); {
		slice := pop[i]
		if slice.version == previousVersion {
			deleteSubtreeSlice(a, slice.subtrees)
			pop = append(pop[:i], pop[i+1:]...)
			continue
		}
		if p.stack.state(slice.version) != goalState {
			p.stack.halt(slice.version)
			deleteSubtreeSlice(a, slice.subtrees)
			pop = append(pop[:i], pop[i+1:]...)
			continue
		}
		errorTrees := p.stack.popError(slice.version)
		if len(errorTrees) > 0 {
			if len(errorTrees) != 1 {
				panic("parse: popError returned more than one tree")
			}
			errorTree := errorTrees[0]
			ec := a.ChildCount(errorTree)
			if ec > 0 {
				nested := make([]tree.Handle, ec)
				for j := uint32(0); j < ec; j++ {
					child := a.Children(errorTree)[j]
					a.Retain(child)
					nested[j] = child
				}
				nestedError := p.newNode(p.language, lang.SymbolErrorRepeat, nested, 0)
				ns := make([]tree.Handle, 0, len(slice.subtrees)+1)
				ns = append(ns, nestedError)
				ns = append(ns, slice.subtrees...)
				slice.subtrees = ns
			}
			deleteSubtreeSlice(a, errorTrees)
		}
		p.trailingExtras = p.trailingExtras[:0]
		slice.subtrees = removeTrailingExtras(a, slice.subtrees, &p.trailingExtras)
		if len(slice.subtrees) > 0 {
			errorNode := p.newErrorNode(p.language, slice.subtrees, true)
			p.stack.push(slice.version, errorNode, false, goalState)
		}
		for _, tr := range p.trailingExtras {
			p.stack.push(slice.version, tr, false, goalState)
		}
		p.trailingExtras = p.trailingExtras[:0]
		previousVersion = slice.version
		i++
	}
	return previousVersion != noStackVersion
}

func (p *Parser) versionStatus(version uint32) errorStatus {
	cost := p.stack.errorCost(version)
	isPaused := p.stack.isPaused(version)
	if isPaused {
		cost += tree.ErrorCostPerSkipTree
	}
	return errorStatus{
		cost:              cost,
		nodeCount:         p.stack.nodeCountSinceError(version),
		dynamicPrecedence: p.stack.dynamicPrecedence(version),
		isInError:         isPaused || p.stack.state(version) == tree.ErrorState,
	}
}

func (p *Parser) compareVersions(a, b errorStatus) uint8 {
	if !a.isInError && b.isInError {
		if a.cost < b.cost {
			return cmpTakeLeft
		}
		return cmpPreferLeft
	}
	if a.isInError && !b.isInError {
		if b.cost < a.cost {
			return cmpTakeRight
		}
		return cmpPreferRight
	}
	if a.cost < b.cost {
		if (b.cost-a.cost)*(1+a.nodeCount) > maxCostDifference {
			return cmpTakeLeft
		}
		return cmpPreferLeft
	}
	if b.cost < a.cost {
		if (a.cost-b.cost)*(1+b.nodeCount) > maxCostDifference {
			return cmpTakeRight
		}
		return cmpPreferRight
	}
	if a.dynamicPrecedence > b.dynamicPrecedence {
		return cmpPreferLeft
	}
	if b.dynamicPrecedence > a.dynamicPrecedence {
		return cmpPreferRight
	}
	return cmpNone
}

func (p *Parser) betterVersionExists(version uint32, isInError bool, cost uint32) bool {
	if p.finishedTree != 0 && p.arena.ErrorCostOf(p.finishedTree) <= cost {
		return true
	}
	position := p.stack.position(version)
	status := errorStatus{
		cost:              cost,
		isInError:         isInError,
		dynamicPrecedence: p.stack.dynamicPrecedence(version),
		nodeCount:         p.stack.nodeCountSinceError(version),
	}
	for i := uint32(0); i < p.stack.versionCount(); i++ {
		if i == version ||
			!p.stack.isActive(i) ||
			p.stack.position(i).Bytes < position.Bytes {
			continue
		}
		statusI := p.versionStatus(i)
		switch p.compareVersions(status, statusI) {
		case cmpTakeRight:
			return true
		case cmpPreferRight:
			if p.stack.canMerge(i, version) {
				return true
			}
		default:
			// TakeLeft, PreferLeft and None keep this version.
		}
	}
	return false
}

//nolint:gocognit,gocyclo,cyclop,funlen,nestif // ported M6 recover (parser.c:1152-1350): spike-verified recovery kept identical for parity.
func (p *Parser) recover(version uint32, lookahead tree.Handle) {
	a := p.arena
	didRecover := false
	previousVersionCount := p.stack.versionCount()
	position := p.stack.position(version)
	summary := p.stack.getSummary(version)
	nodeCountSinceError := p.stack.nodeCountSinceError(version)
	currentErrorCost := p.stack.errorCost(version)

	if summary != nil && !a.IsError(lookahead) {
		for _, entry := range summary {
			if entry.state == tree.ErrorState {
				continue
			}
			if entry.position.Bytes == position.Bytes {
				continue
			}
			depth := entry.depth
			if nodeCountSinceError > 0 {
				depth++
			}
			wouldMerge := false
			for j := uint32(0); j < previousVersionCount; j++ {
				if p.stack.state(j) == entry.state &&
					p.stack.position(j).Bytes == position.Bytes {
					wouldMerge = true
					break
				}
			}
			if wouldMerge {
				continue
			}
			newCost := currentErrorCost +
				entry.depth*tree.ErrorCostPerSkipTree +
				(position.Bytes-entry.position.Bytes)*tree.ErrorCostPerSkipChar +
				(position.Extent.Row-entry.position.Extent.Row)*tree.ErrorCostPerSkipLine
			if p.betterVersionExists(version, false, newCost) {
				break
			}
			if p.language.HasActions(entry.state, a.Symbol(lookahead)) {
				if p.recoverToState(version, depth, entry.state) {
					didRecover = true
					break
				}
			}
		}
	}

	for i := previousVersionCount; i < p.stack.versionCount(); {
		if !p.stack.isActive(i) {
			p.stack.removeVersion(i)
		} else {
			i++
		}
	}

	if a.IsEOF(lookahead) {
		parent := p.newErrorNode(p.language, nil, false)
		p.stack.push(version, parent, false, 1)
		p.accept(version, lookahead)
		return
	}

	if didRecover && p.stack.versionCount() > maxVersionCount {
		p.stack.halt(version)
		a.Release(lookahead)
		return
	}
	// didRecover && has_external_scanner_state_change(lookahead): false for
	// the Go grammar (no external tokens).

	newCost := currentErrorCost + tree.ErrorCostPerSkipTree +
		a.TotalBytes(lookahead)*tree.ErrorCostPerSkipChar +
		a.TotalSize(lookahead).Extent.Row*tree.ErrorCostPerSkipLine
	if p.betterVersionExists(version, false, newCost) {
		p.stack.halt(version)
		a.Release(lookahead)
		return
	}

	actions := p.language.TableEntry(1, a.Symbol(lookahead)).Actions
	if len(actions) > 0 && actions[len(actions)-1].Type == lang.ActionShift && actions[len(actions)-1].Extra {
		mutable := p.makeMut(lookahead)
		lookahead = a.SetExtra(mutable, true)
	}

	children := []tree.Handle{lookahead}
	errorRepeat := p.newNode(p.language, lang.SymbolErrorRepeat, children, 0)

	if nodeCountSinceError > 0 {
		pop := p.stack.popCount(version, 1)
		if len(pop) > 1 {
			for i := 1; i < len(pop); i++ {
				deleteSubtreeSlice(a, pop[i].subtrees)
			}
			for p.stack.versionCount() > pop[0].version+1 {
				p.stack.removeVersion(pop[0].version + 1)
			}
		}
		if len(pop) == 0 {
			panic("parse: recover popCount returned no slices")
		}
		p.stack.renumberVersion(pop[0].version, version)
		subtrees := pop[0].subtrees
		subtrees = append(subtrees, errorRepeat)
		errorRepeat = p.newNode(p.language, lang.SymbolErrorRepeat, subtrees, 0)
	}

	p.stack.push(version, errorRepeat, false, tree.ErrorState)

	hasError := true
	for i := uint32(0); i < p.stack.versionCount(); i++ {
		status := p.versionStatus(i)
		if !status.isInError {
			hasError = false
			break
		}
	}
	p.hasError = hasError
}

//nolint:gocognit,nestif // ported M6 handleError (parser.c:1352-1620): spike-verified recovery kept identical for parity.
func (p *Parser) handleError(version uint32, lookahead tree.Handle) {
	a := p.arena
	previousVersionCount := p.stack.versionCount()
	p.doAllPotentialReductions(version, 0)
	versionCount := p.stack.versionCount()
	position := p.stack.position(version)

	didInsertMissingToken := false
	for v := version; v < versionCount; {
		if !didInsertMissingToken {
			state := p.stack.state(v)
			tokenLimit := p.language.TokenCount
			if tokenLimit > 0xFFFF {
				tokenLimit = 0xFFFF
			}
			for missingSymbol := uint16(1); uint32(missingSymbol) < tokenLimit; missingSymbol++ {
				stateAfter := p.language.NextState(state, lang.Symbol(missingSymbol))
				if stateAfter == 0 || stateAfter == state {
					continue
				}
				te := p.language.TableEntry(stateAfter, a.FirstLeafSymbol(lookahead))
				if len(te.Actions) > 0 && te.Actions[0].Type == lang.ActionReduce {
					p.lexer.Reset(position)
					p.lexer.MarkEnd()
					padding := text.LengthSub(p.lexer.TokenEndPosition(), position)
					lookaheadBytes := a.TotalBytes(lookahead) + a.LookaheadBytes(lookahead)

					versionWithMissing := p.stack.copyVersion(v)
					missingTree := p.newMissingLeaf(p.language, lang.Symbol(missingSymbol), uint16(state), padding, lookaheadBytes)
					p.stack.push(versionWithMissing, missingTree, false, stateAfter)

					if p.doAllPotentialReductions(versionWithMissing, a.FirstLeafSymbol(lookahead)) {
						didInsertMissingToken = true
						break
					}
				}
			}
		}
		p.stack.push(v, 0, false, tree.ErrorState)
		if v == version {
			v = previousVersionCount
		} else {
			v++
		}
	}

	for i := previousVersionCount; i < versionCount; i++ {
		if !p.stack.merge(version, previousVersionCount) {
			panic("parse: handleError merge failed")
		}
	}

	p.stack.recordSummary(version, maxSummaryDepth)

	// Begin recovery with the current lookahead node, rather than waiting for
	// the next turn of the parse loop. This ensures that the tree accounts for
	// the current lookahead token's "lookahead bytes" value. A reused
	// composite lookahead is broken down to a leaf first (parser.c:1614-1616).
	if lookahead != 0 && a.ChildCount(lookahead) > 0 {
		p.breakdownLookahead(&lookahead, tree.ErrorState)
	}
	p.recover(version, lookahead)
}

// --- advance (parser.c:1643-1868) ------------------------------------------

//nolint:gocognit,gocyclo,cyclop,funlen // ported M6 advance (parser.c:1643-1868): spike-verified GLR logic kept identical for parity.
func (p *Parser) advance(version uint32, allowNodeReuse bool) {
	a := p.arena
	p.chargeWork()
	state := p.stack.state(version)
	position := p.stack.position(version).Bytes

	didReuse := true
	var lookahead tree.Handle
	var tableEntry lang.TableEntry

	// If possible, reuse a node from the previous syntax tree.
	if allowNodeReuse {
		lookahead = p.reuseNode(version, &state, position, &tableEntry)
	}

	// If no node from the previous syntax tree could be reused, then try to
	// reuse the token previously returned by the lexer.
	if lookahead == 0 {
		didReuse = false
		lookahead, tableEntry, _ = p.getCachedToken(state, position)
	}

	needsLex := lookahead == 0
	for {
		if needsLex {
			needsLex = false
			lookahead = p.lex(version, state)
			if lookahead != 0 {
				p.setCachedToken(position, lookahead)
				tableEntry = p.language.TableEntry(state, a.Symbol(lookahead))
			} else {
				tableEntry = p.language.TableEntry(state, lang.SymbolEnd)
			}
		}

		didReduce := false
		lastReductionVersion := noStackVersion
		for _, action := range tableEntry.Actions {
			switch action.Type {
			case lang.ActionShift:
				if action.Repetition {
					break
				}
				var nextState lang.State
				if action.Extra {
					nextState = state
				} else {
					nextState = action.State
				}
				if lookahead != 0 && a.ChildCount(lookahead) > 0 {
					p.breakdownLookahead(&lookahead, state)
					nextState = p.language.NextState(state, a.Symbol(lookahead))
				}
				p.shift(version, nextState, lookahead, action.Extra)
				if didReuse {
					p.reusable.advance()
				}
				return

			case lang.ActionReduce:
				isFragile := len(tableEntry.Actions) > 1
				endOfNonTerminalExtra := lookahead == 0
				rv := p.reduce(version, action.Symbol, uint32(action.ChildCount),
					int32(action.DynamicPrecedence), action.ProductionID,
					isFragile, endOfNonTerminalExtra)
				didReduce = true
				if rv != noStackVersion {
					lastReductionVersion = rv
				}

			case lang.ActionAccept:
				p.accept(version, lookahead)
				return

			case lang.ActionRecover:
				if lookahead != 0 && a.ChildCount(lookahead) > 0 {
					p.breakdownLookahead(&lookahead, tree.ErrorState)
				}
				p.recover(version, lookahead)
				if didReuse {
					p.reusable.advance()
				}
				return
			}
		}

		if lastReductionVersion != noStackVersion {
			p.stack.renumberVersion(lastReductionVersion, version)
			state = p.stack.state(version)
			if lookahead == 0 {
				needsLex = true
			} else {
				tableEntry = p.language.TableEntry(state, a.FirstLeafSymbol(lookahead))
			}
			continue
		}

		if didReduce {
			if lookahead != 0 {
				a.Release(lookahead)
			}
			p.stack.halt(version)
			return
		}

		firstLeaf := lookahead
		for firstLeaf != 0 && a.ChildCount(firstLeaf) > 0 {
			firstLeaf = a.Children(firstLeaf)[0]
		}
		if firstLeaf != 0 &&
			a.IsKeyword(firstLeaf) &&
			a.Symbol(firstLeaf) != p.language.KeywordCaptureToken &&
			!p.language.IsReservedWord(state, a.Symbol(firstLeaf)) {
			captureEntry := p.language.TableEntry(state, p.language.KeywordCaptureToken)
			if len(captureEntry.Actions) > 0 {
				// Every node above the keyword has the parse state the keyword
				// was shifted from, which has an action for it, so it isn't
				// `state`, and the breakdown reaches the keyword.
				if lookahead != 0 && a.ChildCount(lookahead) > 0 {
					p.breakdownLookahead(&lookahead, state)
				}
				tableEntry = captureEntry
				mutable := p.makeMut(lookahead)
				lookahead = a.SetSymbol(mutable, p.language.KeywordCaptureToken, p.language)
				continue
			}
		}

		if state == tree.ErrorState {
			p.recover(version, lookahead)
			return
		}

		// If the current lookahead token is not valid and the previous subtree
		// on the stack was reused from an old tree, then it wasn't actually
		// valid to reuse that previous subtree. Remove it from the stack, and
		// in its place, push each of its children. Then try again.
		if p.breakdownTopOfStack(version) {
			state = p.stack.state(version)
			if lookahead != 0 {
				a.Release(lookahead)
			}
			needsLex = true
			continue
		}

		p.stack.pause(version, lookahead)
		return
	}
}

// --- condense + balance -----------------------------------------------------

//nolint:gocognit,gocyclo,cyclop,nestif // ported M6 condenseStack (parser.c:1870-1964): spike-verified GLR logic kept identical for parity.
func (p *Parser) condenseStack() uint32 {
	madeChanges := false
	minErrorCost := ^uint32(0)
	for i := uint32(0); i < p.stack.versionCount(); i++ {
		if p.stack.isHalted(i) {
			p.stack.removeVersion(i)
			i--
			continue
		}
		statusI := p.versionStatus(i)
		if !statusI.isInError && statusI.cost < minErrorCost {
			minErrorCost = statusI.cost
		}
		for j := uint32(0); j < i; j++ {
			statusJ := p.versionStatus(j)
			switch p.compareVersions(statusJ, statusI) {
			case cmpTakeLeft:
				madeChanges = true
				p.stack.removeVersion(i)
				i--
				j = i
			case cmpPreferLeft, cmpNone:
				if p.stack.merge(j, i) {
					madeChanges = true
					i--
					j = i
				}
			case cmpPreferRight:
				madeChanges = true
				if p.stack.merge(j, i) {
					i--
					j = i
				} else {
					p.stack.swapVersions(i, j)
				}
			case cmpTakeRight:
				madeChanges = true
				p.stack.removeVersion(j)
				i--
				j--
			}
		}
	}
	for p.stack.versionCount() > maxVersionCount {
		p.stack.removeVersion(maxVersionCount)
		madeChanges = true
	}
	if p.stack.versionCount() > 0 {
		hasUnpausedVersion := false
		for i, n := uint32(0), p.stack.versionCount(); i < n; i++ {
			if p.stack.isPaused(i) {
				if !hasUnpausedVersion && p.acceptCount < maxVersionCount {
					minErrorCost = p.stack.errorCost(i)
					lookahead := p.stack.resume(i)
					p.handleError(i, lookahead)
					hasUnpausedVersion = true
				} else {
					p.stack.removeVersion(i)
					madeChanges = true
					i--
					n--
				}
			} else {
				hasUnpausedVersion = true
			}
		}
	}
	_ = madeChanges
	return minErrorCost
}

func (p *Parser) balanceSubtree() bool {
	a := p.arena
	finished := p.finishedTree
	p.treeStack = p.treeStack[:0]
	if a.ChildCount(finished) > 0 && a.RefCount(finished) == 1 {
		p.treeStack = append(p.treeStack, finished)
	}
	for len(p.treeStack) > 0 {
		tr := p.treeStack[len(p.treeStack)-1]
		if a.RepeatDepth(tr) > 0 {
			kids := a.Children(tr)
			child1 := kids[0]
			child2 := kids[len(kids)-1]
			depth1 := a.RepeatDepth(child1)
			depth2 := a.RepeatDepth(child2)
			if depth1 > depth2 {
				for i := (depth1 - depth2) / 2; i > 0; i /= 2 {
					tree.CompressNode(a, tr, i, p.language, &p.treeStack)
				}
			}
		}
		p.treeStack = p.treeStack[:len(p.treeStack)-1]
		for _, child := range a.Children(tr) {
			if a.ChildCount(child) > 0 && a.RefCount(child) == 1 {
				p.treeStack = append(p.treeStack, child)
			}
		}
	}
	return true
}
