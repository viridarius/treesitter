package treesitter

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/viridarius/treesitter/internal/lex"
	"github.com/viridarius/treesitter/internal/parse"
	"github.com/viridarius/treesitter/internal/tree"
)

// Limits are per-parse operational safeguards against hostile or pathological
// input: they bound the work and the nodes a single parse call may create. They
// are not a tree-size limit and not a stable parity setting — the units and
// defaults may change between minor releases, so callers that need a
// deterministic budget set explicit values.
//
// A zero field selects the default safeguard for that field; a non-zero value
// is the exact cap. To disable a cap, pass math.MaxUint64 (the caller's risk on
// untrusted input).
//
// Units:
//   - MaxWorkOps counts parser operations: a GLR advance, lex, reduce or shift
//     step and each stack-version creation, including operations on GLR
//     branches that are later discarded or merged. Exceeding it returns
//     ErrWorkLimit before the operation that would exceed the cap.
//   - MaxNodes counts node constructions during the call: every leaf (including
//     inline leaves stored in the tree handle), internal node, ERROR or MISSING
//     node, and every copy-on-write clone allocated during the parse —
//     including nodes built for GLR branches later discarded. It bounds
//     allocation work, not live tree size. Exceeding it returns ErrNodeLimit
//     before the allocation that would exceed the cap.
//
// Both counters belong to one parse call and reset at the start of every call.
// For an input of N bytes the default safeguards are 1,000,000 + 512*N work
// operations and 65,536 + 64*N node constructions.
type Limits struct {
	// MaxWorkOps bounds parser work operations for one parse call; zero selects
	// the default safeguard.
	MaxWorkOps uint64
	// MaxNodes bounds node constructions for one parse call; zero selects the
	// default safeguard.
	MaxNodes uint64
}

// ParserOption configures a Parser at construction. Options are created by the
// With… functions of this package; the interface is sealed.
type ParserOption interface {
	applyParser(*parserConfig)
}

type parserConfig struct {
	limits Limits
}

type parserOptionFunc func(*parserConfig)

func (f parserOptionFunc) applyParser(c *parserConfig) { f(c) }

// WithLimits sets the per-parse work and node caps (see Limits). A zero field
// selects the default safeguard for that field.
func WithLimits(limits Limits) ParserOption {
	return parserOptionFunc(func(c *parserConfig) { c.limits = limits })
}

// Parser is a reusable parser bound to one Language.
//
// A Parser is not safe for concurrent use and executes at most one parse call
// at a time: a parse call made while another call on the same Parser is in
// progress — re-entered from a host callback such as Input.Read, or issued
// from another goroutine — returns ErrParserBusy without disturbing the outer
// call.
//
// Every parse call is a self-contained session: on any return — success, error,
// limit, cancellation or a panicking host callback — the parser's transient
// state is discarded and the next call starts clean for its own input. A
// Parser owns reusable caches only (a bounded idle-arena cache, the parse stack,
// lexer buffers) and has no Release: it is garbage-collected, and live Trees
// hold their own leases and are never invalidated by the Parser's lifetime.
type Parser struct {
	_ [0]func()

	lang *Language
	p    *parse.Parser
	busy atomic.Bool
}

// begin acquires the parser's reentrancy guard for one public parse call and
// returns the function that releases it. Every parse entry calls it after the
// already-done-context check and before any operand validation or host
// callback, so a re-entrant or concurrent call returns ErrParserBusy without
// touching parser state or calling into the host. The internal parser keeps
// its own guard for direct internal callers.
func (p *Parser) begin() (func(), error) {
	if !p.busy.CompareAndSwap(false, true) {
		return nil, fmt.Errorf("%w: another parse call is in progress", ErrParserBusy)
	}
	return func() { p.busy.Store(false) }, nil
}

// NewParser returns a Parser for lang configured with opts.
//
// It returns an error matching ErrLanguageMismatch when lang is nil or a zero
// or unloaded Language (any *Language not returned by LoadLanguage), and an
// error matching ErrInvalidOption for an invalid option.
func NewParser(lang *Language, opts ...ParserOption) (*Parser, error) {
	if lang == nil || lang.internal == nil {
		return nil, fmt.Errorf("%w: nil or unloaded language", ErrLanguageMismatch)
	}
	cfg := parserConfig{}
	for i, opt := range opts {
		if opt == nil {
			return nil, fmt.Errorf("%w: option %d is nil", ErrInvalidOption, i)
		}
		if f, ok := opt.(parserOptionFunc); ok && f == nil {
			return nil, fmt.Errorf("%w: option %d is an uninitialized option function", ErrInvalidOption, i)
		}
		opt.applyParser(&cfg)
	}
	lim := parse.Limits{MaxWorkOps: cfg.limits.MaxWorkOps, MaxNodes: cfg.limits.MaxNodes}
	return &Parser{lang: lang, p: parse.New(lang.internal, &lim)}, nil
}

