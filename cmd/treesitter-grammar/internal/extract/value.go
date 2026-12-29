package extract

import "fmt"

// value is a parsed C initializer expression: an integer/char/string literal,
// an identifier, a macro call, an address-of reference or a braced list with
// optional [index] and .field designators.
type valKind uint8

const (
	valInt valKind = iota
	valString
	valIdent
	valCall
	valRef
	valList
)

type value struct {
	kind   valKind
	line   int
	intVal int64
	strVal []byte
	name   string
	args   []*value
	items  []item
}

type item struct {
	index *value // [expr] designator; nil when positional or field
	field string // .name designator; "" otherwise
	val   *value
}

type tparser struct {
	toks []token
	pos  int
}

func (p *tparser) peek() token { return p.toks[p.pos] }
func (p *tparser) peekAt(off int) token {
	if p.pos+off >= len(p.toks) {
		return p.toks[len(p.toks)-1]
	}
	return p.toks[p.pos+off]
}
func (p *tparser) next() token {
	t := p.toks[p.pos]
	if t.kind != tEOF {
		p.pos++
	}
	return t
}

func (p *tparser) expectPunct(s string) error {
	t := p.next()
	if !t.is(s) {
		return fmt.Errorf("line %d: expected %q, got %q", t.line, s, t.text)
	}
	return nil
}

func (p *tparser) expectIdent() (string, error) {
	t := p.next()
	if t.kind != tIdent {
		return "", fmt.Errorf("line %d: expected identifier, got %q", t.line, t.text)
	}
	return t.text, nil
}

// parseInitializer parses one initializer value at the current position.
func (p *tparser) parseInitializer() (*value, error) {
	if p.peek().is("{") {
		return p.parseList()
	}
	return p.parseScalar()
}

//nolint:gocognit // ported M6 extractor: C initializer list parser kept identical for parity.
func (p *tparser) parseList() (*value, error) {
	open := p.next() // '{'
	if !open.is("{") {
		return nil, fmt.Errorf("line %d: expected {", open.line)
	}
	v := &value{kind: valList, line: open.line}
	for {
		t := p.peek()
		if t.is("}") {
			p.next()
			return v, nil
		}
		if t.kind == tEOF {
			return nil, fmt.Errorf("line %d: unterminated initializer list", open.line)
		}
		var it item
		//nolint:nestif // ported M6 extractor: [index] designator parsing kept identical for parity.
		if t.is("[") {
			p.next()
			idx, err := p.parseScalar()
			if err != nil {
				return nil, err
			}
			if err := p.expectPunct("]"); err != nil {
				return nil, err
			}
			if err := p.expectPunct("="); err != nil {
				return nil, err
			}
			it.index = idx
		} else if t.is(".") {
			p.next()
			f, err := p.expectIdent()
			if err != nil {
				return nil, err
			}
			if err := p.expectPunct("="); err != nil {
				return nil, err
			}
			it.field = f
		}
		val, err := p.parseInitializer()
		if err != nil {
			return nil, err
		}
		it.val = val
		v.items = append(v.items, it)
		sep := p.next()
		if sep.is(",") {
			continue
		}
		if sep.is("}") {
			return v, nil
		}
		return nil, fmt.Errorf("line %d: expected , or } in list, got %q", sep.line, sep.text)
	}
}

// isCast reports whether the parenthesized tokens at the current position are
// a C cast such as (const void*) in `.lex_modes = (const void*)ts_lex_modes`.
func (p *tparser) isCast() bool {
	if !p.peek().is("(") {
		return false
	}
	nxt := p.peekAt(1)
	if nxt.kind != tIdent {
		return false
	}
	switch nxt.text {
	case "const", "void", "unsigned", "signed", "char", "int", "short", "long":
	default:
		return false
	}
	depth := 0
	for off := 0; ; off++ {
		t := p.peekAt(off)
		if t.kind == tEOF {
			return false
		}
		if t.is("(") {
			depth++
		} else if t.is(")") {
			depth--
			if depth == 0 {
				return true
			}
		}
	}
}

