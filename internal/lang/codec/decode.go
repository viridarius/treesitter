package codec

import (
	"encoding/binary"
	"hash/crc32"
	"math"

	"github.com/viridarius/treesitter/internal/lang"
)

const (
	// maxLookaheadRange is the highest lookahead code point (0x10FFFF);
	// TS_DECODE_ERROR (-1) is the lowest value of the lookahead domain.
	maxLookaheadRange = int32(0x10FFFF)

	// maxDFAStates is the highest DFA state count a uint16 target can address.
	maxDFAStates = 1 << 16
)

// Conservative per-element allocation estimates charged against
// MaxDecodedBytes before a table slice is allocated.
const (
	sizeSymbolMetadata = 3
	sizeSymbol         = 2
	sizeStringHeader   = 16
	sizeCharRange      = 8
	sizeMapSlice       = 4
	sizeFieldMapEntry  = 4
	sizeLexerMode      = 6
	sizeActionEntry    = 32
	sizeAction         = 16
	sizeCharSet        = 24
	sizeDFAState       = 24
	sizeDFAClause      = 48
	sizeBool           = 1
)

type dec struct {
	b     []byte
	i     int
	err   *Error
	alloc uint64
}

func (d *dec) failf(format string, args ...any) {
	if d.err == nil {
		d.err = malformed(format, args...)
	}
}

func (d *dec) remaining() int { return len(d.b) - d.i }

// charge accounts allocation bytes against MaxDecodedBytes. It reports false
// (with the sticky error set) when the budget would be exceeded.
func (d *dec) charge(n uint64) bool {
	if n > uint64(MaxDecodedBytes)-d.alloc {
		d.failf("decoded tables exceed the %d byte allocation cap", MaxDecodedBytes)
		return false
	}
	d.alloc += n
	return true
}

//nolint:gosec // n and elemBytes come from countMin-bounded counts and constant element sizes.
func makeSlice[T any](d *dec, n, elemBytes int) []T {
	if d.err != nil || n == 0 {
		return nil
	}
	if !d.charge(uint64(n) * uint64(elemBytes)) {
		return nil
	}
	return make([]T, n)
}

func (d *dec) u() uint64 {
	if d.err != nil {
		return 0
	}
	v, n := binary.Uvarint(d.b[d.i:])
	if n <= 0 {
		d.failf("bad uvarint at %d", d.i)
		return 0
	}
	d.i += n
	return v
}

// s decodes a zigzag-encoded signed integer.
func (d *dec) s() int64 {
	u := d.u()
	return int64(u>>1) ^ -int64(u&1)
}

func (d *dec) u32(field string) uint32 {
	v := d.u()
	if d.err != nil {
		return 0
	}
	if v > math.MaxUint32 {
		d.failf("%s value %d does not fit uint32", field, v)
		return 0
	}
	return uint32(v)
}

func (d *dec) u16(field string) uint16 {
	v := d.u()
	if d.err != nil {
		return 0
	}
	if v > math.MaxUint16 {
		d.failf("%s value %d does not fit uint16", field, v)
		return 0
	}
	return uint16(v)
}

func (d *dec) c() byte {
	if d.err != nil {
		return 0
	}
	if d.i >= len(d.b) {
		d.failf("truncated byte at %d", d.i)
		return 0
	}
	v := d.b[d.i]
	d.i++
	return v
}

// flag reads a canonical boolean byte (0 or 1).
func (d *dec) flag() bool {
	v := d.c()
	if d.err != nil {
		return false
	}
	if v > 1 {
		d.failf("non-canonical boolean %d at %d", v, d.i-1)
		return false
	}
	return v != 0
}

// countMin reads an element count and rejects counts larger than the remaining
// input allows for elements that occupy at least minBytes each. This bounds
// every allocation by the validated remaining payload before makeSlice runs.
//
//nolint:gosec // count is bounded by remaining/minBytes, which fits int on supported platforms.
func (d *dec) countMin(minBytes int) int {
	n := d.u()
	if d.err != nil {
		return 0
	}
	if minBytes < 1 {
		minBytes = 1
	}
	if n > uint64(d.remaining()/minBytes) {
		d.failf("count %d exceeds remaining %d bytes (minimum %d bytes per item)", n, d.remaining(), minBytes)
		return 0
	}
	return int(n)
}

//nolint:gosec // n is bounded by the remaining payload, which fits uint64.
func (d *dec) bytes() []byte {
	n := d.countMin(1)
	if d.err != nil {
		return nil
	}
	if !d.charge(uint64(n)) {
		return nil
	}
	out := d.b[d.i : d.i+n]
	d.i += n
	return out
}

func (d *dec) str() string {
	b := d.bytes()
	if d.err != nil {
		return ""
	}
	return string(b)
}

