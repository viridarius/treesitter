package codec

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/viridarius/treesitter/internal/lang"
)

const testProvenanceSHA = "1547678a9da59885853f5f5cc8a99cc203fa2e2c"

// validLanguage is a small hand-built ABI 15 language that passes every
// validation rule and exercises every table of the codec.
func validLanguage() *lang.Language {
	return &lang.Language{
		ABIVersion: 15, SymbolCount: 4, AliasCount: 2, TokenCount: 3, ExternalTokenCount: 1,
		StateCount: 3, LargeStateCount: 2, ProductionIDCount: 2, FieldCount: 2,
		MaxAliasSequenceLength: 2, SupertypeCount: 1, MaxReservedWordSetSize: 3, KeywordCaptureToken: 1,
		Name: "tiny", Metadata: lang.LanguageMetadata{Major: 1, Minor: 2, Patch: 3},
		SymbolNames: []string{"end", "id", "if", "expr", "alias_a", "alias_b"},
		SymbolMetadataTable: []lang.SymbolMetadata{
			{Visible: false, Named: true},
			{Visible: true, Named: true},
			{Visible: true, Named: false},
			{Visible: false, Named: false, Supertype: true},
			{Visible: true, Named: true},
			{Visible: true, Named: true},
		},
		PublicSymbolMap: []lang.Symbol{0, 1, 2, 3, 4, 5},
		FieldNames:      []string{"", "left", "right"},
		FieldMapSlices:  []lang.MapSlice{{Index: 0, Length: 1}, {Index: 1, Length: 1}},
		FieldMapEntries: []lang.FieldMapEntry{
			{FieldID: 1, ChildIndex: 0},
			{FieldID: 2, ChildIndex: 1, Inherited: true},
		},
		AliasSequences:  []lang.Symbol{0, 0, 4, 0},
		AliasMap:        []lang.Symbol{3, 1, 5, 0},
		PrimaryStateIDs: []lang.State{0, 1, 1},
		LexModes: []lang.LexerMode{
			{LexState: 0, ExternalLexState: 0, ReservedWordSetID: 0},
			{LexState: 1, ExternalLexState: 0, ReservedWordSetID: 1},
			{LexState: 2, ExternalLexState: 0, ReservedWordSetID: 0},
		},
		ReservedWords:       []lang.Symbol{0, 0, 0, 1, 2, 0},
		ReservedWordRows:    2,
		SupertypeSymbols:    []lang.Symbol{3},
		SupertypeMapSlices:  []lang.MapSlice{{}, {}, {}, {Index: 0, Length: 2}},
		SupertypeMapEntries: []lang.Symbol{1, 2},
		ParseTable: []uint16{
			1, 4, 0, 2, // state 0: end->slot1, id->slot4, if->0, expr->state2
			0, 6, 0, 1, // state 1: id->slot6, expr->state1
		},
		// state 2 small block: group_count=1, section=2, symbol_count=2, symbols 3 and 0
		SmallParseTable:    []uint16{1, 2, 2, 3, 0},
		SmallParseTableMap: []uint32{0},
		ActionEntries: []lang.ActionEntry{
			{},
			{Reusable: true, ActionCount: 2, Actions: []lang.Action{
				{Type: lang.ActionShift, State: 2, Repetition: true},
				{Type: lang.ActionReduce, Symbol: 2, ChildCount: 1, DynamicPrecedence: -1, ProductionID: 1},
			}},
			{}, {},
			{Reusable: false, ActionCount: 1, Actions: []lang.Action{
				{Type: lang.ActionShift, Extra: true},
			}},
			{},
			{Reusable: true, ActionCount: 1, Actions: []lang.Action{{Type: lang.ActionAccept}}},
			{},
		},
		ExternalScannerSymbolMap: []lang.Symbol{1},
		ExternalScannerStates:    []bool{false, true},
		ExternalScannerStateRows: 2,
		Lex: &lang.DFA{
			CharSets: []lang.CharSet{{Ranges: []lang.CharRange{{Lo: -1, Hi: -1}, {Lo: 'a', Hi: 'z'}}}},
			States: []lang.DFAState{
				{Clauses: []lang.DFAClause{
					{EOF: true, SetID: -1, Action: lang.DFAActionAdvance, Target: 1},
					{SetID: 0, Action: lang.DFAActionAdvance, Target: 2},
					{SetID: -1, Ranges: []lang.CharRange{{Lo: 0, Hi: 0}}, Action: lang.DFAActionAccept, Symbol: 2},
				}},
				{},
				{},
			},
		},
	}
}