//nolint:gocognit,gocyclo,cyclop,funlen // ported M6 extractor: C scalar initializer parser kept identical for parity.
func (p *tparser) parseScalar() (*value, error) {
	t := p.peek()
	//nolint:nestif // ported M6 extractor: C cast skipping kept identical for parity.
	if t.is("(") && p.isCast() {
		depth := 0
		for {
			c := p.next()
			if c.is("(") {
				depth++
			} else if c.is(")") {
				depth--
				if depth == 0 {
					break
				}
			}
		}
		return p.parseScalar()
	}
	if t.is("-") {
		p.next()
		inner, err := p.parseScalar()
		if err != nil {
			return nil, err
		}
		if inner.kind != valInt {
			return nil, fmt.Errorf("line %d: unary minus on non-integer", t.line)
		}
		inner.intVal = -inner.intVal
		return inner, nil
	}
	if t.is("+") {
		p.next()
		return p.parseScalar()
	}
	if t.is("&") {
		p.next()
		name, err := p.expectIdent()
		if err != nil {
			return nil, err
		}
		ref := &value{kind: valRef, line: t.line, name: name}
		for p.peek().is("[") {
			p.next()
			idx, err := p.parseScalar()
			if err != nil {
				return nil, err
			}
			if err := p.expectPunct("]"); err != nil {
				return nil, err
			}
			ref.args = append(ref.args, idx)
		}
		return ref, nil
	}
	switch t.kind {
	case tNumber, tChar:
		p.next()
		return &value{kind: valInt, line: t.line, intVal: t.i}, nil
	case tString:
		var buf []byte
		line := t.line
		for p.peek().kind == tString {
			s := p.next()
			buf = append(buf, s.s...)
		}
		return &value{kind: valString, line: line, strVal: buf}, nil
	case tIdent:
		p.next()
		//nolint:nestif // ported M6 extractor: macro call parsing kept identical for parity.
		if p.peek().is("(") {
			p.next()
			call := &value{kind: valCall, line: t.line, name: t.text}
			if p.peek().is(")") {
				p.next()
				return call, nil
			}
			for {
				arg, err := p.parseScalar()
				if err != nil {
					return nil, err
				}
				call.args = append(call.args, arg)
				sep := p.next()
				if sep.is(")") {
					break
				}
				if !sep.is(",") {
					return nil, fmt.Errorf("line %d: expected , or ) in call %s, got %q", sep.line, t.text, sep.text)
				}
			}
			return call, nil
		}
		return &value{kind: valIdent, line: t.line, name: t.text}, nil
	case tEOF, tPunct:
	}
	return nil, fmt.Errorf("line %d: unexpected token %q in initializer", t.line, t.text)
}

// constEnv resolves constants in designators and table values.
type constEnv struct {
	defines map[string]int64
	symbols map[string]int64
	fields  map[string]int64
	large   int64
}

func (e *constEnv) eval(v *value) (int64, error) {
	switch v.kind {
	case valInt:
		return v.intVal, nil
	case valIdent:
		if x, ok := e.defines[v.name]; ok {
			return x, nil
		}
		if x, ok := e.symbols[v.name]; ok {
			return x, nil
		}
		if x, ok := e.fields[v.name]; ok {
			return x, nil
		}
		return 0, fmt.Errorf("line %d: unknown constant %q", v.line, v.name)
	case valCall:
		if len(v.args) != 1 {
			return 0, fmt.Errorf("line %d: %s() expects one argument", v.line, v.name)
		}
		arg, err := e.eval(v.args[0])
		if err != nil {
			return 0, err
		}
		switch v.name {
		case "STATE", "ACTIONS":
			return arg, nil
		case "SMALL_STATE":
			return arg - e.large, nil
		default:
			return 0, fmt.Errorf("line %d: unknown macro %s in constant expression", v.line, v.name)
		}
	case valString, valRef, valList:
	}
	return 0, fmt.Errorf("line %d: value is not an integer constant", v.line)
}

// walkArrayItems resolves C array initializer semantics: a positional item
// follows the previous element; a [expr] designator sets the index for that
// item and the next positional one.
func walkArrayItems(list *value, env *constEnv, fn func(idx int, v *value) error) error {
	if list.kind != valList {
		return fmt.Errorf("line %d: expected initializer list", list.line)
	}
	next := 0
	for _, it := range list.items {
		if it.field != "" {
			return fmt.Errorf("line %d: unexpected field designator .%s in array", it.val.line, it.field)
		}
		var idx int
		if it.index != nil {
			x, err := env.eval(it.index)
			if err != nil {
				return err
			}
			if x < 0 {
				return fmt.Errorf("line %d: negative array index %d", it.val.line, x)
			}
			idx = int(x)
		} else {
			idx = next
		}
		next = idx + 1
		if err := fn(idx, it.val); err != nil {
			return err
		}
	}
	return nil
}

func boolVal(v *value) (bool, error) {
	if v.kind == valIdent {
		switch v.name {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	}
	return false, fmt.Errorf("line %d: expected true/false", v.line)
}

// cString returns the bytes of a C string literal up to its first NUL, which
// is what every C runtime consumer sees through strlen/strcmp.
func cString(v *value) (string, error) {
	if v.kind != valString {
		return "", fmt.Errorf("line %d: expected string literal", v.line)
	}
	b := v.strVal
	for i, c := range b {
		if c == 0 {
			b = b[:i]
			break
		}
	}
	return string(b), nil
}

// listFields returns a map of the field-designated items of a struct list.
func listFields(v *value) map[string]*value {
	m := map[string]*value{}
	for _, it := range v.items {
		if it.field != "" {
			m[it.field] = it.val
		}
	}
	return m
}