func decodeRanges(d *dec) []lang.CharRange {
	n := d.countMin(2)
	if d.err != nil || n == 0 {
		return nil
	}
	out := makeSlice[lang.CharRange](d, n, sizeCharRange)
	if d.err != nil {
		return nil
	}
	var prevHi int64 = -2
	for i := 0; i < n; i++ {
		loRaw := d.u()
		span := d.u()
		if d.err != nil {
			return nil
		}
		if loRaw > uint64(maxLookaheadRange)+1 {
			d.failf("range lower bound %d outside [-1,%d]", loRaw, maxLookaheadRange)
			return nil
		}
		lo := int64(loRaw) - 1
		if span > uint64(maxLookaheadRange) {
			d.failf("range span %d exceeds %d", span, maxLookaheadRange)
			return nil
		}
		hi := lo + int64(span)
		if hi < lo || hi > int64(maxLookaheadRange) {
			d.failf("range [%d,%d] outside [-1,%d]", lo, hi, maxLookaheadRange)
			return nil
		}
		if lo <= prevHi {
			d.failf("ranges not sorted/disjoint at %d", i)
			return nil
		}
		out[i] = lang.CharRange{Lo: int32(lo), Hi: int32(hi)}
		prevHi = hi
	}
	return out
}

//nolint:gosec // setID is range-checked against the charset count before narrowing to int32.
func decodeClause(d *dec, dfa *lang.DFA, cl *lang.DFAClause) {
	flags := d.c()
	act := d.c()
	if d.err != nil {
		return
	}
	if flags & ^byte(3) != 0 {
		d.failf("unknown clause flags %#x", flags)
		return
	}
	if act > byte(lang.DFAActionAccept) {
		d.failf("unknown clause action %d", act)
		return
	}
	cl.EOF = flags&1 != 0
	cl.Unconditional = flags&2 != 0
	cl.Action = lang.DFAAction(act)
	cl.SetID = -1
	if cl.EOF && cl.Unconditional {
		d.failf("clause is both eof and unconditional")
		return
	}
	if cl.Unconditional && cl.Action != lang.DFAActionAccept {
		d.failf("unconditional clause action %d is not accept", act)
		return
	}
	if !cl.EOF && !cl.Unconditional {
		setID := d.s()
		if d.err != nil {
			return
		}
		if setID < -1 || setID >= int64(len(dfa.CharSets)) {
			d.failf("bad character set id %d", setID)
			return
		}
		cl.SetID = int32(setID)
		if setID < 0 {
			cl.Ranges = decodeRanges(d)
		}
	}
	if cl.Action == lang.DFAActionAccept {
		cl.Symbol = lang.Symbol(d.u16("clause symbol"))
	} else {
		cl.Target = d.u16("clause target")
	}
}

func decodeDFA(d *dec) *lang.DFA {
	present := d.c()
	if d.err != nil {
		return nil
	}
	if present == 0 {
		return nil
	}
	if present != 1 {
		d.failf("bad DFA presence flag %d", present)
		return nil
	}
	dfa := &lang.DFA{}
	dfa.CharSets = decodeCharSets(d)
	if d.err != nil {
		return nil
	}
	nStates := d.countMin(1)
	if d.err != nil {
		return nil
	}
	if nStates > maxDFAStates {
		d.failf("DFA state count %d exceeds %d", nStates, maxDFAStates)
		return nil
	}
	dfa.States = makeSlice[lang.DFAState](d, nStates, sizeDFAState)
	if d.err != nil {
		return nil
	}
	for i := 0; i < nStates; i++ {
		if !decodeDFAState(d, dfa, &dfa.States[i]) {
			return nil
		}
	}
	return dfa
}

func decodeCharSets(d *dec) []lang.CharSet {
	nSets := d.countMin(1)
	if d.err != nil {
		return nil
	}
	sets := makeSlice[lang.CharSet](d, nSets, sizeCharSet)
	if d.err != nil {
		return nil
	}
	for i := 0; i < nSets; i++ {
		sets[i].Ranges = decodeRanges(d)
		if d.err != nil {
			return nil
		}
	}
	return sets
}

func decodeDFAState(d *dec, dfa *lang.DFA, st *lang.DFAState) bool {
	nClauses := d.countMin(3)
	if d.err != nil {
		return false
	}
	st.Clauses = makeSlice[lang.DFAClause](d, nClauses, sizeDFAClause)
	if d.err != nil {
		return false
	}
	for j := 0; j < nClauses; j++ {
		decodeClause(d, dfa, &st.Clauses[j])
		if d.err != nil {
			return false
		}
	}
	return true
}

func decodeScalars(d *dec, l *lang.Language) {
	l.ABIVersion = d.u32("abi_version")
	l.SymbolCount = d.u32("symbol_count")
	l.AliasCount = d.u32("alias_count")
	l.TokenCount = d.u32("token_count")
	l.ExternalTokenCount = d.u32("external_token_count")
	l.StateCount = d.u32("state_count")
	l.LargeStateCount = d.u32("large_state_count")
	l.ProductionIDCount = d.u32("production_id_count")
	l.FieldCount = d.u32("field_count")
	l.MaxAliasSequenceLength = d.u16("max_alias_sequence_length")
	l.SupertypeCount = d.u32("supertype_count")
	l.MaxReservedWordSetSize = d.u16("max_reserved_word_set_size")
	l.KeywordCaptureToken = lang.Symbol(d.u16("keyword_capture_token"))
	l.Name = d.str()
	if d.err != nil {
		return
	}
	l.Metadata.Major = d.c()
	l.Metadata.Minor = d.c()
	l.Metadata.Patch = d.c()
}

