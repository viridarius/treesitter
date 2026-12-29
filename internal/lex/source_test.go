package lex

import (
	"errors"
	"math"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/text"
)

// goProgram is a token stream lexable from ts_lex state 0 (the default lex
// mode): identifiers, keywords, operators, numbers and comments, including
// multi-byte UTF-8 letters and emoji inside a line comment. Quoted string
// contents are lexed by a parse-state-specific lex mode, not state 0.
const goProgram = "package main\n\nimport fmt\n\nfunc main() {\n\tπ := 42 // ünïcode 😀 comment\n\t_ = π\n}\n"

// spySource is a contract-checking Source. It serves data in bounded chunks,
// records every call, and reports any violation of the Source contract
// (out-of-range offset, zero maxBytes, maxBytes above the window or above the
// remaining bytes). With poison set it reuses one scratch buffer and flips the
// bytes of the previously returned slice on the next Read, which catches any
// lexer that retains a returned slice instead of copying it.
type spySource struct {
	data        []byte
	maxChunk    int
	chunkFn     func(off int64, want int) int
	failAt      int64
	failEnabled bool
	failErr     error
	empty       bool
	overRead    bool
	poison      bool
	total       int64
	hasTotal    bool
	readCount   int
	calls       []readCall
	viol        []string
	last        []byte
	scratch     []byte
}

type readCall struct {
	off int64
	max int
	n   int
}

func (s *spySource) TotalBytes() int64 {
	if s.hasTotal {
		return s.total
	}
	return int64(len(s.data))
}

//nolint:gocognit // test source: every contract check is an explicit branch.
func (s *spySource) Read(byteOffset int64, maxBytes int) ([]byte, error) {
	s.readCount++
	total := s.TotalBytes()
	if byteOffset < 0 || byteOffset >= total {
		s.viol = append(s.viol, "read at offset outside [0,total)")
		return nil, errors.New("spy: bad offset")
	}
	if maxBytes < 1 {
		s.viol = append(s.viol, "read with maxBytes < 1")
		return nil, errors.New("spy: bad maxBytes")
	}
	if maxBytes > WindowSize {
		s.viol = append(s.viol, "read with maxBytes above WindowSize")
		return nil, errors.New("spy: maxBytes above window")
	}
	if int64(maxBytes) > total-byteOffset {
		s.viol = append(s.viol, "read with maxBytes above remaining bytes (not clamped)")
		return nil, errors.New("spy: maxBytes not clamped")
	}
	if s.failEnabled && byteOffset >= s.failAt {
		s.calls = append(s.calls, readCall{off: byteOffset, max: maxBytes, n: 0})
		return nil, s.failErr
	}
	n := int64(maxBytes)
	if rem := total - byteOffset; rem < n {
		n = rem
	}
	if s.chunkFn != nil {
		if want := s.chunkFn(byteOffset, int(n)); int64(want) < n {
			if want < 1 {
				want = 1
			}
			n = int64(want)
		}
	}
	if s.maxChunk > 0 && int64(s.maxChunk) < n {
		n = int64(s.maxChunk)
	}
	s.calls = append(s.calls, readCall{off: byteOffset, max: maxBytes, n: int(n)})
	if s.empty {
		return []byte{}, nil
	}
	if s.overRead {
		out := make([]byte, maxBytes+1)
		copy(out, s.data[byteOffset:byteOffset+n])
		return out, nil
	}
	if s.poison {
		for i := range s.last {
			s.last[i] ^= 0xFF
		}
		if cap(s.scratch) < int(n) {
			s.scratch = make([]byte, n)
		}
		out := s.scratch[:n]
		copy(out, s.data[byteOffset:byteOffset+n])
		s.last = out
		return out, nil
	}
	return s.data[byteOffset : byteOffset+n], nil
}

func (s *spySource) check(t *testing.T) {
	t.Helper()
	if len(s.viol) > 0 {
		t.Errorf("source contract violations: %v", s.viol)
	}
}

type tokenSpan struct {
	sym        lang.Symbol
	start, end text.Length
	lookEnd    uint32
}

