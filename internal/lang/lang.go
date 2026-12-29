// Package lang holds the decoded tree-sitter language tables for ABI 15 and the
// runtime accessors ported from the pinned C runtime v0.27.3 (language.c and
// language.h). It is a leaf package: it imports only the standard library.
//
// The tables mirror the TSLanguage struct of tree-sitter's parser.h; lookups
// and fallback rules follow language.c line for line. Out-of-range arguments
// return zero values instead of reading out of bounds (the C code asserts or
// relies on caller discipline); the valid domain matches C exactly. A decoded
// Language is immutable after load; the compact artifact encoding and its
// validation live in the codec subpackage (internal/lang/codec).
package lang

// Symbol is a TSSymbol. SymbolEnd is ts_builtin_sym_end; the error symbols
// are the two's-complement values of (TSSymbol)-1 and (TSSymbol)-2 (parser.h:12-13).
type Symbol uint16

// State is a TSStateId.
type State uint16

// FieldID is a TSFieldId (1-based; 0 means no field).
type FieldID uint16

// Built-in symbol ids (parser.h:12-13); SymbolError and SymbolErrorRepeat are
// the two's-complement values of (TSSymbol)-1 and (TSSymbol)-2.
const (
	SymbolEnd         Symbol = 0
	SymbolError       Symbol = 0xFFFF // (TSSymbol)-1
	SymbolErrorRepeat Symbol = 0xFFFE // (TSSymbol)-2
)

// ABI versions from language.h:13-14 and api.h:29-35.
const (
	LanguageVersionSupported         = 15
	LanguageVersionWithPrimaryStates = 14
	LanguageVersionWithReservedWords = 15
	MinCompatibleLanguageVersion     = 13
)

// SymbolMetadata is TSSymbolMetadata (parser.h:40-44).
type SymbolMetadata struct {
	Visible   bool
	Named     bool
	Supertype bool
}

// SymbolType is TSSymbolType from api.h.
type SymbolType uint8

// SymbolType values (ts_symbol_type).
const (
	SymbolTypeRegular SymbolType = iota
	SymbolTypeAnonymous
	SymbolTypeSupertype
	SymbolTypeAuxiliary
)

// LexerMode is TSLexerMode (parser.h:88-92, ABI >= 15).
type LexerMode struct {
	LexState          uint16
	ExternalLexState  uint16
	ReservedWordSetID uint16
}

// FieldMapEntry is TSFieldMapEntry (parser.h:28-32). The C struct's child_index
// and inherited fields are emitted only when set; the extractor reconstructs
// the defaults (0, false).
type FieldMapEntry struct {
	FieldID    FieldID
	ChildIndex uint8
	Inherited  bool
}

// MapSlice is TSMapSlice (parser.h:35-38).
type MapSlice struct {
	Index  uint16
	Length uint16
}

// LanguageMetadata is TSLanguageMetadata (parser.h:21-25).
type LanguageMetadata struct {
	Major uint8
	Minor uint8
	Patch uint8
}

// ActionType is TSParseActionType (parser.h:59-64).
type ActionType uint8

// ActionType values (TSParseActionType).
const (
	ActionShift ActionType = iota
	ActionReduce
	ActionAccept
	ActionRecover
)

// Action is one TSParseAction union (parser.h:66-81).
type Action struct {
	Type ActionType

	// Shift fields.
	State      State
	Extra      bool
	Repetition bool

	// Reduce fields.
	Symbol            Symbol
	ChildCount        uint8
	DynamicPrecedence int16
	ProductionID      uint16
}

// ActionEntry is one ts_parse_actions entry: {count, reusable} followed by
// ActionCount actions. The slot index in the C array is the table value.
// ActionEntries in Language is indexed by that slot; only entry slots carry
// data. Zero ActionCount/Reusable represent the C entry at slot 0.
type ActionEntry struct {
	Reusable    bool
	ActionCount uint8
	Actions     []Action
}

// TableEntry is TableEntry (language.h:16-20).
type TableEntry struct {
	Actions  []Action
	Reusable bool
}