func decodeSymbolTables(d *dec, l *lang.Language) {
	n := d.countMin(1)
	l.SymbolNames = makeSlice[string](d, n, sizeStringHeader)
	for i := range l.SymbolNames {
		l.SymbolNames[i] = d.str()
		if d.err != nil {
			return
		}
	}
	n = d.countMin(1)
	l.SymbolMetadataTable = makeSlice[lang.SymbolMetadata](d, n, sizeSymbolMetadata)
	for i := range l.SymbolMetadataTable {
		bits := d.c()
		if d.err != nil {
			return
		}
		if bits & ^byte(7) != 0 {
			d.failf("unknown symbol metadata bits %#x at index %d", bits, i)
			return
		}
		l.SymbolMetadataTable[i] = lang.SymbolMetadata{
			Visible:   bits&1 != 0,
			Named:     bits&2 != 0,
			Supertype: bits&4 != 0,
		}
	}
	n = d.countMin(1)
	l.PublicSymbolMap = makeSlice[lang.Symbol](d, n, sizeSymbol)
	for i := range l.PublicSymbolMap {
		l.PublicSymbolMap[i] = lang.Symbol(d.u16("public_symbol_map"))
	}
	n = d.countMin(1)
	l.FieldNames = makeSlice[string](d, n, sizeStringHeader)
	for i := range l.FieldNames {
		l.FieldNames[i] = d.str()
	}
}

// decodeStateAndFieldTables decodes the field, alias, state, lex-mode and
// supertype tables in the exact order of the M6 table encoder.
func decodeStateAndFieldTables(d *dec, l *lang.Language) {
	n := d.countMin(2)
	l.FieldMapSlices = makeSlice[lang.MapSlice](d, n, sizeMapSlice)
	for i := range l.FieldMapSlices {
		l.FieldMapSlices[i] = lang.MapSlice{
			Index:  d.u16("field_map_slice.index"),
			Length: d.u16("field_map_slice.length"),
		}
	}
	n = d.countMin(3)
	l.FieldMapEntries = makeSlice[lang.FieldMapEntry](d, n, sizeFieldMapEntry)
	for i := range l.FieldMapEntries {
		l.FieldMapEntries[i] = lang.FieldMapEntry{
			FieldID:    lang.FieldID(d.u16("field_map_entry.field_id")),
			ChildIndex: d.c(),
			Inherited:  d.flag(),
		}
	}
	n = d.countMin(1)
	l.AliasSequences = makeSlice[lang.Symbol](d, n, sizeSymbol)
	for i := range l.AliasSequences {
		l.AliasSequences[i] = lang.Symbol(d.u16("alias_sequences"))
	}
	n = d.countMin(1)
	l.AliasMap = makeSlice[lang.Symbol](d, n, sizeSymbol)
	for i := range l.AliasMap {
		l.AliasMap[i] = lang.Symbol(d.u16("alias_map"))
	}
	n = d.countMin(1)
	l.PrimaryStateIDs = makeSlice[lang.State](d, n, sizeSymbol)
	for i := range l.PrimaryStateIDs {
		l.PrimaryStateIDs[i] = lang.State(d.u16("primary_state_ids"))
	}
	n = d.countMin(3)
	l.LexModes = makeSlice[lang.LexerMode](d, n, sizeLexerMode)
	for i := range l.LexModes {
		l.LexModes[i] = lang.LexerMode{
			LexState:          d.u16("lex_mode.lex_state"),
			ExternalLexState:  d.u16("lex_mode.external_lex_state"),
			ReservedWordSetID: d.u16("lex_mode.reserved_word_set_id"),
		}
	}
	l.ReservedWordRows = d.countMin(1)
	n = d.countMin(1)
	l.ReservedWords = makeSlice[lang.Symbol](d, n, sizeSymbol)
	for i := range l.ReservedWords {
		l.ReservedWords[i] = lang.Symbol(d.u16("reserved_words"))
	}
	n = d.countMin(1)
	l.SupertypeSymbols = makeSlice[lang.Symbol](d, n, sizeSymbol)
	for i := range l.SupertypeSymbols {
		l.SupertypeSymbols[i] = lang.Symbol(d.u16("supertype_symbols"))
	}
	n = d.countMin(2)
	l.SupertypeMapSlices = makeSlice[lang.MapSlice](d, n, sizeMapSlice)
	for i := range l.SupertypeMapSlices {
		l.SupertypeMapSlices[i] = lang.MapSlice{
			Index:  d.u16("supertype_map_slice.index"),
			Length: d.u16("supertype_map_slice.length"),
		}
	}
	n = d.countMin(1)
	l.SupertypeMapEntries = makeSlice[lang.Symbol](d, n, sizeSymbol)
	for i := range l.SupertypeMapEntries {
		l.SupertypeMapEntries[i] = lang.Symbol(d.u16("supertype_map_entries"))
	}
}

