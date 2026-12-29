package lex

import (
	"github.com/viridarius/treesitter/internal/lang"
)

// Run executes one generated lexer state machine (ts_lex or ts_lex_keywords)
// starting in the given state. It reproduces START_LEXER / ADVANCE / SKIP /
// ACCEPT_TOKEN / END_STATE of parser.h:182-224 exactly:
//
//   - the first state is entered without advancing;
//   - each state evaluates its ordered clauses against the current lookahead
//     and eof (recomputed at every state entry, as C does after the start:
//     label);
//   - ACCEPT_TOKEN sets result_symbol = symbol and calls mark_end, then
//     execution continues with the remaining statements of the same case;
//   - ADVANCE/SKIP jump to next_state, which calls advance(skip) and re-enters
//     the switch at the target state;
//   - falling off the statement list returns result.
func Run(l *Lexer, dfa *lang.DFA, state uint16) bool {
	accepted, _, _ := run(l, dfa, state, 0)
	return accepted
}

// RunBounded is Run with a state-entry step cap (0 = unlimited), used by the
// lexer-state sweep self-check to reject any DFA cycle on an arbitrary start
// state at EOF without changing the behavior of real lexing calls.
func RunBounded(l *Lexer, dfa *lang.DFA, state uint16, maxSteps int) (accepted bool, steps int, exceeded bool) {
	return run(l, dfa, state, maxSteps)
}

func run(l *Lexer, dfa *lang.DFA, state uint16, maxSteps int) (result bool, steps int, exceeded bool) {
	first := true
	pendingSkip := false
	for {
		if !first {
			l.Advance(pendingSkip)
			pendingSkip = false
		}
		first = false
		steps++
		if maxSteps > 0 && steps > maxSteps {
			return result, steps, true
		}
		if int(state) >= len(dfa.States) {
			return result, steps, false
		}
		eof := l.EOF()
		clauses := dfa.States[state].Clauses
		advanced := false
		for i := range clauses {
			cl := &clauses[i]
			if !dfa.Matches(cl, l.Lookahead(), eof) {
				continue
			}
			if cl.Action == lang.DFAActionAccept {
				result = true
				l.SetResultSymbol(cl.Symbol)
				l.MarkEnd()
				continue
			}
			state = cl.Target
			pendingSkip = cl.Action == lang.DFAActionSkip
			advanced = true
			break
		}
		if !advanced {
			return result, steps, false
		}
	}
}
