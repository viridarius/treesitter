package parse

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"testing"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/lex"
)

type corpusCase struct {
	id       string
	sha256   string
	hasError bool
}

// The 18 Go parse-input cases whose instrumented C parse reports glr.forks ==
// 0; sha256 is the C harness sexpSha256 of the named-only ts_node_string.
var forkFreeCases = []corpusCase{
	{"go/invalid/01-truncated-token-eof.go", "0539ea577a84e19e143896f0db5b8c093bf04b565c6a5068f1f3309f3cb16784", true}, //gitleaks:allow sha256 digest, not a secret
	{"go/invalid/03-extra-closing-brace.go", "2cba189b68c706a76fde1b57b021ad8fed9c71eea0b6d14f5b85f7fec24b9ced", true},
	{"go/invalid/06-unclosed-string.go", "a358b139c42618505e76e3b32c90b486642a6f724aaa6d50c7b48ada1ae0963a", true},
	{"go/invalid/07-unclosed-raw-string.go", "279f6affe9e92c0b82c12407391e66f84d31b8b3b71918e73647e1c7b4b85ae5", true},
	{"go/invalid/09-misplaced-keyword.go", "deb62b62d56954ee42dbbc98843229631e3988d85ac5b4afb70d5baab33b2925", true},
	{"go/invalid/10-invalid-expression.go", "961b95ba1a6e4882eae83ec1d47920ddd2d2c9a9f2c5517d3e0884f4a20d3976", false},
	{"go/invalid/11-invalid-statement.go", "f07fa63b27cf27f5e4c489711ac249e99dff091b27d9b16dca505a80316f21d2", true},
	{"go/invalid/12-broken-struct.go", "a95bdfae0988ba4ad67d9a88d5ac6d80c054156c239a16c17e10da559decdee0", false},
	{"go/invalid/13-broken-interface.go", "15a217b949b063ba92b81423e4f0944e2175a3d08d873167e089fcc1e8dbdb7b", true},
	{"go/invalid/14-broken-generic.go", "17089934942fa31e537365a990558bd3d98d8f302bee7871bb1bac148a807744", true},
	{"go/invalid/15-broken-import.go", "80162b92be4fd7373c0777576718d615d1e0cd5ca3048a4b4f802d0c3d87de43", true},
	{"go/invalid/16-mismatched-delimiters.go", "9b0121ff4e07cf02bd740a6dd1cbc97cb8c4feef2156e8cf91e2c91e60db592a", true},
	{"go/invalid/17-broken-switch.go", "a88189c243348224ecccce0d941e6f71654a2b7847c32f2d43e10d068a4be100", true},
	{"go/robustness/robust-01-empty.go", "ab7679278e9f4248530c30cb2c0778d19d550428406f7a2d378a38c252402463", false},
	{"go/robustness/robust-04-token-truncated-eof.go", "f4a180347b6e9e5033b9f8d26f915ea2dcc6f0e88518da6416bd4ecad91c834e", true}, //gitleaks:allow sha256 digest, not a secret
	{"go/robustness/robust-05-deep-nesting.go", "0ab4de6db27b73a882511c03efee600b962225698f63aabaf5d29fc652f17420", false},
	{"go/robustness/robust-06-long-line.go", "035afd2ca421a0284e7d8e9822f3fe5d75cd52210233d086a81e52c44513f1c2", false},
	{"go/robustness/robust-08-utf8-truncated-eof.go", "a358b139c42618505e76e3b32c90b486642a6f724aaa6d50c7b48ada1ae0963a", true},
}

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func TestForkFreeCorpusMatchesCOracle(t *testing.T) {
	l := loadGrammar(t)
	for _, c := range forkFreeCases {
		input := readCorpus(t, c.id)
		tr := parseText(t, l, string(input))
		sexp := tr.Sexp()
		if got := sha256Hex(sexp); got != c.sha256 {
			t.Errorf("%s: sexp sha256 = %s, C oracle %s (len %d)", c.id, got, c.sha256, len(sexp))
		}
		if tr.HasError() != c.hasError {
			t.Errorf("%s: HasError = %v, C oracle %v", c.id, tr.HasError(), c.hasError)
		}
		tr2 := parseText(t, l, string(input))
		if tr2.Sexp() != sexp {
			t.Errorf("%s: parse is not deterministic", c.id)
		}
		tr.Release()
		tr2.Release()
	}
}