func decodeParseTables(d *dec, l *lang.Language) {
	n := d.countMin(1)
	l.ParseTable = makeSlice[uint16](d, n, sizeSymbol)
	for i := range l.ParseTable {
		l.ParseTable[i] = d.u16("parse_table")
	}
	n = d.countMin(1)
	l.SmallParseTable = makeSlice[uint16](d, n, sizeSymbol)
	for i := range l.SmallParseTable {
		l.SmallParseTable[i] = d.u16("small_parse_table")
	}
	n = d.countMin(1)
	l.SmallParseTableMap = makeSlice[uint32](d, n, 4)
	for i := range l.SmallParseTableMap {
		l.SmallParseTableMap[i] = d.u32("small_parse_table_map")
	}
}

func decodeAction(d *dec, a *lang.Action) {
	a.Type = lang.ActionType(d.c())
	if d.err != nil {
		return
	}
	switch a.Type {
	case lang.ActionShift:
		a.State = lang.State(d.u16("shift state"))
		flags := d.c()
		if d.err != nil {
			return
		}
		if flags & ^byte(3) != 0 {
			d.failf("unknown shift flags %#x", flags)
			return
		}
		a.Extra = flags&1 != 0
		a.Repetition = flags&2 != 0
	case lang.ActionReduce:
		a.Symbol = lang.Symbol(d.u16("reduce symbol"))
		a.ChildCount = d.c()
		dp := d.s()
		if d.err != nil {
			return
		}
		if dp < math.MinInt16 || dp > math.MaxInt16 {
			d.failf("reduce dynamic precedence %d does not fit int16", dp)
			return
		}
		a.DynamicPrecedence = int16(dp)
		a.ProductionID = d.u16("reduce production id")
	case lang.ActionAccept, lang.ActionRecover:
	default:
		d.failf("unknown action type %d", a.Type)
	}
}

// decodeActionEntries decodes the sparse parse-actions slots and their action
// lists (the M6 format).
//
//nolint:gocognit,gosec // sequential sparse slot decoding; slot values are range-checked before narrowing.
func decodeActionEntries(d *dec, l *lang.Language) {
	slotCount := d.countMin(1)
	if d.err != nil {
		return
	}
	if slotCount > MaxActionSlots {
		d.failf("action slot count %d exceeds limit %d", slotCount, MaxActionSlots)
		return
	}
	l.ActionEntries = makeSlice[lang.ActionEntry](d, slotCount, sizeActionEntry)
	if d.err != nil {
		return
	}
	nEntries := d.countMin(3)
	if d.err != nil {
		return
	}
	prevSlot := uint32(0)
	for i := 0; i < nEntries; i++ {
		delta := d.u()
		if d.err != nil {
			return
		}
		if delta > math.MaxUint32 {
			d.failf("action entry slot delta %d does not fit uint32", delta)
			return
		}
		slot64 := uint64(prevSlot) + delta
		if slot64 >= uint64(slotCount) {
			d.failf("action entry slot %d >= slot count %d", slot64, slotCount)
			return
		}
		slot := uint32(slot64)
		prevSlot = slot
		count := d.u()
		if d.err != nil {
			return
		}
		if count > 255 {
			d.failf("action count %d > 255", count)
			return
		}
		reusable := d.flag()
		if d.err != nil {
			return
		}
		actions := makeSlice[lang.Action](d, int(count), sizeAction)
		if d.err != nil {
			return
		}
		for j := range actions {
			decodeAction(d, &actions[j])
			if d.err != nil {
				return
			}
		}
		l.ActionEntries[slot] = lang.ActionEntry{
			Reusable:    reusable,
			ActionCount: uint8(count),
			Actions:     actions,
		}
	}
}

func decodeExternalAndDFAs(d *dec, l *lang.Language) {
	n := d.countMin(1)
	l.ExternalScannerSymbolMap = makeSlice[lang.Symbol](d, n, sizeSymbol)
	for i := range l.ExternalScannerSymbolMap {
		l.ExternalScannerSymbolMap[i] = lang.Symbol(d.u16("external_scanner_symbol_map"))
	}
	l.ExternalScannerStateRows = d.countMin(1)
	n = d.countMin(1)
	l.ExternalScannerStates = makeSlice[bool](d, n, sizeBool)
	for i := range l.ExternalScannerStates {
		l.ExternalScannerStates[i] = d.flag()
	}
	if d.err != nil {
		return
	}
	l.Lex = decodeDFA(d)
	if d.err != nil {
		return
	}
	l.Keywords = decodeDFA(d)
}

// decodeLanguage reads the Language fields in the exact encoded order.
func decodeLanguage(d *dec) (*lang.Language, error) {
	l := &lang.Language{}
	decodeScalars(d, l)
	if d.err != nil {
		return nil, d.err
	}
	decodeSymbolTables(d, l)
	if d.err != nil {
		return nil, d.err
	}
	decodeStateAndFieldTables(d, l)
	if d.err != nil {
		return nil, d.err
	}
	decodeParseTables(d, l)
	if d.err != nil {
		return nil, d.err
	}
	decodeActionEntries(d, l)
	if d.err != nil {
		return nil, d.err
	}
	decodeExternalAndDFAs(d, l)
	if d.err != nil {
		return nil, d.err
	}
	return l, nil
}