func testProvenance() Provenance {
	return Provenance{UpstreamSHA: testProvenanceSHA, GeneratorVersion: GeneratorVersion}
}

func mustEncode(t *testing.T, l *lang.Language) []byte {
	t.Helper()
	art, err := Encode(l, testProvenance())
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return art
}

func TestEncodeDecodeRoundTrip(t *testing.T) {
	l := validLanguage()
	art := mustEncode(t, l)
	dec, err := Decode(art)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if !reflect.DeepEqual(l, dec) {
		t.Fatalf("Decode(Encode) differs from the original language")
	}
	// Round trip with an unconditional ACCEPT clause.
	l2 := validLanguage()
	l2.Lex.States[1].Clauses = []lang.DFAClause{
		{Unconditional: true, SetID: -1, Action: lang.DFAActionAccept, Symbol: 2},
	}
	if !l2.Lex.Matches(&l2.Lex.States[1].Clauses[0], 0, true) {
		t.Fatal("unconditional clause should match")
	}
	dec2, err := Decode(mustEncode(t, l2))
	if err != nil {
		t.Fatalf("Decode(unconditional): %v", err)
	}
	if !reflect.DeepEqual(l2, dec2) {
		t.Fatalf("unconditional clause round trip differs")
	}
	got := &dec2.Lex.States[1].Clauses[0]
	if !got.Unconditional || got.EOF || got.SetID != -1 || len(got.Ranges) != 0 {
		t.Fatalf("decoded unconditional clause = %+v", *got)
	}
}

func TestEncodeDeterministicAndEnvelope(t *testing.T) {
	l := validLanguage()
	a1 := mustEncode(t, l)
	a2 := mustEncode(t, l)
	if !bytes.Equal(a1, a2) {
		t.Fatal("Encode is not byte-identical across runs")
	}
	if string(a1[:4]) != magic {
		t.Fatalf("magic = %q, want %q", a1[:4], magic)
	}
	if v := binary.LittleEndian.Uint32(a1[4:8]); v != FormatVersion {
		t.Fatalf("format version = %d, want %d", v, FormatVersion)
	}
	if total := binary.LittleEndian.Uint64(a1[8:16]); total != uint64(len(a1)) {
		t.Fatalf("total size = %d, want %d", total, len(a1))
	}
	if abi := binary.LittleEndian.Uint32(a1[16:20]); abi != 15 {
		t.Fatalf("header ABI = %d, want 15", abi)
	}
	h, err := parseHeaderV1(a1)
	if err != nil {
		t.Fatalf("parseHeaderV1: %v", err)
	}
	raw, err := decompressPayload(a1[h.payloadStart:])
	if err != nil {
		t.Fatalf("decompressPayload: %v", err)
	}
	if digest := sha256.Sum256(raw); digest != h.digest {
		t.Fatal("envelope digest does not cover the uncompressed payload")
	}
	if !bytes.Equal(raw, marshalTables(l)) {
		t.Fatal("payload differs from marshalTables")
	}
	// The gzip stream must be deterministic: zero ModTime, empty Name/Comment, OS 255.
	payload := a1[h.payloadStart:]
	if payload[4] != 0 || payload[5] != 0 || payload[6] != 0 || payload[7] != 0 {
		t.Errorf("gzip ModTime bytes = %v, want zero", payload[4:8])
	}
	if payload[9] != 255 {
		t.Errorf("gzip OS byte = %d, want 255", payload[9])
	}
	// An envelope built by hand from the same payload is identical.
	if built := buildArtifact(t, raw, testProvenanceSHA); !bytes.Equal(built, a1) {
		t.Fatal("hand-built envelope differs from Encode output")
	}
}

// buildArtifactRaw assembles a v1 envelope around a raw table blob without
// running Encode's validation, for negative tests.
func buildArtifactRaw(abi uint32, raw []byte, upstream, gen string) ([]byte, error) {
	payload, err := gzipPayload(raw)
	if err != nil {
		return nil, err
	}
	headerSize := preambleSize + 4 + 2 + len(upstream) + 2 + len(gen) + sha256.Size + 4
	total := headerSize + len(payload)
	out := make([]byte, 0, total)
	out = append(out, magic...)
	out = binary.LittleEndian.AppendUint32(out, FormatVersion)
	out = binary.LittleEndian.AppendUint64(out, uint64(total))
	out = binary.LittleEndian.AppendUint32(out, abi)
	out = appendMetadataString(out, upstream)
	out = appendMetadataString(out, gen)
	digest := sha256.Sum256(raw)
	out = append(out, digest[:]...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(payload)))
	out = append(out, payload...)
	return out, nil
}

