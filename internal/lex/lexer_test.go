package lex

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/lang/codec"
	"github.com/viridarius/treesitter/internal/text"
)

// bytesSource is the simplest compliant Source: the whole remaining buffer on
// every Read.
type bytesSource struct{ data []byte }

func (s *bytesSource) TotalBytes() int64 { return int64(len(s.data)) }

func (s *bytesSource) Read(byteOffset int64, maxBytes int) ([]byte, error) {
	if byteOffset < 0 || byteOffset >= int64(len(s.data)) || maxBytes < 1 {
		return nil, errors.New("bytesSource: bad read request")
	}
	n := int64(len(s.data)) - byteOffset
	if n > int64(maxBytes) {
		n = int64(maxBytes)
	}
	return s.data[byteOffset : byteOffset+n], nil
}

func newBytes(data []byte) *Lexer { return New(&bytesSource{data: data}) }

func acceptAll(sym lang.Symbol) lang.DFAClause {
	return lang.DFAClause{
		SetID:  -1,
		Ranges: []lang.CharRange{{Lo: -1, Hi: 0x10FFFF}},
		Action: lang.DFAActionAccept,
		Symbol: sym,
	}
}

func rangeAdvance(lo, hi int32) lang.DFAClause {
	return lang.DFAClause{
		SetID:  -1,
		Ranges: []lang.CharRange{{Lo: lo, Hi: hi}},
		Action: lang.DFAActionAdvance,
		Target: 1,
	}
}

func rangeSkip(lo, hi int32) lang.DFAClause {
	return lang.DFAClause{
		SetID:  -1,
		Ranges: []lang.CharRange{{Lo: lo, Hi: hi}},
		Action: lang.DFAActionSkip,
	}
}

func TestAcceptContinuesAndLongestMatch(t *testing.T) {
	// state 0: 'x' -> state 1
	// state 1: unconditional ACCEPT sym 2, then 'y' -> state 1
	dfa := &lang.DFA{States: []lang.DFAState{
		{Clauses: []lang.DFAClause{rangeAdvance('x', 'x')}},
		{Clauses: []lang.DFAClause{
			acceptAll(2),
			rangeAdvance('y', 'y'),
		}},
	}}
	l := newBytes([]byte("xyy"))
	l.Start()
	if !Run(l, dfa, 0) {
		t.Fatal("Run returned false")
	}
	if l.ResultSymbol() != 2 {
		t.Errorf("symbol = %d, want 2", l.ResultSymbol())
	}
	if l.TokenStartPosition().Bytes != 0 || l.TokenEndPosition().Bytes != 3 {
		t.Errorf("token span = %d..%d, want 0..3", l.TokenStartPosition().Bytes, l.TokenEndPosition().Bytes)
	}
	if !l.EOF() {
		t.Errorf("lexer should be at EOF after consuming xyy")
	}
}

func TestSkipEOFAndEndToken(t *testing.T) {
	dfa := &lang.DFA{States: []lang.DFAState{
		{Clauses: []lang.DFAClause{
			{EOF: true, Action: lang.DFAActionAdvance, Target: 2},
			rangeSkip(' ', ' '),
			rangeAdvance('a', 'a'),
		}},
		{Clauses: []lang.DFAClause{acceptAll(1)}},
		{Clauses: []lang.DFAClause{acceptAll(0)}},
	}}
	l := newBytes([]byte("  a"))
	l.Start()
	if !Run(l, dfa, 0) {
		t.Fatal("Run(\"  a\") = false")
	}
	if l.ResultSymbol() != 1 {
		t.Errorf("symbol = %d, want 1", l.ResultSymbol())
	}
	if l.TokenStartPosition().Bytes != 2 || l.TokenEndPosition().Bytes != 3 {
		t.Errorf("token span = %d..%d, want 2..3 (two spaces skipped as padding)",
			l.TokenStartPosition().Bytes, l.TokenEndPosition().Bytes)
	}

	l = newBytes(nil)
	l.Start()
	if !l.EOF() {
		t.Fatal("empty input should be at EOF after Start")
	}
	if !Run(l, dfa, 0) || l.ResultSymbol() != 0 {
		t.Errorf("empty input: Run=%v symbol=%d, want true symbol 0", true, l.ResultSymbol())
	}
	if l.TokenEndPosition().Bytes != 0 {
		t.Errorf("empty input token end = %d, want 0", l.TokenEndPosition().Bytes)
	}

	// Trailing whitespace: the EOF token keeps the skipped padding start.
	l = newBytes([]byte("  "))
	l.Start()
	if !Run(l, dfa, 0) || l.ResultSymbol() != 0 {
		t.Fatal("whitespace-only input should yield EOF token")
	}
	if l.TokenStartPosition().Bytes != 2 || l.TokenEndPosition().Bytes != 2 {
		t.Errorf("whitespace-only span = %d..%d, want 2..2",
			l.TokenStartPosition().Bytes, l.TokenEndPosition().Bytes)
	}
}