// unmarshalTables decodes and validates the compact table blob. Every error is
// a *Error with KindMalformed.
func unmarshalTables(raw []byte) (*lang.Language, error) {
	if len(raw) < len(blobMagic)+4 {
		return nil, malformed("table blob too short: %d bytes", len(raw))
	}
	payload := raw[:len(raw)-4]
	want := binary.BigEndian.Uint32(raw[len(raw)-4:])
	if got := crc32.ChecksumIEEE(payload); got != want {
		return nil, malformed("table blob CRC mismatch: got %#08x want %#08x", got, want)
	}
	if len(payload) < len(blobMagic) || string(payload[:len(blobMagic)]) != blobMagic {
		return nil, malformed("bad table blob magic")
	}
	d := &dec{b: payload, i: len(blobMagic)}
	v := d.u()
	if d.err != nil {
		return nil, d.err
	}
	if v != blobVersion {
		return nil, malformed("unsupported table blob version %d", v)
	}
	l, err := decodeLanguage(d)
	if err != nil {
		return nil, err
	}
	if d.i != len(payload) {
		return nil, malformed("%d trailing bytes in table blob", len(payload)-d.i)
	}
	if err := validate(l); err != nil {
		return nil, err
	}
	return l, nil
}

// validate checks every table's domains, lengths and cross-table references.
// It runs after decoding, so all slices are populated and bounded by the
// allocation caps; every failure is a *Error with KindMalformed.
//
//nolint:gocyclo,cyclop // sequential domain and length validation with one branch per table invariant.
func validate(l *lang.Language) error {
	if l == nil {
		return malformed("nil language")
	}
	total64 := uint64(l.SymbolCount) + uint64(l.AliasCount)
	if total64 == 0 || total64 > math.MaxUint32 {
		return malformed("symbol count %d invalid", total64)
	}
	if uint64(len(l.SymbolNames)) != total64 ||
		uint64(len(l.SymbolMetadataTable)) != total64 ||
		uint64(len(l.PublicSymbolMap)) != total64 {
		return malformed("symbol table lengths names=%d metadata=%d public=%d, want %d",
			len(l.SymbolNames), len(l.SymbolMetadataTable), len(l.PublicSymbolMap), total64)
	}
	total := int(total64)
	// Symbol names may legitimately be empty: the generated Go grammar names
	// its "\0" token with an empty C string (cString truncates at NUL).
	for i, s := range l.PublicSymbolMap {
		if int(s) >= total {
			return malformed("public symbol map[%d] = %d out of [0,%d)", i, s, total)
		}
	}
	if l.TokenCount > l.SymbolCount {
		return malformed("token count %d exceeds symbol count %d", l.TokenCount, l.SymbolCount)
	}
	if l.LargeStateCount > l.StateCount {
		return malformed("large state count %d exceeds state count %d", l.LargeStateCount, l.StateCount)
	}
	if uint64(len(l.LexModes)) != uint64(l.StateCount) ||
		uint64(len(l.PrimaryStateIDs)) != uint64(l.StateCount) {
		return malformed("lex_modes/primary_state_ids lengths %d/%d != state_count %d",
			len(l.LexModes), len(l.PrimaryStateIDs), l.StateCount)
	}
	stateCount := int(l.StateCount)
	for i, id := range l.PrimaryStateIDs {
		if int(id) >= stateCount {
			return malformed("primary_state_ids[%d] = %d >= state_count %d", i, id, stateCount)
		}
	}
	if err := validateFields(l, total); err != nil {
		return err
	}
	if err := validateParseTables(l, stateCount); err != nil {
		return err
	}
	if err := validateActions(l, stateCount); err != nil {
		return err
	}
	if err := validateExternalAndModes(l, total); err != nil {
		return err
	}
	return validateDFAs(l, total)
}

