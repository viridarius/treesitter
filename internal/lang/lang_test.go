package lang

import (
	"reflect"
	"testing"
)

// testLanguage is a small hand-built ABI 15 language exercising every accessor.
func testLanguage() *Language {
	return &Language{
		ABIVersion: 15, SymbolCount: 4, AliasCount: 2, TokenCount: 3, ExternalTokenCount: 1,
		StateCount: 3, LargeStateCount: 2, ProductionIDCount: 2, FieldCount: 2,
		MaxAliasSequenceLength: 2, SupertypeCount: 1, MaxReservedWordSetSize: 3, KeywordCaptureToken: 1,
		Name: "tiny", Metadata: LanguageMetadata{Major: 1, Minor: 2, Patch: 3},
		SymbolNames: []string{"end", "id", "if", "expr", "alias_a", "alias_b"},
		SymbolMetadataTable: []SymbolMetadata{
			{Visible: false, Named: true},                   // 0 end: auxiliary
			{Visible: true, Named: true},                    // 1 id: regular
			{Visible: true, Named: false},                   // 2 if: anonymous
			{Visible: false, Named: false, Supertype: true}, // 3 expr: supertype
			{Visible: true, Named: true},                    // 4 alias_a
			{Visible: true, Named: true},                    // 5 alias_b
		},
		PublicSymbolMap: []Symbol{0, 1, 2, 3, 4, 5},
		FieldNames:      []string{"", "left", "right"},
		FieldMapSlices:  []MapSlice{{Index: 0, Length: 1}, {Index: 1, Length: 1}},
		FieldMapEntries: []FieldMapEntry{
			{FieldID: 1, ChildIndex: 0},
			{FieldID: 2, ChildIndex: 1, Inherited: true},
		},
		AliasSequences:      []Symbol{0, 0, 4, 0},
		AliasMap:            []Symbol{3, 1, 5, 0},
		PrimaryStateIDs:     []State{0, 1, 1},
		LexModes:            []LexerMode{{0, 0, 0}, {1, 0, 1}, {2, 0, 0}},
		ReservedWords:       []Symbol{0, 0, 0, 1, 2, 0},
		ReservedWordRows:    2,
		SupertypeSymbols:    []Symbol{3},
		SupertypeMapSlices:  []MapSlice{{}, {}, {}, {Index: 0, Length: 2}},
		SupertypeMapEntries: []Symbol{1, 2},
		ParseTable: []uint16{
			1, 4, 0, 2, // state 0: end->slot1, id->slot4, if->0, expr->state2
			0, 6, 0, 1, // state 1: id->slot6, expr->state1
		},
		// state 2 small block: group_count=1, section=7, symbol_count=2, symbols 3 and 0
		SmallParseTable:    []uint16{1, 7, 2, 3, 0},
		SmallParseTableMap: []uint32{0},
		ActionEntries: []ActionEntry{
			{},
			{Reusable: true, ActionCount: 2, Actions: []Action{
				{Type: ActionShift, State: 3, Repetition: true},
				{Type: ActionReduce, Symbol: 2, ChildCount: 1, DynamicPrecedence: -1, ProductionID: 1},
			}},
			{}, {}, // slots 2,3 = actions of slot 1
			{Reusable: false, ActionCount: 1, Actions: []Action{
				{Type: ActionShift, Extra: true},
			}},
			{}, // slot 5 = action of slot 4
			{Reusable: true, ActionCount: 1, Actions: []Action{{Type: ActionAccept}}},
			{}, // slot 7 = action of slot 6
		},
		ExternalScannerSymbolMap: []Symbol{1},
		ExternalScannerStates:    []bool{false, true},
		ExternalScannerStateRows: 2,
		Lex: &DFA{
			CharSets: []CharSet{{Ranges: []CharRange{{Lo: -1, Hi: -1}, {Lo: 'a', Hi: 'z'}}}},
			States: []DFAState{{Clauses: []DFAClause{
				{EOF: true, SetID: -1, Action: DFAActionAdvance, Target: 1},
				{SetID: 0, Action: DFAActionAdvance, Target: 2},
				{SetID: -1, Ranges: []CharRange{{Lo: 0, Hi: 0}}, Action: DFAActionAccept, Symbol: 2},
			}}},
		},
	}
}