func TestDecodeErrorLookaheadAndAdvance(t *testing.T) {
	dfa := &lang.DFA{States: []lang.DFAState{
		{Clauses: []lang.DFAClause{{
			SetID:  -1,
			Ranges: []lang.CharRange{{Lo: -1, Hi: -1}},
			Action: lang.DFAActionAccept,
			Symbol: 3,
		}}},
	}}
	l := newBytes([]byte{0xFF})
	l.Start()
	if l.Lookahead() != DecodeError || l.LookaheadSize() != 1 {
		t.Fatalf("lookahead = %d size %d, want -1/1", l.Lookahead(), l.LookaheadSize())
	}
	if !Run(l, dfa, 0) || l.ResultSymbol() != 3 {
		t.Fatalf("decode-error clause did not fire")
	}
	l.Advance(false)
	if l.CurrentPosition().Bytes != 1 || !l.EOF() || l.Lookahead() != 0 {
		t.Errorf("after advancing decode error: pos=%d eof=%v lookahead=%d",
			l.CurrentPosition().Bytes, l.EOF(), l.Lookahead())
	}
}

func TestUTF8Lookahead(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
		cp   int32
		size uint32
	}{
		{"ascii", []byte("A"), 'A', 1},
		{"nul", []byte{0}, 0, 1},
		{"2byte", []byte{0xC3, 0xA9}, 0xE9, 2},
		{"3byte", []byte{0xE2, 0x82, 0xAC}, 0x20AC, 3},
		{"4byte", []byte{0xF0, 0x9F, 0x98, 0x80}, 0x1F600, 4},
		{"bad-lead-c0", []byte{0xC0, 0x80}, DecodeError, 1},
		{"bad-lead-c1", []byte{0xC1, 0x80}, DecodeError, 1},
		{"lone-trail", []byte{0x80}, DecodeError, 1},
		{"overlong-e0", []byte{0xE0, 0x80, 0x80}, DecodeError, 1},
		{"surrogate-ed", []byte{0xED, 0xA0, 0x80}, DecodeError, 1},
		{"overlong-f0", []byte{0xF0, 0x80, 0x80, 0x80}, DecodeError, 1},
		{"too-high-f4", []byte{0xF4, 0x90, 0x80, 0x80}, DecodeError, 1},
		{"truncated-3", []byte{0xE2, 0x82}, DecodeError, 1},
		{"truncated-4", []byte{0xF0, 0x9F, 0x98}, DecodeError, 1},
		{"bad-cont", []byte{0xE2, 0x28, 0xA1}, DecodeError, 1},
		{"ff", []byte{0xFF}, DecodeError, 1},
	}
	for _, c := range cases {
		l := newBytes(c.in)
		l.Start()
		if l.Lookahead() != c.cp || l.LookaheadSize() != c.size {
			t.Errorf("%s: lookahead=%d size=%d, want %d/%d",
				c.name, l.Lookahead(), l.LookaheadSize(), c.cp, c.size)
		}
	}
}