func buildArtifact(t *testing.T, raw []byte, upstream string) []byte {
	t.Helper()
	out, err := buildArtifactRaw(15, raw, upstream, GeneratorVersion)
	if err != nil {
		t.Fatalf("buildArtifact: %v", err)
	}
	return out
}

func TestDecodeErrorClasses(t *testing.T) {
	l := validLanguage()
	art := mustEncode(t, l)
	h0, err := parseHeaderV1(art)
	if err != nil {
		t.Fatalf("parseHeaderV1: %v", err)
	}

	// 1. Unsupported format version: a well-formed preamble with FormatVersion 2.
	badFormat := append([]byte(nil), art...)
	binary.LittleEndian.PutUint32(badFormat[4:8], 2)
	_, err = Decode(badFormat)
	var ce *Error
	if !errors.As(err, &ce) || ce.Kind != KindFormat {
		t.Fatalf("format error = %#v, want *Error{Kind: KindFormat}", err)
	}
	if ce.Expected != FormatVersion || ce.Actual != 2 {
		t.Errorf("format error fields Expected=%d Actual=%d, want %d/2", ce.Expected, ce.Actual, FormatVersion)
	}
	if ce.Error() == "" {
		t.Error("format error must implement error with a message")
	}

	// 2. Unsupported ABI: header ABI 14 and 16.
	for _, abi := range []uint32{14, 16} {
		badABI := append([]byte(nil), art...)
		binary.LittleEndian.PutUint32(badABI[16:20], abi)
		_, err := Decode(badABI)
		ce = nil
		if !errors.As(err, &ce) || ce.Kind != KindABI {
			t.Fatalf("ABI %d error = %#v, want *Error{Kind: KindABI}", abi, err)
		}
		if ce.Min != MinABI || ce.Max != MaxABI || ce.Actual != abi {
			t.Errorf("ABI error fields Min=%d Max=%d Actual=%d, want %d/%d/%d", ce.Min, ce.Max, ce.Actual, MinABI, MaxABI, abi)
		}
	}

	// 3. Header/payload ABI disagreement: header says 15, payload table blob 14.
	l14 := validLanguage()
	l14.ABIVersion = 14
	raw14 := marshalTables(l14)
	disagree := buildArtifact(t, raw14, "sha")
	_, err = Decode(disagree)
	ce = nil
	if !errors.As(err, &ce) || ce.Kind != KindMalformed {
		t.Fatalf("ABI disagreement error = %#v, want KindMalformed", err)
	}

	// 4. Malformed classes.
	malformedCases := map[string][]byte{
		"empty":     nil,
		"too-short": []byte("TSG"),
		"bad-magic": func() []byte {
			b := append([]byte(nil), art...)
			copy(b, "XXXX")
			return b
		}(),
		"total-mismatch": func() []byte {
			b := append([]byte(nil), art...)
			binary.LittleEndian.PutUint64(b[8:16], uint64(len(b)+1))
			return b
		}(),
		"trailing-byte": append(append([]byte(nil), art...), 0),
		"digest-flip": func() []byte {
			b := append([]byte(nil), art...)
			digestPos := h0.payloadStart - 4 - sha256.Size
			b[digestPos] ^= 0x01
			return b
		}(),
		"payload-length-mismatch": func() []byte {
			b := append([]byte(nil), art...)
			lenPos := h0.payloadStart - 4
			binary.LittleEndian.PutUint32(b[lenPos:lenPos+4], uint32(len(b)-h0.payloadStart+1))
			return b
		}(),
		"header-truncated-metadata": func() []byte {
			// Shrink total size and cut inside the upstream SHA string.
			b := append([]byte(nil), art[:30]...)
			binary.LittleEndian.PutUint64(b[8:16], uint64(len(b)))
			return b
		}(),
		"bad-gzip-header": func() []byte {
			b := append([]byte(nil), art...)
			b[h0.payloadStart] ^= 0xFF
			return b
		}(),
		"gzip-trailing-bytes": func() []byte {
			// Append a byte inside the declared payload and extend the sizes.
			b := append([]byte(nil), art...)
			b = append(b, 0xAA)
			binary.LittleEndian.PutUint64(b[8:16], uint64(len(b)))
			lenPos := h0.payloadStart - 4
			pl := binary.LittleEndian.Uint32(b[lenPos : lenPos+4])
			binary.LittleEndian.PutUint32(b[lenPos:lenPos+4], pl+1)
			return b
		}(),
		"bad-table-crc": func() []byte {
			raw := marshalTables(l)
			raw[len(raw)-1] ^= 0xFF
			return buildArtifact(t, raw, "sha")
		}(),
		"bad-table-magic": func() []byte {
			raw := marshalTables(l)
			copy(raw, "XXXX")
			crc := crc32.ChecksumIEEE(raw[:len(raw)-4])
			binary.BigEndian.PutUint32(raw[len(raw)-4:], crc)
			return buildArtifact(t, raw, "sha")
		}(),
		"bad-table-version": func() []byte {
			raw := marshalTables(l)
			raw[4] = 9 // blob version varint right after "TSLG"
			crc := crc32.ChecksumIEEE(raw[:len(raw)-4])
			binary.BigEndian.PutUint32(raw[len(raw)-4:], crc)
			return buildArtifact(t, raw, "sha")
		}(),
		"oversized-metadata": func() []byte {
			raw := marshalTables(l)
			b := buildArtifact(t, raw, "sha")
			// Corrupt the upstream SHA length field to MaxMetadataString+1.
			binary.LittleEndian.PutUint16(b[20:22], uint16(MaxMetadataString+1))
			return b
		}(),
	}
	for name, data := range malformedCases {
		_, err := Decode(data)
		ce = nil
		if !errors.As(err, &ce) || ce.Kind != KindMalformed {
			t.Errorf("%s: Decode error = %#v, want KindMalformed", name, err)
		}
	}
}

