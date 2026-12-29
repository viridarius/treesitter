package extract

import (
	"fmt"

	"github.com/viridarius/treesitter/internal/lang"
)

// SelfCheck runs cross-table invariants on the extracted language beyond the
// structural checks performed while building it: parse-table value domains,
// the small parse table block walk, lex modes, DFAs, and the 2-D table sizes
// against the #defines.
//
//nolint:gocognit,gocyclo,cyclop,funlen,maintidx,gosec // ported M6 extractor self-check: spike-verified checks kept identical; #define counts fit the table widths built from them.
func (r *Result) SelfCheck() error {
	l := r.Language
	if l == nil {
		return fmt.Errorf("no language built")
	}
	total := l.NumSymbols()
	if l.SymbolCount != uint32(r.Defines["SYMBOL_COUNT"]) ||
		l.AliasCount != uint32(r.Defines["ALIAS_COUNT"]) ||
		l.TokenCount != uint32(r.Defines["TOKEN_COUNT"]) ||
		l.StateCount != uint32(r.Defines["STATE_COUNT"]) ||
		l.LargeStateCount != uint32(r.Defines["LARGE_STATE_COUNT"]) ||
		l.ProductionIDCount != uint32(r.Defines["PRODUCTION_ID_COUNT"]) ||
		l.FieldCount != uint32(r.Defines["FIELD_COUNT"]) ||
		l.SupertypeCount != uint32(r.Defines["SUPERTYPE_COUNT"]) ||
		int(l.MaxAliasSequenceLength) != int(r.Defines["MAX_ALIAS_SEQUENCE_LENGTH"]) ||
		int(l.MaxReservedWordSetSize) != int(r.Defines["MAX_RESERVED_WORD_SET_SIZE"]) {
		return fmt.Errorf("scalar counts disagree with #defines")
	}
	if len(l.SymbolNames) != total || len(l.SymbolMetadataTable) != total || len(l.PublicSymbolMap) != total {
		return fmt.Errorf("symbol tables: names=%d metadata=%d map=%d, want %d",
			len(l.SymbolNames), len(l.SymbolMetadataTable), len(l.PublicSymbolMap), total)
	}
	if len(l.FieldNames) != int(l.FieldCount)+1 {
		return fmt.Errorf("field names len %d != FIELD_COUNT+1", len(l.FieldNames))
	}
	if len(l.ParseTable) != int(l.LargeStateCount)*int(l.SymbolCount) {
		return fmt.Errorf("parse_table len %d != large_state_count*symbol_count", len(l.ParseTable))
	}
	if len(l.AliasSequences) != int(l.ProductionIDCount)*int(l.MaxAliasSequenceLength) {
		return fmt.Errorf("alias_sequences len %d != production_id_count*max_alias_sequence_length", len(l.AliasSequences))
	}
	if len(l.LexModes) != int(l.StateCount) || len(l.PrimaryStateIDs) != int(l.StateCount) {
		return fmt.Errorf("lex_modes/primary_state_ids lengths %d/%d != state_count %d", len(l.LexModes), len(l.PrimaryStateIDs), l.StateCount)
	}
	if len(l.SmallParseTableMap) != int(l.StateCount-l.LargeStateCount) {
		return fmt.Errorf("small_parse_table_map len %d != state_count-large_state_count", len(l.SmallParseTableMap))
	}
	if len(l.ReservedWords) != l.ReservedWordRows*int(l.MaxReservedWordSetSize) {
		return fmt.Errorf("reserved_words len %d != %d*%d", len(l.ReservedWords), l.ReservedWordRows, l.MaxReservedWordSetSize)
	}

	// Primary state ids and lex modes domain checks.
	for s, id := range l.PrimaryStateIDs {
		if int(id) >= int(l.StateCount) {
			return fmt.Errorf("primary_state_ids[%d] = %d >= state_count", s, id)
		}
	}
	lexStates := 0
	if l.Lex != nil {
		lexStates = len(l.Lex.States)
	}
	for s, m := range l.LexModes {
		if int(m.LexState) >= lexStates {
			return fmt.Errorf("lex_modes[%d].lex_state = %d >= ts_lex states %d", s, m.LexState, lexStates)
		}
		if int(m.ReservedWordSetID) >= l.ReservedWordRows {
			return fmt.Errorf("lex_modes[%d].reserved_word_set_id = %d >= reserved word rows %d", s, m.ReservedWordSetID, l.ReservedWordRows)
		}
	}

	// Large parse table value domains.
	for s := 0; s < int(l.LargeStateCount); s++ {
		for sym := 0; sym < int(l.SymbolCount); sym++ {
			v := l.ParseTable[s*int(l.SymbolCount)+sym]
			if sym < int(l.TokenCount) {
				if int(v) >= len(l.ActionEntries) {
					return fmt.Errorf("parse_table[%d][%d] = %d indexes past %d action slots", s, sym, v, len(l.ActionEntries))
				}
			} else if int(v) >= int(l.StateCount) {
				return fmt.Errorf("parse_table[%d][%d] = %d next state >= state_count", s, sym, v)
			}
		}
	}

	// Small parse table walk: blocks are laid out consecutively in state order
	// up to the end of the table.
	smallStates := int(l.StateCount - l.LargeStateCount)
	p := uint32(0)
	for m := 0; m < smallStates; m++ {
		start := l.SmallParseTableMap[m]
		if start != p {
			return fmt.Errorf("small_parse_table_map[%d] = %d, expected block start %d", m, start, p)
		}
		state := int(l.LargeStateCount) + m
		if int(p) >= len(l.SmallParseTable) {
			return fmt.Errorf("small table block %d starts at %d past len %d", state, p, len(l.SmallParseTable))
		}
		groupCount := uint32(l.SmallParseTable[p])
		p++
		for g := uint32(0); g < groupCount; g++ {
			if int(p)+1 >= len(l.SmallParseTable) {
				return fmt.Errorf("small table state %d truncated", state)
			}
			sectionValue := l.SmallParseTable[p]
			symbolCount := uint32(l.SmallParseTable[p+1])
			p += 2
			if int(p)+int(symbolCount) > len(l.SmallParseTable) {
				return fmt.Errorf("small table state %d group %d truncated", state, g)
			}
			for j := uint32(0); j < symbolCount; j++ {
				sym := l.SmallParseTable[p]
				p++
				if int(sym) >= int(l.SymbolCount) {
					return fmt.Errorf("small table state %d symbol %d >= symbol_count", state, sym)
				}
				if int(sym) < int(l.TokenCount) {
					if int(sectionValue) >= len(l.ActionEntries) {
						return fmt.Errorf("small table state %d sym %d action slot %d past %d", state, sym, sectionValue, len(l.ActionEntries))
					}
				} else if int(sectionValue) >= int(l.StateCount) {
					return fmt.Errorf("small table state %d sym %d next state %d >= state_count", state, sym, sectionValue)
				}
			}
		}
	}
	if int(p) != len(l.SmallParseTable) {
		return fmt.Errorf("small parse table walk ended at %d, table len %d", p, len(l.SmallParseTable))
	}
	r.Stats.SmallWalkLen = p

	// Action entries walk: every slot is covered exactly once by entry+actions.
	slot := 0
	for slot < len(l.ActionEntries) {
		en := &l.ActionEntries[slot]
		if int(en.ActionCount) != len(en.Actions) {
			return fmt.Errorf("action entry slot %d: ActionCount %d != len(Actions) %d", slot, en.ActionCount, len(en.Actions))
		}
		if slot == 0 && (en.ActionCount != 0 || en.Reusable) {
			return fmt.Errorf("action entry slot 0 is not the empty entry")
		}
		slot += 1 + len(en.Actions)
	}
	if slot != len(l.ActionEntries) {
		return fmt.Errorf("action entries walk ended at %d, slots %d", slot, len(l.ActionEntries))
	}

	// Field map slices bounds (already checked in build) and supertype slices.
	for i, sl := range l.SupertypeMapSlices {
		if int(sl.Index)+int(sl.Length) > len(l.SupertypeMapEntries) {
			return fmt.Errorf("supertype slice %d = {%d,%d} exceeds entries %d", i, sl.Index, sl.Length, len(l.SupertypeMapEntries))
		}
	}

	// DFA target/domain checks.
	checkDFA := func(name string, d *lang.DFA, stats DFAStats) error {
		if d == nil {
			return fmt.Errorf("%s: nil DFA", name)
		}
		for s := range d.States {
			for ci := range d.States[s].Clauses {
				cl := &d.States[s].Clauses[ci]
				if cl.Action == lang.DFAActionAccept {
					if int(cl.Symbol) >= total {
						return fmt.Errorf("%s state %d clause %d: accept symbol %d >= %d", name, s, ci, cl.Symbol, total)
					}
				} else if int(cl.Target) >= len(d.States) {
					return fmt.Errorf("%s state %d clause %d: target %d >= states %d", name, s, ci, cl.Target, len(d.States))
				}
				//nolint:nestif // ported M6 extractor self-check: clause condition checks kept identical for parity.
				if cl.Unconditional {
					if cl.EOF || cl.Action != lang.DFAActionAccept {
						return fmt.Errorf("%s state %d clause %d: unconditional clause must be a non-eof accept", name, s, ci)
					}
				} else if !cl.EOF {
					var ranges []lang.CharRange
					if cl.SetID >= 0 {
						if int(cl.SetID) >= len(d.CharSets) {
							return fmt.Errorf("%s state %d clause %d: set id %d out of range", name, s, ci, cl.SetID)
						}
						ranges = d.CharSets[cl.SetID].Ranges
					} else {
						ranges = cl.Ranges
					}
					if len(ranges) == 0 {
						return fmt.Errorf("%s state %d clause %d: clause has no matching condition", name, s, ci)
					}
					for k, rg := range ranges {
						if rg.Lo > rg.Hi || rg.Lo < -1 || rg.Hi > 0x10FFFF {
							return fmt.Errorf("%s state %d clause %d range %d invalid", name, s, ci, k)
						}
						if k > 0 && rg.Lo <= ranges[k-1].Hi {
							return fmt.Errorf("%s state %d clause %d ranges unsorted", name, s, ci)
						}
					}
				}
			}
		}
		r.Checks = append(r.Checks, fmt.Sprintf("DFA %s verified: %d states, %d char sets, %d ranges expanded",
			name, stats.States, len(d.CharSets), stats.Ranges))
		return nil
	}
	if err := checkDFA("ts_lex", l.Lex, r.Stats.Lex); err != nil {
		return err
	}
	if err := checkDFA("ts_lex_keywords", l.Keywords, r.Stats.Keywords); err != nil {
		return err
	}

	r.Checks = append(r.Checks,
		fmt.Sprintf(
			"counts vs defines: symbols=%d+%d=%d tokens=%d states=%d large=%d fields=%d productions=%d supertypes=%d reserved=%dx%d",
			l.SymbolCount, l.AliasCount, total, l.TokenCount, l.StateCount, l.LargeStateCount,
			l.FieldCount, l.ProductionIDCount, l.SupertypeCount, l.ReservedWordRows, l.MaxReservedWordSetSize),
		fmt.Sprintf("small parse table: %d states, %d entries, walk end %d",
			smallStates, len(l.SmallParseTable), p))
	return nil
}
