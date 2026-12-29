package extract

import (
	"fmt"
	"math"
	"sort"

	"github.com/viridarius/treesitter/internal/lang"
)

// The lookahead domain of a generated grammar condition: TS_DECODE_ERROR is
// U_SENTINEL = -1 (unicode.h:39) and code points run to 0x10FFFF; 0 is also the
// value at EOF. Negated conditions (lookahead != ...) include -1 in C, so the
// interval algebra below works on the closed domain [-1, 0x10FFFF].
const (
	lookaheadMin = int32(-1)
	lookaheadMax = int32(0x10FFFF)
)

type iv struct{ lo, hi int32 }

func ivNormalize(in []iv) []iv {
	var c []iv
	for _, r := range in {
		if r.hi < lookaheadMin || r.lo > lookaheadMax {
			continue
		}
		if r.lo < lookaheadMin {
			r.lo = lookaheadMin
		}
		if r.hi > lookaheadMax {
			r.hi = lookaheadMax
		}
		if r.lo <= r.hi {
			c = append(c, r)
		}
	}
	sort.Slice(c, func(i, j int) bool {
		if c[i].lo != c[j].lo {
			return c[i].lo < c[j].lo
		}
		return c[i].hi < c[j].hi
	})
	var out []iv
	for _, r := range c {
		if len(out) > 0 && int64(r.lo) <= int64(out[len(out)-1].hi)+1 {
			if r.hi > out[len(out)-1].hi {
				out[len(out)-1].hi = r.hi
			}
			continue
		}
		out = append(out, r)
	}
	return out
}

func ivUnion(a, b []iv) []iv {
	all := make([]iv, 0, len(a)+len(b))
	all = append(all, a...)
	all = append(all, b...)
	return ivNormalize(all)
}

func ivIntersect(a, b []iv) []iv {
	var out []iv
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		lo := a[i].lo
		if b[j].lo > lo {
			lo = b[j].lo
		}
		hi := a[i].hi
		if b[j].hi < hi {
			hi = b[j].hi
		}
		if lo <= hi {
			out = append(out, iv{lo, hi})
		}
		if a[i].hi < b[j].hi {
			i++
		} else {
			j++
		}
	}
	return out
}

func ivComplement(a []iv) []iv {
	a = ivNormalize(a)
	var out []iv
	next := lookaheadMin
	for _, r := range a {
		if r.lo > next {
			out = append(out, iv{next, r.lo - 1})
		}
		if r.hi == lookaheadMax {
			return out
		}
		next = r.hi + 1
	}
	if next <= lookaheadMax {
		out = append(out, iv{next, lookaheadMax})
	}
	return out
}

func ivContains(a []iv, x int32) bool {
	for _, r := range a {
		if x < r.lo {
			return false
		}
		if x <= r.hi {
			return true
		}
	}
	return false
}

func ivFromLang(rs []lang.CharRange) []iv {
	out := make([]iv, len(rs))
	for i, r := range rs {
		out[i] = iv{r.Lo, r.Hi}
	}
	return out
}

func ivToLang(rs []iv) []lang.CharRange {
	out := make([]lang.CharRange, len(rs))
	for i, r := range rs {
		out[i] = lang.CharRange{Lo: r.lo, Hi: r.hi}
	}
	return out
}

func cmpRanges(op string, lit int32) ([]iv, error) {
	switch op {
	case "==":
		return ivNormalize([]iv{{lit, lit}}), nil
	case "!=":
		return ivComplement(ivNormalize([]iv{{lit, lit}})), nil
	case "<=":
		return ivNormalize([]iv{{lookaheadMin, lit}}), nil
	case "<":
		if lit == math.MinInt32 {
			return nil, nil
		}
		return ivNormalize([]iv{{lookaheadMin, lit - 1}}), nil
	case ">=":
		return ivNormalize([]iv{{lit, lookaheadMax}}), nil
	case ">":
		if lit == math.MaxInt32 {
			return nil, nil
		}
		return ivNormalize([]iv{{lit + 1, lookaheadMax}}), nil
	}
	return nil, fmt.Errorf("unknown comparison operator %q", op)
}

type condKind uint8

const (
	condAnd condKind = iota
	condOr
	condCmp
	condSet
	condEOF
)

type condNode struct {
	kind condKind
	line int
	kids []*condNode
	op   string
	lit  int32
	set  string
}

