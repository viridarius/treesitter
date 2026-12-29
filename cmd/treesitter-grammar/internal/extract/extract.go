package extract

import (
	"fmt"
	"sort"
	"strings"

	"github.com/viridarius/treesitter/internal/lang"
)

type arrayDecl struct {
	name string
	typ  string
	dims []int64 // -1 for []
	init *value
	line int
}

type enumDecl struct {
	name   string
	values map[string]int64
	order  []string
}

// DFAStats summarizes one extracted lexer DFA for self-checks and reports.
type DFAStats struct {
	States       int
	Clauses      int
	Transitions  int // advance/skip clauses (generated rules)
	Ranges       int // expanded character ranges across transitions
	AcceptStates int
	EOFStates    int
	SetRefs      int
	InlineRanges int
}

// Result holds the extracted language plus the parsed source structures and
// the self-check facts gathered while building it.
type Result struct {
	Language *lang.Language
	Defines  map[string]int64
	Enums    map[string]*enumDecl
	Arrays   map[string]*arrayDecl
	Funcs    map[string][]token
	CharSets map[string][]lang.CharRange
	Stats    struct {
		Lex                                     DFAStats
		Keywords                                DFAStats
		ActionSlots, ActionEntries, ActionCount int
		SmallWalkLen                            uint32
		SmallTableLen                           int
		SmallMapLen                             int
		CharsetRanges                           map[string]int
	}
	Checks []string
}

// Extract parses the generated parser.c into a decoded ABI 15 Language.
func Extract(src []byte) (*Result, error) {
	body, defs := preprocess(src)
	toks, err := tokenize(body)
	if err != nil {
		return nil, fmt.Errorf("extract: %w", err)
	}
	r := &Result{
		Defines: defs,
		Enums:   map[string]*enumDecl{},
		Arrays:  map[string]*arrayDecl{},
		Funcs:   map[string][]token{},
	}
	p := &tparser{toks: toks}
	for p.peek().kind != tEOF {
		t := p.peek()
		if t.kind == tIdent {
			switch t.text {
			case "enum":
				if err := parseEnumDecl(p, r); err != nil {
					return nil, fmt.Errorf("extract: %w", err)
				}
				continue
			case "static":
				if err := parseStaticDecl(p, r); err != nil {
					return nil, fmt.Errorf("extract: %w", err)
				}
				continue
			}
		}
		p.next()
	}
	l, err := build(r)
	if err != nil {
		return nil, fmt.Errorf("extract: %w", err)
	}
	r.Language = l
	if err := r.SelfCheck(); err != nil {
		return nil, fmt.Errorf("extract self-check: %w", err)
	}
	return r, nil
}

//nolint:gocognit // ported M6 extractor: C enum parser kept identical for parity.
func parseEnumDecl(p *tparser, r *Result) error {
	p.next() // enum
	name, err := p.expectIdent()
	if err != nil {
		return err
	}
	if err := p.expectPunct("{"); err != nil {
		return err
	}
	e := &enumDecl{name: name, values: map[string]int64{}}
	prev := int64(-1)
	for {
		t := p.peek()
		if t.is("}") {
			p.next()
			break
		}
		if t.kind == tEOF {
			return fmt.Errorf("line %d: unterminated enum %s", t.line, name)
		}
		key, err := p.expectIdent()
		if err != nil {
			return err
		}
		var val int64
		if p.peek().is("=") {
			p.next()
			nt := p.next()
			if nt.kind != tNumber {
				return fmt.Errorf("line %d: enum %s value for %s is not a number", nt.line, name, key)
			}
			val = nt.i
		} else {
			if prev < 0 {
				return fmt.Errorf("line %d: enum %s first entry has no value", t.line, name)
			}
			val = prev + 1
		}
		prev = val
		if _, dup := e.values[key]; dup {
			return fmt.Errorf("line %d: duplicate enum entry %s.%s", t.line, name, key)
		}
		e.values[key] = val
		e.order = append(e.order, key)
		sep := p.peek()
		if sep.is(",") {
			p.next()
		} else if !sep.is("}") {
			return fmt.Errorf("line %d: expected , or } in enum %s, got %q", sep.line, name, sep.text)
		}
	}
	if err := p.expectPunct(";"); err != nil {
		return err
	}
	if _, dup := r.Enums[name]; dup {
		return fmt.Errorf("line %d: duplicate enum %s", p.peek().line, name)
	}
	r.Enums[name] = e
	return nil
}

//nolint:gocognit,nestif,gocyclo,cyclop,funlen // ported M6 extractor: C declarator parser kept identical for parity.
func parseStaticDecl(p *tparser, r *Result) error {
	startLine := p.next().line // static
	if p.peek().kind == tIdent && p.peek().text == "bool" {
		p.next()
		name, err := p.expectIdent()
		if err != nil {
			return err
		}
		if err := p.expectPunct("("); err != nil {
			return err
		}
		if err := skipBalanced(p, "(", ")"); err != nil {
			return err
		}
		if err := p.expectPunct("{"); err != nil {
			return err
		}
		body, err := captureBraces(p)
		if err != nil {
			return err
		}
		if _, dup := r.Funcs[name]; dup {
			return fmt.Errorf("line %d: duplicate function %s", startLine, name)
		}
		r.Funcs[name] = body
		return nil
	}
	if p.peek().kind == tIdent && p.peek().text == "const" {
		p.next()
	} else {
		t := p.peek()
		return fmt.Errorf("line %d: unexpected static declaration near %q", t.line, t.text)
	}
	var declToks []token
	for {
		t := p.peek()
		if t.kind == tEOF {
			return fmt.Errorf("line %d: unterminated declaration", startLine)
		}
		if t.is("=") {
			break
		}
		declToks = append(declToks, p.next())
	}
	if err := p.expectPunct("="); err != nil {
		return err
	}
	init, err := p.parseInitializer()
	if err != nil {
		return err
	}
	if err := p.expectPunct(";"); err != nil {
		return err
	}
	firstBracket := -1
	for i, t := range declToks {
		if t.is("[") {
			firstBracket = i
			break
		}
	}
	nameIdx := len(declToks) - 1
	if firstBracket >= 0 {
		nameIdx = firstBracket - 1
	}
	if nameIdx < 1 || declToks[nameIdx].kind != tIdent {
		return fmt.Errorf("line %d: cannot find declarator name", startLine)
	}
	name := declToks[nameIdx].text
	var typParts []string
	for _, t := range declToks[:nameIdx] {
		typParts = append(typParts, t.text)
	}
	typ := strings.Join(typParts, " ")
	var dims []int64
	if firstBracket >= 0 {
		i := firstBracket
		for i < len(declToks) {
			if !declToks[i].is("[") {
				return fmt.Errorf("line %d: unexpected token %q in declarator %s", declToks[i].line, declToks[i].text, name)
			}
			i++
			start := i
			depth := 1
			for i < len(declToks) && depth > 0 {
				if declToks[i].is("[") {
					depth++
				} else if declToks[i].is("]") {
					depth--
					if depth == 0 {
						break
					}
				}
				i++
			}
			if depth != 0 {
				return fmt.Errorf("line %d: unbalanced [ ] in %s", startLine, name)
			}
			inner := declToks[start:i]
			i++ // skip ]
			if len(inner) == 0 {
				dims = append(dims, -1)
				continue
			}
			if len(inner) == 1 && inner[0].kind == tNumber {
				dims = append(dims, inner[0].i)
				continue
			}
			if len(inner) == 1 && inner[0].kind == tIdent {
				v, ok := r.Defines[inner[0].text]
				if !ok {
					return fmt.Errorf("line %d: unknown dimension constant %q in %s", inner[0].line, inner[0].text, name)
				}
				dims = append(dims, v)
				continue
			}
			return fmt.Errorf("line %d: unsupported dimension expression in %s", startLine, name)
		}
		if i != len(declToks) {
			return fmt.Errorf("line %d: trailing tokens in declarator %s", startLine, name)
		}
	}
	if _, dup := r.Arrays[name]; dup {
		return fmt.Errorf("line %d: duplicate array %s", startLine, name)
	}
	r.Arrays[name] = &arrayDecl{name: name, typ: typ, dims: dims, init: init, line: startLine}
	return nil
}