// lexAll lexes a whole document token by token, as the parser loop does:
// Reset, Start, Run(ts_lex), Finish, capture the token span, move to the token
// end.
func lexAll(t *testing.T, l *Lexer, g *lang.Language) []tokenSpan {
	t.Helper()
	var out []tokenSpan
	for i := 0; i < 1<<16; i++ {
		l.Start()
		if !Run(l, g.Lex, 0) {
			t.Fatalf("token %d: Run returned false at %+v (err %v)", i, l.CurrentPosition(), l.Err())
		}
		sym := l.ResultSymbol()
		var lookEnd uint32
		l.Finish(&lookEnd)
		start := l.TokenStartPosition()
		end := l.TokenEndPosition()
		if end.Bytes < start.Bytes {
			t.Fatalf("token %d: inverted span %d..%d", i, start.Bytes, end.Bytes)
		}
		out = append(out, tokenSpan{sym: sym, start: start, end: end, lookEnd: lookEnd})
		if sym == lang.SymbolEnd {
			return out
		}
		if l.Err() != nil {
			t.Fatalf("token %d: source error %v", i, l.Err())
		}
		if end.Bytes == start.Bytes && end.Bytes == l.CurrentPosition().Bytes {
			t.Fatalf("token %d: zero-width non-EOF token %d at byte %d", i, sym, end.Bytes)
		}
		l.Reset(end)
	}
	t.Fatalf("lexAll did not reach the end symbol within %d tokens", 1<<16)
	return nil
}

func TestChunkBoundaryInvariance(t *testing.T) {
	g := loadGrammar(t)
	inputs := []string{
		goProgram,
		"a",
		"func foo() {\n\treturn 1\n}\n",
		"π 日本語 héllo",
		"// comment ünïcode 😀\n",
		"123.45e+6 0xFF 0b1010",
	}
	for _, input := range inputs {
		ref := lexAll(t, newBytes([]byte(input)), g)
		if len(ref) == 0 {
			t.Fatalf("reference lexing of %q produced no tokens", input)
		}
		for _, chunk := range []int{1, 2, 3, 4, 5, 7, 11, 64, 512, WindowSize} {
			for _, poison := range []bool{false, true} {
				src := &spySource{data: []byte(input), maxChunk: chunk, poison: poison}
				l := New(src)
				got := lexAll(t, l, g)
				if !reflect.DeepEqual(got, ref) {
					t.Errorf("input %q chunk %d poison %v: tokens differ\n got %v\nwant %v", input, chunk, poison, got, ref)
				}
				src.check(t)
				if l.Err() != nil {
					t.Errorf("input %q chunk %d: Err() = %v", input, chunk, l.Err())
				}
			}
		}
	}
}

func TestRandomChunkBoundaries(t *testing.T) {
	g := loadGrammar(t)
	ref := lexAll(t, newBytes([]byte(goProgram)), g)
	for seed := uint64(1); seed <= 12; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*7+1))
		src := &spySource{
			data: []byte(goProgram),
			chunkFn: func(_ int64, want int) int {
				limit := 1 + rng.IntN(13)
				if want > limit {
					return limit
				}
				return want
			},
		}
		got := lexAll(t, New(src), g)
		if !reflect.DeepEqual(got, ref) {
			t.Errorf("seed %d: tokens differ with random chunk boundaries", seed)
		}
		src.check(t)
	}
}

//nolint:gocognit // nested table loops over rune forms, padding and chunk sizes
func TestUTF8SplitAtEveryBoundary(t *testing.T) {
	runes := []struct {
		name string
		b    []byte
		cp   int32
		size uint32
	}{
		{"2byte", []byte("é"), 0xE9, 2},
		{"3byte", []byte("€"), 0x20AC, 3},
		{"4byte", []byte("😀"), 0x1F600, 4},
	}
	for _, r := range runes {
		for pad := 0; pad < 3; pad++ {
			data := append([]byte(strings.Repeat("a", pad)), r.b...)
			data = append(data, 'z')
			for chunk := 1; chunk <= len(data); chunk++ {
				src := &spySource{data: data, maxChunk: chunk, poison: true}
				l := New(src)
				l.Start()
				for i := 0; i < pad; i++ {
					if l.Lookahead() != 'a' {
						t.Fatalf("%s pad %d chunk %d: lookahead = %d, want 'a'", r.name, pad, chunk, l.Lookahead())
					}
					l.Advance(true)
				}
				if l.Lookahead() != r.cp || l.LookaheadSize() != r.size {
					t.Errorf("%s pad %d chunk %d: lookahead=%d size=%d, want %d/%d",
						r.name, pad, chunk, l.Lookahead(), l.LookaheadSize(), r.cp, r.size)
				}
				l.Advance(true)
				if l.Lookahead() != 'z' {
					t.Errorf("%s pad %d chunk %d: after rune lookahead = %d, want 'z'", r.name, pad, chunk, l.Lookahead())
				}
				pos := l.CurrentPosition()
				if wantBytes := uint32(pad) + r.size; pos.Bytes != wantBytes || pos.Extent.Column != wantBytes {
					t.Errorf("%s pad %d chunk %d: position = %+v, want byte+column %d", r.name, pad, chunk, pos, wantBytes)
				}
				src.check(t)
			}
		}
	}
}

