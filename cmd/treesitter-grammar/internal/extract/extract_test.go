package extract

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/lang/codec"
)

// testUpstreamSHA is the pinned tree-sitter-go commit used by the testdata
// artifact.
const testUpstreamSHA = "1547678a9da59885853f5f5cc8a99cc203fa2e2c"

func condTokens(t *testing.T, src string) []token {
	t.Helper()
	toks, err := tokenize([]byte(src))
	if err != nil {
		t.Fatalf("tokenize(%q): %v", src, err)
	}
	if len(toks) == 0 || toks[len(toks)-1].kind != tEOF {
		t.Fatalf("tokenize(%q): missing EOF token", src)
	}
	return toks[:len(toks)-1]
}

func mustCondRanges(t *testing.T, src string, sets map[string][]lang.CharRange) []lang.CharRange {
	t.Helper()
	n, err := parseCond(condTokens(t, src), sets)
	if err != nil {
		t.Fatalf("parseCond(%q): %v", src, err)
	}
	ivs, err := condRanges(n, sets)
	if err != nil {
		t.Fatalf("condRanges(%q): %v", src, err)
	}
	if err := checkCondSamples(n, ivs, sets); err != nil {
		t.Fatalf("checkCondSamples(%q): %v", src, err)
	}
	return ivToLang(ivs)
}

func TestConditionIntervals(t *testing.T) {
	// Negated condition: domain includes TS_DECODE_ERROR (-1), so the complement
	// has three ranges: [-1,-1], [1,'`'-1], ['`'+1, 0x10FFFF].
	got := mustCondRanges(t, "lookahead != 0 && lookahead != '`'", nil)
	want := []lang.CharRange{{Lo: -1, Hi: -1}, {Lo: 1, Hi: 0x60 - 1}, {Lo: 0x61, Hi: 0x10FFFF}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("negated ranges = %v, want %v", got, want)
	}

	got = mustCondRanges(t, "('\\t' <= lookahead && lookahead <= '\\r') || lookahead == ' '", nil)
	want = []lang.CharRange{{Lo: 9, Hi: 13}, {Lo: 32, Hi: 32}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("whitespace ranges = %v, want %v", got, want)
	}

	// Adjacent ranges merge.
	got = mustCondRanges(t, "lookahead == 'a' || lookahead == 'b'", nil)
	if !reflect.DeepEqual(got, []lang.CharRange{{Lo: 'a', Hi: 'b'}}) {
		t.Errorf("adjacent union = %v", got)
	}

	// Reversed operand order ('A' <= lookahead && lookahead <= 'Z').
	got = mustCondRanges(t, "('A' <= lookahead && lookahead <= 'Z') || lookahead == '_'", nil)
	want = []lang.CharRange{{Lo: 'A', Hi: 'Z'}, {Lo: '_', Hi: '_'}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("upper ranges = %v, want %v", got, want)
	}

	got = mustCondRanges(t, "lookahead > 'x'", nil)
	if !reflect.DeepEqual(got, []lang.CharRange{{Lo: 'y', Hi: 0x10FFFF}}) {
		t.Errorf("lookahead > 'x' = %v", got)
	}
	got = mustCondRanges(t, "'x' < lookahead", nil)
	if !reflect.DeepEqual(got, []lang.CharRange{{Lo: 'y', Hi: 0x10FFFF}}) {
		t.Errorf("'x' < lookahead = %v", got)
	}

	got = mustCondRanges(t, "lookahead == 0", nil)
	if !reflect.DeepEqual(got, []lang.CharRange{{Lo: 0, Hi: 0}}) {
		t.Errorf("lookahead == 0 = %v", got)
	}

	sets := map[string][]lang.CharRange{
		"set1": {{Lo: '0', Hi: '9'}, {Lo: 'a', Hi: 'z'}},
	}
	got = mustCondRanges(t, "set_contains(set1, 2, lookahead)", sets)
	if !reflect.DeepEqual(got, sets["set1"]) {
		t.Errorf("set_contains ranges = %v", got)
	}

	if _, err := parseCond(condTokens(t, "set_contains(set1, 3, lookahead)"), sets); err == nil {
		t.Errorf("set_contains length mismatch should fail")
	}
	if _, err := parseCond(condTokens(t, "set_contains(nope, 2, lookahead)"), sets); err == nil {
		t.Errorf("unknown set should fail")
	}
	if _, err := parseCond(condTokens(t, "lookahead == nope"), sets); err == nil {
		t.Errorf("unknown operand should fail")
	}
	if _, err := parseCond(condTokens(t, "lookahead == 'a' && 'b' == 'c'"), sets); err == nil {
		t.Errorf("comparison without lookahead should fail")
	}

	eofNode, err := parseCond(condTokens(t, "eof"), nil)
	if err != nil {
		t.Fatalf("parse eof: %v", err)
	}
	if eofNode.kind != condEOF || !condContainsEOF(eofNode) {
		t.Errorf("eof node not recognized")
	}
	mix, err := parseCond(condTokens(t, "eof || lookahead == 'a'"), nil)
	if err != nil {
		t.Fatalf("parse mixed eof: %v", err)
	}
	if !condContainsEOF(mix) {
		t.Errorf("mixed eof not detected")
	}
}