// CharRange is TSCharacterRange (parser.h:102-105), a closed interval of
// lookahead values. The extractor's interval domain is {-1} ∪ [0, 0x10FFFF]:
// -1 is TS_DECODE_ERROR (U_SENTINEL, unicode.h:39) and 0 is also the value at
// EOF (lexer.c:112); complements of negated grammar conditions include -1.
type CharRange struct {
	Lo int32
	Hi int32
}

// CharSet is a named character set from the generated parser.c (for example
// sym_identifier_character_set_1).
type CharSet struct {
	Ranges []CharRange
}

// DFAAction is the effect of one ordered lexer clause.
type DFAAction uint8

const (
	// DFAActionAdvance consumes one code point (skip=false) and switches to Target.
	DFAActionAdvance DFAAction = iota
	// DFAActionSkip consumes one code point with skip=true and switches to Target.
	DFAActionSkip
	// DFAActionAccept records Symbol and marks the token end, then continues
	// evaluating the remaining clauses of the state (ACCEPT_TOKEN does not return).
	DFAActionAccept
)

// DFAClause is one ordered rule of a generated lexer state. EOF clauses come
// from `if (eof) ADVANCE(n)` and match only when the lexer is at EOF; range
// clauses match on the current lookahead value (which is 0 at EOF, so a
// lookahead == 0 clause still fires at EOF when no eof clause precedes it).
//
// Unconditional marks a standalone `ACCEPT_TOKEN(sym);` statement (not inside
// an `if`): it matches every state entry, whatever the lookahead or eof flag
// (C executes it unconditionally, including lookahead 0 at EOF and -1 on a
// decode error). A conditional clause whose ranges are empty is NOT
// unconditional and never matches.
type DFAClause struct {
	EOF           bool
	Unconditional bool
	SetID         int32       // >= 0: use DFA.CharSets[SetID]; -1: use Ranges
	Ranges        []CharRange // sorted, disjoint, within [-1, 0x10FFFF] when SetID == -1
	Action        DFAAction
	Target        uint16 // Advance/Skip
	Symbol        Symbol // Accept
}

// DFAState is one `case N:` of a generated ts_lex/ts_lex_keywords switch.
type DFAState struct {
	Clauses []DFAClause
}

// DFA is a generated lexer state machine.
type DFA struct {
	States   []DFAState
	CharSets []CharSet
}

// Language is the decoded TSLanguage for ABI 15. Field names follow the C
// struct (parser.h:107-152). The artifact codec that encodes and decodes it
// lives in internal/lang/codec.
type Language struct {
	ABIVersion             uint32
	SymbolCount            uint32 // base symbols (not alias symbols)
	AliasCount             uint32
	TokenCount             uint32
	ExternalTokenCount     uint32
	StateCount             uint32
	LargeStateCount        uint32
	ProductionIDCount      uint32
	FieldCount             uint32
	MaxAliasSequenceLength uint16
	SupertypeCount         uint32
	MaxReservedWordSetSize uint16
	KeywordCaptureToken    Symbol
	Name                   string
	Metadata               LanguageMetadata

	SymbolNames              []string
	SymbolMetadataTable      []SymbolMetadata
	PublicSymbolMap          []Symbol
	FieldNames               []string // [0] is unused (NULL in C); ids are 1..FieldCount
	FieldMapSlices           []MapSlice
	FieldMapEntries          []FieldMapEntry
	AliasSequences           []Symbol // ProductionIDCount * MaxAliasSequenceLength
	AliasMap                 []Symbol // flat: sym, count, syms..., 0, ...
	PrimaryStateIDs          []State
	LexModes                 []LexerMode
	ReservedWords            []Symbol // ReservedWordRows * MaxReservedWordSetSize
	ReservedWordRows         int
	SupertypeSymbols         []Symbol
	SupertypeMapSlices       []MapSlice
	SupertypeMapEntries      []Symbol
	ParseTable               []uint16 // LargeStateCount * SymbolCount
	SmallParseTable          []uint16
	SmallParseTableMap       []uint32
	ActionEntries            []ActionEntry // indexed by parse-actions slot
	ExternalScannerSymbolMap []Symbol
	ExternalScannerStates    []bool
	ExternalScannerStateRows int

	Lex      *DFA
	Keywords *DFA
}

