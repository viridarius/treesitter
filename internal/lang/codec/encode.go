package codec

import (
	"encoding/binary"
	"hash/crc32"

	"github.com/viridarius/treesitter/internal/lang"
)

// Table blob format (ported unchanged from the M6 spike codec): "TSLG", a blob
// version, then the decoded tables in the order declared in lang.Language,
// uvarint-encoded (zigzag for signed values), followed by a CRC-32/IEEE of
// everything before it (big-endian).
const (
	blobMagic   = "TSLG"
	blobVersion = 1
)

type enc struct {
	b []byte
}

func (e *enc) u(v uint64) { e.b = binary.AppendUvarint(e.b, v) }

//nolint:gosec // ported M6 table encoder: zigzag conversion is well-defined on all int64 values.
func (e *enc) s(v int64) { e.u(uint64(v<<1) ^ uint64(v>>63)) }
func (e *enc) c(v byte)  { e.b = append(e.b, v) }
func (e *enc) str(s string) {
	e.u(uint64(len(s)))
	e.b = append(e.b, s...)
}

func (e *enc) bool(v bool) {
	if v {
		e.c(1)
	} else {
		e.c(0)
	}
}

//nolint:gosec // ported M6 table encoder: validated ranges lie in [-1, 0x10FFFF], so Lo+1 and Hi-Lo are non-negative.
func encRanges(e *enc, ranges []lang.CharRange) {
	e.u(uint64(len(ranges)))
	for _, r := range ranges {
		e.u(uint64(r.Lo + 1)) // Lo >= -1
		e.u(uint64(r.Hi - r.Lo))
	}
}

//nolint:gocognit // ported M6 table encoder: sequential format walk kept identical for parity.
func encDFA(e *enc, d *lang.DFA) {
	if d == nil {
		e.c(0)
		return
	}
	e.c(1)
	e.u(uint64(len(d.CharSets)))
	for _, cs := range d.CharSets {
		encRanges(e, cs.Ranges)
	}
	e.u(uint64(len(d.States)))
	for _, st := range d.States {
		e.u(uint64(len(st.Clauses)))
		for _, cl := range st.Clauses {
			var flags byte
			if cl.EOF {
				flags |= 1
			}
			if cl.Unconditional {
				flags |= 2
			}
			e.c(flags)
			e.c(byte(cl.Action))
			if !cl.EOF && !cl.Unconditional {
				e.s(int64(cl.SetID))
				if cl.SetID < 0 {
					encRanges(e, cl.Ranges)
				}
			}
			if cl.Action == lang.DFAActionAccept {
				e.u(uint64(cl.Symbol))
			} else {
				e.u(uint64(cl.Target))
			}
		}
	}
}