func TestLookup(t *testing.T) {
	l := testLanguage()
	cases := []struct {
		state State
		sym   Symbol
		want  uint16
	}{
		{0, 0, 1}, {0, 1, 4}, {0, 2, 0}, {0, 3, 2},
		{1, 0, 0}, {1, 1, 6}, {1, 3, 1},
		{2, 3, 7}, {2, 0, 7}, {2, 1, 0}, {2, 2, 0},
		{3, 0, 0}, // state out of range
		{0, 4, 0}, // symbol >= SymbolCount (alias symbol is not in the parse table)
	}
	for _, c := range cases {
		if got := l.Lookup(c.state, c.sym); got != c.want {
			t.Errorf("Lookup(%d,%d) = %d, want %d", c.state, c.sym, got, c.want)
		}
	}
}

func TestTableEntryAndNextState(t *testing.T) {
	l := testLanguage()
	te := l.TableEntry(0, 0)
	if !te.Reusable || len(te.Actions) != 2 {
		t.Fatalf("TableEntry(0,0) = %+v", te)
	}
	if te.Actions[0] != (Action{Type: ActionShift, State: 3, Repetition: true}) {
		t.Errorf("action 0 = %+v", te.Actions[0])
	}
	if te.Actions[1] != (Action{Type: ActionReduce, Symbol: 2, ChildCount: 1, DynamicPrecedence: -1, ProductionID: 1}) {
		t.Errorf("action 1 = %+v", te.Actions[1])
	}
	if e := l.TableEntry(0, 2); e.Reusable || len(e.Actions) != 0 {
		t.Errorf("empty cell entry = %+v", e)
	}
	if e := l.TableEntry(0, SymbolError); len(e.Actions) != 0 || e.Reusable {
		t.Errorf("error symbol entry = %+v", e)
	}
	if e := l.TableEntry(0, 3); len(e.Actions) != 0 {
		t.Errorf("non-terminal symbol entry = %+v", e)
	}

	// NextState takes the last action of a terminal's action list: slot 1 ends
	// with a reduce, so state 0 on end is 0; an extra shift returns the same state.
	checks := []struct {
		state State
		sym   Symbol
		want  State
	}{
		{0, 0, 0}, {0, 1, 0}, {1, 1, 0},
		{0, 3, 2}, // non-terminal: table value is the successor state
		{1, 3, 1},
		{0, 2, 0}, // no entry
		{0, SymbolError, 0}, {0, SymbolErrorRepeat, 0},
		{0, 4, 0}, // alias symbol >= SymbolCount
		{3, 0, 0}, // state out of range
	}
	for _, c := range checks {
		if got := l.NextState(c.state, c.sym); got != c.want {
			t.Errorf("NextState(%d,%d) = %d, want %d", c.state, c.sym, got, c.want)
		}
	}
	if !l.HasActions(0, 0) || l.HasActions(0, 2) {
		t.Errorf("HasActions mismatch")
	}

	// A terminal whose last action is a plain shift returns the shift state.
	l2 := testLanguage()
	l2.ActionEntries[1] = ActionEntry{Reusable: true, ActionCount: 1, Actions: []Action{{Type: ActionShift, State: 2}}}
	if got := l2.NextState(0, 0); got != 2 {
		t.Errorf("NextState plain shift = %d, want 2", got)
	}
}