type condParser struct {
	toks []token
	pos  int
	sets map[string][]lang.CharRange
}

func (c *condParser) peek() token {
	if c.pos >= len(c.toks) {
		return token{kind: tEOF}
	}
	return c.toks[c.pos]
}
func (c *condParser) next() token {
	t := c.peek()
	if t.kind != tEOF {
		c.pos++
	}
	return t
}
func (c *condParser) expectPunct(s string) error {
	t := c.next()
	if !t.is(s) {
		return fmt.Errorf("line %d: condition: expected %q, got %q", t.line, s, t.text)
	}
	return nil
}

func (c *condParser) parseOr() (*condNode, error) {
	left, err := c.parseAnd()
	if err != nil {
		return nil, err
	}
	for c.peek().is("||") {
		c.next()
		right, err := c.parseAnd()
		if err != nil {
			return nil, err
		}
		left = &condNode{kind: condOr, line: left.line, kids: []*condNode{left, right}}
	}
	return left, nil
}

func (c *condParser) parseAnd() (*condNode, error) {
	left, err := c.parsePrimary()
	if err != nil {
		return nil, err
	}
	for c.peek().is("&&") {
		c.next()
		right, err := c.parsePrimary()
		if err != nil {
			return nil, err
		}
		left = &condNode{kind: condAnd, line: left.line, kids: []*condNode{left, right}}
	}
	return left, nil
}

type operand struct {
	isLookahead bool
	lit         int32
}

func (c *condParser) parseOperand() (operand, error) {
	t := c.peek()
	if t.kind == tIdent && t.text == "lookahead" {
		c.next()
		return operand{isLookahead: true}, nil
	}
	neg := false
	if t.is("-") {
		c.next()
		neg = true
		t = c.peek()
	}
	if t.kind == tNumber || t.kind == tChar {
		c.next()
		if t.i < -0x10FFFF || t.i > 0x10FFFF {
			return operand{}, fmt.Errorf("line %d: condition literal %d out of range", t.line, t.i)
		}
		v := int32(t.i)
		if neg {
			v = -v
		}
		return operand{lit: v}, nil
	}
	return operand{}, fmt.Errorf("line %d: unexpected condition operand %q", t.line, t.text)
}

//nolint:gocognit,gocyclo,cyclop,funlen // ported M6 extractor: condition parser kept identical for parity.
func (c *condParser) parsePrimary() (*condNode, error) {
	t := c.peek()
	if t.is("(") {
		c.next()
		n, err := c.parseOr()
		if err != nil {
			return nil, err
		}
		if err := c.expectPunct(")"); err != nil {
			return nil, err
		}
		return n, nil
	}
	if t.kind == tIdent && t.text == "eof" {
		c.next()
		return &condNode{kind: condEOF, line: t.line}, nil
	}
	//nolint:nestif // ported M6 extractor: set_contains condition parsing kept identical for parity.
	if t.kind == tIdent && t.text == "set_contains" {
		c.next()
		if err := c.expectPunct("("); err != nil {
			return nil, err
		}
		nameTok := c.next()
		if nameTok.kind != tIdent {
			return nil, fmt.Errorf("line %d: set_contains: expected set name", nameTok.line)
		}
		if err := c.expectPunct(","); err != nil {
			return nil, err
		}
		lenTok := c.next()
		if lenTok.kind != tNumber {
			return nil, fmt.Errorf("line %d: set_contains: expected length", lenTok.line)
		}
		if err := c.expectPunct(","); err != nil {
			return nil, err
		}
		la := c.next()
		if la.kind != tIdent || la.text != "lookahead" {
			return nil, fmt.Errorf("line %d: set_contains: expected lookahead", la.line)
		}
		if err := c.expectPunct(")"); err != nil {
			return nil, err
		}
		rs, ok := c.sets[nameTok.text]
		if !ok {
			return nil, fmt.Errorf("line %d: set_contains references unknown character set %s", nameTok.line, nameTok.text)
		}
		if int(lenTok.i) != len(rs) {
			return nil, fmt.Errorf("line %d: set_contains(%s, %d) does not match extracted set size %d", nameTok.line, nameTok.text, lenTok.i, len(rs))
		}
		return &condNode{kind: condSet, line: t.line, set: nameTok.text}, nil
	}
	left, err := c.parseOperand()
	if err != nil {
		return nil, err
	}
	opTok := c.next()
	var op string
	switch opTok.text {
	case "==", "!=", "<=", ">=", "<", ">":
		if opTok.kind == tPunct {
			op = opTok.text
		}
	}
	if op == "" {
		return nil, fmt.Errorf("line %d: expected comparison operator, got %q", opTok.line, opTok.text)
	}
	right, err := c.parseOperand()
	if err != nil {
		return nil, err
	}
	var lit int32
	switch {
	case left.isLookahead && !right.isLookahead:
		lit = right.lit
	case !left.isLookahead && right.isLookahead:
		lit = left.lit
		switch op {
		case "<=":
			op = ">="
		case "<":
			op = ">"
		case ">=":
			op = "<="
		case ">":
			op = "<"
		}
	default:
		return nil, fmt.Errorf("line %d: condition comparison needs exactly one lookahead operand", opTok.line)
	}
	return &condNode{kind: condCmp, line: opTok.line, op: op, lit: lit}, nil
}