// marshalTables encodes the compact table blob (see the blob format comment).
//
//nolint:gocognit,gocyclo,cyclop,funlen,gosec // ported M6 table encoder: sequential format walk kept identical; counts were validated non-negative by validate.
func marshalTables(l *lang.Language) []byte {
	e := &enc{b: make([]byte, 0, 1<<16)}
	e.b = append(e.b, blobMagic...)
	e.u(blobVersion)
	e.u(uint64(l.ABIVersion))
	e.u(uint64(l.SymbolCount))
	e.u(uint64(l.AliasCount))
	e.u(uint64(l.TokenCount))
	e.u(uint64(l.ExternalTokenCount))
	e.u(uint64(l.StateCount))
	e.u(uint64(l.LargeStateCount))
	e.u(uint64(l.ProductionIDCount))
	e.u(uint64(l.FieldCount))
	e.u(uint64(l.MaxAliasSequenceLength))
	e.u(uint64(l.SupertypeCount))
	e.u(uint64(l.MaxReservedWordSetSize))
	e.u(uint64(l.KeywordCaptureToken))
	e.str(l.Name)
	e.c(l.Metadata.Major)
	e.c(l.Metadata.Minor)
	e.c(l.Metadata.Patch)

	e.u(uint64(len(l.SymbolNames)))
	for _, s := range l.SymbolNames {
		e.str(s)
	}
	e.u(uint64(len(l.SymbolMetadataTable)))
	for _, m := range l.SymbolMetadataTable {
		var bits byte
		if m.Visible {
			bits |= 1
		}
		if m.Named {
			bits |= 2
		}
		if m.Supertype {
			bits |= 4
		}
		e.c(bits)
	}
	e.u(uint64(len(l.PublicSymbolMap)))
	for _, s := range l.PublicSymbolMap {
		e.u(uint64(s))
	}
	e.u(uint64(len(l.FieldNames)))
	for _, s := range l.FieldNames {
		e.str(s)
	}
	e.u(uint64(len(l.FieldMapSlices)))
	for _, m := range l.FieldMapSlices {
		e.u(uint64(m.Index))
		e.u(uint64(m.Length))
	}
	e.u(uint64(len(l.FieldMapEntries)))
	for _, f := range l.FieldMapEntries {
		e.u(uint64(f.FieldID))
		e.c(f.ChildIndex)
		e.bool(f.Inherited)
	}
	e.u(uint64(len(l.AliasSequences)))
	for _, s := range l.AliasSequences {
		e.u(uint64(s))
	}
	e.u(uint64(len(l.AliasMap)))
	for _, s := range l.AliasMap {
		e.u(uint64(s))
	}
	e.u(uint64(len(l.PrimaryStateIDs)))
	for _, s := range l.PrimaryStateIDs {
		e.u(uint64(s))
	}
	e.u(uint64(len(l.LexModes)))
	for _, m := range l.LexModes {
		e.u(uint64(m.LexState))
		e.u(uint64(m.ExternalLexState))
		e.u(uint64(m.ReservedWordSetID))
	}
	e.u(uint64(l.ReservedWordRows))
	e.u(uint64(len(l.ReservedWords)))
	for _, s := range l.ReservedWords {
		e.u(uint64(s))
	}
	e.u(uint64(len(l.SupertypeSymbols)))
	for _, s := range l.SupertypeSymbols {
		e.u(uint64(s))
	}
	e.u(uint64(len(l.SupertypeMapSlices)))
	for _, m := range l.SupertypeMapSlices {
		e.u(uint64(m.Index))
		e.u(uint64(m.Length))
	}
	e.u(uint64(len(l.SupertypeMapEntries)))
	for _, s := range l.SupertypeMapEntries {
		e.u(uint64(s))
	}
	e.u(uint64(len(l.ParseTable)))
	for _, v := range l.ParseTable {
		e.u(uint64(v))
	}
	e.u(uint64(len(l.SmallParseTable)))
	for _, v := range l.SmallParseTable {
		e.u(uint64(v))
	}
	e.u(uint64(len(l.SmallParseTableMap)))
	for _, v := range l.SmallParseTableMap {
		e.u(uint64(v))
	}

	// Action entries: only non-empty slots are stored, with slot delta.
	e.u(uint64(len(l.ActionEntries)))
	var nonEmpty []uint32
	for i := range l.ActionEntries {
		en := &l.ActionEntries[i]
		if en.ActionCount != 0 || en.Reusable || len(en.Actions) != 0 {
			nonEmpty = append(nonEmpty, uint32(i))
		}
	}
	e.u(uint64(len(nonEmpty)))
	prevSlot := uint32(0)
	for _, slot := range nonEmpty {
		en := &l.ActionEntries[slot]
		e.u(uint64(slot - prevSlot))
		prevSlot = slot
		e.u(uint64(len(en.Actions)))
		e.bool(en.Reusable)
		for _, a := range en.Actions {
			e.c(byte(a.Type))
			switch a.Type {
			case lang.ActionShift:
				e.u(uint64(a.State))
				var flags byte
				if a.Extra {
					flags |= 1
				}
				if a.Repetition {
					flags |= 2
				}
				e.c(flags)
			case lang.ActionReduce:
				e.u(uint64(a.Symbol))
				e.c(a.ChildCount)
				e.s(int64(a.DynamicPrecedence))
				e.u(uint64(a.ProductionID))
			case lang.ActionAccept, lang.ActionRecover:
			default:
				// validate() rejects unknown action types before encoding.
			}
		}
	}

	e.u(uint64(len(l.ExternalScannerSymbolMap)))
	for _, s := range l.ExternalScannerSymbolMap {
		e.u(uint64(s))
	}
	e.u(uint64(l.ExternalScannerStateRows))
	e.u(uint64(len(l.ExternalScannerStates)))
	for _, v := range l.ExternalScannerStates {
		e.bool(v)
	}
	encDFA(e, l.Lex)
	encDFA(e, l.Keywords)

	crc := crc32.ChecksumIEEE(e.b)
	e.b = binary.BigEndian.AppendUint32(e.b, crc)
	return e.b
}