//nolint:gocyclo,gocognit,cyclop,gosec // sequential field/alias/table validation with one branch per reference check; lengths are non-negative after decoding.
func validateFields(l *lang.Language, total int) error {
	if l.FieldCount == 0 {
		if len(l.FieldNames) != 0 && len(l.FieldNames) != 1 {
			return malformed("field names length %d with field_count 0", len(l.FieldNames))
		}
	} else if uint64(len(l.FieldNames)) != uint64(l.FieldCount)+1 {
		return malformed("field names length %d != field_count+1", len(l.FieldNames))
	}
	if len(l.FieldNames) > 0 && l.FieldNames[0] != "" {
		return malformed("field_names[0] must be empty")
	}
	for i := 1; i < len(l.FieldNames); i++ {
		if l.FieldNames[i] == "" {
			return malformed("field %d has no name", i)
		}
	}
	if uint64(len(l.FieldMapSlices)) > uint64(l.ProductionIDCount) {
		return malformed("field_map_slices length %d exceeds production_id_count %d", len(l.FieldMapSlices), l.ProductionIDCount)
	}
	if l.FieldCount > 0 && uint64(len(l.FieldMapSlices)) != uint64(l.ProductionIDCount) {
		return malformed("field_map_slices length %d != production_id_count %d", len(l.FieldMapSlices), l.ProductionIDCount)
	}
	for i, s := range l.FieldMapSlices {
		if uint64(s.Index)+uint64(s.Length) > uint64(len(l.FieldMapEntries)) {
			return malformed("field_map_slices[%d] = {%d,%d} exceeds %d entries", i, s.Index, s.Length, len(l.FieldMapEntries))
		}
	}
	for i, e := range l.FieldMapEntries {
		if e.FieldID == 0 || uint32(e.FieldID) > l.FieldCount {
			return malformed("field_map_entries[%d].field_id = %d out of [1,%d]", i, e.FieldID, l.FieldCount)
		}
	}
	wantAliasSeq := uint64(l.ProductionIDCount) * uint64(l.MaxAliasSequenceLength)
	if uint64(len(l.AliasSequences)) != wantAliasSeq {
		return malformed("alias_sequences length %d != production_id_count*max_alias_sequence_length %d", len(l.AliasSequences), wantAliasSeq)
	}
	for i, s := range l.AliasSequences {
		if int(s) >= total {
			return malformed("alias_sequences[%d] = %d out of [0,%d)", i, s, total)
		}
	}
	if err := validateAliasMap(l.AliasMap, total); err != nil {
		return err
	}
	if l.ReservedWordRows < 0 {
		return malformed("negative reserved word rows %d", l.ReservedWordRows)
	}
	wantReserved := uint64(l.ReservedWordRows) * uint64(l.MaxReservedWordSetSize)
	if uint64(len(l.ReservedWords)) != wantReserved {
		return malformed("reserved_words length %d != reserved_word_rows*max_reserved_word_set_size %d", len(l.ReservedWords), wantReserved)
	}
	for i, s := range l.ReservedWords {
		if int(s) >= total {
			return malformed("reserved_words[%d] = %d out of [0,%d)", i, s, total)
		}
	}
	if uint64(l.SupertypeCount) > uint64(total) || uint64(len(l.SupertypeSymbols)) != uint64(l.SupertypeCount) {
		return malformed("supertype_symbols length %d != supertype_count %d", len(l.SupertypeSymbols), l.SupertypeCount)
	}
	for i, s := range l.SupertypeSymbols {
		if int(s) >= total {
			return malformed("supertype_symbols[%d] = %d out of [0,%d)", i, s, total)
		}
		if !l.SymbolMetadataTable[s].Supertype {
			return malformed("supertype_symbols[%d] = %d is not marked supertype", i, s)
		}
	}
	if uint64(len(l.SupertypeMapSlices)) > uint64(total) {
		return malformed("supertype_map_slices length %d exceeds symbol count %d", len(l.SupertypeMapSlices), total)
	}
	for i, s := range l.SupertypeMapSlices {
		if uint64(s.Index)+uint64(s.Length) > uint64(len(l.SupertypeMapEntries)) {
			return malformed("supertype_map_slices[%d] = {%d,%d} exceeds %d entries", i, s.Index, s.Length, len(l.SupertypeMapEntries))
		}
	}
	for _, sym := range l.SupertypeSymbols {
		if int(sym) >= len(l.SupertypeMapSlices) {
			return malformed("supertype symbol %d has no supertype map slice", sym)
		}
		if l.SupertypeMapSlices[sym].Length == 0 {
			return malformed("supertype symbol %d has an empty supertype map slice", sym)
		}
	}
	for i, s := range l.SupertypeMapEntries {
		if int(s) >= total {
			return malformed("supertype_map_entries[%d] = %d out of [0,%d)", i, s, total)
		}
	}
	return nil
}

func validateAliasMap(m []lang.Symbol, total int) error {
	idx := 0
	for {
		if idx >= len(m) {
			return malformed("alias map is missing its terminating zero")
		}
		sym := m[idx]
		idx++
		if sym == 0 {
			break
		}
		if int(sym) >= total {
			return malformed("alias map symbol %d out of [0,%d)", sym, total)
		}
		if idx >= len(m) {
			return malformed("alias map is truncated at symbol %d", sym)
		}
		count := int(m[idx])
		idx++
		if idx+count > len(m) {
			return malformed("alias map group for symbol %d overruns", sym)
		}
		for k := 0; k < count; k++ {
			if int(m[idx+k]) >= total {
				return malformed("alias map entry %d out of [0,%d)", m[idx+k], total)
			}
		}
		idx += count
	}
	if idx != len(m) {
		return malformed("alias map has %d trailing entries after its terminator", len(m)-idx)
	}
	return nil
}