// Parse parses src as a complete document. Malformed source is not an error:
// the result is a non-nil Tree whose root reports HasError, with ERROR and
// MISSING nodes in place. Operational failures return (nil, err).
//
// Cancellation and deadlines are observed between parse steps; an already-done
// context makes Parse return an error wrapping ctx.Err() without parsing.
// Cancellation never yields a partial tree. A nil ctx panics.
//
// Errors include ErrWorkLimit and ErrNodeLimit (see Limits), ErrRangeOverflow
// for a source larger than math.MaxUint32 bytes, and ctx.Err() wrapped on
// cancellation.
func (p *Parser) Parse(ctx context.Context, src []byte) (*Tree, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	release, err := p.begin()
	if err != nil {
		return nil, err
	}
	defer release()
	if int64(len(src)) > maxInputBytes {
		return nil, fmt.Errorf("%w: source length %d exceeds the maximum %d bytes", ErrRangeOverflow, len(src), maxInputBytes)
	}
	return p.parseSource(ctx, &bytesSource{data: src}, nil)
}

// ParseIncremental parses src using old as the previous tree snapshot. old must
// already have been edited with Tree.Edit or Tree.EditAll to describe the
// changes between its text and src (C ts_tree_edit parity); the runtime cannot
// verify that.
//
// ParseIncremental borrows old: it never consumes or releases it and leaves a
// live old unchanged. The returned Tree owns its own lease and shares unchanged
// subtrees copy-on-write with old; releasing either never invalidates the other.
//
// A nil old performs a full parse. An old tree whose language identity differs
// from the parser's returns ErrLanguageMismatch; a released old returns
// ErrReleasedTree. Other errors are those of Parse.
func (p *Parser) ParseIncremental(ctx context.Context, src []byte, old *Tree) (*Tree, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	release, err := p.begin()
	if err != nil {
		return nil, err
	}
	defer release()
	if int64(len(src)) > maxInputBytes {
		return nil, fmt.Errorf("%w: source length %d exceeds the maximum %d bytes", ErrRangeOverflow, len(src), maxInputBytes)
	}
	oldTree, err := p.checkOldTree(old)
	if err != nil {
		return nil, err
	}
	return p.parseSource(ctx, &bytesSource{data: src}, oldTree)
}

// ParseInput parses a document served by a chunked random-access Input (see
// Input for the contract). The runtime never retains the Input or any chunk
// after the call. Otherwise identical to Parse: a negative TotalBytes or a
// reader contract violation returns ErrInvalidInput, and an input larger than
// math.MaxUint32 bytes returns ErrRangeOverflow.
func (p *Parser) ParseInput(ctx context.Context, in Input) (*Tree, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	release, err := p.begin()
	if err != nil {
		return nil, err
	}
	defer release()
	src, err := newInputSource(in)
	if err != nil {
		return nil, err
	}
	return p.parseSource(ctx, src, nil)
}

// ParseIncrementalInput is ParseInput with incremental reuse from old, with the
// borrowing, editing and error rules of ParseIncremental.
func (p *Parser) ParseIncrementalInput(ctx context.Context, in Input, old *Tree) (*Tree, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	release, err := p.begin()
	if err != nil {
		return nil, err
	}
	defer release()
	src, err := newInputSource(in)
	if err != nil {
		return nil, err
	}
	oldTree, err := p.checkOldTree(old)
	if err != nil {
		return nil, err
	}
	return p.parseSource(ctx, src, oldTree)
}

// newInputSource validates in and calls its TotalBytes exactly once: a nil
// Input or a negative length returns ErrInvalidInput, a length above
// math.MaxUint32 returns ErrRangeOverflow. The length error surfaces here,
// immediately after the single TotalBytes call — before any limit is derived,
// any parse session is acquired or any Read is attempted.
func newInputSource(in Input) (*inputSource, error) {
	if in == nil {
		return nil, fmt.Errorf("%w: nil input", ErrInvalidInput)
	}
	s := &inputSource{in: in}
	n := in.TotalBytes()
	switch {
	case n < 0:
		return nil, fmt.Errorf("%w: TotalBytes() returned %d", ErrInvalidInput, n)
	case n > maxInputBytes:
		return nil, fmt.Errorf("%w: input length %d exceeds the maximum %d bytes", ErrRangeOverflow, n, maxInputBytes)
	}
	s.total = n
	return s, nil
}

// checkOldTree validates the optional old tree of an incremental parse before
// the internal parser sees it: nil means a full parse; a non-nil zero Tree
// wrapper is ErrNilTree; a released tree is ErrReleasedTree; a tree of another
// language identity is ErrLanguageMismatch.
//
//nolint:nilnil // a nil old tree with no error is the documented full-parse case (C NULL old-tree parity).
func (p *Parser) checkOldTree(old *Tree) (*tree.Tree, error) {
	if old == nil {
		return nil, nil
	}
	if old.t == nil {
		return nil, fmt.Errorf("%w: incremental parse old tree is zero", ErrNilTree)
	}
	if old.t.Released() {
		return nil, fmt.Errorf("%w: incremental parse old tree is released", ErrReleasedTree)
	}
	if old.t.Language() != p.lang.internal {
		return nil, fmt.Errorf("%w: old tree language differs from parser language", ErrLanguageMismatch)
	}
	return old.t, nil
}

// parseSource runs the internal parser on src and wraps its result.
func (p *Parser) parseSource(ctx context.Context, src lex.Source, old *tree.Tree) (*Tree, error) {
	tt, err := p.p.Parse(ctx, src, old)
	if err != nil {
		return nil, mapErr(err)
	}
	return &Tree{t: tt}, nil
}