// ABI returns ts_language_abi_version.
func (l *Language) ABI() uint32 { return l.ABIVersion }

// NumSymbols returns ts_language_symbol_count: symbol_count + alias_count.
func (l *Language) NumSymbols() int { return int(l.SymbolCount + l.AliasCount) }

// NumStates returns ts_language_state_count.
func (l *Language) NumStates() int { return int(l.StateCount) }

// NumFields returns ts_language_field_count.
func (l *Language) NumFields() int { return int(l.FieldCount) }

// LanguageName returns ts_language_name (ABI >= 15 only).
func (l *Language) LanguageName() (string, bool) {
	if l.ABIVersion < LanguageVersionWithReservedWords {
		return "", false
	}
	return l.Name, true
}

// LanguageMetadata returns ts_language_metadata (ABI >= 15 only).
func (l *Language) LanguageMetadata() (LanguageMetadata, bool) {
	if l.ABIVersion < LanguageVersionWithReservedWords {
		return LanguageMetadata{}, false
	}
	return l.Metadata, true
}

// contains reports whether x lies in one of the sorted disjoint ranges.
// Same binary search as C set_contains (parser.h:154-170).
func contains(ranges []CharRange, x int32) bool {
	index := 0
	size := len(ranges) - index
	for size > 1 {
		half := size / 2
		mid := index + half
		r := ranges[mid]
		if x >= r.Lo && x <= r.Hi {
			return true
		} else if x > r.Hi {
			index = mid
		}
		size -= half
	}
	if len(ranges) == 0 {
		return false
	}
	r := ranges[index]
	return x >= r.Lo && x <= r.Hi
}

// Lookup mirrors the static inline ts_language_lookup (language.h:82-102).
// A large state indexes parse_table directly; a small state walks groups in
// small_parse_table starting at small_parse_table_map[state-large_state_count].
//
//nolint:gocognit,nestif // ported M6 lang lookup: spike-verified logic kept identical for parity
func (l *Language) Lookup(state State, symbol Symbol) uint16 {
	if uint32(state) >= l.StateCount || uint32(symbol) >= l.SymbolCount {
		return 0
	}
	if uint32(state) >= l.LargeStateCount {
		m := uint32(state) - l.LargeStateCount
		if int(m) >= len(l.SmallParseTableMap) {
			return 0
		}
		p := uint64(l.SmallParseTableMap[m])
		if p >= uint64(len(l.SmallParseTable)) {
			return 0
		}
		table := l.SmallParseTable
		groupCount := uint64(table[p])
		p++
		for g := uint64(0); g < groupCount; g++ {
			if p+1 >= uint64(len(table)) {
				return 0
			}
			sectionValue := table[p]
			symbolCount := uint64(table[p+1])
			p += 2
			for j := uint64(0); j < symbolCount; j++ {
				if p >= uint64(len(table)) {
					return 0
				}
				if table[p] == uint16(symbol) {
					return sectionValue
				}
				p++
			}
		}
		return 0
	}
	idx := uint64(state)*uint64(l.SymbolCount) + uint64(symbol)
	if idx >= uint64(len(l.ParseTable)) {
		return 0
	}
	return l.ParseTable[idx]
}

// TableEntry mirrors ts_language_table_entry (language.c:162-180). For the
// error and repeated-error symbols it returns the empty entry; otherwise the
// table value is an index into the parse actions.
func (l *Language) TableEntry(state State, symbol Symbol) TableEntry {
	if symbol == SymbolError || symbol == SymbolErrorRepeat {
		return TableEntry{}
	}
	if uint32(symbol) >= l.TokenCount {
		return TableEntry{}
	}
	slot := l.Lookup(state, symbol)
	if int(slot) >= len(l.ActionEntries) {
		return TableEntry{}
	}
	e := l.ActionEntries[slot]
	return TableEntry{Actions: e.Actions, Reusable: e.Reusable}
}