func TestExactSexpSamples(t *testing.T) {
	l := loadGrammar(t)

	// Empty input: root with zero children prints without a space.
	tr := parseText(t, l, "")
	if got, want := tr.Sexp(), "(source_file)"; got != want {
		t.Errorf("empty input sexp = %q, want %q", got, want)
	}
	tr.Release()

	// Missing anonymous token prints quoted: (MISSING ")").
	const brokenImport = "package invalid\n\nimport (\n\t\"fmt\"\n\t\"strings\"\n"
	tr = parseText(t, l, brokenImport)
	want15 := `(source_file (package_clause (package_identifier)) (import_declaration (import_spec_list (import_spec path: (interpreted_string_literal (interpreted_string_literal_content))) (import_spec path: (interpreted_string_literal (interpreted_string_literal_content))) (MISSING ")"))))`
	if got := tr.Sexp(); got != want15 {
		t.Errorf("invalid/15 sexp = %q, want %q", got, want15)
	}
	tr.Release()

	// Unclosed string: error-recovery ERROR node with two children.
	const unclosedString = "package invalid\n\nvar greeting = \"hello, world\n"
	tr = parseText(t, l, unclosedString)
	want06 := `(source_file (package_clause (package_identifier)) (ERROR (identifier) (interpreted_string_literal_content)))`
	if got := tr.Sexp(); got != want06 {
		t.Errorf("invalid/06 sexp = %q, want %q", got, want06)
	}
	tr.Release()
}

//nolint:gocognit // lex-mode/DFA reachability table test.
func TestLexModeTablesAndDFAReachability(t *testing.T) {
	l := loadGrammar(t)
	initialLex := map[int]bool{}
	initialKw := map[int]bool{0: true}
	for st := 0; st < l.NumStates(); st++ {
		m := l.LexModeForState(lang.State(st))
		if m.LexState != 0xFFFF {
			if int(m.LexState) >= len(l.Lex.States) {
				t.Errorf("state %d: lex_state %d out of ts_lex range", st, m.LexState)
			}
			initialLex[int(m.LexState)] = true
		}
		if m.ExternalLexState != 0 {
			t.Errorf("state %d: external_lex_state %d, Go grammar has none", st, m.ExternalLexState)
		}
		if int(m.ReservedWordSetID) > l.ReservedWordRows {
			t.Errorf("state %d: reserved_word_set_id %d > rows %d", st, m.ReservedWordSetID, l.ReservedWordRows)
		}
	}
	if len(initialLex) == 0 {
		t.Fatal("no lex states referenced by lex_modes")
	}
	reach := func(d *lang.DFA, initials map[int]bool) int {
		seen := make([]bool, len(d.States))
		var q []int
		for s := range initials {
			if s >= 0 && s < len(d.States) {
				seen[s] = true
				q = append(q, s)
			}
		}
		for len(q) > 0 {
			s := q[0]
			q = q[1:]
			for _, cl := range d.States[s].Clauses {
				if cl.Action == lang.DFAActionAccept {
					continue
				}
				tgt := int(cl.Target)
				if tgt >= len(d.States) {
					t.Errorf("state %d: target %d out of range", s, tgt)
					continue
				}
				if !seen[tgt] {
					seen[tgt] = true
					q = append(q, tgt)
				}
			}
		}
		n := 0
		for _, v := range seen {
			if v {
				n++
			}
		}
		return n
	}
	if got := reach(l.Lex, initialLex); got != len(l.Lex.States) {
		t.Errorf("reachable ts_lex states %d/%d", got, len(l.Lex.States))
	}
	if got := reach(l.Keywords, initialKw); got != len(l.Keywords.States) {
		t.Errorf("reachable ts_lex_keywords states %d/%d", got, len(l.Keywords.States))
	}
}

func hashToken(h hash.Hash, ev TokenInfo) {
	var b [8]byte
	put := func(v uint64) {
		binary.LittleEndian.PutUint64(b[:], v)
		h.Write(b[:])
	}
	put(uint64(ev.ParseState))
	put(uint64(ev.StartByte))
	put(uint64(ev.TokenStartByte))
	put(uint64(ev.TokenEndByte))
	put(uint64(ev.PaddingBytes))
	put(uint64(ev.SizeBytes))
	put(uint64(ev.LookaheadBytes))
	put(uint64(ev.Symbol))
	var flags uint64
	if ev.SkippedError {
		flags |= 1
	}
	if ev.Keyword {
		flags |= 2
	}
	put(flags)
}