//nolint:gocyclo,gocognit,cyclop,gosec // sequential table validation with per-cell reference checks; state counts are non-negative after decoding.
func validateParseTables(l *lang.Language, stateCount int) error {
	if uint64(len(l.ParseTable)) != uint64(l.LargeStateCount)*uint64(l.SymbolCount) {
		return malformed("parse_table length %d != large_state_count*symbol_count", len(l.ParseTable))
	}
	large := int(l.LargeStateCount)
	symbolCount := int(l.SymbolCount)
	slots := len(l.ActionEntries)
	for s := 0; s < large; s++ {
		base := s * symbolCount
		for sym := 0; sym < symbolCount; sym++ {
			v := l.ParseTable[base+sym]
			if uint32(sym) < l.TokenCount {
				if int(v) >= slots {
					return malformed("parse_table[%d][%d] = %d indexes past %d action slots", s, sym, v, slots)
				}
			} else if int(v) >= stateCount {
				return malformed("parse_table[%d][%d] = %d next state >= state_count %d", s, sym, v, stateCount)
			}
		}
	}
	smallStates := stateCount - large
	if uint64(smallStates) != uint64(len(l.SmallParseTableMap)) {
		return malformed("small_parse_table_map length %d != state_count-large_state_count", len(l.SmallParseTableMap))
	}
	tableLen := uint64(len(l.SmallParseTable))
	for m := 0; m < smallStates; m++ {
		p := uint64(l.SmallParseTableMap[m])
		if p >= tableLen {
			return malformed("small_parse_table_map[%d] = %d out of range %d", m, p, tableLen)
		}
		groupCount := uint64(l.SmallParseTable[p])
		p++
		for g := uint64(0); g < groupCount; g++ {
			if p+1 >= tableLen {
				return malformed("small parse table block %d truncated", m)
			}
			sectionValue := uint32(l.SmallParseTable[p])
			groupSymbols := uint64(l.SmallParseTable[p+1])
			p += 2
			if p+groupSymbols > tableLen {
				return malformed("small parse table block %d group %d truncated", m, g)
			}
			for j := uint64(0); j < groupSymbols; j++ {
				sym := uint32(l.SmallParseTable[p])
				p++
				if sym >= l.SymbolCount {
					return malformed("small parse table symbol %d >= symbol_count %d", sym, l.SymbolCount)
				}
				if sym < l.TokenCount {
					if int(sectionValue) >= slots {
						return malformed("small parse table action slot %d out of range %d", sectionValue, slots)
					}
				} else if int(sectionValue) >= stateCount {
					return malformed("small parse table next state %d >= state_count %d", sectionValue, stateCount)
				}
			}
		}
	}
	return nil
}

func validateActions(l *lang.Language, stateCount int) error {
	slot := 0
	for slot < len(l.ActionEntries) {
		en := &l.ActionEntries[slot]
		if int(en.ActionCount) != len(en.Actions) {
			return malformed("action entry slot %d: count %d != len(actions) %d", slot, en.ActionCount, len(en.Actions))
		}
		if slot == 0 && (en.ActionCount != 0 || en.Reusable || len(en.Actions) != 0) {
			return malformed("action entry slot 0 is not the empty entry")
		}
		next := slot + 1 + len(en.Actions)
		if next > len(l.ActionEntries) {
			return malformed("action entry slot %d with %d actions overruns %d slots", slot, len(en.Actions), len(l.ActionEntries))
		}
		for k := slot + 1; k < next; k++ {
			p := &l.ActionEntries[k]
			if p.ActionCount != 0 || p.Reusable || len(p.Actions) != 0 {
				return malformed("action payload slot %d is not empty", k)
			}
		}
		for i := range en.Actions {
			if err := validateAction(&en.Actions[i], l, stateCount); err != nil {
				return err
			}
		}
		slot = next
	}
	return nil
}

func validateAction(a *lang.Action, l *lang.Language, stateCount int) error {
	switch a.Type {
	case lang.ActionShift:
		if int(a.State) >= stateCount {
			return malformed("shift action state %d >= state_count %d", a.State, stateCount)
		}
	case lang.ActionReduce:
		if uint32(a.Symbol) >= l.SymbolCount {
			return malformed("reduce action symbol %d >= symbol_count %d", a.Symbol, l.SymbolCount)
		}
		if a.ProductionID != 0 && uint32(a.ProductionID) >= l.ProductionIDCount {
			return malformed("reduce action production id %d >= production_id_count %d", a.ProductionID, l.ProductionIDCount)
		}
	case lang.ActionAccept, lang.ActionRecover:
	default:
		return malformed("unknown action type %d", a.Type)
	}
	return nil
}

func validateExternalAndModes(l *lang.Language, total int) error {
	if err := validateExternalTables(l, total); err != nil {
		return err
	}
	if l.Lex == nil {
		return malformed("language has no lex DFA")
	}
	return validateLexModes(l)
}

func validateExternalTables(l *lang.Language, total int) error {
	if uint64(len(l.ExternalScannerSymbolMap)) != uint64(l.ExternalTokenCount) {
		return malformed("external_scanner_symbol_map length %d != external_token_count %d",
			len(l.ExternalScannerSymbolMap), l.ExternalTokenCount)
	}
	for i, s := range l.ExternalScannerSymbolMap {
		if int(s) >= total {
			return malformed("external_scanner_symbol_map[%d] = %d out of [0,%d)", i, s, total)
		}
	}
	rows := l.ExternalScannerStateRows
	if rows < 0 {
		return malformed("negative external scanner state rows %d", rows)
	}
	wantStates := uint64(rows) * uint64(l.ExternalTokenCount)
	if uint64(len(l.ExternalScannerStates)) != wantStates {
		return malformed("external_scanner_states length %d != rows*external_token_count %d", len(l.ExternalScannerStates), wantStates)
	}
	if l.ExternalTokenCount == 0 && rows != 0 {
		return malformed("external scanner state rows %d with no external tokens", rows)
	}
	if l.ExternalTokenCount != 0 && rows == 0 {
		return malformed("external tokens declared with zero scanner state rows")
	}
	return nil
}