// HasActions mirrors ts_language_has_actions (language.h:104-106).
func (l *Language) HasActions(state State, symbol Symbol) bool {
	return l.Lookup(state, symbol) != 0
}

// NextState mirrors ts_language_next_state (language.c:236-261).
//
//nolint:nestif // ported M6 lang lookup: spike-verified logic kept identical for parity
func (l *Language) NextState(state State, symbol Symbol) State {
	if symbol == SymbolError || symbol == SymbolErrorRepeat ||
		uint32(symbol) >= l.SymbolCount || uint32(state) >= l.StateCount {
		return 0
	}
	if uint32(symbol) < l.TokenCount {
		entry := l.TableEntry(state, symbol)
		if len(entry.Actions) > 0 {
			a := entry.Actions[len(entry.Actions)-1]
			if a.Type == ActionShift {
				if a.Extra {
					return state
				}
				return a.State
			}
		}
		return 0
	}
	return State(l.Lookup(state, symbol))
}

// LexModeForState mirrors ts_language_lex_mode_for_state (language.c:182-196)
// for ABI 15. ABI 14's smaller TSLexMode layout is out of the M0 slice.
func (l *Language) LexModeForState(state State) LexerMode {
	if l.ABIVersion < 15 || uint32(state) >= l.StateCount || int(state) >= len(l.LexModes) {
		return LexerMode{}
	}
	return l.LexModes[state]
}

// SymbolMetadata mirrors ts_language_symbol_metadata (language.c:215-226).
func (l *Language) SymbolMetadata(symbol Symbol) SymbolMetadata {
	if symbol == SymbolError {
		return SymbolMetadata{Visible: true, Named: true}
	}
	if symbol == SymbolErrorRepeat {
		return SymbolMetadata{}
	}
	if int(symbol) >= len(l.SymbolMetadataTable) {
		return SymbolMetadata{}
	}
	return l.SymbolMetadataTable[symbol]
}

// PublicSymbol mirrors ts_language_public_symbol (language.c:228-234).
func (l *Language) PublicSymbol(symbol Symbol) Symbol {
	if symbol == SymbolError {
		return symbol
	}
	if int(symbol) >= len(l.PublicSymbolMap) {
		return 0
	}
	return l.PublicSymbolMap[symbol]
}

// SymbolName mirrors ts_language_symbol_name (language.c:263-276).
func (l *Language) SymbolName(symbol Symbol) (string, bool) {
	if symbol == SymbolError {
		return "ERROR", true
	}
	if symbol == SymbolErrorRepeat {
		return "_ERROR", true
	}
	if int(symbol) < l.NumSymbols() && int(symbol) < len(l.SymbolNames) {
		return l.SymbolNames[symbol], true
	}
	return "", false
}

// SymbolForName mirrors ts_language_symbol_for_name (language.c:278-295).
func (l *Language) SymbolForName(name string, isNamed bool) Symbol {
	if isNamed && name == "ERROR" {
		return SymbolError
	}
	//nolint:gosec // ported M6 lang loop: C iterates symbol ids, which are uint16 (TSSymbol)
	count := uint16(l.NumSymbols())
	for i := 0; i < int(count); i++ {
		m := l.SymbolMetadata(Symbol(i))
		if (!m.Visible && !m.Supertype) || m.Named != isNamed {
			continue
		}
		if i < len(l.SymbolNames) && l.SymbolNames[i] == name {
			return l.PublicSymbol(Symbol(i))
		}
	}
	return 0
}

// SymbolType mirrors ts_language_symbol_type (language.c:297-311).
func (l *Language) SymbolType(symbol Symbol) SymbolType {
	m := l.SymbolMetadata(symbol)
	switch {
	case m.Named && m.Visible:
		return SymbolTypeRegular
	case m.Visible:
		return SymbolTypeAnonymous
	case m.Supertype:
		return SymbolTypeSupertype
	default:
		return SymbolTypeAuxiliary
	}
}