func parseCond(toks []token, sets map[string][]lang.CharRange) (*condNode, error) {
	c := &condParser{toks: toks, sets: sets}
	if len(toks) == 0 {
		return nil, fmt.Errorf("empty condition")
	}
	n, err := c.parseOr()
	if err != nil {
		return nil, err
	}
	if c.pos != len(toks) {
		t := c.peek()
		return nil, fmt.Errorf("line %d: trailing tokens in condition near %q", t.line, t.text)
	}
	return n, nil
}

func condContainsEOF(n *condNode) bool {
	if n.kind == condEOF {
		return true
	}
	for _, k := range n.kids {
		if condContainsEOF(k) {
			return true
		}
	}
	return false
}

func condRanges(n *condNode, sets map[string][]lang.CharRange) ([]iv, error) {
	switch n.kind {
	case condCmp:
		return cmpRanges(n.op, n.lit)
	case condSet:
		return ivNormalize(ivFromLang(sets[n.set])), nil
	case condOr:
		var out []iv
		for _, k := range n.kids {
			r, err := condRanges(k, sets)
			if err != nil {
				return nil, err
			}
			out = ivUnion(out, r)
		}
		return out, nil
	case condAnd:
		var out []iv
		for i, k := range n.kids {
			r, err := condRanges(k, sets)
			if err != nil {
				return nil, err
			}
			if i == 0 {
				out = r
			} else {
				out = ivIntersect(out, r)
			}
		}
		return out, nil
	case condEOF:
	}
	return nil, fmt.Errorf("unsupported condition node")
}

//nolint:gocyclo,cyclop // ported M6 extractor: condition evaluator kept identical for parity.
func condEval(n *condNode, la int32, sets map[string][]lang.CharRange) bool {
	switch n.kind {
	case condCmp:
		switch n.op {
		case "==":
			return la == n.lit
		case "!=":
			return la != n.lit
		case "<=":
			return la <= n.lit
		case "<":
			return la < n.lit
		case ">=":
			return la >= n.lit
		case ">":
			return la > n.lit
		}
	case condSet:
		rs := sets[n.set]
		lo, hi := 0, len(rs)-1
		for lo <= hi {
			mid := (lo + hi) / 2
			r := rs[mid]
			switch {
			case la < r.Lo:
				hi = mid - 1
			case la > r.Hi:
				lo = mid + 1
			default:
				return true
			}
		}
		return false
	case condOr:
		for _, k := range n.kids {
			if condEval(k, la, sets) {
				return true
			}
		}
		return false
	case condAnd:
		for _, k := range n.kids {
			if !condEval(k, la, sets) {
				return false
			}
		}
		return true
	case condEOF:
	}
	return false
}

// checkCondSamples verifies the interval translation against direct AST
// evaluation at every range endpoint and every literal in the expression.
//
//nolint:gocognit // ported M6 extractor: condition interval sampler kept identical for parity.
func checkCondSamples(n *condNode, ranges []iv, sets map[string][]lang.CharRange) error {
	pts := map[int32]bool{lookaheadMin: true, 0: true, lookaheadMax: true}
	for _, r := range ranges {
		for _, p := range []int32{r.lo, r.hi, r.lo - 1, r.hi + 1} {
			if p >= lookaheadMin && p <= lookaheadMax {
				pts[p] = true
			}
		}
	}
	var addLits func(*condNode)
	addLits = func(x *condNode) {
		if x.kind == condCmp {
			for _, p := range []int32{x.lit, x.lit - 1, x.lit + 1} {
				if p >= lookaheadMin && p <= lookaheadMax {
					pts[p] = true
				}
			}
		}
		for _, k := range x.kids {
			addLits(k)
		}
	}
	addLits(n)
	for p := range pts {
		want := condEval(n, p, sets)
		got := ivContains(ranges, p)
		if want != got {
			return fmt.Errorf("line %d: condition interval check failed at lookahead %d: C eval %v, ranges %v", n.line, p, want, got)
		}
	}
	return nil
}