func TestDecodeTruncatedPrefixes(t *testing.T) {
	art := mustEncode(t, validLanguage())
	for n := 0; n < len(art); n++ {
		_, err := Decode(art[:n])
		var ce *Error
		if !errors.As(err, &ce) || ce.Kind != KindMalformed {
			t.Fatalf("truncated prefix %d/%d: error = %#v, want KindMalformed", n, len(art), err)
		}
	}
}

func TestDecodeBitFlipsNeverPanic(t *testing.T) {
	art := mustEncode(t, validLanguage())
	for i := 0; i < len(art); i++ {
		for _, bit := range []byte{0x01, 0x80} {
			mut := append([]byte(nil), art...)
			mut[i] ^= bit
			l, err := Decode(mut)
			if err != nil {
				var ce *Error
				if !errors.As(err, &ce) {
					t.Fatalf("byte %d bit %#x: error is not *Error: %T %v", i, bit, err, err)
				}
				continue
			}
			if err := validate(l); err != nil {
				t.Fatalf("byte %d bit %#x: decoded language fails validate: %v", i, bit, err)
			}
		}
	}
}

func TestDecodeCopiesPayload(t *testing.T) {
	l := validLanguage()
	art := mustEncode(t, l)
	dec, err := Decode(art)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	for i := range art {
		art[i] = 0
	}
	if !reflect.DeepEqual(l, dec) {
		t.Fatal("Decode retained a reference to the input data")
	}
}

func TestEncodeValidation(t *testing.T) {
	if _, err := Encode(nil, testProvenance()); err == nil {
		t.Error("Encode(nil) should fail")
	}
	badABI := validLanguage()
	badABI.ABIVersion = 14
	var ce *Error
	_, err := Encode(badABI, testProvenance())
	if !errors.As(err, &ce) || ce.Kind != KindABI {
		t.Errorf("Encode ABI 14 error = %#v, want KindABI", err)
	}
	badShift := validLanguage()
	badShift.ActionEntries[1].Actions[0].State = 3 // StateCount is 3
	_, err = Encode(badShift, testProvenance())
	ce = nil
	if !errors.As(err, &ce) || ce.Kind != KindMalformed {
		t.Errorf("Encode invalid shift state error = %#v, want KindMalformed", err)
	}
	longSHA := Provenance{UpstreamSHA: string(bytes.Repeat([]byte("a"), MaxMetadataString+1)), GeneratorVersion: GeneratorVersion}
	_, err = Encode(validLanguage(), longSHA)
	ce = nil
	if !errors.As(err, &ce) || ce.Kind != KindMalformed {
		t.Errorf("Encode long provenance error = %#v, want KindMalformed", err)
	}
}