// FieldNameForID mirrors ts_language_field_name_for_id (language.c:313-323).
// The C array has field_count+1 entries with index 0 = NULL, so id 0 yields
// NULL (not found here).
func (l *Language) FieldNameForID(id FieldID) (string, bool) {
	if l.FieldCount == 0 || id == 0 || uint32(id) > l.FieldCount || int(id) >= len(l.FieldNames) {
		return "", false
	}
	return l.FieldNames[id], true
}

// FieldIDForName mirrors ts_language_field_id_for_name (language.c:325-343).
// The C loop scans field_names[1..count] in order; exact equality gives the
// same result as its prefix comparison plus length check.
func (l *Language) FieldIDForName(name string) FieldID {
	//nolint:gosec // ported M6 lang loop: C iterates field ids, which are uint16 (TSFieldId)
	count := uint16(l.FieldCount)
	for i := 1; i < int(count)+1; i++ {
		if i < len(l.FieldNames) && l.FieldNames[i] == name {
			return FieldID(i)
		}
	}
	return 0
}

// FieldMap mirrors ts_language_field_map (language.h:243-258).
func (l *Language) FieldMap(productionID uint32) []FieldMapEntry {
	if l.FieldCount == 0 {
		return nil
	}
	if int(productionID) >= len(l.FieldMapSlices) {
		return nil
	}
	s := l.FieldMapSlices[productionID]
	start := uint64(s.Index)
	end := start + uint64(s.Length)
	if end > uint64(len(l.FieldMapEntries)) {
		return nil
	}
	return l.FieldMapEntries[start:end]
}

// AliasAt mirrors ts_language_alias_at (language.h:233-241).
func (l *Language) AliasAt(productionID, childIndex uint32) Symbol {
	if productionID == 0 || productionID >= l.ProductionIDCount ||
		childIndex >= uint32(l.MaxAliasSequenceLength) {
		return 0
	}
	idx := uint64(productionID)*uint64(l.MaxAliasSequenceLength) + uint64(childIndex)
	if idx >= uint64(len(l.AliasSequences)) {
		return 0
	}
	return l.AliasSequences[idx]
}

// AliasSequence mirrors ts_language_alias_sequence (language.h:224-231):
// production id 0 has no alias sequence (NULL in C).
func (l *Language) AliasSequence(productionID uint32) []Symbol {
	if productionID == 0 || productionID >= l.ProductionIDCount ||
		l.MaxAliasSequenceLength == 0 {
		return nil
	}
	start := uint64(productionID) * uint64(l.MaxAliasSequenceLength)
	end := start + uint64(l.MaxAliasSequenceLength)
	if end > uint64(len(l.AliasSequences)) {
		return nil
	}
	return l.AliasSequences[start:end]
}

// AliasesForSymbol mirrors ts_language_aliases_for_symbol (language.h:260-281).
func (l *Language) AliasesForSymbol(original Symbol) []Symbol {
	if int(original) >= len(l.PublicSymbolMap) {
		return nil
	}
	start, end := -1, -1
	idx := 0
	for idx < len(l.AliasMap) {
		symbol := l.AliasMap[idx]
		idx++
		if symbol == 0 || symbol > original {
			break
		}
		if idx >= len(l.AliasMap) {
			break
		}
		count := int(l.AliasMap[idx])
		idx++
		if symbol == original {
			if idx+count <= len(l.AliasMap) {
				start, end = idx, idx+count
			}
			break
		}
		idx += count
	}
	if start >= 0 {
		return l.AliasMap[start:end]
	}
	return []Symbol{l.PublicSymbolMap[original]}
}