//nolint:gocognit // nested table loops over rune forms, window offsets and chunk sizes
func TestUTF8AcrossWindowBoundary(t *testing.T) {
	if WindowSize < 4 {
		t.Fatalf("WindowSize %d is too small to hold a UTF-8 code point", WindowSize)
	}
	runes := []struct {
		b    string
		cp   int32
		size uint32
	}{
		{"é", 0xE9, 2},
		{"€", 0x20AC, 3},
		{"😀", 0x1F600, 4},
	}
	for _, r := range runes {
		for k := 1; k <= 3; k++ {
			pad := WindowSize - k
			data := []byte(strings.Repeat("a", pad) + r.b + "z")
			for _, chunk := range []int{0, 1, 3} {
				src := &spySource{data: data, maxChunk: chunk, poison: chunk != 0}
				l := New(src)
				l.Start()
				for i := 0; i < pad; i++ {
					if l.Lookahead() != 'a' {
						t.Fatalf("rune %q k=%d chunk=%d: padding lookahead = %d at %d", r.b, k, chunk, l.Lookahead(), i)
					}
					l.Advance(true)
				}
				if l.Lookahead() != r.cp || l.LookaheadSize() != r.size {
					t.Errorf("rune %q k=%d chunk=%d: lookahead=%d size=%d, want %d/%d",
						r.b, k, chunk, l.Lookahead(), l.LookaheadSize(), r.cp, r.size)
				}
				l.Advance(true)
				if l.Lookahead() != 'z' {
					t.Errorf("rune %q k=%d chunk=%d: lookahead after rune = %d, want 'z'", r.b, k, chunk, l.Lookahead())
				}
				pos := l.CurrentPosition()
				want := uint32(pad) + r.size
				if pos.Bytes != want || pos.Extent.Column != want {
					t.Errorf("rune %q k=%d chunk=%d: position = %+v, want byte+column %d", r.b, k, chunk, pos, want)
				}
				src.check(t)
			}
		}
	}
}

func TestGetColumnAcrossWindowsAndBackwardReads(t *testing.T) {
	lineLen := 2*WindowSize + 123
	data := strings.Repeat("a", lineLen) + "\n" + strings.Repeat("b", 7)
	src := &spySource{data: []byte(data), maxChunk: 100}
	l := New(src)
	// Jump to byte 5000 on the first line, then ask for the column: the lexer
	// must back up to the line start (a backward read) and scan across the
	// window boundaries.
	l.Reset(text.Length{Bytes: 5000, Extent: text.Point{Row: 0, Column: 5000}})
	l.Start()
	if got := l.GetColumn(); got != 5000 {
		t.Errorf("GetColumn at byte 5000 = %d, want 5000", got)
	}
	sawBackward := false
	for i := 1; i < len(src.calls); i++ {
		if src.calls[i].off < src.calls[i-1].off {
			sawBackward = true
			break
		}
	}
	if !sawBackward && len(src.calls) > 1 {
		t.Errorf("expected a backward read during GetColumn; calls = %v", src.calls)
	}
	src.check(t)

	// At the start of the second line: column 0; then advance 3 bytes.
	src2 := &spySource{data: []byte(data), maxChunk: 50}
	l2 := New(src2)
	line2 := uint32(lineLen + 1)
	l2.Reset(text.Length{Bytes: line2, Extent: text.Point{Row: 1, Column: 0}})
	l2.Start()
	l2.Advance(true)
	l2.Advance(true)
	l2.Advance(true)
	if got := l2.GetColumn(); got != 3 {
		t.Errorf("GetColumn at row 1 col 3 = %d, want 3", got)
	}
	if pos := l2.CurrentPosition(); pos.Bytes != line2+3 || pos.Extent.Row != 1 || pos.Extent.Column != 3 {
		t.Errorf("position after GetColumn = %+v, want row 1 column 3 at byte %d", pos, line2+3)
	}
	src2.check(t)
}