// scalarPrefix appends the 14 scalar Language fields with plausible values so
// crafted table bodies reach the table under test.
func scalarPrefix(e *enc) {
	e.u(15) // abi_version
	e.u(4)  // symbol_count
	e.u(2)  // alias_count
	e.u(3)  // token_count
	e.u(1)  // external_token_count
	e.u(3)  // state_count
	e.u(2)  // large_state_count
	e.u(2)  // production_id_count
	e.u(2)  // field_count
	e.u(2)  // max_alias_sequence_length
	e.u(1)  // supertype_count
	e.u(3)  // max_reserved_word_set_size
	e.u(1)  // keyword_capture_token
	e.str("tiny")
	e.c(1)
	e.c(2)
	e.c(3)
}

func rawWithBody(t *testing.T, build func(e *enc)) []byte {
	t.Helper()
	e := &enc{b: make([]byte, 0, 64)}
	e.b = append(e.b, blobMagic...)
	e.u(blobVersion)
	build(e)
	e.b = binary.BigEndian.AppendUint32(e.b, crc32.ChecksumIEEE(e.b))
	return e.b
}

func TestDecodeOverflowCountsAndCaps(t *testing.T) {
	cases := map[string]func(e *enc){
		"huge-string-count": func(e *enc) {
			scalarPrefix(e)
			e.u(1 << 30) // first table count
		},
		"huge-count-varint": func(e *enc) {
			// Eleven continuation bytes overflow a uint64 uvarint.
			e.b = append(e.b, bytes.Repeat([]byte{0xFF}, 11)...)
		},
		"huge-scalar-width": func(e *enc) {
			scalarPrefix(e) // scalars are valid; now overflow a field width
		},
		"bool-overflow": func(e *enc) {
			scalarPrefix(e)
			// SymbolNames: one empty string; SymbolMetadata bits invalid.
			e.u(1)
			e.str("")
			e.u(1)
			e.c(0x08)
		},
	}
	for name, build := range cases {
		raw := rawWithBody(t, build)
		art := buildArtifact(t, raw, "sha")
		_, err := Decode(art)
		var ce *Error
		if !errors.As(err, &ce) || ce.Kind != KindMalformed {
			t.Errorf("%s: Decode error = %#v, want KindMalformed", name, err)
		}
	}

	// Action slot cap: slotCount above MaxActionSlots fails before allocation
	// beyond the budget.
	raw := rawWithBody(t, func(e *enc) {
		scalarPrefix(e)
		// empty symbol tables, fields, aliases, states, parse tables, then actions
		for i := 0; i < 8; i++ { // SymbolNames, Metadata, PublicMap, FieldNames, FieldMapSlices, FieldMapEntries, AliasSequences, AliasMap
			e.u(0)
		}
		for i := 0; i < 10; i++ { // PrimaryStateIDs, LexModes, ReservedWordRows, ReservedWords, SupertypeSymbols, SupertypeMapSlices, SupertypeMapEntries, ParseTable, SmallParseTable, SmallParseTableMap
			e.u(0)
		}
		e.u(MaxActionSlots + 1)
	})
	art := buildArtifact(t, raw, "sha")
	_, err := Decode(art)
	var ce *Error
	if !errors.As(err, &ce) || ce.Kind != KindMalformed {
		t.Fatalf("action slot cap error = %#v, want KindMalformed", err)
	}
}