//nolint:gocognit // table-driven accessor test ported from M6
func TestSymbolAccessors(t *testing.T) {
	l := testLanguage()
	if l.NumSymbols() != 6 || l.NumStates() != 3 || l.NumFields() != 2 || l.ABI() != 15 {
		t.Errorf("scalar accessors wrong")
	}
	if n, ok := l.LanguageName(); !ok || n != "tiny" {
		t.Errorf("LanguageName = %q,%v", n, ok)
	}
	if m, ok := l.LanguageMetadata(); !ok || m != (LanguageMetadata{1, 2, 3}) {
		t.Errorf("LanguageMetadata = %+v,%v", m, ok)
	}
	if m := l.SymbolMetadata(SymbolError); !m.Visible || !m.Named || m.Supertype {
		t.Errorf("metadata(ERROR) = %+v", m)
	}
	if m := l.SymbolMetadata(SymbolErrorRepeat); m.Visible || m.Named || m.Supertype {
		t.Errorf("metadata(_ERROR) = %+v", m)
	}
	if m := l.SymbolMetadata(3); !m.Supertype || m.Visible || m.Named {
		t.Errorf("metadata(3) = %+v", m)
	}
	if l.PublicSymbol(SymbolError) != SymbolError {
		t.Errorf("PublicSymbol(ERROR) wrong")
	}
	if s, ok := l.SymbolName(SymbolError); !ok || s != "ERROR" {
		t.Errorf("SymbolName(ERROR) = %q,%v", s, ok)
	}
	if s, ok := l.SymbolName(SymbolErrorRepeat); !ok || s != "_ERROR" {
		t.Errorf("SymbolName(_ERROR) = %q,%v", s, ok)
	}
	if s, ok := l.SymbolName(4); !ok || s != "alias_a" {
		t.Errorf("SymbolName(4) = %q,%v", s, ok)
	}
	if _, ok := l.SymbolName(6); ok {
		t.Errorf("SymbolName(6) should not be found")
	}

	nameCases := []struct {
		name  string
		named bool
		want  Symbol
	}{
		{"ERROR", true, SymbolError},
		{"ERROR", false, 0},
		{"id", true, 1},
		{"id", false, 0},
		{"if", false, 2},
		{"if", true, 0},
		{"expr", false, 3}, // supertype is visible for lookup even with visible=false
		{"expr", true, 0},  // but not named
		{"alias_a", true, 4},
		{"", false, 0},
		{"nope", true, 0},
	}
	for _, c := range nameCases {
		if got := l.SymbolForName(c.name, c.named); got != c.want {
			t.Errorf("SymbolForName(%q,%v) = %d, want %d", c.name, c.named, got, c.want)
		}
	}

	typeCases := []struct {
		sym  Symbol
		want SymbolType
	}{
		{0, SymbolTypeAuxiliary}, {1, SymbolTypeRegular}, {2, SymbolTypeAnonymous},
		{3, SymbolTypeSupertype}, {SymbolError, SymbolTypeRegular}, {SymbolErrorRepeat, SymbolTypeAuxiliary},
	}
	for _, c := range typeCases {
		if got := l.SymbolType(c.sym); got != c.want {
			t.Errorf("SymbolType(%d) = %d, want %d", c.sym, got, c.want)
		}
	}
}

//nolint:gocognit // table-driven accessor test ported from M6
func TestFieldAliasReservedSupertype(t *testing.T) {
	l := testLanguage()
	if _, ok := l.FieldNameForID(0); ok {
		t.Errorf("FieldNameForID(0) should not be found")
	}
	if n, ok := l.FieldNameForID(1); !ok || n != "left" {
		t.Errorf("FieldNameForID(1) = %q,%v", n, ok)
	}
	if _, ok := l.FieldNameForID(3); ok {
		t.Errorf("FieldNameForID(3) should not be found")
	}
	if l.FieldIDForName("left") != 1 || l.FieldIDForName("right") != 2 || l.FieldIDForName("leftx") != 0 || l.FieldIDForName("") != 0 {
		t.Errorf("FieldIDForName mismatch")
	}
	if fm := l.FieldMap(0); len(fm) != 1 || fm[0] != (FieldMapEntry{FieldID: 1, ChildIndex: 0}) {
		t.Errorf("FieldMap(0) = %+v", fm)
	}
	if fm := l.FieldMap(1); len(fm) != 1 || fm[0] != (FieldMapEntry{FieldID: 2, ChildIndex: 1, Inherited: true}) {
		t.Errorf("FieldMap(1) = %+v", fm)
	}
	if fm := l.FieldMap(2); fm != nil {
		t.Errorf("FieldMap(2) = %+v", fm)
	}

	if l.AliasAt(0, 0) != 0 || l.AliasAt(1, 0) != 4 || l.AliasAt(1, 1) != 0 || l.AliasAt(2, 0) != 0 || l.AliasAt(1, 2) != 0 {
		t.Errorf("AliasAt mismatch")
	}
	if l.AliasSequence(0) != nil {
		t.Errorf("AliasSequence(0) should be nil")
	}
	if got := l.AliasSequence(1); !reflect.DeepEqual(got, []Symbol{4, 0}) {
		t.Errorf("AliasSequence(1) = %v", got)
	}
	if l.AliasSequence(2) != nil {
		t.Errorf("AliasSequence(2) should be nil")
	}
	if got := l.AliasesForSymbol(3); !reflect.DeepEqual(got, []Symbol{5}) {
		t.Errorf("AliasesForSymbol(3) = %v", got)
	}
	if got := l.AliasesForSymbol(1); !reflect.DeepEqual(got, []Symbol{1}) {
		t.Errorf("AliasesForSymbol(1) = %v", got)
	}

	if !l.IsReservedWord(1, 1) || !l.IsReservedWord(1, 2) || l.IsReservedWord(1, 3) {
		t.Errorf("IsReservedWord(state 1) mismatch")
	}
	if l.IsReservedWord(0, 1) || l.IsReservedWord(2, 1) {
		t.Errorf("IsReservedWord with set id 0 should be false")
	}
	// C checks equality before the zero terminator break (language.c:208-209),
	// so symbol 0 matches the terminator cell of a short reserved-word row.
	if !l.IsReservedWord(1, 0) {
		t.Errorf("IsReservedWord(1, SymbolEnd) should match C's equality-first loop")
	}

	if got := l.Supertypes(); !reflect.DeepEqual(got, []Symbol{3}) {
		t.Errorf("Supertypes = %v", got)
	}
	if got := l.Subtypes(3); !reflect.DeepEqual(got, []Symbol{1, 2}) {
		t.Errorf("Subtypes(3) = %v", got)
	}
	if l.Subtypes(1) != nil || l.Subtypes(SymbolError) != nil {
		t.Errorf("Subtypes of non-supertype should be nil")
	}
	if got := l.SymbolSupertypes(1); !reflect.DeepEqual(got, []Symbol{3}) {
		t.Errorf("SymbolSupertypes(1) = %v", got)
	}
	if got := l.SymbolSupertypes(2); !reflect.DeepEqual(got, []Symbol{3}) {
		t.Errorf("SymbolSupertypes(2) = %v", got)
	}
	if l.SymbolSupertypes(3) != nil || l.SymbolSupertypes(0) != nil {
		t.Errorf("SymbolSupertypes of non-subtype should be nil")
	}
	if !l.StateIsPrimary(0) || !l.StateIsPrimary(1) || l.StateIsPrimary(2) {
		t.Errorf("StateIsPrimary mismatch")
	}
	if l.EnabledExternalTokens(0) != nil {
		t.Errorf("EnabledExternalTokens(0) should be nil")
	}
	if got := l.EnabledExternalTokens(1); !reflect.DeepEqual(got, []bool{true}) {
		t.Errorf("EnabledExternalTokens(1) = %v", got)
	}
	if l.EnabledExternalTokens(2) != nil {
		t.Errorf("EnabledExternalTokens(2) out of range should be nil")
	}
}