//nolint:gocognit,nestif // lexer trace corpus assertions kept together.
func TestLexerTraceOnForkFreeCorpus(t *testing.T) {
	l := loadGrammar(t)
	for _, c := range forkFreeCases {
		input := readCorpus(t, c.id)
		run := func() (string, string, int) {
			h := sha256.New()
			events := 0
			tr, err := New(l, nil).ParseWithTrace(context.Background(), bytesSource(input), nil, func(ev TokenInfo) {
				events++
				hashToken(h, ev)
				if int(ev.ParseState) >= l.NumStates() {
					t.Fatalf("%s: parse state %d out of range", c.id, ev.ParseState)
				}
				m := l.LexModeForState(ev.ParseState)
				if m.LexState == 0xFFFF || int(m.LexState) >= len(l.Lex.States) {
					t.Fatalf("%s: state %d invalid lex_state %d", c.id, ev.ParseState, m.LexState)
				}
				if m.ExternalLexState != 0 {
					t.Fatalf("%s: state %d external_lex_state %d", c.id, ev.ParseState, m.ExternalLexState)
				}
				if int(m.ReservedWordSetID) > l.ReservedWordRows {
					t.Fatalf("%s: state %d reserved set %d", c.id, ev.ParseState, m.ReservedWordSetID)
				}
				if ev.StartByte > uint32(len(input)) ||
					ev.TokenStartByte != ev.StartByte+ev.PaddingBytes ||
					ev.TokenEndByte != ev.TokenStartByte+ev.SizeBytes ||
					ev.TokenEndByte > uint32(len(input)) ||
					ev.TokenStartByte > ev.TokenEndByte {
					t.Fatalf("%s: bad token bounds %+v (len %d)", c.id, ev, len(input))
				}
				if ev.SkippedError {
					if ev.Symbol != lang.SymbolError {
						t.Fatalf("%s: skipped-error event symbol %d", c.id, ev.Symbol)
					}
				} else {
					if ev.Symbol == lang.SymbolError {
						t.Fatalf("%s: non-error event has error symbol", c.id)
					}
					if _, ok := l.SymbolName(ev.Symbol); !ok {
						t.Fatalf("%s: unknown token symbol %d", c.id, ev.Symbol)
					}
				}
			})
			if err != nil {
				t.Fatalf("%s: ParseWithTrace: %v", c.id, err)
			}
			sexp := tr.Sexp()
			tr.Release()
			return sha256Hex(sexp), hex.EncodeToString(h.Sum(nil)), events
		}
		sexp1, trace1, n1 := run()
		sexp2, trace2, n2 := run()
		if n1 == 0 {
			t.Errorf("%s: no token events", c.id)
		}
		if sexp1 != sexp2 || trace1 != trace2 || n1 != n2 {
			t.Errorf("%s: trace/sexp not deterministic (events %d vs %d)", c.id, n1, n2)
		}
	}
}

func TestDFAStateSweepRepresentative(t *testing.T) {
	l := loadGrammar(t)
	files := []string{
		"go/glr/glr-01-conversion-vs-call.go",
		"go/invalid/02-missing-closing-brace.go",
		"go/robustness/robust-01-empty.go",
		"go/robustness/robust-02-invalid-utf8.go",
		"go/robustness/robust-03-nul-bytes.go",
		"go/robustness/robust-04-token-truncated-eof.go",
		"go/utf8/utf8_fixture.go",
	}
	sweep := func(dfa *lang.DFA, name string, input []byte) {
		maxSteps := 4*len(input) + 4096
		for s := range dfa.States {
			lx := lex.New(bytesSource(input))
			lx.Start()
			var end uint32
			acc, _, exceeded := lex.RunBounded(lx, dfa, uint16(s), maxSteps)
			lx.Finish(&end)
			if exceeded {
				t.Fatalf("%s state %d exceeded %d steps on len %d", name, s, maxSteps, len(input))
			}
			if acc {
				sym := lx.ResultSymbol()
				if _, ok := l.SymbolName(sym); !ok || sym == lang.SymbolError {
					t.Fatalf("%s state %d accepted bad symbol %d", name, s, sym)
				}
				ts := lx.TokenStartPosition().Bytes
				te := lx.TokenEndPosition().Bytes
				if te < ts || te > uint32(len(input)) {
					t.Fatalf("%s state %d bad span %d..%d len %d", name, s, ts, te, len(input))
				}
			}
		}
	}
	for _, f := range files {
		input := readCorpus(t, f)
		sweep(l.Lex, "ts_lex", input)
		sweep(l.Keywords, "ts_lex_keywords", input)
	}
}