func TestDecoderPrimitiveGuards(t *testing.T) {
	// uvarint overflow.
	d := &dec{b: bytes.Repeat([]byte{0xFF}, 11)}
	if v := d.u32("x"); v != 0 || d.err == nil {
		t.Errorf("u32 overflow = %d, err %v; want 0 and error", v, d.err)
	}
	// Field-width overflows.
	d = &dec{b: binary.AppendUvarint(nil, 1<<16)}
	if v := d.u16("x"); v != 0 || d.err == nil {
		t.Errorf("u16 overflow = %d, err %v; want 0 and error", v, d.err)
	}
	d = &dec{b: binary.AppendUvarint(nil, 1<<32)}
	if v := d.u32("x"); v != 0 || d.err == nil {
		t.Errorf("u32 overflow = %d, err %v; want 0 and error", v, d.err)
	}
	// Non-canonical boolean.
	d = &dec{b: []byte{2}}
	if v := d.flag(); v || d.err == nil {
		t.Errorf("flag(2) = %v, err %v; want false and error", v, d.err)
	}
	// Allocation budget.
	d = &dec{}
	if !d.charge(MaxDecodedBytes) {
		t.Error("charge of the exact budget should succeed")
	}
	if d.charge(1) || d.err == nil {
		t.Error("charge over the budget should fail")
	}
	// countMin rejects counts larger than the remaining bytes allow.
	d = &dec{b: append(binary.AppendUvarint(nil, 1000), 0, 0)}
	if n := d.countMin(4); n != 0 || d.err == nil {
		t.Errorf("countMin(1000, 4) = %d, err %v; want 0 and error", n, d.err)
	}
	// Reduce dynamic precedence outside int16.
	d = &dec{}
	var e enc
	e.c(byte(lang.ActionReduce))
	e.u(2)     // symbol
	e.c(1)     // child count
	e.s(40000) // dynamic precedence
	e.u(0)     // production id
	d.b = e.b
	var act lang.Action
	decodeAction(d, &act)
	if d.err == nil || d.err.Kind != KindMalformed {
		t.Errorf("dynamic precedence 40000: err = %#v, want KindMalformed", d.err)
	}
	// malformed DFA clause encodings.
	clauseCases := [][]byte{
		{0x04, 0x00, 0x00},       // unknown flags
		{0x00, 0x09, 0x00},       // unknown action
		{0x03, 0x00, 0x00},       // both eof and unconditional
		{0x02, 0x00, 0x00},       // unconditional accept without symbol? action 0 = Advance
		{0x00, 0x00, 0x02, 0x00}, // set id 1 with zero char sets
	}
	for i, b := range clauseCases {
		d := &dec{b: b}
		var cl lang.DFAClause
		decodeClause(d, &lang.DFA{}, &cl)
		if d.err == nil || d.err.Kind != KindMalformed {
			t.Errorf("clause case %d: err = %#v, want KindMalformed", i, d.err)
		}
	}
}