func TestBOMAndGetColumn(t *testing.T) {
	// UTF-8 BOM at byte 0 is skipped as padding; the token starts at byte 3.
	dfa := &lang.DFA{States: []lang.DFAState{
		{Clauses: []lang.DFAClause{
			{EOF: true, Action: lang.DFAActionAdvance, Target: 2},
			rangeAdvance('a', 'a'),
		}},
		{Clauses: []lang.DFAClause{acceptAll(1)}},
		{Clauses: []lang.DFAClause{acceptAll(0)}},
	}}
	l := newBytes(append([]byte{0xEF, 0xBB, 0xBF}, 'a'))
	l.Start()
	if l.TokenStartPosition().Bytes != 3 {
		t.Errorf("after BOM token start = %d, want 3", l.TokenStartPosition().Bytes)
	}
	if !Run(l, dfa, 0) || l.ResultSymbol() != 1 {
		t.Fatal("BOM input should lex 'a'")
	}
	if l.TokenStartPosition().Bytes != 3 || l.TokenEndPosition().Bytes != 4 {
		t.Errorf("BOM token span = %d..%d, want 3..4",
			l.TokenStartPosition().Bytes, l.TokenEndPosition().Bytes)
	}
	// C's ts_lexer_start sets column_data(0) after the BOM advance, while the
	// extent column includes the 3 BOM bytes (lexer.c:438-443, do_advance).
	if l.CurrentPosition().Extent.Column != 4 {
		t.Errorf("extent column after BOM+'a' = %d, want 4", l.CurrentPosition().Extent.Column)
	}

	// get_column lazily rescans the current line from its start.
	l2 := newBytes([]byte("ab\ncd"))
	l2.Reset(text.Length{Bytes: 4, Extent: text.Point{Row: 1, Column: 1}})
	l2.Start()
	if got := l2.GetColumn(); got != 1 {
		t.Errorf("GetColumn at row 1 col 1 = %d, want 1", got)
	}
	if !l2.DidGetColumn() {
		t.Errorf("DidGetColumn should be true after GetColumn")
	}
}

func TestFinish(t *testing.T) {
	// Normal input: lookahead_end_byte becomes current byte + 1.
	l := newBytes([]byte("abc"))
	l.Start()
	var end uint32
	l.Finish(&end)
	if l.TokenEndPosition().Bytes != 0 {
		t.Errorf("Finish should mark end at the current position, got %d", l.TokenEndPosition().Bytes)
	}
	if end != 1 {
		t.Errorf("lookaheadEndByte = %d, want 1", end)
	}
	// Decode error adds 4 bytes, mirroring ts_lexer_finish.
	l = newBytes([]byte{0xFF})
	l.Start()
	end = 0
	l.Finish(&end)
	if l.TokenEndPosition().Bytes != 0 || end != 5 {
		t.Errorf("decode-error Finish: end pos %d, lookaheadEndByte %d; want 0 and 5",
			l.TokenEndPosition().Bytes, end)
	}
	// An existing larger lookaheadEndByte is kept.
	l = newBytes([]byte("abc"))
	l.Start()
	end = 100
	l.Finish(&end)
	if end != 100 {
		t.Errorf("lookaheadEndByte = %d, want 100 to be kept", end)
	}
}

func loadGrammar(t *testing.T) *lang.Language {
	t.Helper()
	path := filepath.Join("..", "..", "testdata", "grammar", "go.tsgrammar")
	blob, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("grammar artifact is required (%s): %v", path, err)
	}
	l, err := codec.Decode(blob)
	if err != nil {
		t.Fatalf("Decode(%s): %v", path, err)
	}
	return l
}

// TestSetInputResetsToZero pins the SetInput reuse contract: swapping the
// input source restarts the lexer at byte 0 (not at the previous position), so
// a lexer can be reused for a second and third input.
func TestSetInputResetsToZero(t *testing.T) {
	g := loadGrammar(t)
	l := newBytes([]byte("package first"))
	l.Start()
	if !Run(l, g.Lex, 0) {
		t.Fatal("first lex failed")
	}
	if l.ResultSymbol() != 1 || l.TokenStartPosition().Bytes != 0 || l.TokenEndPosition().Bytes != 7 {
		t.Fatalf("first token sym=%d span=%d..%d, want 1 0..7",
			l.ResultSymbol(), l.TokenStartPosition().Bytes, l.TokenEndPosition().Bytes)
	}
	// Reuse twice with different inputs; each must start at position 0.
	for i, input := range []string{"package second", "func third"} {
		l.SetInput(&bytesSource{data: []byte(input)})
		l.Start()
		if !Run(l, g.Lex, 0) {
			t.Fatalf("reuse %d lex failed", i)
		}
		wantEnd := uint32(7)
		if i == 1 {
			wantEnd = 4
		}
		if l.ResultSymbol() != 1 || l.TokenStartPosition().Bytes != 0 || l.TokenEndPosition().Bytes != wantEnd {
			t.Fatalf("reuse %d token sym=%d span=%d..%d, want 1 0..%d", i,
				l.ResultSymbol(), l.TokenStartPosition().Bytes, l.TokenEndPosition().Bytes, wantEnd)
		}
	}
	l.SetInput(&bytesSource{data: nil})
	l.Start()
	if !Run(l, g.Lex, 0) || l.ResultSymbol() != lang.SymbolEnd {
		t.Fatalf("empty input after reuse: sym=%d, want end", l.ResultSymbol())
	}
	if l.Err() != nil {
		t.Fatalf("Err() = %v, want nil", l.Err())
	}
}

