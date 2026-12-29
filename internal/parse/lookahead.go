package parse

import (
	"github.com/viridarius/treesitter/internal/lang"
)

// lookaheadIterator mirrors ts_language_lookaheads / ts_lookahead_iterator__next
// (language.h:118-198): large states scan symbols in numeric order; small
// states follow the symbol groups in table order. The order matters for
// ts_parser__do_all_potential_reductions, whose reduce-action insertion order
// can affect equal-symbol ordering.
type lookaheadIterator struct {
	language *lang.Language
	state    lang.State
	isSmall  bool
	phase    uint8 // 0 fresh, 1 positioned, 2 done
	symbol   uint16

	// Large-state cursor.
	rowStart int

	// Small-state cursor.
	data       []uint16 // smallParseTable
	pos        int
	groupEnd   int
	groupCount uint16
	tableValue uint16

	actions     []lang.Action
	actionCount uint8
	nextState   lang.State
}

const (
	laFresh uint8 = iota
	laPositioned
	laDone
)

func newLookaheadIterator(l *lang.Language, state lang.State) lookaheadIterator {
	it := lookaheadIterator{language: l, state: state, phase: laFresh, symbol: 0xFFFF}
	if uint32(state) >= l.StateCount {
		it.phase = laDone
		return it
	}
	if uint32(state) >= l.LargeStateCount {
		it.isSmall = true
		m := int(uint32(state) - l.LargeStateCount)
		idx := int(l.SmallParseTableMap[m])
		it.data = l.SmallParseTable
		it.pos = idx
		it.groupEnd = idx + 1
		if idx < len(it.data) {
			it.groupCount = it.data[idx]
		}
	} else {
		it.rowStart = int(uint32(state) * l.SymbolCount)
	}
	return it
}

//nolint:gocognit,gocyclo,cyclop,nestif // ported M6 lookahead iterator (lookahead.c): spike-verified state machine kept identical.
func (it *lookaheadIterator) next() bool {
	if it.phase == laDone {
		return false
	}
	l := it.language
	if it.isSmall {
		it.pos++
		if it.pos == it.groupEnd {
			if it.groupCount == 0 {
				it.phase = laDone
				return false
			}
			it.groupCount--
			if it.pos+1 >= len(it.data) {
				it.phase = laDone
				return false
			}
			it.tableValue = it.data[it.pos]
			it.pos++
			symbolCount := int(it.data[it.pos])
			it.pos++
			it.groupEnd = it.pos + symbolCount
			if it.pos >= len(it.data) {
				it.phase = laDone
				return false
			}
			it.symbol = it.data[it.pos]
		} else {
			if it.pos >= len(it.data) {
				it.phase = laDone
				return false
			}
			it.symbol = it.data[it.pos]
			it.phase = laPositioned
			return true
		}
	} else {
		var symbol uint32
		if it.phase != laFresh {
			symbol = uint32(it.symbol) + 1
		}
		row := it.rowStart
		for symbol < l.SymbolCount {
			idx := row + int(symbol)
			if idx >= len(l.ParseTable) {
				break
			}
			if l.ParseTable[idx] != 0 {
				break
			}
			symbol++
		}
		if symbol >= l.SymbolCount || row+int(symbol) >= len(l.ParseTable) {
			it.phase = laDone
			return false
		}
		it.symbol = uint16(symbol)
		it.tableValue = l.ParseTable[row+int(symbol)]
	}

	if uint32(it.symbol) < l.TokenCount {
		if int(it.tableValue) < len(l.ActionEntries) {
			entry := &l.ActionEntries[it.tableValue]
			it.actionCount = entry.ActionCount
			it.actions = entry.Actions
		} else {
			it.actionCount = 0
			it.actions = nil
		}
		it.nextState = 0
	} else {
		it.actionCount = 0
		it.actions = nil
		it.nextState = lang.State(it.tableValue)
	}
	it.phase = laPositioned
	return true
}