func TestLexModeAndDFAMatches(t *testing.T) {
	l := testLanguage()
	if got := l.LexModeForState(1); got != (LexerMode{LexState: 1, ExternalLexState: 0, ReservedWordSetID: 1}) {
		t.Errorf("LexModeForState(1) = %+v", got)
	}
	if got := l.LexModeForState(9); got != (LexerMode{}) {
		t.Errorf("LexModeForState(out of range) = %+v", got)
	}
	d := l.Lex
	c0 := &d.States[0].Clauses[0]
	c1 := &d.States[0].Clauses[1]
	c2 := &d.States[0].Clauses[2]
	if !d.Matches(c0, 0, true) || d.Matches(c0, 0, false) {
		t.Errorf("eof clause matching wrong")
	}
	if d.Matches(c1, 0, false) || !d.Matches(c1, 'm', false) || !d.Matches(c1, -1, false) {
		t.Errorf("set clause matching wrong")
	}
	if !d.Matches(c2, 0, false) || d.Matches(c2, 1, false) {
		t.Errorf("range clause matching wrong")
	}
	// A range clause does not consult eof: lookahead 0 also matches at EOF.
	if !d.Matches(c2, 0, true) {
		t.Errorf("range clause at eof/lookahead 0 should match")
	}
}

func TestDFAUnconditionalMatches(t *testing.T) {
	l := testLanguage()
	uncond := &DFAClause{Unconditional: true, SetID: -1, Action: DFAActionAccept, Symbol: 2}
	d := l.Lex
	for _, lk := range []int32{-1, 0, 'a', 0x10FFFF} {
		for _, eof := range []bool{false, true} {
			if !d.Matches(uncond, lk, eof) {
				t.Errorf("unconditional Matches(%d, %v) = false, want true", lk, eof)
			}
		}
	}
	// A conditional-but-empty clause is different from Unconditional: never matches.
	empty := &DFAClause{SetID: -1, Action: DFAActionAccept, Symbol: 2}
	for _, lk := range []int32{-1, 0, 'a'} {
		for _, eof := range []bool{false, true} {
			if d.Matches(empty, lk, eof) {
				t.Errorf("conditional-but-empty Matches(%d, %v) = true, want false", lk, eof)
			}
		}
	}
}