//nolint:gocognit // ported M6 grammar lexing test with table assertions
func TestGrammarUnconditionalAcceptAndTokens(t *testing.T) {
	l := loadGrammar(t)
	// M0 encoded a standalone ACCEPT_TOKEN with an empty range list, which
	// could never match. M2 models it as an explicit Unconditional clause,
	// distinct from a conditional-but-empty clause (which stays non-matching).
	st59 := l.Lex.States[59].Clauses
	if len(st59) != 1 || st59[0].Action != lang.DFAActionAccept ||
		st59[0].Symbol != lang.SymbolEnd || !st59[0].Unconditional ||
		st59[0].EOF || st59[0].SetID != -1 || len(st59[0].Ranges) != 0 {
		t.Fatalf("ts_lex state 59 clauses = %+v, want unconditional ACCEPT(end)", st59)
	}
	st61 := l.Lex.States[61].Clauses
	if len(st61) != 1 || st61[0].Action != lang.DFAActionAccept ||
		st61[0].Symbol != 3 || !st61[0].Unconditional || st61[0].EOF {
		t.Fatalf("ts_lex state 61 clauses = %+v, want unconditional ACCEPT(;)", st61)
	}
	if !l.Lex.Matches(&st61[0], 'x', false) || !l.Lex.Matches(&st61[0], 0, true) ||
		!l.Lex.Matches(&st61[0], -1, false) {
		t.Fatalf("ts_lex state 61 unconditional clause should match every lookahead/eof")
	}
	for _, c := range l.Lex.States[142].Clauses {
		if c.Action == lang.DFAActionAccept && !c.Unconditional && len(c.Ranges) == 0 && c.SetID < 0 && !c.EOF {
			t.Fatalf("accept clause with empty condition remains in ts_lex")
		}
	}

	// ts_lex state 0 on "package main" yields the identifier token.
	lx := newBytes([]byte("package main"))
	lx.Start()
	if !Run(lx, l.Lex, 0) {
		t.Fatal("ts_lex state 0 on \"package main\" returned false")
	}
	if lx.ResultSymbol() != lang.Symbol(1) {
		t.Errorf("symbol = %d, want 1 (identifier)", lx.ResultSymbol())
	}
	if lx.TokenStartPosition().Bytes != 0 || lx.TokenEndPosition().Bytes != 7 {
		t.Errorf("token span = %d..%d, want 0..7",
			lx.TokenStartPosition().Bytes, lx.TokenEndPosition().Bytes)
	}

	// Leading whitespace is skipped (padding), token starts at 'p'.
	lx = newBytes([]byte(" \t\npackage"))
	lx.Start()
	if !Run(lx, l.Lex, 0) {
		t.Fatal("ts_lex state 0 on whitespace+package returned false")
	}
	if lx.ResultSymbol() != lang.Symbol(1) || lx.TokenStartPosition().Bytes != 3 || lx.TokenEndPosition().Bytes != 10 {
		t.Errorf("whitespace lex: sym=%d span=%d..%d, want 1 3..10",
			lx.ResultSymbol(), lx.TokenStartPosition().Bytes, lx.TokenEndPosition().Bytes)
	}

	// ts_lex state 0 on empty input yields the EOF token.
	lx = newBytes(nil)
	lx.Start()
	if !Run(lx, l.Lex, 0) || lx.ResultSymbol() != lang.SymbolEnd {
		t.Errorf("ts_lex state 0 on empty input should accept end, got %v sym=%d", true, lx.ResultSymbol())
	}

	// ts_lex_keywords state 0 on "func" accepts the func keyword.
	lx = newBytes([]byte("func"))
	lx.Start()
	if !Run(lx, l.Keywords, 0) {
		t.Fatal("ts_lex_keywords state 0 on \"func\" returned false")
	}
	wantFunc := l.SymbolForName("func", false)
	if lx.ResultSymbol() != wantFunc || lx.TokenEndPosition().Bytes != 4 {
		t.Errorf("keyword func: sym=%d want=%d end=%d, want 4",
			lx.ResultSymbol(), wantFunc, lx.TokenEndPosition().Bytes)
	}
}