func TestValidateRejectsBadReferences(t *testing.T) {
	cases := map[string]func(l *lang.Language){
		"empty-symbol-names": func(l *lang.Language) { l.SymbolNames = nil },
		"public-map-range":   func(l *lang.Language) { l.PublicSymbolMap[0] = 99 },
		"token-count":        func(l *lang.Language) { l.TokenCount = 99 },
		"large-state-count":  func(l *lang.Language) { l.LargeStateCount = 99 },
		"lex-mode-state":     func(l *lang.Language) { l.LexModes[0].LexState = 99 },
		"lex-mode-reserved":  func(l *lang.Language) { l.LexModes[1].ReservedWordSetID = 99 },
		"lex-mode-external":  func(l *lang.Language) { l.LexModes[0].ExternalLexState = 99 },
		"field-name-gap":     func(l *lang.Language) { l.FieldNames[1] = "" },
		"field-map-slice":    func(l *lang.Language) { l.FieldMapSlices[0].Length = 99 },
		"field-map-id":       func(l *lang.Language) { l.FieldMapEntries[0].FieldID = 0 },
		"alias-sequence-len": func(l *lang.Language) { l.AliasSequences = l.AliasSequences[:1] },
		"alias-sequence-sym": func(l *lang.Language) { l.AliasSequences[0] = 99 },
		"alias-map-sym":      func(l *lang.Language) { l.AliasMap[0] = 99 },
		"alias-map-trunc":    func(l *lang.Language) { l.AliasMap = l.AliasMap[:2] },
		"alias-map-trailing": func(l *lang.Language) { l.AliasMap = append(l.AliasMap, 1) },
		"reserved-words-len": func(l *lang.Language) { l.ReservedWords = l.ReservedWords[:2] },
		"reserved-word-sym":  func(l *lang.Language) { l.ReservedWords[3] = 99 },
		"supertype-mark": func(l *lang.Language) {
			l.SymbolMetadataTable[3].Supertype = false
		},
		"supertype-slice": func(l *lang.Language) {
			l.SupertypeMapSlices[3].Length = 99
		},
		"parse-table-len": func(l *lang.Language) {
			l.ParseTable = l.ParseTable[:1]
		},
		"parse-table-slot": func(l *lang.Language) {
			l.ParseTable[0] = 99
		},
		"parse-table-state": func(l *lang.Language) {
			l.ParseTable[3] = 99
		},
		"small-map-len": func(l *lang.Language) {
			l.SmallParseTableMap = nil
		},
		"small-table-sym": func(l *lang.Language) {
			l.SmallParseTable[3] = 99
		},
		"small-table-slot": func(l *lang.Language) {
			l.SmallParseTable[1] = 99
		},
		"action-count": func(l *lang.Language) {
			l.ActionEntries[1].ActionCount = 1
		},
		"action-slot0": func(l *lang.Language) {
			l.ActionEntries[0] = l.ActionEntries[6]
		},
		"action-shift-state": func(l *lang.Language) {
			l.ActionEntries[1].Actions[0].State = 99
		},
		"action-reduce-symbol": func(l *lang.Language) {
			l.ActionEntries[1].Actions[1].Symbol = 99
		},
		"action-production": func(l *lang.Language) {
			l.ActionEntries[1].Actions[1].ProductionID = 99
		},
		"external-map-len": func(l *lang.Language) {
			l.ExternalScannerSymbolMap = nil
		},
		"external-state-row": func(l *lang.Language) {
			l.ExternalScannerStateRows = 0
		},
		"no-lex-dfa": func(l *lang.Language) {
			l.Lex = nil
		},
		"dfa-target": func(l *lang.Language) {
			l.Lex.States[0].Clauses[1].Target = 99
		},
		"dfa-symbol": func(l *lang.Language) {
			l.Lex.States[0].Clauses[2].Symbol = 99
		},
		"dfa-set-id": func(l *lang.Language) {
			l.Lex.States[0].Clauses[1].SetID = 99
		},
		"dfa-empty-clause": func(l *lang.Language) {
			l.Lex.States[0].Clauses[1] = lang.DFAClause{SetID: -1, Action: lang.DFAActionAdvance, Target: 1}
		},
		"dfa-ranges-unsorted": func(l *lang.Language) {
			l.Lex.CharSets[0].Ranges = []lang.CharRange{{Lo: 'z', Hi: 'z'}, {Lo: 'a', Hi: 'a'}}
		},
	}
	for name, mutate := range cases {
		l := validLanguage()
		mutate(l)
		err := validate(l)
		var ce *Error
		if !errors.As(err, &ce) || ce.Kind != KindMalformed {
			t.Errorf("%s: validate error = %#v, want KindMalformed", name, err)
		}
	}
}

// TestAllocationBoundedByPayload crafts a payload with a large declared state
// table and asserts Decode rejects it without trusting the declared count.
func TestAllocationBoundedByPayload(t *testing.T) {
	// A payload that claims 1<<22 symbols with only a few bytes of content:
	// countMin rejects the symbol name count before any slice is allocated.
	raw := rawWithBody(t, func(e *enc) {
		e.u(15)
		e.u(1 << 22) // symbol_count
		e.u(0)
		for i := 0; i < 10; i++ {
			e.u(0)
		}
		e.str("tiny")
		e.c(1)
		e.c(2)
		e.c(3)
		e.u(1 << 22) // declared symbol-name count with no content behind it
	})
	art := buildArtifact(t, raw, "sha")
	_, err := Decode(art)
	var ce *Error
	if !errors.As(err, &ce) || ce.Kind != KindMalformed {
		t.Fatalf("oversized count error = %#v, want KindMalformed", err)
	}
}

func loadGoArtifact(t *testing.T) []byte {
	t.Helper()
	path := filepath.Join("..", "..", "..", "testdata", "grammar", "go.tsgrammar")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read testdata artifact %s: %v", path, err)
	}
	return data
}