// IsReservedWord mirrors ts_language_is_reserved_word (language.c:198-213).
// The order of the C checks is preserved on purpose: equality is tested before
// the zero terminator break, so for a short reserved-word row symbol 0
// (ts_builtin_sym_end) matches the terminator cell. The C oracle returns the
// same answer (verified for all states x symbols; e.g. state 9 uses set 2).
func (l *Language) IsReservedWord(state State, symbol Symbol) bool {
	mode := l.LexModeForState(state)
	if mode.ReservedWordSetID > 0 {
		start := uint32(mode.ReservedWordSetID) * uint32(l.MaxReservedWordSetSize)
		end := start + uint32(l.MaxReservedWordSetSize)
		for i := start; i < end; i++ {
			if int(i) >= len(l.ReservedWords) {
				break
			}
			if l.ReservedWords[i] == symbol {
				return true
			}
			if l.ReservedWords[i] == 0 {
				break
			}
		}
	}
	return false
}

// Supertypes mirrors ts_language_supertypes (language.c:117-125).
func (l *Language) Supertypes() []Symbol {
	if l.ABIVersion < LanguageVersionWithReservedWords {
		return nil
	}
	n := int(l.SupertypeCount)
	if n > len(l.SupertypeSymbols) {
		n = len(l.SupertypeSymbols)
	}
	return l.SupertypeSymbols[:n]
}

// Subtypes mirrors ts_language_subtypes (language.c:127-144).
func (l *Language) Subtypes(supertype Symbol) []Symbol {
	if l.ABIVersion < LanguageVersionWithReservedWords ||
		int(supertype) >= l.NumSymbols() || !l.SymbolMetadata(supertype).Supertype {
		return nil
	}
	if int(supertype) >= len(l.SupertypeMapSlices) {
		return nil
	}
	s := l.SupertypeMapSlices[supertype]
	start := uint64(s.Index)
	end := start + uint64(s.Length)
	if end > uint64(len(l.SupertypeMapEntries)) {
		return nil
	}
	return l.SupertypeMapEntries[start:end]
}

// SymbolSupertypes returns the ordered supertypes of symbol from the language
// relation: every supertype in ts_language_supertypes order whose subtype list
// contains symbol. This is the `supertypes` column of the S7 node table
// (protocol §15 S7); the C harness derives it the same way (harness.c
// buf_append_symbol_supertypes).
func (l *Language) SymbolSupertypes(symbol Symbol) []Symbol {
	var out []Symbol
	for _, st := range l.Supertypes() {
		for _, sub := range l.Subtypes(st) {
			if sub == symbol {
				out = append(out, st)
				break
			}
		}
	}
	return out
}

// StateIsPrimary mirrors ts_language_state_is_primary (language.h:202-211).
func (l *Language) StateIsPrimary(state State) bool {
	if l.ABIVersion < LanguageVersionWithPrimaryStates {
		return true
	}
	if uint32(state) >= l.StateCount || int(state) >= len(l.PrimaryStateIDs) {
		return true
	}
	return state == l.PrimaryStateIDs[state]
}

// EnabledExternalTokens mirrors ts_language_enabled_external_tokens
// (language.h:213-222). externalScannerState 0 has no whitelist (NULL in C).
func (l *Language) EnabledExternalTokens(externalScannerState uint32) []bool {
	if externalScannerState == 0 || l.ExternalTokenCount == 0 {
		return nil
	}
	start := uint64(l.ExternalTokenCount) * uint64(externalScannerState)
	end := start + uint64(l.ExternalTokenCount)
	if end > uint64(len(l.ExternalScannerStates)) {
		return nil
	}
	return l.ExternalScannerStates[start:end]
}

// DFAContains reports whether lookahead x is in a clause's character set.
func (d *DFA) DFAContains(c *DFAClause, x int32) bool {
	if c.SetID >= 0 {
		if int(c.SetID) >= len(d.CharSets) {
			return false
		}
		return contains(d.CharSets[c.SetID].Ranges, x)
	}
	return contains(c.Ranges, x)
}

// Matches reports whether clause c fires for the given lookahead and eof flag
// (see DFAClause for the eof/lookahead interplay). Unconditional clauses match
// on every entry; a conditional clause with no ranges/set does not match.
func (d *DFA) Matches(c *DFAClause, lookahead int32, eof bool) bool {
	if c.Unconditional {
		return true
	}
	if c.EOF {
		return eof
	}
	return d.DFAContains(c, lookahead)
}