// TestUnconditionalAcceptState61 pins the explicit unconditional-accept
// representation on a real unconditional accept state of the pinned Go
// grammar: parser.c state 61 (lines 4445-4447) is
//
//	ACCEPT_TOKEN(anon_sym_SEMI);
//	END_STATE();
//
// The clause must be Unconditional (not a full-domain range and not an empty
// conditional clause): Matches returns true for arbitrary lookahead, for the
// decode error -1, and for the defined EOF case (lookahead 0, eof true).
// Conditional-but-empty, EOF, set and range clauses keep their strict
// semantics.
//
//nolint:gocognit // ported M6 grammar clause test
func TestUnconditionalAcceptState61(t *testing.T) {
	path := pinnedParserC()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("pinned tree-sitter-go parser.c is required (OWN_SLICE_PARSER_C or default %s): %v", path, err)
	}
	res, err := Extract(src)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	l := res.Language
	const anonSymSemi lang.Symbol = 3 // anon_sym_SEMI, ts_symbol_names[";"]
	if name, _ := l.SymbolName(anonSymSemi); name != ";" {
		t.Fatalf("symbol 3 name = %q, want \";\"", name)
	}
	if len(l.Lex.States) <= 61 || len(l.Lex.States[61].Clauses) != 1 {
		t.Fatalf("ts_lex state 61 shape: %+v", l.Lex.States[61])
	}
	c61 := &l.Lex.States[61].Clauses[0]
	if !c61.Unconditional || c61.EOF || c61.SetID != -1 || len(c61.Ranges) != 0 ||
		c61.Action != lang.DFAActionAccept || c61.Symbol != anonSymSemi {
		t.Fatalf("ts_lex state 61 clause = %+v, want unconditional ACCEPT(;) only", *c61)
	}
	for _, lk := range []int32{-1, 0, ';', 'x', 0x10FFFF} {
		for _, eof := range []bool{false, true} {
			if !l.Lex.Matches(c61, lk, eof) {
				t.Errorf("unconditional state 61 clause Matches(lookahead=%d, eof=%v) = false, want true", lk, eof)
			}
		}
	}

	// Negative coverage: conditional-but-empty stays non-matching (never
	// true), unlike unconditional.
	condEmpty := &lang.DFAClause{SetID: -1, Action: lang.DFAActionAccept, Symbol: anonSymSemi}
	for _, lk := range []int32{-1, 0, ';', 'x', 0x10FFFF} {
		for _, eof := range []bool{false, true} {
			if l.Lex.Matches(condEmpty, lk, eof) {
				t.Errorf("conditional-but-empty clause Matches(lookahead=%d, eof=%v) = true, want false", lk, eof)
			}
		}
	}
	// EOF clause: true only when eof; the lookahead value (0) does not matter.
	d := &lang.DFA{
		CharSets: []lang.CharSet{{Ranges: []lang.CharRange{{Lo: 'a', Hi: 'z'}}}},
	}
	eofClause := &lang.DFAClause{EOF: true, Action: lang.DFAActionAdvance, Target: 1}
	if !d.Matches(eofClause, 0, true) || !d.Matches(eofClause, 'q', true) {
		t.Errorf("eof clause should match at eof")
	}
	if d.Matches(eofClause, 0, false) || d.Matches(eofClause, 'q', false) {
		t.Errorf("eof clause should not match outside eof")
	}
	// Set clause: matches only values inside the set (lookahead 0 outside it
	// matches even when eof is true, as C never tests eof for range clauses).
	setClause := &lang.DFAClause{SetID: 0, Action: lang.DFAActionAdvance, Target: 1}
	if !d.Matches(setClause, 'm', false) || d.Matches(setClause, 0, false) || d.Matches(setClause, -1, false) {
		t.Errorf("set clause matching wrong")
	}
	if d.Matches(setClause, 0, true) {
		t.Errorf("set clause with lookahead 0 at eof should not match this set")
	}
	// Range clause: inclusive boundaries, outside false, and lookahead 0 (eof)
	// fires when the range contains 0.
	rangeClause := &lang.DFAClause{SetID: -1, Ranges: []lang.CharRange{{Lo: 'a', Hi: 'c'}}, Action: lang.DFAActionAdvance, Target: 1}
	if !d.Matches(rangeClause, 'a', false) || !d.Matches(rangeClause, 'c', false) ||
		d.Matches(rangeClause, 'd', false) || d.Matches(rangeClause, '`', false) {
		t.Errorf("range clause matching wrong")
	}
	zeroRange := &lang.DFAClause{SetID: -1, Ranges: []lang.CharRange{{Lo: 0, Hi: 0}}, Action: lang.DFAActionAccept, Symbol: 1}
	if !d.Matches(zeroRange, 0, false) || !d.Matches(zeroRange, 0, true) || d.Matches(zeroRange, 1, false) {
		t.Errorf("range clause with lookahead 0 should match at eof too")
	}
}