func TestEmptyAndNilSource(t *testing.T) {
	dfa := &lang.DFA{States: []lang.DFAState{
		{Clauses: []lang.DFAClause{
			{EOF: true, Action: lang.DFAActionAdvance, Target: 1},
			rangeAdvance('a', 'a'),
		}},
		{Clauses: []lang.DFAClause{acceptAll(0)}},
	}}
	// Nil source behaves as an empty source.
	l := New(nil)
	l.Start()
	if !l.EOF() || l.Lookahead() != 0 || l.LookaheadSize() != 1 {
		t.Errorf("nil source: eof=%v lookahead=%d size=%d", l.EOF(), l.Lookahead(), l.LookaheadSize())
	}
	if l.Err() != nil {
		t.Errorf("nil source Err() = %v, want nil", l.Err())
	}
	if !Run(l, dfa, 0) || l.ResultSymbol() != 0 {
		t.Errorf("nil source lex: Run=%v symbol=%d", true, l.ResultSymbol())
	}
	l.Advance(false)
	if l.CurrentPosition() != (text.Length{}) {
		t.Errorf("Advance at EOF moved the position to %+v", l.CurrentPosition())
	}

	// Empty non-nil source performs no reads at all.
	src := &spySource{data: nil}
	l = New(src)
	l.Start()
	l.Advance(false)
	if !l.EOF() || len(src.calls) != 0 {
		t.Errorf("empty source: eof=%v calls=%d, want true and 0 reads", l.EOF(), len(src.calls))
	}
	src.check(t)

	// Negative and too-large TotalBytes are rejected with a sticky error and
	// no Read call.
	for _, total := range []int64{-1, math.MaxUint32 + 1} {
		bad := &spySource{total: total, hasTotal: true}
		l = New(bad)
		l.Start()
		if !l.EOF() || l.Err() == nil || !errors.Is(l.Err(), errSourceInvalidLength) {
			t.Errorf("TotalBytes %d: eof=%v err=%v, want EOF and invalid-length error", total, l.EOF(), l.Err())
		}
		if len(bad.calls) != 0 {
			t.Errorf("TotalBytes %d: Read called %d times, want 0", total, len(bad.calls))
		}
		if l.Lookahead() != 0 || l.LookaheadSize() != 1 {
			t.Errorf("TotalBytes %d: lookahead=%d size=%d, want 0/1", total, l.Lookahead(), l.LookaheadSize())
		}
		l.Advance(false)
		_ = l.GetColumn()
		bad.check(t)
	}
}

func TestStickySourceError(t *testing.T) {
	g := loadGrammar(t)
	boom := errors.New("boom")
	src := &spySource{data: []byte(goProgram), maxChunk: 2, failAt: 4, failEnabled: true, failErr: boom}
	l := New(src)
	l.Start()
	l.Finish(new(uint32))
	if l.EOF() {
		t.Fatal("lexer should not be at EOF at byte 0")
	}
	// Advance until the failing read at byte 4 is reached.
	for i := 0; i < len(goProgram)+4 && l.Err() == nil; i++ {
		l.Advance(false)
	}
	if !errors.Is(l.Err(), boom) {
		t.Fatalf("Err() = %v, want wrapped boom", l.Err())
	}
	if !l.EOF() || l.Lookahead() != 0 || l.LookaheadSize() != 1 {
		t.Errorf("after source error: eof=%v lookahead=%d size=%d, want true/0/1", l.EOF(), l.Lookahead(), l.LookaheadSize())
	}
	if !errors.Is(l.Err(), boom) {
		t.Fatalf("Err() no longer matches boom: %v", l.Err())
	}
	calls := src.readCount
	// Once failed, the lexer stops: no further reads, no state change, no panic.
	l.Advance(false)
	l.Advance(true)
	l.Start()
	l.Reset(text.Length{})
	l.Start()
	_ = l.GetColumn()
	l.Advance(false)
	if src.readCount != calls {
		t.Errorf("lexer issued %d reads after the sticky error, want 0", src.readCount-calls)
	}
	if !errors.Is(l.Err(), boom) {
		t.Errorf("sticky error changed: %v", l.Err())
	}
	if !l.EOF() || l.Lookahead() != 0 {
		t.Errorf("after post-error calls: eof=%v lookahead=%d", l.EOF(), l.Lookahead())
	}
	// A DFA run at the error EOF terminates without panicking.
	_ = Run(l, g.Lex, 0)
	if src.readCount != calls {
		t.Errorf("Run after error issued unexpected reads")
	}
	src.check(t)

	// Error on the very first read.
	first := &spySource{data: []byte(goProgram), failAt: 0, failEnabled: true, failErr: boom}
	l2 := New(first)
	l2.Start()
	if !errors.Is(l2.Err(), boom) || !l2.EOF() || l2.Lookahead() != 0 {
		t.Errorf("first-read failure: err=%v eof=%v lookahead=%d", l2.Err(), l2.EOF(), l2.Lookahead())
	}
	if len(first.calls) != 1 {
		t.Errorf("first-read failure: %d reads, want 1", len(first.calls))
	}
}