type rawClause struct {
	eof           bool
	unconditional bool
	setRef        string
	ranges        []lang.CharRange
	action        lang.DFAAction
	target        uint16
	symbol        lang.Symbol
}

func lookupSymbolName(env *constEnv, name string, line int) (lang.Symbol, error) {
	v, ok := env.symbols[name]
	if !ok {
		return 0, fmt.Errorf("line %d: unknown symbol %q", line, name)
	}
	if v < 0 || v > 0xFFFF {
		return 0, fmt.Errorf("line %d: symbol %q = %d out of range", line, name, v)
	}
	return lang.Symbol(v), nil
}

func literalInt32(t token) (int32, error) {
	if t.kind == tChar || t.kind == tNumber {
		if t.i < -0x10FFFF || t.i > 0x10FFFF {
			return 0, fmt.Errorf("line %d: lexer literal %d out of range", t.line, t.i)
		}
		return int32(t.i), nil
	}
	return 0, fmt.Errorf("line %d: expected character literal, got %q", t.line, t.text)
}

//nolint:gocognit,gocyclo,cyclop,funlen,maintidx // ported M6 extractor: lexer statement parser kept identical for parity.
func parseLexStmts(toks []token, env *constEnv, sets map[string][]lang.CharRange) ([]rawClause, error) {
	var out []rawClause
	q := 0
	peek := func() token {
		if q >= len(toks) {
			return token{kind: tEOF}
		}
		return toks[q]
	}
	next := func() token {
		t := peek()
		if t.kind != tEOF {
			q++
		}
		return t
	}
	expect := func(s string) error {
		t := next()
		if !t.is(s) {
			return fmt.Errorf("line %d: lexer: expected %q, got %q", t.line, s, t.text)
		}
		return nil
	}
	for q < len(toks) {
		t := peek()
		if t.kind != tIdent {
			return nil, fmt.Errorf("line %d: lexer: unexpected token %q", t.line, t.text)
		}
		switch t.text {
		case "END_STATE":
			next()
			if err := expect("("); err != nil {
				return nil, err
			}
			if err := expect(")"); err != nil {
				return nil, err
			}
			if err := expect(";"); err != nil {
				return nil, err
			}
			if q != len(toks) {
				nt := peek()
				return nil, fmt.Errorf("line %d: statement after END_STATE", nt.line)
			}
			return out, nil
		case "ACCEPT_TOKEN":
			next()
			if err := expect("("); err != nil {
				return nil, err
			}
			symTok := next()
			if symTok.kind != tIdent {
				return nil, fmt.Errorf("line %d: ACCEPT_TOKEN expects symbol", symTok.line)
			}
			if err := expect(")"); err != nil {
				return nil, err
			}
			if err := expect(";"); err != nil {
				return nil, err
			}
			sym, err := lookupSymbolName(env, symTok.text, symTok.line)
			if err != nil {
				return nil, err
			}
			// An unconditional ACCEPT_TOKEN (not inside an `if`) executes for
			// every lookahead value, including the lookahead 0 at EOF and -1
			// (TS_DECODE_ERROR). It is represented explicitly as Unconditional
			// rather than as a range over the full lookahead domain, so it
			// stays distinct from a conditional-but-empty clause (which must
			// never match) and does not inflate the inline range stats.
			out = append(out, rawClause{
				unconditional: true,
				action:        lang.DFAActionAccept,
				symbol:        sym,
			})
		case "ADVANCE_MAP":
			next()
			if err := expect("("); err != nil {
				return nil, err
			}
			for {
				if peek().is(")") {
					next()
					break
				}
				litTok := next()
				c, err := literalInt32(litTok)
				if err != nil {
					return nil, err
				}
				if err := expect(","); err != nil {
					return nil, err
				}
				toTok := next()
				if toTok.kind != tNumber || toTok.i < 0 || toTok.i > 0xFFFF {
					return nil, fmt.Errorf("line %d: ADVANCE_MAP target must be a state", toTok.line)
				}
				out = append(out, rawClause{
					ranges: []lang.CharRange{{Lo: c, Hi: c}},
					action: lang.DFAActionAdvance,
					target: uint16(toTok.i),
				})
				if peek().is(",") {
					next()
				}
			}
			if err := expect(";"); err != nil {
				return nil, err
			}
		case "if":
			next()
			if err := expect("("); err != nil {
				return nil, err
			}
			start := q
			depth := 1
			for depth > 0 {
				tt := next()
				if tt.kind == tEOF {
					return nil, fmt.Errorf("line %d: unterminated if condition", t.line)
				}
				if tt.is("(") {
					depth++
				} else if tt.is(")") {
					depth--
				}
			}
			condToks := toks[start : q-1]
			actTok := next()
			if actTok.kind != tIdent {
				return nil, fmt.Errorf("line %d: expected lexer action, got %q", actTok.line, actTok.text)
			}
			if err := expect("("); err != nil {
				return nil, err
			}
			argTok := next()
			if err := expect(")"); err != nil {
				return nil, err
			}
			if err := expect(";"); err != nil {
				return nil, err
			}
			rc := rawClause{}
			switch actTok.text {
			case "ADVANCE", "SKIP":
				if argTok.kind != tNumber || argTok.i < 0 || argTok.i > 0xFFFF {
					return nil, fmt.Errorf("line %d: %s expects a state argument", argTok.line, actTok.text)
				}
				if actTok.text == "SKIP" {
					rc.action = lang.DFAActionSkip
				} else {
					rc.action = lang.DFAActionAdvance
				}
				rc.target = uint16(argTok.i)
			case "ACCEPT_TOKEN":
				if argTok.kind != tIdent {
					return nil, fmt.Errorf("line %d: ACCEPT_TOKEN expects a symbol", argTok.line)
				}
				sym, err := lookupSymbolName(env, argTok.text, argTok.line)
				if err != nil {
					return nil, err
				}
				rc.action = lang.DFAActionAccept
				rc.symbol = sym
			default:
				return nil, fmt.Errorf("line %d: unsupported lexer action %s", actTok.line, actTok.text)
			}
			if len(condToks) == 1 && condToks[0].kind == tIdent && condToks[0].text == "eof" {
				if rc.action == lang.DFAActionAccept {
					return nil, fmt.Errorf("line %d: ACCEPT_TOKEN under if(eof) unsupported", t.line)
				}
				rc.eof = true
				out = append(out, rc)
				continue
			}
			ast, err := parseCond(condToks, sets)
			if err != nil {
				return nil, err
			}
			if condContainsEOF(ast) {
				return nil, fmt.Errorf("line %d: eof combined with lookahead condition is unsupported", t.line)
			}
			ivs, err := condRanges(ast, sets)
			if err != nil {
				return nil, err
			}
			if err := checkCondSamples(ast, ivs, sets); err != nil {
				return nil, err
			}
			if ast.kind == condSet {
				rc.setRef = ast.set
			} else {
				rc.ranges = ivToLang(ivs)
			}
			out = append(out, rc)
		default:
			return nil, fmt.Errorf("line %d: unexpected lexer statement %q", t.line, t.text)
		}
	}
	return nil, fmt.Errorf("lexer state has no END_STATE")
}