func TestCStringNUL(t *testing.T) {
	toks, err := tokenize([]byte(`{"a\0b", "\0", "q\"r", "\n", "ab" "cd"}`))
	if err != nil {
		t.Fatal(err)
	}
	p := &tparser{toks: toks}
	list, err := p.parseInitializer()
	if err != nil {
		t.Fatalf("parseInitializer: %v", err)
	}
	if list.kind != valList || len(list.items) != 5 {
		t.Fatalf("expected 5 list items, got kind %d len %d", list.kind, len(list.items))
	}
	got := make([]string, 0, len(list.items))
	for i, it := range list.items {
		s, err := cString(it.val)
		if err != nil {
			t.Fatalf("cString %d: %v", i, err)
		}
		got = append(got, s)
	}
	want := []string{"a", "", `q"r`, "\n", "abcd"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("cString = %q, want %q", got, want)
	}
}

func pinnedParserC() string {
	if p := os.Getenv("TREESITTER_GRAMMAR_PARSER_C"); p != "" {
		return p
	}
	return filepath.Join("..", "..", "..", "..", "testdata", "grammar", "tree-sitter-go", "parser.c")
}

//nolint:gocognit // ported M6 pinned-grammar extraction assertions
func TestPinnedGoGrammar(t *testing.T) {
	path := pinnedParserC()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("vendored tree-sitter-go parser.c is required (TREESITTER_GRAMMAR_PARSER_C or default %s): %v", path, err)
	}
	res, err := Extract(src)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	l := res.Language

	if l.ABIVersion != 15 || l.Name != "go" ||
		l.Metadata != (lang.LanguageMetadata{Major: 0, Minor: 25, Patch: 0}) {
		t.Errorf("header = abi %d name %q meta %+v", l.ABIVersion, l.Name, l.Metadata)
	}
	if l.SymbolCount != 214 || l.AliasCount != 5 || l.NumSymbols() != 219 || l.TokenCount != 95 ||
		l.StateCount != 1442 || l.LargeStateCount != 29 || l.FieldCount != 35 ||
		l.ProductionIDCount != 111 || l.SupertypeCount != 4 || l.MaxReservedWordSetSize != 25 ||
		l.MaxAliasSequenceLength != 9 || l.KeywordCaptureToken != 1 {
		t.Errorf("counts mismatch: %+v", l)
	}
	if l.ReservedWordRows != 8 || len(l.ReservedWords) != 200 {
		t.Errorf("reserved words: rows %d len %d", l.ReservedWordRows, len(l.ReservedWords))
	}
	if len(l.SymbolNames) != 219 || len(l.SymbolMetadataTable) != 219 || len(l.PublicSymbolMap) != 219 {
		t.Errorf("symbol table lengths wrong")
	}
	if res.Stats.ActionSlots != 3053 || res.Stats.ActionEntries != 1482 || res.Stats.ActionCount != 1571 {
		t.Errorf("action totals = %d slots, %d entries, %d actions", res.Stats.ActionSlots, res.Stats.ActionEntries, res.Stats.ActionCount)
	}
	if res.Stats.SmallTableLen != 62444 || res.Stats.SmallMapLen != 1413 || res.Stats.SmallWalkLen != 62444 {
		t.Errorf("small table stats = %+v", res.Stats)
	}
	if res.Stats.CharsetRanges["sym_identifier_character_set_1"] != 685 ||
		res.Stats.CharsetRanges["sym_identifier_character_set_2"] != 800 ||
		res.Stats.CharsetRanges["sym_rune_literal_character_set_1"] != 11 {
		t.Errorf("charset ranges = %v", res.Stats.CharsetRanges)
	}
	// Unconditional ACCEPT_TOKEN clauses carry the explicit Unconditional flag
	// and no inline ranges (106 in ts_lex, 32 in ts_lex_keywords), so the
	// inline range totals are the M0 structural totals 558 and 130.
	wantLex := DFAStats{States: 165, Clauses: 570, Transitions: 459, Ranges: 6164, AcceptStates: 106, EOFStates: 5, SetRefs: 9, InlineRanges: 558}
	wantKw := DFAStats{States: 129, Clauses: 161, Transitions: 129, Ranges: 130, AcceptStates: 32, EOFStates: 0, SetRefs: 0, InlineRanges: 130}
	if res.Stats.Lex != wantLex {
		t.Errorf("ts_lex stats = %+v, want %+v", res.Stats.Lex, wantLex)
	}
	if res.Stats.Keywords != wantKw {
		t.Errorf("ts_lex_keywords stats = %+v, want %+v", res.Stats.Keywords, wantKw)
	}

	// Spot accessor answers (the full state x symbol equality is cmd/verify).
	if got := l.Lookup(0, lang.SymbolEnd); got != 1 {
		t.Errorf("Lookup(0, end) = %d, want 1", got)
	}
	te := l.TableEntry(0, lang.SymbolEnd)
	if te.Reusable || len(te.Actions) != 1 || te.Actions[0].Type != lang.ActionRecover {
		t.Errorf("TableEntry(0, end) = %+v", te)
	}
	if got := l.LexModeForState(0); got != (lang.LexerMode{}) {
		t.Errorf("LexModeForState(0) = %+v", got)
	}
	if got := l.LexModeForState(1); got != (lang.LexerMode{LexState: 58, ExternalLexState: 0, ReservedWordSetID: 1}) {
		t.Errorf("LexModeForState(1) = %+v", got)
	}
	if got := l.SymbolForName("identifier", true); got != 1 {
		t.Errorf("SymbolForName(identifier, true) = %d", got)
	}
	if got := l.SymbolForName("ERROR", true); got != lang.SymbolError {
		t.Errorf("SymbolForName(ERROR, true) = %d", got)
	}
	if got := l.SymbolForName("struct", false); got != 21 {
		t.Errorf("SymbolForName(struct, false) = %d", got)
	}
	if id := l.FieldIDForName("type"); id != 31 {
		t.Errorf("FieldIDForName(type) = %d", id)
	}
	if name, ok := l.FieldNameForID(31); !ok || name != "type" {
		t.Errorf("FieldNameForID(31) = %q,%v", name, ok)
	}
	if _, ok := l.FieldNameForID(0); ok {
		t.Errorf("FieldNameForID(0) should not be found")
	}
	if got := l.Supertypes(); !reflect.DeepEqual(got, []lang.Symbol{169, 140, 119, 138}) {
		t.Errorf("Supertypes = %v", got)
	}
	if subs := l.Subtypes(169); len(subs) != 25 {
		t.Errorf("Subtypes(169) len = %d", len(subs))
	}
	if got := l.SymbolSupertypes(61); !reflect.DeepEqual(got, []lang.Symbol{169}) {
		t.Errorf("SymbolSupertypes(61) = %v", got)
	}
	if l.AliasAt(0, 0) != 0 || l.AliasAt(1, 0) == 0 {
		t.Errorf("AliasAt(0,0)/(1,0) wrong: %d %d", l.AliasAt(0, 0), l.AliasAt(1, 0))
	}
	if !l.IsReservedWord(1, 21) {
		t.Errorf("struct should be reserved in state 1")
	}
	if l.IsReservedWord(0, 21) {
		t.Errorf("state 0 has no reserved word set")
	}
	// C checks equality before the zero terminator break; state 9 uses set 2
	// (short row), so symbol 0 matches the terminator cell in C as well.
	if !l.IsReservedWord(9, lang.SymbolEnd) {
		t.Errorf("state 9 / SymbolEnd should match C's equality-first loop")
	}
	if !l.StateIsPrimary(0) {
		t.Errorf("state 0 should be primary")
	}
	if l.Keywords == nil || len(l.Keywords.States) != 129 || len(l.Keywords.CharSets) != 0 {
		t.Errorf("keyword DFA shape wrong")
	}
	if l.Lex == nil || len(l.Lex.States) != 165 || len(l.Lex.CharSets) != 3 {
		t.Errorf("lex DFA shape wrong")
	}
	if c := l.Lex.States[0].Clauses[0]; !c.EOF || c.Action != lang.DFAActionAdvance || c.Target != 59 {
		t.Errorf("ts_lex state 0 clause 0 = %+v", c)
	}
	if !l.Lex.Matches(&l.Lex.States[0].Clauses[0], 0, true) {
		t.Errorf("ts_lex eof clause should match at eof")
	}
	// A standalone ACCEPT_TOKEN is modeled as an explicit Unconditional
	// clause (M0 encoded it with an empty range list; M1 as the full lookahead
	// domain; M2 keeps the explicit flag so a conditional-but-empty clause
	// stays non-matching).
	if c := l.Lex.States[59].Clauses[0]; c.Action != lang.DFAActionAccept ||
		c.Symbol != lang.SymbolEnd || !c.Unconditional || c.EOF ||
		c.SetID != -1 || len(c.Ranges) != 0 {
		t.Errorf("ts_lex state 59 unconditional accept clause = %+v", c)
	}
	if c := l.Lex.States[61].Clauses[0]; c.Action != lang.DFAActionAccept ||
		c.Symbol != 3 || !c.Unconditional || c.EOF ||
		c.SetID != -1 || len(c.Ranges) != 0 {
		t.Errorf("ts_lex state 61 unconditional accept clause = %+v (want anon_sym_SEMI=3)", c)
	}
	if c := l.Keywords.States[1].Clauses[0]; c.Action != lang.DFAActionAccept ||
		!c.Unconditional || c.EOF || c.SetID != -1 || len(c.Ranges) != 0 {
		t.Errorf("ts_lex_keywords state 1 unconditional accept clause = %+v", c)
	}
	for _, d := range []*lang.DFA{l.Lex, l.Keywords} {
		for s := range d.States {
			for ci := range d.States[s].Clauses {
				c := &d.States[s].Clauses[ci]
				if !c.EOF && !c.Unconditional && c.SetID < 0 && len(c.Ranges) == 0 {
					t.Errorf("DFA state %d clause %d has no matching condition", s, ci)
				}
			}
		}
	}

	// Artifact round-trip and determinism.
	prov := codec.Provenance{UpstreamSHA: testUpstreamSHA, GeneratorVersion: codec.GeneratorVersion}
	art, err := codec.Encode(l, prov)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	dec, err := codec.Decode(art)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if !reflect.DeepEqual(l, dec) {
		t.Fatalf("artifact round trip differs")
	}
	art2, err := codec.Encode(l, prov)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(art, art2) {
		t.Errorf("Encode is not deterministic")
	}
}