func validateLexModes(l *lang.Language) error {
	rows := l.ExternalScannerStateRows
	lexStates := len(l.Lex.States)
	for s, m := range l.LexModes {
		if int(m.LexState) >= lexStates {
			return malformed("lex_modes[%d].lex_state = %d >= ts_lex states %d", s, m.LexState, lexStates)
		}
		if m.ReservedWordSetID != 0 && int(m.ReservedWordSetID) >= l.ReservedWordRows {
			return malformed("lex_modes[%d].reserved_word_set_id = %d >= reserved word rows %d", s, m.ReservedWordSetID, l.ReservedWordRows)
		}
		if err := validateExternalLexState(m, s, rows); err != nil {
			return err
		}
	}
	return nil
}

func validateExternalLexState(m lang.LexerMode, state, rows int) error {
	if rows == 0 {
		if m.ExternalLexState != 0 {
			return malformed("lex_modes[%d].external_lex_state = %d with no external scanner states", state, m.ExternalLexState)
		}
		return nil
	}
	if int(m.ExternalLexState) >= rows {
		return malformed("lex_modes[%d].external_lex_state = %d >= rows %d", state, m.ExternalLexState, rows)
	}
	return nil
}

func validateDFAs(l *lang.Language, total int) error {
	if err := validateDFA(l.Lex, "ts_lex", total); err != nil {
		return err
	}
	return validateDFA(l.Keywords, "ts_lex_keywords", total)
}

func validateDFA(d *lang.DFA, name string, total int) error {
	if d == nil {
		return nil
	}
	if len(d.States) > maxDFAStates {
		return malformed("%s: %d states exceed uint16 target range", name, len(d.States))
	}
	for si, set := range d.CharSets {
		if err := validateRanges(set.Ranges); err != nil {
			return malformed("%s: char set %d: %s", name, si, err.Msg)
		}
	}
	for si := range d.States {
		clauses := d.States[si].Clauses
		for ci := range clauses {
			if err := validateClause(d, &clauses[ci], name, si, ci, total); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateRanges(ranges []lang.CharRange) *Error {
	for i, r := range ranges {
		if r.Lo > r.Hi || r.Lo < -1 || r.Hi > maxLookaheadRange {
			return malformed("range %d [%d,%d] outside [-1,%d]", i, r.Lo, r.Hi, maxLookaheadRange)
		}
		if i > 0 && r.Lo <= ranges[i-1].Hi {
			return malformed("ranges not sorted/disjoint at index %d", i)
		}
	}
	return nil
}

func validateClauseAction(d *lang.DFA, cl *lang.DFAClause, name string, si, ci, total int) error {
	switch cl.Action {
	case lang.DFAActionAccept:
		if int(cl.Symbol) >= total {
			return malformed("%s state %d clause %d: accept symbol %d out of [0,%d)", name, si, ci, cl.Symbol, total)
		}
	case lang.DFAActionAdvance, lang.DFAActionSkip:
		if int(cl.Target) >= len(d.States) {
			return malformed("%s state %d clause %d: target %d >= states %d", name, si, ci, cl.Target, len(d.States))
		}
	default:
		return malformed("%s state %d clause %d: unknown action %d", name, si, ci, cl.Action)
	}
	return nil
}

func validateClause(d *lang.DFA, cl *lang.DFAClause, name string, si, ci, total int) error {
	if err := validateClauseAction(d, cl, name, si, ci, total); err != nil {
		return err
	}
	if cl.Unconditional {
		if cl.EOF || cl.Action != lang.DFAActionAccept {
			return malformed("%s state %d clause %d: unconditional clause must be a non-eof accept", name, si, ci)
		}
		return nil
	}
	if cl.EOF {
		return nil
	}
	var ranges []lang.CharRange
	switch {
	case cl.SetID >= 0:
		if int(cl.SetID) >= len(d.CharSets) {
			return malformed("%s state %d clause %d: set id %d out of [0,%d)", name, si, ci, cl.SetID, len(d.CharSets))
		}
		ranges = d.CharSets[cl.SetID].Ranges
	case cl.SetID == -1:
		ranges = cl.Ranges
	default:
		return malformed("%s state %d clause %d: bad set id %d", name, si, ci, cl.SetID)
	}
	if len(ranges) == 0 {
		return malformed("%s state %d clause %d: clause has no matching condition", name, si, ci)
	}
	if err := validateRanges(ranges); err != nil {
		return malformed("%s state %d clause %d: %s", name, si, ci, err.Msg)
	}
	return nil
}
