package tree

import (
	"strconv"
	"strings"

	"github.com/viridarius/treesitter/internal/lang"
)

// rootFieldName is ROOT_FIELD from subtree.c:828.
const rootFieldName = "__ROOT__"

func writeChar(b *strings.Builder, chr int32) {
	switch {
	case chr == -1:
		b.WriteString("INVALID")
	case chr == 0:
		b.WriteString("'\\0'")
	case chr == '\n':
		b.WriteString("'\\n'")
	case chr == '\t':
		b.WriteString("'\\t'")
	case chr == '\r':
		b.WriteString("'\\r'")
	case chr > 0 && chr < 128 && chr >= 0x20 && chr <= 0x7E:
		b.WriteByte('\'')
		b.WriteByte(byte(chr))
		b.WriteByte('\'')
	default:
		b.WriteString(strconv.FormatInt(int64(chr), 10))
	}
}

type writeFrame struct {
	subtree       Handle
	aliasSymbol   lang.Symbol
	aliasIsNamed  bool
	fieldName     string
	hasFieldName  bool
	isRoot        bool
	preWritten    bool
	isVisible     bool
	childIndex    uint32
	structuralIdx uint32
	aliasSequence []lang.Symbol
	fieldMap      []lang.FieldMapEntry
}

// SubtreeString mirrors ts_subtree__write_to_string (subtree.c:846-983) and
// the ts_subtree_string wrapper (985-1005). ts_node_string passes
// alias_symbol=0, alias_is_named=false, include_all=false, root_field_name=
// ROOT_FIELD; include_all is kept as a parameter for self-checks.
//
//nolint:gocognit,gocyclo,cyclop,funlen,nestif // ported M6 ts_subtree__write_to_string: spike-verified S-expression writer kept identical.
func SubtreeString(a *Arena, root Handle, language *lang.Language, includeAll bool) string {
	var b strings.Builder
	stack := []writeFrame{{
		subtree:      root,
		fieldName:    rootFieldName,
		hasFieldName: true,
		isRoot:       true,
	}}

	for len(stack) > 0 {
		idx := len(stack) - 1
		f := &stack[idx]
		nd := f.subtree

		if nd == 0 {
			if !f.isRoot {
				b.WriteByte(' ')
				if f.hasFieldName {
					b.WriteString(f.fieldName)
					b.WriteString(": ")
				}
			}
			b.WriteString("(NULL)")
			stack = stack[:idx]
			continue
		}

		if !f.preWritten {
			aliasVisible := a.Visible(nd) && a.Named(nd)
			if f.aliasSymbol != 0 {
				aliasVisible = f.aliasIsNamed
			}
			isVisible := includeAll || a.IsMissing(nd) || aliasVisible

			if isVisible {
				if !f.isRoot {
					b.WriteByte(' ')
					if f.hasFieldName {
						b.WriteString(f.fieldName)
						b.WriteString(": ")
					}
				}
				if a.IsError(nd) && a.ChildCount(nd) == 0 && a.Size(nd).Bytes > 0 {
					b.WriteString("(UNEXPECTED ")
					writeChar(&b, a.LookaheadChar(nd))
				} else {
					symbol := a.Symbol(nd)
					if f.aliasSymbol != 0 {
						symbol = f.aliasSymbol
					}
					name, _ := language.SymbolName(symbol)
					if a.IsMissing(nd) {
						b.WriteString("(MISSING ")
						if f.aliasIsNamed || a.Named(nd) {
							b.WriteString(name)
						} else {
							b.WriteByte('"')
							b.WriteString(name)
							b.WriteByte('"')
						}
					} else {
						b.WriteByte('(')
						b.WriteString(name)
					}
				}
			} else if f.isRoot {
				symbol := a.Symbol(nd)
				if f.aliasSymbol != 0 {
					symbol = f.aliasSymbol
				}
				name, _ := language.SymbolName(symbol)
				switch {
				case a.ChildCount(nd) > 0:
					b.WriteByte('(')
					b.WriteString(name)
				case a.Named(nd):
					b.WriteByte('(')
					b.WriteString(name)
					b.WriteByte(')')
				default:
					b.WriteString("(\"")
					b.WriteString(name)
					b.WriteString("\")")
				}
			}

			if a.ChildCount(nd) > 0 {
				f.aliasSequence = language.AliasSequence(uint32(a.ProductionID(nd)))
				f.fieldMap = language.FieldMap(uint32(a.ProductionID(nd)))
			}
			f.isVisible = isVisible
			f.preWritten = true
		}

		if f.childIndex < a.ChildCount(nd) {
			child := a.Children(nd)[f.childIndex]
			childFrame := writeFrame{subtree: child}
			// Extra children carry no alias/field info.
			if !a.Extra(child) {
				var subtreeAlias lang.Symbol
				if f.aliasSequence != nil && int(f.structuralIdx) < len(f.aliasSequence) {
					subtreeAlias = f.aliasSequence[f.structuralIdx]
				}
				subtreeAliasIsNamed := false
				if subtreeAlias != 0 {
					subtreeAliasIsNamed = language.SymbolMetadata(subtreeAlias).Named
				}
				childFieldName := ""
				childHasField := false
				if !f.isVisible && f.hasFieldName {
					childFieldName = f.fieldName
					childHasField = true
				}
				for _, m := range f.fieldMap {
					if !m.Inherited && uint32(m.ChildIndex) == f.structuralIdx {
						if name, ok := language.FieldNameForID(m.FieldID); ok {
							childFieldName = name
						} else {
							childFieldName = ""
						}
						childHasField = true
						break
					}
				}
				childFrame.aliasSymbol = subtreeAlias
				childFrame.aliasIsNamed = subtreeAliasIsNamed
				childFrame.fieldName = childFieldName
				childFrame.hasFieldName = childHasField
				f.structuralIdx++
			}
			f.childIndex++
			stack = append(stack, childFrame)
			continue
		}

		if f.isVisible {
			b.WriteByte(')')
		}
		stack = stack[:idx]
	}
	return b.String()
}