func TestSourceContractViolations(t *testing.T) {
	// Empty chunk below TotalBytes.
	empty := &spySource{data: []byte("abc"), empty: true}
	l := New(empty)
	l.Start()
	if !errors.Is(l.Err(), errSourceNoProgress) || !l.EOF() {
		t.Errorf("empty chunk: err=%v eof=%v, want no-progress error and EOF", l.Err(), l.EOF())
	}
	if empty.readCount != 1 {
		t.Errorf("empty chunk: %d reads, want 1 (no retry loop)", empty.readCount)
	}
	// More bytes than requested.
	over := &spySource{data: []byte("abc"), overRead: true}
	l = New(over)
	l.Start()
	if !errors.Is(l.Err(), errSourceOverRead) || !l.EOF() {
		t.Errorf("over-read: err=%v eof=%v, want over-read error and EOF", l.Err(), l.EOF())
	}
	if over.readCount != 1 {
		t.Errorf("over-read: %d reads, want 1", over.readCount)
	}
	empty.check(t)
}

func TestRetentionProbeWithLookahead(t *testing.T) {
	// The poison source flips every previously returned slice on the next
	// Read; correct lookahead and column data must survive.
	data := []byte("ab\ncdé€😀\npackage main\n")
	for _, chunk := range []int{1, 2, 3, 5, 4096} {
		src := &spySource{data: data, maxChunk: chunk, poison: true}
		l := New(src)
		l.Start()
		for i := 0; i < len(data)+2; i++ {
			if l.EOF() {
				break
			}
			l.Advance(true)
		}
		if !l.EOF() {
			t.Errorf("chunk %d: lexer did not reach EOF", chunk)
		}
		pos := l.CurrentPosition()
		if pos.Bytes != uint32(len(data)) || pos.Extent.Row != 3 || pos.Extent.Column != 0 {
			t.Errorf("chunk %d: final position = %+v, want byte %d row 3 col 0", chunk, pos, len(data))
		}
		src.check(t)
	}
}

func TestWindowReadLimits(t *testing.T) {
	long := []byte(strings.Repeat("ab\n", WindowSize)) // 3*WindowSize bytes
	src := &spySource{data: long, maxChunk: 1000}
	l := New(src)
	l.Start()
	for !l.EOF() {
		l.Advance(true)
	}
	src.check(t)
	if len(src.calls) == 0 {
		t.Fatal("expected reads")
	}
	if got := src.calls[0].max; got != WindowSize {
		t.Errorf("first read maxBytes = %d, want WindowSize %d", got, WindowSize)
	}
	for _, c := range src.calls {
		if c.max > WindowSize || c.max < 1 {
			t.Errorf("read maxBytes %d outside [1,%d]", c.max, WindowSize)
		}
	}

	// A short source clamps the request to TotalBytes-byteOffset.
	short := &spySource{data: []byte("hello")}
	ls := New(short)
	ls.Start()
	short.check(t)
	if len(short.calls) == 0 || short.calls[0].max != 5 {
		t.Errorf("short source first read = %+v, want maxBytes 5", short.calls)
	}
}