// skipBalanced consumes tokens after an opening bracket until its matching
// closing bracket (the opening one was already consumed).
func skipBalanced(p *tparser, open, closing string) error {
	depth := 1
	for depth > 0 {
		t := p.next()
		if t.kind == tEOF {
			return fmt.Errorf("line %d: unbalanced %s%s", t.line, open, closing)
		}
		if t.is(open) {
			depth++
		} else if t.is(closing) {
			depth--
		}
	}
	return nil
}

// captureBraces consumes tokens up to the closing brace matching an already
// consumed '{' and returns the tokens inside.
func captureBraces(p *tparser) ([]token, error) {
	var body []token
	depth := 1
	for depth > 0 {
		t := p.next()
		if t.kind == tEOF {
			return nil, fmt.Errorf("line %d: unterminated brace body", t.line)
		}
		if t.is("{") {
			depth++
		} else if t.is("}") {
			depth--
			if depth == 0 {
				break
			}
		}
		body = append(body, t)
	}
	return body, nil
}

// denseArrayItems resolves an array initializer whose items must fill indices
// 0..n-1 with no hole or duplicate.
func denseArrayItems(list *value, env *constEnv, what string) ([]*value, error) {
	var out []*value
	seen := map[int]bool{}
	err := walkArrayItems(list, env, func(idx int, v *value) error {
		if seen[idx] {
			return fmt.Errorf("line %d: duplicate initializer index %d in %s", v.line, idx, what)
		}
		seen[idx] = true
		for len(out) <= idx {
			out = append(out, nil)
		}
		out[idx] = v
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i, v := range out {
		if v == nil {
			return nil, fmt.Errorf("%s: missing initializer index %d", what, i)
		}
	}
	return out, nil
}

func asSym(v *value, env *constEnv) (lang.Symbol, error) {
	x, err := env.eval(v)
	if err != nil {
		return 0, err
	}
	if x < 0 || x > 0xFFFF {
		return 0, fmt.Errorf("line %d: symbol value %d out of range", v.line, x)
	}
	return lang.Symbol(x), nil
}

func asU16(v *value, env *constEnv) (uint16, error) {
	x, err := env.eval(v)
	if err != nil {
		return 0, err
	}
	if x < 0 || x > 0xFFFF {
		return 0, fmt.Errorf("line %d: value %d does not fit uint16", v.line, x)
	}
	return uint16(x), nil
}

func asU8(v *value, env *constEnv) (uint8, error) {
	x, err := env.eval(v)
	if err != nil {
		return 0, err
	}
	if x < 0 || x > 0xFF {
		return 0, fmt.Errorf("line %d: value %d does not fit uint8", v.line, x)
	}
	return uint8(x), nil
}

func asI64(v *value, env *constEnv) (int64, error) {
	return env.eval(v)
}

// build turns the parsed structures into a lang.Language.
//
//nolint:gocognit,gocyclo,cyclop,funlen,maintidx,gosec // ported M6 extractor: sequential table builder kept identical for parity; counts come from the grammar #defines and are range-checked as the build proceeds.
func build(r *Result) (*lang.Language, error) {
	needDefines := []string{
		"LANGUAGE_VERSION", "STATE_COUNT", "LARGE_STATE_COUNT", "SYMBOL_COUNT",
		"ALIAS_COUNT", "TOKEN_COUNT", "EXTERNAL_TOKEN_COUNT", "FIELD_COUNT",
		"MAX_ALIAS_SEQUENCE_LENGTH", "MAX_RESERVED_WORD_SET_SIZE",
		"PRODUCTION_ID_COUNT", "SUPERTYPE_COUNT",
	}
	for _, n := range needDefines {
		if _, ok := r.Defines[n]; !ok {
			return nil, fmt.Errorf("missing #define %s", n)
		}
	}
	if v := r.Defines["LANGUAGE_VERSION"]; v != 15 {
		return nil, fmt.Errorf("LANGUAGE_VERSION is %d; the grammar extractor supports ABI 15 only", v)
	}
	if v := r.Defines["EXTERNAL_TOKEN_COUNT"]; v != 0 {
		return nil, fmt.Errorf("EXTERNAL_TOKEN_COUNT is %d; external scanners are not supported by the grammar extractor yet", v)
	}

	se, ok := r.Enums["ts_symbol_identifiers"]
	if !ok {
		return nil, fmt.Errorf("enum ts_symbol_identifiers not found")
	}
	fe, ok := r.Enums["ts_field_identifiers"]
	if !ok {
		return nil, fmt.Errorf("enum ts_field_identifiers not found")
	}
	symbols := map[string]int64{
		"ts_builtin_sym_end":          0,
		"ts_builtin_sym_error":        -1,
		"ts_builtin_sym_error_repeat": -2,
	}
	for k, v := range se.values {
		if _, dup := symbols[k]; dup {
			return nil, fmt.Errorf("enum ts_symbol_identifiers redefines %s", k)
		}
		symbols[k] = v
	}
	fields := map[string]int64{}
	for k, v := range fe.values {
		fields[k] = v
	}

	symbolCount := int(r.Defines["SYMBOL_COUNT"])
	aliasCount := int(r.Defines["ALIAS_COUNT"])
	tokenCount := int(r.Defines["TOKEN_COUNT"])
	externalCount := int(r.Defines["EXTERNAL_TOKEN_COUNT"])
	stateCount := int(r.Defines["STATE_COUNT"])
	largeCount := int(r.Defines["LARGE_STATE_COUNT"])
	prodCount := int(r.Defines["PRODUCTION_ID_COUNT"])
	fieldCount := int(r.Defines["FIELD_COUNT"])
	maxAliasLen := int(r.Defines["MAX_ALIAS_SEQUENCE_LENGTH"])
	maxReserved := int(r.Defines["MAX_RESERVED_WORD_SET_SIZE"])
	supertypeCount := int(r.Defines["SUPERTYPE_COUNT"])
	totalSymbols := symbolCount + aliasCount

	env := &constEnv{defines: r.Defines, symbols: symbols, fields: fields, large: int64(largeCount)}

	// Enum consistency against #defines.
	seenSym := make([]bool, totalSymbols)
	countSym := 0
	for k, v := range symbols {
		if k == "ts_builtin_sym_error" || k == "ts_builtin_sym_error_repeat" {
			continue
		}
		if v < 0 || v >= int64(totalSymbols) {
			return nil, fmt.Errorf("symbol %s = %d outside [0,%d)", k, v, totalSymbols)
		}
		if seenSym[v] {
			return nil, fmt.Errorf("duplicate symbol id %d (%s)", v, k)
		}
		seenSym[v] = true
		countSym++
	}
	if countSym != totalSymbols {
		return nil, fmt.Errorf("symbol enum covers %d ids, want SYMBOL_COUNT+ALIAS_COUNT=%d", countSym, totalSymbols)
	}
	seenField := make([]bool, fieldCount+1)
	for k, v := range fields {
		if v < 1 || v > int64(fieldCount) {
			return nil, fmt.Errorf("field %s = %d outside [1,%d]", k, v, fieldCount)
		}
		if seenField[v] {
			return nil, fmt.Errorf("duplicate field id %d (%s)", v, k)
		}
		seenField[v] = true
	}
	if len(fields) != fieldCount {
		return nil, fmt.Errorf("field enum has %d entries, want FIELD_COUNT=%d", len(fields), fieldCount)
	}

	used := map[string]bool{}
	arr := func(name string) (*arrayDecl, error) {
		a, ok := r.Arrays[name]
		if !ok {
			return nil, fmt.Errorf("array %s not found", name)
		}
		used[name] = true
		return a, nil
	}

	l := &lang.Language{
		ABIVersion:             uint32(r.Defines["LANGUAGE_VERSION"]),
		SymbolCount:            uint32(symbolCount),
		AliasCount:             uint32(aliasCount),
		TokenCount:             uint32(tokenCount),
		ExternalTokenCount:     uint32(externalCount),
		StateCount:             uint32(stateCount),
		LargeStateCount:        uint32(largeCount),
		ProductionIDCount:      uint32(prodCount),
		FieldCount:             uint32(fieldCount),
		MaxAliasSequenceLength: uint16(maxAliasLen),
		SupertypeCount:         uint32(supertypeCount),
		MaxReservedWordSetSize: uint16(maxReserved),
	}

	// --- ts_symbol_names ---
	{
		a, err := arr("ts_symbol_names")
		if err != nil {
			return nil, err
		}
		names := make([]string, totalSymbols)
		seen := make([]bool, totalSymbols)
		if err := walkArrayItems(a.init, env, func(idx int, v *value) error {
			if idx >= totalSymbols {
				return fmt.Errorf("line %d: ts_symbol_names index %d >= %d", v.line, idx, totalSymbols)
			}
			if seen[idx] {
				return fmt.Errorf("line %d: duplicate ts_symbol_names index %d", v.line, idx)
			}
			seen[idx] = true
			s, err := cString(v)
			if err != nil {
				return err
			}
			names[idx] = s
			return nil
		}); err != nil {
			return nil, err
		}
		for i, s := range seen {
			if !s {
				return nil, fmt.Errorf("ts_symbol_names: missing index %d", i)
			}
		}
		l.SymbolNames = names
	}

	// --- ts_symbol_metadata ---
	{
		a, err := arr("ts_symbol_metadata")
		if err != nil {
			return nil, err
		}
		meta := make([]lang.SymbolMetadata, totalSymbols)
		seen := make([]bool, totalSymbols)
		if err := walkArrayItems(a.init, env, func(idx int, v *value) error {
			if idx >= totalSymbols {
				return fmt.Errorf("line %d: ts_symbol_metadata index %d >= %d", v.line, idx, totalSymbols)
			}
			if seen[idx] {
				return fmt.Errorf("line %d: duplicate ts_symbol_metadata index %d", v.line, idx)
			}
			seen[idx] = true
			if v.kind != valList {
				return fmt.Errorf("line %d: symbol metadata is not a struct literal", v.line)
			}
			var m lang.SymbolMetadata
			pos := 0
			for _, it := range v.items {
				b, err := boolVal(it.val)
				if err != nil {
					return err
				}
				if it.field != "" {
					switch it.field {
					case "visible":
						m.Visible = b
					case "named":
						m.Named = b
					case "supertype":
						m.Supertype = b
					default:
						return fmt.Errorf("line %d: unknown symbol metadata field .%s", it.val.line, it.field)
					}
					continue
				}
				switch pos {
				case 0:
					m.Visible = b
				case 1:
					m.Named = b
				case 2:
					m.Supertype = b
				default:
					return fmt.Errorf("line %d: too many symbol metadata fields", it.val.line)
				}
				pos++
			}
			meta[idx] = m
			return nil
		}); err != nil {
			return nil, err
		}
		l.SymbolMetadataTable = meta
	}

	// --- ts_symbol_map (public_symbol_map) ---
	{
		a, err := arr("ts_symbol_map")
		if err != nil {
			return nil, err
		}
		m := make([]lang.Symbol, totalSymbols)
		seen := make([]bool, totalSymbols)
		if err := walkArrayItems(a.init, env, func(idx int, v *value) error {
			if idx >= totalSymbols {
				return fmt.Errorf("line %d: ts_symbol_map index %d >= %d", v.line, idx, totalSymbols)
			}
			if seen[idx] {
				return fmt.Errorf("line %d: duplicate ts_symbol_map index %d", v.line, idx)
			}
			seen[idx] = true
			s, err := asSym(v, env)
			if err != nil {
				return err
			}
			m[idx] = s
			return nil
		}); err != nil {
			return nil, err
		}
		for i, s := range seen {
			if !s {
				return nil, fmt.Errorf("ts_symbol_map: missing index %d", i)
			}
		}
		l.PublicSymbolMap = m
	}

	// --- ts_field_names ---
	{
		a, err := arr("ts_field_names")
		if err != nil {
			return nil, err
		}
		names := make([]string, fieldCount+1)
		seen := make([]bool, fieldCount+1)
		if err := walkArrayItems(a.init, env, func(idx int, v *value) error {
			if idx >= fieldCount+1 {
				return fmt.Errorf("line %d: ts_field_names index %d > %d", v.line, idx, fieldCount)
			}
			if seen[idx] {
				return fmt.Errorf("line %d: duplicate ts_field_names index %d", v.line, idx)
			}
			seen[idx] = true
			if v.kind == valIdent && v.name == "NULL" {
				if idx != 0 {
					return fmt.Errorf("line %d: NULL field name at index %d", v.line, idx)
				}
				return nil
			}
			s, err := cString(v)
			if err != nil {
				return err
			}
			names[idx] = s
			return nil
		}); err != nil {
			return nil, err
		}
		if !seen[0] {
			return nil, fmt.Errorf("ts_field_names: index 0 (NULL) missing")
		}
		for i := 1; i <= fieldCount; i++ {
			if !seen[i] {
				return nil, fmt.Errorf("ts_field_names: missing index %d", i)
			}
		}
		// Enum names field_X must match the string at id X.
		for k, id := range fields {
			want := strings.TrimPrefix(k, "field_")
			if names[id] != want {
				return nil, fmt.Errorf("field enum %s = %d but field_names[%d] = %q", k, id, id, names[id])
			}
		}
		l.FieldNames = names
	}

	// --- ts_field_map_slices ---
	{
		a, err := arr("ts_field_map_slices")
		if err != nil {
			return nil, err
		}
		slices := make([]lang.MapSlice, prodCount)
		seen := make([]bool, prodCount)
		if err := walkArrayItems(a.init, env, func(idx int, v *value) error {
			if idx >= prodCount {
				return fmt.Errorf("line %d: ts_field_map_slices index %d >= %d", v.line, idx, prodCount)
			}
			if seen[idx] {
				return fmt.Errorf("line %d: duplicate ts_field_map_slices index %d", v.line, idx)
			}
			seen[idx] = true
			ms, err := parseMapSlice(v, env)
			if err != nil {
				return err
			}
			slices[idx] = ms
			return nil
		}); err != nil {
			return nil, err
		}
		l.FieldMapSlices = slices
	}

	// --- ts_field_map_entries ---
	{
		a, err := arr("ts_field_map_entries")
		if err != nil {
			return nil, err
		}
		items, err := denseArrayItems(a.init, env, "ts_field_map_entries")
		if err != nil {
			return nil, err
		}
		entries := make([]lang.FieldMapEntry, len(items))
		for i, v := range items {
			if v.kind != valList {
				return nil, fmt.Errorf("line %d: field map entry is not a struct literal", v.line)
			}
			var e lang.FieldMapEntry
			pos := 0
			for _, it := range v.items {
				if it.field != "" {
					switch it.field {
					case "inherited":
						b, err := boolVal(it.val)
						if err != nil {
							return nil, err
						}
						e.Inherited = b
					case "child_index":
						n, err := asU8(it.val, env)
						if err != nil {
							return nil, err
						}
						e.ChildIndex = n
					case "field_id":
						n, err := asU16(it.val, env)
						if err != nil {
							return nil, err
						}
						e.FieldID = lang.FieldID(n)
					default:
						return nil, fmt.Errorf("line %d: unknown field map entry field .%s", it.val.line, it.field)
					}
					continue
				}
				switch pos {
				case 0:
					n, err := asU16(it.val, env)
					if err != nil {
						return nil, err
					}
					if n == 0 || int(n) > fieldCount {
						return nil, fmt.Errorf("line %d: field map entry field id %d out of [1,%d]", it.val.line, n, fieldCount)
					}
					e.FieldID = lang.FieldID(n)
				case 1:
					n, err := asU8(it.val, env)
					if err != nil {
						return nil, err
					}
					e.ChildIndex = n
				case 2:
					b, err := boolVal(it.val)
					if err != nil {
						return nil, err
					}
					e.Inherited = b
				default:
					return nil, fmt.Errorf("line %d: too many positional fields in field map entry", it.val.line)
				}
				pos++
			}
			entries[i] = e
		}
		for p, s := range l.FieldMapSlices {
			if int(s.Index)+int(s.Length) > len(entries) {
				return nil, fmt.Errorf("ts_field_map_slices[%d] = {%d,%d} exceeds %d entries", p, s.Index, s.Length, len(entries))
			}
		}
		l.FieldMapEntries = entries
	}

	// --- ts_alias_sequences ---
	{
		a, err := arr("ts_alias_sequences")
		if err != nil {
			return nil, err
		}
		if len(a.dims) != 2 || a.dims[0] != int64(prodCount) || a.dims[1] != int64(maxAliasLen) {
			return nil, fmt.Errorf("ts_alias_sequences dims %v != [%d][%d]", a.dims, prodCount, maxAliasLen)
		}
		flat := make([]lang.Symbol, prodCount*maxAliasLen)
		seenRow := make([]bool, prodCount)
		if err := walkArrayItems(a.init, env, func(row int, rv *value) error {
			if row >= prodCount {
				return fmt.Errorf("line %d: ts_alias_sequences row %d >= %d", rv.line, row, prodCount)
			}
			if seenRow[row] {
				return fmt.Errorf("line %d: duplicate ts_alias_sequences row %d", rv.line, row)
			}
			seenRow[row] = true
			if rv.kind != valList {
				return fmt.Errorf("line %d: ts_alias_sequences row is not a list", rv.line)
			}
			seenCol := map[int]bool{}
			return walkArrayItems(rv, env, func(col int, cv *value) error {
				if col >= maxAliasLen {
					return fmt.Errorf("line %d: ts_alias_sequences col %d >= %d", cv.line, col, maxAliasLen)
				}
				if seenCol[col] {
					return fmt.Errorf("line %d: duplicate ts_alias_sequences [%d][%d]", cv.line, row, col)
				}
				seenCol[col] = true
				s, err := asSym(cv, env)
				if err != nil {
					return err
				}
				flat[row*maxAliasLen+col] = s
				return nil
			})
		}); err != nil {
			return nil, err
		}
		l.AliasSequences = flat
	}

	// --- ts_non_terminal_alias_map ---
	{
		a, err := arr("ts_non_terminal_alias_map")
		if err != nil {
			return nil, err
		}
		items, err := denseArrayItems(a.init, env, "ts_non_terminal_alias_map")
		if err != nil {
			return nil, err
		}
		m := make([]lang.Symbol, len(items))
		for i, v := range items {
			s, err := asSym(v, env)
			if err != nil {
				return nil, err
			}
			m[i] = s
		}
		// Walk sym,count,syms...,0 and require exact termination.
		idx := 0
		groups := 0
		for {
			if idx >= len(m) {
				return nil, fmt.Errorf("ts_non_terminal_alias_map: missing terminating 0")
			}
			sym := m[idx]
			idx++
			if sym == 0 {
				break
			}
			if idx >= len(m) {
				return nil, fmt.Errorf("ts_non_terminal_alias_map: truncated count")
			}
			count := int(m[idx])
			idx++
			if idx+count > len(m) {
				return nil, fmt.Errorf("ts_non_terminal_alias_map: group overruns")
			}
			idx += count
			groups++
		}
		if idx != len(m) {
			return nil, fmt.Errorf("ts_non_terminal_alias_map: %d trailing entries after terminator", len(m)-idx)
		}
		l.AliasMap = m
		r.Checks = append(r.Checks, fmt.Sprintf("alias_map: %d groups, %d entries", groups, len(m)))
	}

	// --- ts_primary_state_ids ---
	{
		a, err := arr("ts_primary_state_ids")
		if err != nil {
			return nil, err
		}
		items, err := denseArrayItems(a.init, env, "ts_primary_state_ids")
		if err != nil {
			return nil, err
		}
		if len(items) != stateCount {
			return nil, fmt.Errorf("ts_primary_state_ids has %d entries, want STATE_COUNT=%d", len(items), stateCount)
		}
		ids := make([]lang.State, stateCount)
		for i, v := range items {
			u, err := asU16(v, env)
			if err != nil {
				return nil, err
			}
			ids[i] = lang.State(u)
		}
		l.PrimaryStateIDs = ids
	}

	// --- ts_lex_modes ---
	{
		a, err := arr("ts_lex_modes")
		if err != nil {
			return nil, err
		}
		items, err := denseArrayItems(a.init, env, "ts_lex_modes")
		if err != nil {
			return nil, err
		}
		if len(items) != stateCount {
			return nil, fmt.Errorf("ts_lex_modes has %d entries, want STATE_COUNT=%d", len(items), stateCount)
		}
		modes := make([]lang.LexerMode, stateCount)
		for i, v := range items {
			if v.kind != valList {
				return nil, fmt.Errorf("line %d: ts_lex_modes entry is not a struct literal", v.line)
			}
			var m lang.LexerMode
			pos := 0
			for _, it := range v.items {
				var dst *uint16
				if it.field != "" {
					switch it.field {
					case "lex_state":
						dst = &m.LexState
					case "external_lex_state":
						dst = &m.ExternalLexState
					case "reserved_word_set_id":
						dst = &m.ReservedWordSetID
					default:
						return nil, fmt.Errorf("line %d: unknown lex_mode field .%s", it.val.line, it.field)
					}
				} else {
					switch pos {
					case 0:
						dst = &m.LexState
					case 1:
						dst = &m.ExternalLexState
					case 2:
						dst = &m.ReservedWordSetID
					default:
						return nil, fmt.Errorf("line %d: too many lex_mode fields", it.val.line)
					}
					pos++
				}
				u, err := asU16(it.val, env)
				if err != nil {
					return nil, err
				}
				*dst = u
			}
			modes[i] = m
		}
		l.LexModes = modes
	}

	// --- ts_reserved_words ---
	{
		a, err := arr("ts_reserved_words")
		if err != nil {
			return nil, err
		}
		if len(a.dims) != 2 || a.dims[0] <= 0 || a.dims[1] != int64(maxReserved) {
			return nil, fmt.Errorf("ts_reserved_words dims %v incompatible with MAX_RESERVED_WORD_SET_SIZE=%d", a.dims, maxReserved)
		}
		rows := int(a.dims[0])
		flat := make([]lang.Symbol, rows*maxReserved)
		seenRow := make([]bool, rows)
		if err := walkArrayItems(a.init, env, func(row int, rv *value) error {
			if row >= rows {
				return fmt.Errorf("line %d: ts_reserved_words row %d >= %d", rv.line, row, rows)
			}
			if seenRow[row] {
				return fmt.Errorf("line %d: duplicate ts_reserved_words row %d", rv.line, row)
			}
			seenRow[row] = true
			if rv.kind != valList {
				return fmt.Errorf("line %d: ts_reserved_words row is not a list", rv.line)
			}
			return walkArrayItems(rv, env, func(col int, cv *value) error {
				if col >= maxReserved {
					return fmt.Errorf("line %d: ts_reserved_words col %d >= %d", cv.line, col, maxReserved)
				}
				s, err := asSym(cv, env)
				if err != nil {
					return err
				}
				flat[row*maxReserved+col] = s
				return nil
			})
		}); err != nil {
			return nil, err
		}
		l.ReservedWords = flat
		l.ReservedWordRows = rows
	}

	// --- ts_supertype_symbols / slices / entries ---
	{
		a, err := arr("ts_supertype_symbols")
		if err != nil {
			return nil, err
		}
		items, err := denseArrayItems(a.init, env, "ts_supertype_symbols")
		if err != nil {
			return nil, err
		}
		if len(items) != supertypeCount {
			return nil, fmt.Errorf("ts_supertype_symbols has %d entries, want SUPERTYPE_COUNT=%d", len(items), supertypeCount)
		}
		syms := make([]lang.Symbol, supertypeCount)
		for i, v := range items {
			s, err := asSym(v, env)
			if err != nil {
				return nil, err
			}
			syms[i] = s
		}
		l.SupertypeSymbols = syms

		sa, err := arr("ts_supertype_map_slices")
		if err != nil {
			return nil, err
		}
		type pair struct {
			idx int
			ms  lang.MapSlice
		}
		var pairs []pair
		maxIdx := -1
		if err := walkArrayItems(sa.init, env, func(idx int, v *value) error {
			if idx >= symbolCount {
				return fmt.Errorf("line %d: supertype slice index %d >= SYMBOL_COUNT=%d", v.line, idx, symbolCount)
			}
			ms, err := parseMapSlice(v, env)
			if err != nil {
				return err
			}
			pairs = append(pairs, pair{idx, ms})
			if idx > maxIdx {
				maxIdx = idx
			}
			return nil
		}); err != nil {
			return nil, err
		}
		sliceLen := maxIdx + 1
		allSlices := make([]lang.MapSlice, sliceLen)
		sliceSeen := make([]bool, sliceLen)
		for _, p := range pairs {
			if sliceSeen[p.idx] {
				return nil, fmt.Errorf("duplicate ts_supertype_map_slices index %d", p.idx)
			}
			sliceSeen[p.idx] = true
			allSlices[p.idx] = p.ms
		}
		for _, s := range syms {
			if int(s) >= sliceLen || allSlices[s].Length == 0 {
				return nil, fmt.Errorf("supertype symbol %d has no supertype map slice", s)
			}
		}
		for i := 0; i < sliceLen; i++ {
			if allSlices[i].Length == 0 {
				continue
			}
			found := false
			for _, s := range syms {
				if int(s) == i {
					found = true
				}
			}
			if !found {
				return nil, fmt.Errorf("supertype map slice at %d is not a supertype symbol", i)
			}
		}
		l.SupertypeMapSlices = allSlices

		ea, err := arr("ts_supertype_map_entries")
		if err != nil {
			return nil, err
		}
		eitems, err := denseArrayItems(ea.init, env, "ts_supertype_map_entries")
		if err != nil {
			return nil, err
		}
		entries := make([]lang.Symbol, len(eitems))
		for i, v := range eitems {
			s, err := asSym(v, env)
			if err != nil {
				return nil, err
			}
			entries[i] = s
		}
		for _, s := range syms {
			ms := allSlices[s]
			if int(ms.Index)+int(ms.Length) > len(entries) {
				return nil, fmt.Errorf("supertype slice for %d = {%d,%d} exceeds %d entries", s, ms.Index, ms.Length, len(entries))
			}
		}
		l.SupertypeMapEntries = entries
		r.Checks = append(r.Checks, fmt.Sprintf("supertypes: %d symbols, %d slice slots, %d entries", len(syms), len(allSlices), len(entries)))
	}

	// --- ts_parse_table ---
	{
		a, err := arr("ts_parse_table")
		if err != nil {
			return nil, err
		}
		if len(a.dims) != 2 || a.dims[0] != int64(largeCount) || a.dims[1] != int64(symbolCount) {
			return nil, fmt.Errorf("ts_parse_table dims %v != [%d][%d]", a.dims, largeCount, symbolCount)
		}
		flat := make([]uint16, largeCount*symbolCount)
		seenRow := make([]bool, largeCount)
		seenRows := 0
		if err := walkArrayItems(a.init, env, func(s int, rv *value) error {
			if s >= largeCount {
				return fmt.Errorf("line %d: ts_parse_table row %d >= %d", rv.line, s, largeCount)
			}
			if seenRow[s] {
				return fmt.Errorf("line %d: duplicate ts_parse_table row %d", rv.line, s)
			}
			seenRow[s] = true
			seenRows++
			sawCol := map[int]bool{}
			return walkArrayItems(rv, env, func(sym int, cv *value) error {
				if sym >= symbolCount {
					return fmt.Errorf("line %d: ts_parse_table col %d >= %d", cv.line, sym, symbolCount)
				}
				if sawCol[sym] {
					return fmt.Errorf("line %d: duplicate ts_parse_table cell [%d][%d]", cv.line, s, sym)
				}
				sawCol[sym] = true
				x, err := asI64(cv, env)
				if err != nil {
					return err
				}
				if x < 0 || x > 0xFFFF {
					return fmt.Errorf("line %d: ts_parse_table value %d out of uint16", cv.line, x)
				}
				flat[s*symbolCount+sym] = uint16(x)
				return nil
			})
		}); err != nil {
			return nil, err
		}
		if seenRows != largeCount {
			return nil, fmt.Errorf("ts_parse_table has %d rows, want LARGE_STATE_COUNT=%d", seenRows, largeCount)
		}
		l.ParseTable = flat
	}

	// --- ts_small_parse_table_map ---
	{
		a, err := arr("ts_small_parse_table_map")
		if err != nil {
			return nil, err
		}
		items, err := denseArrayItems(a.init, env, "ts_small_parse_table_map")
		if err != nil {
			return nil, err
		}
		mapLen := stateCount - largeCount
		if len(items) != mapLen {
			return nil, fmt.Errorf("ts_small_parse_table_map has %d entries, want STATE_COUNT-LARGE_STATE_COUNT=%d", len(items), mapLen)
		}
		m := make([]uint32, mapLen)
		for i, v := range items {
			x, err := asI64(v, env)
			if err != nil {
				return nil, err
			}
			if x < 0 || x > 0xFFFFFFFF {
				return nil, fmt.Errorf("line %d: small_parse_table_map value out of uint32", v.line)
			}
			m[i] = uint32(x)
		}
		l.SmallParseTableMap = m
	}

	// --- ts_small_parse_table ---
	{
		a, err := arr("ts_small_parse_table")
		if err != nil {
			return nil, err
		}
		items, err := denseArrayItems(a.init, env, "ts_small_parse_table")
		if err != nil {
			return nil, err
		}
		flat := make([]uint16, len(items))
		for i, v := range items {
			u, err := asU16(v, env)
			if err != nil {
				return nil, err
			}
			flat[i] = u
		}
		l.SmallParseTable = flat
		r.Stats.SmallTableLen = len(flat)
		r.Stats.SmallMapLen = len(l.SmallParseTableMap)
	}

	// --- ts_parse_actions ---
	{
		a, err := arr("ts_parse_actions")
		if err != nil {
			return nil, err
		}
		items, err := denseArrayItems(a.init, env, "ts_parse_actions")
		if err != nil {
			return nil, err
		}
		slots := make([]actionSlot, len(items))
		for i, v := range items {
			s, err := parseActionSlot(v, env)
			if err != nil {
				return nil, err
			}
			slots[i] = s
		}
		entries := make([]lang.ActionEntry, len(slots))
		slot := 0
		entriesCount, actionsCount := 0, 0
		for slot < len(slots) {
			en := slots[slot]
			if en.kind != slotEntry {
				return nil, fmt.Errorf("line %d: parse action slot %d is not an entry", en.line, slot)
			}
			cnt := int(en.count)
			if slot+1+cnt > len(slots) {
				return nil, fmt.Errorf("line %d: entry at slot %d has count %d, only %d slots follow", en.line, slot, cnt, len(slots)-slot-1)
			}
			var acts []lang.Action
			if cnt > 0 {
				acts = make([]lang.Action, cnt)
			}
			for j := 0; j < cnt; j++ {
				as := slots[slot+1+j]
				switch as.kind {
				case slotShift:
					acts[j] = lang.Action{Type: lang.ActionShift, State: lang.State(as.state)}
				case slotShiftRepeat:
					acts[j] = lang.Action{Type: lang.ActionShift, State: lang.State(as.state), Repetition: true}
				case slotShiftExtra:
					acts[j] = lang.Action{Type: lang.ActionShift, Extra: true}
				case slotReduce:
					acts[j] = lang.Action{
						Type: lang.ActionReduce, Symbol: as.symbol, ChildCount: as.childCount,
						DynamicPrecedence: as.dynPrec, ProductionID: as.prodID,
					}
				case slotAccept:
					acts[j] = lang.Action{Type: lang.ActionAccept}
				case slotRecover:
					acts[j] = lang.Action{Type: lang.ActionRecover}
				default:
					return nil, fmt.Errorf("line %d: slot %d is an entry inside an action list", as.line, slot+1+j)
				}
			}
			entries[slot] = lang.ActionEntry{Reusable: en.reusable, ActionCount: en.count, Actions: acts}
			slot += 1 + cnt
			entriesCount++
			actionsCount += cnt
		}
		if slot != len(slots) {
			return nil, fmt.Errorf("ts_parse_actions walk ended at %d of %d slots", slot, len(slots))
		}
		l.ActionEntries = entries
		r.Stats.ActionSlots = len(slots)
		r.Stats.ActionEntries = entriesCount
		r.Stats.ActionCount = actionsCount
		r.Checks = append(r.Checks, fmt.Sprintf("actions: %d slots = %d entries + %d actions", len(slots), entriesCount, actionsCount))
	}

	// --- character sets ---
	{
		r.CharSets = map[string][]lang.CharRange{}
		var setNames []string
		for name, a := range r.Arrays {
			if a.typ != "TSCharacterRange" {
				continue
			}
			used[name] = true
			items, err := denseArrayItems(a.init, env, name)
			if err != nil {
				return nil, err
			}
			ranges := make([]lang.CharRange, len(items))
			for i, v := range items {
				if v.kind != valList {
					return nil, fmt.Errorf("line %d: %s element is not a range literal", v.line, name)
				}
				rng, err := parseCharRange(v, env)
				if err != nil {
					return nil, err
				}
				if i > 0 && rng.Lo <= ranges[i-1].Hi {
					return nil, fmt.Errorf("%s: range %d [%d,%d] overlaps or is unsorted after [%d,%d]", name, i, rng.Lo, rng.Hi, ranges[i-1].Lo, ranges[i-1].Hi)
				}
				if rng.Lo < 0 || rng.Hi > 0x10FFFF {
					return nil, fmt.Errorf("%s: range [%d,%d] outside [0,0x10FFFF]", name, rng.Lo, rng.Hi)
				}
				ranges[i] = rng
			}
			r.CharSets[name] = ranges
			setNames = append(setNames, name)
		}
		sort.Strings(setNames)
		if r.Stats.CharsetRanges == nil {
			r.Stats.CharsetRanges = map[string]int{}
		}
		for _, n := range setNames {
			r.Stats.CharsetRanges[n] = len(r.CharSets[n])
			r.Checks = append(r.Checks, fmt.Sprintf("charset %s: %d ranges, [%d,%d]..[%d,%d]", n, len(r.CharSets[n]),
				r.CharSets[n][0].Lo, r.CharSets[n][0].Hi,
				r.CharSets[n][len(r.CharSets[n])-1].Lo, r.CharSets[n][len(r.CharSets[n])-1].Hi))
		}
	}

	// --- lexer DFAs ---
	body, ok := r.Funcs["ts_lex"]
	if !ok {
		return nil, fmt.Errorf("function ts_lex not found")
	}
	lexDFA, lexStats, err := parseLexDFA("ts_lex", body, env, r.CharSets)
	if err != nil {
		return nil, err
	}
	l.Lex = lexDFA
	r.Stats.Lex = lexStats
	body, ok = r.Funcs["ts_lex_keywords"]
	if !ok {
		return nil, fmt.Errorf("function ts_lex_keywords not found")
	}
	kwDFA, kwStats, err := parseLexDFA("ts_lex_keywords", body, env, r.CharSets)
	if err != nil {
		return nil, err
	}
	l.Keywords = kwDFA
	r.Stats.Keywords = kwStats
	r.Checks = append(r.Checks,
		fmt.Sprintf("DFA ts_lex: states=%d transitions=%d ranges=%d acceptStates=%d eofStates=%d setRefs=%d",
			lexStats.States, lexStats.Transitions, lexStats.Ranges, lexStats.AcceptStates, lexStats.EOFStates, lexStats.SetRefs),
		fmt.Sprintf("DFA ts_lex_keywords: states=%d transitions=%d ranges=%d acceptStates=%d eofStates=%d setRefs=%d",
			kwStats.States, kwStats.Transitions, kwStats.Ranges, kwStats.AcceptStates, kwStats.EOFStates, kwStats.SetRefs))

	// --- TSLanguage literal ---
	langDecl, ok := r.Arrays["language"]
	if !ok || langDecl.typ != "TSLanguage" {
		return nil, fmt.Errorf("TSLanguage literal `language` not found")
	}
	used["language"] = true
	if langDecl.init.kind != valList {
		return nil, fmt.Errorf("TSLanguage literal is not a list")
	}
	lf := listFields(langDecl.init)
	get := func(name string) (*value, error) {
		v, ok := lf[name]
		if !ok {
			return nil, fmt.Errorf("TSLanguage literal missing field .%s", name)
		}
		return v, nil
	}
	checkScalar := func(field, define string) error {
		v, err := get(field)
		if err != nil {
			return err
		}
		x, err := env.eval(v)
		if err != nil {
			return err
		}
		want := r.Defines[define]
		if x != want {
			return fmt.Errorf("TSLanguage.%s = %d, want %s=%d", field, x, define, want)
		}
		return nil
	}
	for _, c := range [][2]string{
		{"abi_version", "LANGUAGE_VERSION"}, {"symbol_count", "SYMBOL_COUNT"}, {"alias_count", "ALIAS_COUNT"},
		{"token_count", "TOKEN_COUNT"}, {"external_token_count", "EXTERNAL_TOKEN_COUNT"},
		{"state_count", "STATE_COUNT"}, {"large_state_count", "LARGE_STATE_COUNT"},
		{"production_id_count", "PRODUCTION_ID_COUNT"}, {"field_count", "FIELD_COUNT"},
		{"max_alias_sequence_length", "MAX_ALIAS_SEQUENCE_LENGTH"},
		{"supertype_count", "SUPERTYPE_COUNT"}, {"max_reserved_word_set_size", "MAX_RESERVED_WORD_SET_SIZE"},
	} {
		if err := checkScalar(c[0], c[1]); err != nil {
			return nil, err
		}
	}
	{
		v, err := get("keyword_capture_token")
		if err != nil {
			return nil, err
		}
		s, err := asSym(v, env)
		if err != nil {
			return nil, err
		}
		l.KeywordCaptureToken = s
		v, err = get("name")
		if err != nil {
			return nil, err
		}
		s2, err := cString(v)
		if err != nil {
			return nil, err
		}
		l.Name = s2
		v, err = get("metadata")
		if err != nil {
			return nil, err
		}
		if v.kind != valList {
			return nil, fmt.Errorf("TSLanguage.metadata is not a struct literal")
		}
		md := listFields(v)
		parseMD := func(name string) (uint8, error) {
			mv, ok := md[name]
			if !ok {
				return 0, fmt.Errorf("metadata missing .%s", name)
			}
			u, err := asU8(mv, env)
			if err != nil {
				return 0, err
			}
			return u, nil
		}
		if l.Metadata.Major, err = parseMD("major_version"); err != nil {
			return nil, err
		}
		if l.Metadata.Minor, err = parseMD("minor_version"); err != nil {
			return nil, err
		}
		if l.Metadata.Patch, err = parseMD("patch_version"); err != nil {
			return nil, err
		}
	}
	refRoot := func(v *value) (string, error) {
		switch v.kind {
		case valRef, valIdent:
			return v.name, nil
		case valCall:
			return v.name, nil
		default:
			return "", fmt.Errorf("line %d: expected array/function reference", v.line)
		}
	}
	checkRef := func(field, want string) error {
		v, err := get(field)
		if err != nil {
			return err
		}
		got, err := refRoot(v)
		if err != nil {
			return fmt.Errorf("TSLanguage.%s: %w", field, err)
		}
		if got != want {
			return fmt.Errorf("TSLanguage.%s references %q, want %q", field, got, want)
		}
		return nil
	}
	for _, c := range [][2]string{
		{"parse_table", "ts_parse_table"}, {"small_parse_table", "ts_small_parse_table"},
		{"small_parse_table_map", "ts_small_parse_table_map"}, {"parse_actions", "ts_parse_actions"},
		{"symbol_names", "ts_symbol_names"}, {"field_names", "ts_field_names"},
		{"field_map_slices", "ts_field_map_slices"}, {"field_map_entries", "ts_field_map_entries"},
		{"supertype_map_slices", "ts_supertype_map_slices"}, {"supertype_map_entries", "ts_supertype_map_entries"},
		{"supertype_symbols", "ts_supertype_symbols"}, {"symbol_metadata", "ts_symbol_metadata"},
		{"public_symbol_map", "ts_symbol_map"}, {"alias_map", "ts_non_terminal_alias_map"},
		{"alias_sequences", "ts_alias_sequences"}, {"lex_modes", "ts_lex_modes"},
		{"lex_fn", "ts_lex"}, {"keyword_lex_fn", "ts_lex_keywords"},
		{"primary_state_ids", "ts_primary_state_ids"}, {"reserved_words", "ts_reserved_words"},
	} {
		if err := checkRef(c[0], c[1]); err != nil {
			return nil, err
		}
	}

	// Any parsed array not consumed above is unexpected.
	for name := range r.Arrays {
		if !used[name] {
			return nil, fmt.Errorf("unhandled array %s (type %s)", name, r.Arrays[name].typ)
		}
	}
	return l, nil
}

func parseMapSlice(v *value, env *constEnv) (lang.MapSlice, error) {
	if v.kind != valList {
		return lang.MapSlice{}, fmt.Errorf("line %d: TSMapSlice is not a struct literal", v.line)
	}
	var ms lang.MapSlice
	pos := 0
	for _, it := range v.items {
		var dst *uint16
		if it.field != "" {
			switch it.field {
			case "index":
				dst = &ms.Index
			case "length":
				dst = &ms.Length
			default:
				return ms, fmt.Errorf("line %d: unknown TSMapSlice field .%s", it.val.line, it.field)
			}
		} else {
			switch pos {
			case 0:
				dst = &ms.Index
			case 1:
				dst = &ms.Length
			default:
				return ms, fmt.Errorf("line %d: too many TSMapSlice fields", it.val.line)
			}
			pos++
		}
		u, err := asU16(it.val, env)
		if err != nil {
			return ms, err
		}
		*dst = u
	}
	return ms, nil
}

//nolint:gosec // both bounds are validated to [0, 0x10FFFF] before the int32 conversion.
func parseCharRange(v *value, env *constEnv) (lang.CharRange, error) {
	if v.kind != valList || len(v.items) != 2 {
		return lang.CharRange{}, fmt.Errorf("line %d: character range must have two bounds", v.line)
	}
	lo, err := env.eval(v.items[0].val)
	if err != nil {
		return lang.CharRange{}, err
	}
	hi, err := env.eval(v.items[1].val)
	if err != nil {
		return lang.CharRange{}, err
	}
	if lo > hi || lo < 0 || hi > 0x10FFFF {
		return lang.CharRange{}, fmt.Errorf("line %d: bad character range [%d,%d]", v.line, lo, hi)
	}
	return lang.CharRange{Lo: int32(lo), Hi: int32(hi)}, nil
}

type slotKind uint8

const (
	slotEntry slotKind = iota
	slotShift
	slotShiftRepeat
	slotShiftExtra
	slotReduce
	slotAccept
	slotRecover
)

type actionSlot struct {
	kind       slotKind
	line       int
	count      uint8
	reusable   bool
	state      uint16
	symbol     lang.Symbol
	childCount uint8
	dynPrec    int16
	prodID     uint16
}

//nolint:gocognit,gocyclo,cyclop,funlen // ported M6 extractor: parse-action macro parser kept identical for parity.
func parseActionSlot(v *value, env *constEnv) (actionSlot, error) {
	switch v.kind {
	case valInt, valString, valIdent, valRef:
	case valList:
		f := listFields(v)
		ev, ok := f["entry"]
		if !ok || len(f) != 1 || ev.kind != valList {
			return actionSlot{}, fmt.Errorf("line %d: action slot list is not {.entry = {...}}", v.line)
		}
		ef := listFields(ev)
		countV, ok1 := ef["count"]
		reusableV, ok2 := ef["reusable"]
		if !ok1 || !ok2 || len(ef) != 2 {
			return actionSlot{}, fmt.Errorf("line %d: entry literal must have .count and .reusable", v.line)
		}
		cnt, err := asU8(countV, env)
		if err != nil {
			return actionSlot{}, err
		}
		re, err := boolVal(reusableV)
		if err != nil {
			return actionSlot{}, err
		}
		return actionSlot{kind: slotEntry, line: v.line, count: cnt, reusable: re}, nil
	case valCall:
		switch v.name {
		case "SHIFT", "SHIFT_REPEAT":
			if len(v.args) != 1 {
				return actionSlot{}, fmt.Errorf("line %d: %s expects one argument", v.line, v.name)
			}
			st, err := asU16(v.args[0], env)
			if err != nil {
				return actionSlot{}, err
			}
			k := slotShift
			if v.name == "SHIFT_REPEAT" {
				k = slotShiftRepeat
			}
			return actionSlot{kind: k, line: v.line, state: st}, nil
		case "SHIFT_EXTRA":
			if len(v.args) != 0 {
				return actionSlot{}, fmt.Errorf("line %d: SHIFT_EXTRA takes no arguments", v.line)
			}
			return actionSlot{kind: slotShiftExtra, line: v.line}, nil
		case "REDUCE":
			if len(v.args) != 4 {
				return actionSlot{}, fmt.Errorf("line %d: REDUCE expects four arguments", v.line)
			}
			sym, err := asSym(v.args[0], env)
			if err != nil {
				return actionSlot{}, err
			}
			cc, err := asU8(v.args[1], env)
			if err != nil {
				return actionSlot{}, err
			}
			dp, err := asI64(v.args[2], env)
			if err != nil {
				return actionSlot{}, err
			}
			if dp < -32768 || dp > 32767 {
				return actionSlot{}, fmt.Errorf("line %d: REDUCE dynamic precedence %d out of int16", v.line, dp)
			}
			pid, err := asU16(v.args[3], env)
			if err != nil {
				return actionSlot{}, err
			}
			return actionSlot{kind: slotReduce, line: v.line, symbol: sym, childCount: cc, dynPrec: int16(dp), prodID: pid}, nil
		case "ACCEPT_INPUT":
			if len(v.args) != 0 {
				return actionSlot{}, fmt.Errorf("line %d: ACCEPT_INPUT takes no arguments", v.line)
			}
			return actionSlot{kind: slotAccept, line: v.line}, nil
		case "RECOVER":
			if len(v.args) != 0 {
				return actionSlot{}, fmt.Errorf("line %d: RECOVER takes no arguments", v.line)
			}
			return actionSlot{kind: slotRecover, line: v.line}, nil
		default:
			return actionSlot{}, fmt.Errorf("line %d: unknown parse action macro %s", v.line, v.name)
		}
	}
	return actionSlot{}, fmt.Errorf("line %d: unsupported parse action initializer", v.line)
}
