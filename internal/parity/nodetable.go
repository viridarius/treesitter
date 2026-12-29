// Package parity is test/harness support for the treesitter runtime: the C
// oracle node-table row format, the JSONL writer and symbol supertype name
// helpers. It is imported only by tests and harnesses, never by runtime code.
package parity

import (
	"bufio"
	"encoding/json"
	"io"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/tree"
)

// NodeTableSchema is the schema string of the C harness -nodes JSONL.
const NodeTableSchema = "treesitter-spike-nodes/1"

// NodeTableRow is one line of the C harness -nodes JSONL (harness.c:1298-1400).
// Field order matches the C key order.
type NodeTableRow struct {
	Schema           string   `json:"schema"`
	CaseID           string   `json:"caseId"`
	Index            int      `json:"index"`
	Depth            int      `json:"depth"`
	Kind             string   `json:"kind"`
	Alias            string   `json:"alias"`
	GrammarKind      string   `json:"grammarKind"`
	Named            bool     `json:"named"`
	IsError          bool     `json:"isError"`
	IsMissing        bool     `json:"isMissing"`
	HasError         bool     `json:"hasError"`
	StartByte        uint32   `json:"startByte"`
	EndByte          uint32   `json:"endByte"`
	StartRow         uint32   `json:"startRow"`
	StartCol         uint32   `json:"startCol"`
	EndRow           uint32   `json:"endRow"`
	EndCol           uint32   `json:"endCol"`
	FieldName        string   `json:"fieldName"`
	IsExtra          bool     `json:"isExtra"`
	Supertypes       []string `json:"supertypes"`
	CursorSupertypes []string `json:"cursorSupertypes"`
	FieldID          uint16   `json:"fieldId"`
	FieldInherited   bool     `json:"fieldInherited"`
}

// BuildNodeTableRow computes the node-table row for the cursor's current
// node, mirroring walk_tree in the C harness (harness.c).
func BuildNodeTableRow(cur *tree.TreeCursor, caseID string, index, depth int) NodeTableRow {
	l := cur.Tree().Language()
	node := cur.CurrentNode()
	kind := node.Type()
	grammarKind := node.GrammarType()
	alias := ""
	if kind != grammarKind {
		alias = kind
	}
	status := cur.CurrentStatus(8)
	fieldID := status.FieldID
	fieldInherited := cur.CurrentFieldInherited(fieldID)
	sp := node.StartPoint()
	ep := node.EndPoint()

	supertypes := make([]string, 0, len(l.SymbolSupertypes(node.Symbol())))
	for _, sym := range l.SymbolSupertypes(node.Symbol()) {
		name, _ := l.SymbolName(sym)
		supertypes = append(supertypes, name)
	}
	cursorSupertypes := make([]string, 0, len(status.Supertypes))
	for _, sym := range status.Supertypes {
		name, _ := l.SymbolName(sym)
		cursorSupertypes = append(cursorSupertypes, name)
	}

	return NodeTableRow{
		Schema:           NodeTableSchema,
		CaseID:           caseID,
		Index:            index,
		Depth:            depth,
		Kind:             kind,
		Alias:            alias,
		GrammarKind:      grammarKind,
		Named:            node.Named(),
		IsError:          node.IsError(),
		IsMissing:        node.IsMissing(),
		HasError:         node.HasError(),
		StartByte:        node.StartByte(),
		EndByte:          node.EndByte(),
		StartRow:         sp.Row,
		StartCol:         sp.Column,
		EndRow:           ep.Row,
		EndCol:           ep.Column,
		FieldName:        cur.CurrentFieldName(),
		IsExtra:          node.IsExtra(),
		Supertypes:       supertypes,
		CursorSupertypes: cursorSupertypes,
		FieldID:          uint16(fieldID),
		FieldInherited:   fieldInherited,
	}
}

// WalkNodeTable performs the iterative pre-order cursor walk of the C harness
// (harness.c walk_tree) over the visible tree. It calls emit for every node
// (when emit is not nil) and returns the number of nodes (root included).
func WalkNodeTable(tr *tree.Tree, caseID string, emit func(NodeTableRow) error) (int, error) {
	if tr == nil || tr.Released() || tr.Root() == 0 {
		return 0, nil
	}
	cur := tree.NewTreeCursor(tr.RootNode())
	idx := 0
	depth := 0
	for {
		if emit != nil {
			row := BuildNodeTableRow(cur, caseID, idx, depth)
			if err := emit(row); err != nil {
				return idx, err
			}
		}
		idx++
		if cur.GotoFirstChild() {
			depth++
			continue
		}
		moved := false
		for {
			if cur.GotoNextSibling() {
				moved = true
				break
			}
			if !cur.GotoParent() {
				break
			}
			depth--
		}
		if !moved {
			break
		}
	}
	return idx, nil
}

// NodeTableJSONLWriter writes NodeTableRow lines with the C harness column
// order and without HTML escaping.
type NodeTableJSONLWriter struct {
	w   *bufio.Writer
	enc *json.Encoder
}

// NewNodeTableJSONLWriter wraps w for JSONL row encoding.
func NewNodeTableJSONLWriter(w io.Writer) *NodeTableJSONLWriter {
	bw := bufio.NewWriterSize(w, 1<<20)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	return &NodeTableJSONLWriter{w: bw, enc: enc}
}

// WriteRow encodes one row as a single JSON line.
func (nw *NodeTableJSONLWriter) WriteRow(row NodeTableRow) error {
	return nw.enc.Encode(&row)
}

// Flush flushes buffered output.
func (nw *NodeTableJSONLWriter) Flush() error { return nw.w.Flush() }

// SymbolSupertypesNames returns the ordered supertype names of a symbol.
func SymbolSupertypesNames(l *lang.Language, sym lang.Symbol) []string {
	sts := l.SymbolSupertypes(sym)
	out := make([]string, 0, len(sts))
	for _, st := range sts {
		name, _ := l.SymbolName(st)
		out = append(out, name)
	}
	return out
}
