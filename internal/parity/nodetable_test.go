package parity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/lang/codec"
	"github.com/viridarius/treesitter/internal/parse"
	"github.com/viridarius/treesitter/internal/tree"
)

type paritySource []byte

func (s paritySource) TotalBytes() int64 { return int64(len(s)) }

func (s paritySource) Read(byteOffset int64, maxBytes int) ([]byte, error) {
	if byteOffset < 0 || byteOffset >= int64(len(s)) || maxBytes < 1 {
		return nil, errors.New("read out of range")
	}
	end := byteOffset + int64(maxBytes)
	if end > int64(len(s)) {
		end = int64(len(s))
	}
	return s[byteOffset:end], nil
}

func parityGrammar(t *testing.T) *lang.Language {
	t.Helper()
	path := filepath.Join("..", "..", "testdata", "grammar", "go.tsgrammar")
	blob, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	l, err := codec.Decode(blob)
	if err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return l
}

func parityParse(t *testing.T, l *lang.Language, src string) *tree.Tree {
	t.Helper()
	p := parse.New(l, nil)
	tr, err := p.Parse(context.Background(), paritySource(src), nil)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return tr
}

//nolint:gocognit // node-table row/JSONL assertions kept in one walk.
func TestWalkNodeTableRowsAndJSONL(t *testing.T) {
	l := parityGrammar(t)
	src := "package p\n\nvar x = 1\n\nfunc f(a int) int { return a + x }\n"
	tr := parityParse(t, l, src)
	defer tr.Release()

	var rows []NodeTableRow
	n, err := WalkNodeTable(tr, "case-1", func(row NodeTableRow) error {
		rows = append(rows, row)
		return nil
	})
	if err != nil {
		t.Fatalf("WalkNodeTable: %v", err)
	}
	if n != len(rows) || n < 5 {
		t.Fatalf("WalkNodeTable count=%d rows=%d", n, len(rows))
	}
	if rows[0].Schema != NodeTableSchema || rows[0].CaseID != "case-1" {
		t.Fatalf("root row schema/case = %q/%q", rows[0].Schema, rows[0].CaseID)
	}
	if rows[0].Index != 0 || rows[0].Depth != 0 || rows[0].Kind != "source_file" || !rows[0].Named {
		t.Fatalf("root row = %+v", rows[0])
	}
	if rows[0].GrammarKind != "source_file" || rows[0].Alias != "" {
		t.Fatalf("root kind/grammarKind/alias = %q/%q/%q", rows[0].Kind, rows[0].GrammarKind, rows[0].Alias)
	}
	var sawFunc, sawFieldName, sawFieldValue bool
	for i, r := range rows {
		if r.Index != i {
			t.Fatalf("row %d index=%d", i, r.Index)
		}
		if r.Depth < 0 || (i > 0 && r.Depth > rows[i-1].Depth+1) {
			t.Fatalf("row %d depth=%d after %d", i, r.Depth, rows[i-1].Depth)
		}
		if r.StartByte > r.EndByte {
			t.Fatalf("row %d span %d..%d", i, r.StartByte, r.EndByte)
		}
		if r.Supertypes == nil || r.CursorSupertypes == nil {
			t.Fatalf("row %d has nil supertype slices (JSON null instead of [])", i)
		}
		if r.Kind == "function_declaration" && r.Named {
			sawFunc = true
		}
		if r.FieldName == "name" {
			sawFieldName = true
		}
		if r.FieldName == "value" {
			sawFieldValue = true
		}
	}
	if !sawFunc {
		t.Fatal("no function_declaration row")
	}
	if !sawFieldName || !sawFieldValue {
		t.Fatalf("missing field names: name=%v value=%v", sawFieldName, sawFieldValue)
	}
	// Last row is EOF-like leaf: end byte equals source length for the root.
	if rows[0].StartByte != 0 || rows[0].EndByte != uint32(len(src)) {
		t.Fatalf("root span = %d..%d, want 0..%d", rows[0].StartByte, rows[0].EndByte, len(src))
	}
	// BuildNodeTableRow directly on a fresh cursor matches the walk's first row.
	cur := tree.NewTreeCursor(tr.RootNode())
	if got := BuildNodeTableRow(cur, "case-1", 0, 0); !reflect.DeepEqual(got, rows[0]) {
		t.Fatalf("BuildNodeTableRow root = %+v, want %+v", got, rows[0])
	}

	var buf bytes.Buffer
	w := NewNodeTableJSONLWriter(&buf)
	for i, r := range rows {
		if err := w.WriteRow(r); err != nil {
			t.Fatalf("WriteRow(%d): %v", i, err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != len(rows) {
		t.Fatalf("JSONL lines=%d, want %d", len(lines), len(rows))
	}
	if !strings.Contains(lines[0], `"schema":"treesitter-spike-nodes/1"`) ||
		!strings.Contains(lines[0], `"caseId":"case-1"`) ||
		!strings.Contains(lines[0], `"supertypes":[]`) {
		t.Fatalf("first JSONL line = %s", lines[0])
	}
	for i, line := range lines {
		var got NodeTableRow
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("unmarshal line %d: %v", i, err)
		}
		if !reflect.DeepEqual(got, rows[i]) {
			t.Fatalf("JSONL round trip row %d differs", i)
		}
	}
}

func TestWalkNodeTableEmitErrorAndBounds(t *testing.T) {
	l := parityGrammar(t)
	tr := parityParse(t, l, "package p\nvar x = 1\n")
	defer tr.Release()
	total, err := WalkNodeTable(tr, "case", nil)
	if err != nil || total == 0 {
		t.Fatalf("WalkNodeTable(nil emit) = %d, %v", total, err)
	}
	sentinel := errors.New("stop walk")
	seen := 0
	got, err := WalkNodeTable(tr, "case", func(NodeTableRow) error {
		seen++
		if seen == 2 {
			return sentinel
		}
		return nil
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("emit error = %v, want sentinel", err)
	}
	if got >= total || got == 0 {
		t.Fatalf("partial walk count = %d, total %d", got, total)
	}
	if n, err := WalkNodeTable(nil, "case", nil); n != 0 || err != nil {
		t.Fatalf("nil tree walk = %d, %v", n, err)
	}
	tr.Release()
	if n, err := WalkNodeTable(tr, "case", nil); n != 0 || err != nil {
		t.Fatalf("released tree walk = %d, %v", n, err)
	}
}

//nolint:gocognit // supertype relation assertions.
func TestSymbolSupertypesNames(t *testing.T) {
	l := parityGrammar(t)
	unknown := SymbolSupertypesNames(l, 0xFFFF)
	if unknown == nil || len(unknown) != 0 {
		t.Fatalf("unknown symbol supertypes = %#v, want empty non-nil", unknown)
	}
	supertypes := l.Supertypes()
	if len(supertypes) == 0 {
		t.Skip("grammar declares no supertypes")
	}
	tested := false
	for _, st := range supertypes {
		for _, sub := range l.Subtypes(st) {
			names := SymbolSupertypesNames(l, sub)
			stName, ok := l.SymbolName(st)
			if !ok {
				t.Fatalf("supertype %d has no name", st)
			}
			found := false
			for _, name := range names {
				if name == stName {
					found = true
				}
			}
			if !found {
				t.Fatalf("SymbolSupertypesNames(%d) = %v, missing supertype %q", sub, names, stName)
			}
			tested = true
			break
		}
		if tested {
			break
		}
	}
	if !tested {
		t.Skip("grammar supertypes have no subtypes")
	}
}

type errWriter struct{ err error }

func (w errWriter) Write([]byte) (int, error) { return 0, w.err }

func TestNodeTableJSONLWriterErrorPropagation(t *testing.T) {
	sentinel := errors.New("write failed")
	w := NewNodeTableJSONLWriter(errWriter{err: sentinel})
	row := NodeTableRow{Schema: NodeTableSchema, CaseID: "c"}
	if err := w.WriteRow(row); err != nil {
		t.Fatalf("WriteRow (buffered) = %v, want nil", err)
	}
	if err := w.Flush(); !errors.Is(err, sentinel) {
		t.Fatalf("Flush = %v, want sentinel", err)
	}
}