//nolint:gocognit,gocyclo,cyclop,funlen,maintidx // ported M6 extractor: lexer DFA parser kept identical for parity.
func parseLexDFA(name string, body []token, env *constEnv, sets map[string][]lang.CharRange) (*lang.DFA, DFAStats, error) {
	var stats DFAStats
	i := 0
	for i < len(body) && (body[i].kind != tIdent || body[i].text != "switch") {
		i++
	}
	if i >= len(body) {
		return nil, stats, fmt.Errorf("%s: switch (state) not found", name)
	}
	want := []string{"(", "state", ")", "{"}
	for k, w := range want {
		if i+1+k >= len(body) || body[i+1+k].text != w {
			return nil, stats, fmt.Errorf("%s: malformed switch header", name)
		}
	}
	i += len(want) + 1 // past the opening brace
	type block struct {
		num  int
		toks []token
	}
	var blocks []block
	for i < len(body) {
		t := body[i]
		//nolint:nestif // ported M6 extractor: switch case scanning kept identical for parity.
		if t.kind == tIdent && t.text == "case" {
			if i+2 >= len(body) || body[i+1].kind != tNumber || !body[i+2].is(":") {
				return nil, stats, fmt.Errorf("%s: malformed case label at line %d", name, t.line)
			}
			num := int(body[i+1].i)
			i += 3
			start := i
			depth := 0
			for i < len(body) {
				tt := body[i]
				if depth == 0 {
					if tt.kind == tIdent && (tt.text == "case" || tt.text == "default") {
						break
					}
					if tt.is("}") {
						break
					}
				}
				if tt.is("(") {
					depth++
				} else if tt.is(")") {
					depth--
				}
				i++
			}
			blocks = append(blocks, block{num, body[start:i]})
			continue
		}
		if t.kind == tIdent && t.text == "default" {
			i++
			if i < len(body) && body[i].is(":") {
				i++
			}
			for i < len(body) && !body[i].is("}") {
				i++
			}
			continue
		}
		if t.is("}") {
			break
		}
		return nil, stats, fmt.Errorf("%s: unexpected token %q in switch at line %d", name, t.text, t.line)
	}
	if len(blocks) == 0 {
		return nil, stats, fmt.Errorf("%s: no case states", name)
	}
	byNum := make(map[int]block, len(blocks))
	for _, b := range blocks {
		if _, dup := byNum[b.num]; dup {
			return nil, stats, fmt.Errorf("%s: duplicate case %d", name, b.num)
		}
		byNum[b.num] = b
	}
	n := len(byNum)
	rawStates := make([][]rawClause, n)
	setRefs := map[string]bool{}
	for s := 0; s < n; s++ {
		b, ok := byNum[s]
		if !ok {
			return nil, stats, fmt.Errorf("%s: state %d missing (states must be 0..%d)", name, s, n-1)
		}
		clauses, err := parseLexStmts(b.toks, env, sets)
		if err != nil {
			return nil, stats, fmt.Errorf("%s state %d: %w", name, s, err)
		}
		rawStates[s] = clauses
		for _, rc := range clauses {
			if rc.setRef != "" {
				setRefs[rc.setRef] = true
			}
		}
	}

	var usedSets []string
	for s := range setRefs {
		usedSets = append(usedSets, s)
	}
	sort.Strings(usedSets)
	setIdx := map[string]int32{}
	dfa := &lang.DFA{}
	for k, s := range usedSets {
		setIdx[s] = int32(k)
		dfa.CharSets = append(dfa.CharSets, lang.CharSet{Ranges: sets[s]})
	}
	dfa.States = make([]lang.DFAState, n)
	stats.States = n
	for s := 0; s < n; s++ {
		raw := rawStates[s]
		clauses := make([]lang.DFAClause, len(raw))
		hasAccept, hasEOF := false, false
		for j, rc := range raw {
			c := lang.DFAClause{
				EOF:           rc.eof,
				Unconditional: rc.unconditional,
				SetID:         -1,
				Action:        rc.action,
				Target:        rc.target,
				Symbol:        rc.symbol,
			}
			//nolint:nestif // ported M6 extractor: clause set/inline range resolution kept identical for parity.
			if !rc.eof && !rc.unconditional {
				if rc.setRef != "" {
					if _, ok := setIdx[rc.setRef]; !ok {
						return nil, stats, fmt.Errorf("%s: internal: missing set %s", name, rc.setRef)
					}
					c.SetID = setIdx[rc.setRef]
					stats.SetRefs++
				} else {
					c.Ranges = rc.ranges
					stats.InlineRanges += len(rc.ranges)
				}
			}
			if rc.eof {
				hasEOF = true
			} else {
				switch rc.action {
				case lang.DFAActionAccept:
					hasAccept = true
				default:
					stats.Transitions++
					if rc.setRef != "" {
						stats.Ranges += len(sets[rc.setRef])
					} else {
						stats.Ranges += len(rc.ranges)
					}
				}
			}
			if rc.action == lang.DFAActionAccept {
				hasAccept = true
			}
			clauses[j] = c
		}
		stats.Clauses += len(clauses)
		if hasAccept {
			stats.AcceptStates++
		}
		if hasEOF {
			stats.EOFStates++
		}
		dfa.States[s] = lang.DFAState{Clauses: clauses}
	}
	return dfa, stats, nil
}