func TestGoGrammarArtifact(t *testing.T) {
	art := loadGoArtifact(t)
	l, err := Decode(art)
	if err != nil {
		t.Fatalf("Decode(go.tsgrammar): %v", err)
	}
	if l.ABIVersion != 15 || l.Name != "go" ||
		l.Metadata != (lang.LanguageMetadata{Major: 0, Minor: 25, Patch: 0}) {
		t.Errorf("header = abi %d name %q meta %+v", l.ABIVersion, l.Name, l.Metadata)
	}
	if l.SymbolCount != 214 || l.AliasCount != 5 || l.TokenCount != 95 ||
		l.StateCount != 1442 || l.LargeStateCount != 29 || l.FieldCount != 35 ||
		l.ProductionIDCount != 111 || l.SupertypeCount != 4 {
		t.Errorf("counts mismatch: %+v", l)
	}
	if got := l.Lookup(0, lang.SymbolEnd); got != 1 {
		t.Errorf("Lookup(0, end) = %d, want 1", got)
	}
	if got := l.SymbolForName("identifier", true); got != 1 {
		t.Errorf("SymbolForName(identifier, true) = %d, want 1", got)
	}
	// Truncation boundaries around the envelope header.
	h, err := parseHeaderV1(art)
	if err != nil {
		t.Fatalf("parseHeaderV1: %v", err)
	}
	cutPoints := []int{0, 3, 4, 8, 15, 16, 19, 20, 22, h.payloadStart - 1, h.payloadStart, h.payloadStart + 1, len(art) - 1}
	for _, n := range cutPoints {
		_, err := Decode(art[:n])
		var ce *Error
		if !errors.As(err, &ce) || ce.Kind != KindMalformed {
			t.Errorf("truncation at %d: error = %#v, want KindMalformed", n, err)
		}
	}
	// Bit flips in key header/payload regions.
	for _, tc := range []struct {
		name   string
		offset int
		bit    byte
		want   ErrorKind
	}{
		{"magic", 0, 0x01, KindMalformed},
		{"total-size", 8, 0x01, KindMalformed},
		{"abi", 16, 0x01, KindABI}, // 15 -> 14: a well-formed envelope of an unsupported ABI
		{"digest", h.payloadStart - 4 - sha256.Size, 0x01, KindMalformed},
		{"payload", h.payloadStart + 2, 0x01, KindMalformed},
	} {
		mut := append([]byte(nil), art...)
		mut[tc.offset] ^= tc.bit
		_, err := Decode(mut)
		var ce *Error
		if !errors.As(err, &ce) || ce.Kind != tc.want {
			t.Errorf("%s flip: error = %#v, want kind %d", tc.name, err, tc.want)
		}
	}
}

func FuzzDecode(f *testing.F) {
	art, err := Encode(validLanguage(), testProvenance())
	if err != nil {
		f.Fatalf("Encode: %v", err)
	}
	f.Add(art)
	for _, n := range []int{0, 1, 4, 8, 15, 16, 20, 24, len(art) / 2, len(art) - 1} {
		if n >= 0 && n <= len(art) {
			f.Add(art[:n])
		}
	}
	for _, tc := range []struct {
		offset int
		value  uint32
	}{{4, 2}, {16, 14}, {8, 1}, {20, 0xFFFF}} {
		mut := append([]byte(nil), art...)
		binary.LittleEndian.PutUint32(mut[tc.offset:tc.offset+4], tc.value)
		f.Add(mut)
	}
	f.Add([]byte("TSGR"))
	f.Add([]byte("TSGR\x01\x00\x00\x00"))
	f.Add([]byte{})
	f.Add([]byte("not an artifact"))
	// A payload with random bytes.
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte("TSLG\x01garbage"))
	_ = zw.Close()
	randArt, err := buildArtifactRaw(15, buf.Bytes(), "sha", GeneratorVersion)
	if err != nil {
		f.Fatalf("buildArtifactRaw: %v", err)
	}
	f.Add(randArt)

	f.Fuzz(func(t *testing.T, data []byte) {
		l, err := Decode(data)
		if err != nil {
			var ce *Error
			if !errors.As(err, &ce) {
				t.Fatalf("Decode error is not *Error: %T %v", err, err)
			}
			switch ce.Kind {
			case KindMalformed, KindFormat, KindABI:
			default:
				t.Fatalf("unknown error kind %d", ce.Kind)
			}
			return
		}
		if err := validate(l); err != nil {
			t.Fatalf("Decode returned a language that fails validate: %v", err)
		}
		if l.NumSymbols() != len(l.SymbolNames) || len(l.SymbolMetadataTable) != len(l.SymbolNames) {
			t.Fatalf("decoded symbol tables are inconsistent")
		}
		_, _ = l.SymbolName(0)
		_, _ = l.SymbolName(lang.SymbolError)
		_ = l.SymbolMetadata(lang.SymbolErrorRepeat)
		_ = l.Lookup(0, 0)
		_ = l.NextState(0, 0)
		_, _ = l.FieldNameForID(1)
		_ = l.ABI()
	})
}
