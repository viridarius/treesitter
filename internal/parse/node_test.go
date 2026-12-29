package parse

import (
	"reflect"
	"testing"

	"github.com/viridarius/treesitter/internal/parity"
	"github.com/viridarius/treesitter/internal/tree"
)

func loadNodeTestTree(t *testing.T, relPath string) *tree.Tree {
	t.Helper()
	l := loadGrammar(t)
	input := readCorpus(t, relPath)
	return parseText(t, l, string(input))
}

//nolint:gocognit // node/cursor accessor case table.
func TestNodeAccessorsAndCursorOnGLR01(t *testing.T) {
	tr := loadNodeTestTree(t, "go/glr/glr-01-conversion-vs-call.go")
	defer tr.Release()
	root := tr.RootNode()
	if root.IsNull() || root.Type() != "source_file" || root.GrammarType() != "source_file" || !root.Named() {
		t.Fatalf("root = type %q grammar %q named %v", root.Type(), root.GrammarType(), root.Named())
	}
	if root.StartByte() != 0 || root.EndByte() != 153 {
		t.Errorf("root span = %d..%d, want 0..153", root.StartByte(), root.EndByte())
	}
	if root.ChildCount() != 3 || root.NamedChildCount() != 3 {
		t.Errorf("root child counts = %d/%d, want 3/3", root.ChildCount(), root.NamedChildCount())
	}
	comment := root.Child(0)
	if comment.Type() != "comment" || !comment.IsExtra() || comment.Named() != true {
		t.Errorf("child 0 = %q extra=%v named=%v, want comment extra named", comment.Type(), comment.IsExtra(), comment.Named())
	}
	pkg := root.Child(1)
	if pkg.Type() != "package_clause" || pkg.IsExtra() {
		t.Errorf("child 1 = %q extra=%v, want package_clause", pkg.Type(), pkg.IsExtra())
	}
	fn := root.Child(2)
	if fn.Type() != "function_declaration" {
		t.Errorf("child 2 = %q, want function_declaration", fn.Type())
	}
	// Siblings and parent walks.
	if got := comment.NextSibling(); got.IsNull() || got.Type() != "package_clause" {
		t.Errorf("comment.NextSibling = %q", got.Type())
	}
	if got := pkg.PrevSibling(); got.IsNull() || got.Type() != "comment" {
		t.Errorf("package_clause.PrevSibling = %q", got.Type())
	}
	if got := pkg.NextSibling(); got.IsNull() || got.Type() != "function_declaration" {
		t.Errorf("package_clause.NextSibling = %q", got.Type())
	}
	if got := fn.PrevSibling(); got.IsNull() || got.Type() != "package_clause" {
		t.Errorf("function_declaration.PrevSibling = %q", got.Type())
	}
	if got := fn.Parent(); got.IsNull() || got.Type() != "source_file" || got.StartByte() != root.StartByte() {
		t.Errorf("function_declaration.Parent = %q", got.Type())
	}
	if !root.Parent().IsNull() {
		t.Errorf("root.Parent should be null")
	}
	// Aliases: package_clause -> package_identifier (alias of identifier).
	aliasNode := pkg.NamedChild(0)
	if aliasNode.Type() != "package_identifier" || aliasNode.GrammarType() != "identifier" {
		t.Errorf("package identifier alias = %q grammar %q, want package_identifier/identifier", aliasNode.Type(), aliasNode.GrammarType())
	}
	// Field names through the node API.
	nameNode := fn.ChildByFieldName("name")
	if nameNode.IsNull() || nameNode.Type() != "identifier" || nameNode.StartByte() != 102 || nameNode.EndByte() != 109 {
		t.Errorf("fn.ChildByFieldName(name) = %q %d..%d", nameNode.Type(), nameNode.StartByte(), nameNode.EndByte())
	}
	if name, ok := fn.FieldNameForChild(1); !ok || name != "name" {
		t.Errorf("fn.FieldNameForChild(1) = %q,%v, want name", name, ok)
	}
	if name, ok := fn.FieldNameForNamedChild(0); !ok || name != "name" {
		t.Errorf("fn.FieldNameForNamedChild(0) = %q,%v, want name", name, ok)
	}
	if got := fn.ChildByFieldName("body"); got.IsNull() || got.Type() != "block" {
		t.Errorf("fn.ChildByFieldName(body) = %q, want block", got.Type())
	}
	if got := fn.ChildByFieldName("no_such_field"); !got.IsNull() {
		t.Errorf("unknown field should be null, got %q", got.Type())
	}

	// Cursor walking: first child / next sibling / parent / last child.
	cur := tree.NewTreeCursor(root)
	if !cur.GotoFirstChild() || cur.CurrentNode().Type() != "comment" {
		t.Fatalf("cursor first child = %q", cur.CurrentNode().Type())
	}
	if cur.CurrentDepth() != 1 {
		t.Errorf("depth after first child = %d, want 1", cur.CurrentDepth())
	}
	if !cur.GotoNextSibling() || cur.CurrentNode().Type() != "package_clause" {
		t.Fatalf("cursor next sibling = %q", cur.CurrentNode().Type())
	}
	if !cur.GotoNextSibling() || cur.CurrentNode().Type() != "function_declaration" {
		t.Fatalf("cursor next sibling = %q", cur.CurrentNode().Type())
	}
	if cur.GotoNextSibling() {
		t.Errorf("cursor next sibling past end should fail")
	}
	if !cur.GotoParent() || cur.CurrentNode().Type() != "source_file" || cur.CurrentDepth() != 0 {
		t.Errorf("cursor parent = %q depth %d", cur.CurrentNode().Type(), cur.CurrentDepth())
	}
	if !cur.GotoLastChild() || cur.CurrentNode().Type() != "function_declaration" {
		t.Errorf("cursor last child = %q", cur.CurrentNode().Type())
	}
	if !cur.GotoPreviousSibling() || cur.CurrentNode().Type() != "package_clause" {
		t.Errorf("cursor previous sibling = %q", cur.CurrentNode().Type())
	}
	if !cur.GotoPreviousSibling() || cur.CurrentNode().Type() != "comment" {
		t.Errorf("cursor previous sibling = %q", cur.CurrentNode().Type())
	}
	if cur.GotoPreviousSibling() {
		t.Errorf("cursor previous sibling past start should fail")
	}

	// Full node table walk: 57 rows; check the node-table columns on known rows.
	var rows []parity.NodeTableRow
	n, err := parity.WalkNodeTable(tr, "go/glr/glr-01-conversion-vs-call.go", func(r parity.NodeTableRow) error {
		rows = append(rows, r)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 57 || len(rows) != 57 {
		t.Fatalf("node count = %d rows %d, want 57", n, len(rows))
	}
	// index 4: aliased package identifier.
	if r := rows[4]; r.Kind != "package_identifier" || r.GrammarKind != "identifier" ||
		r.Alias != "package_identifier" || r.Depth != 2 || r.StartByte != 92 || r.EndByte != 95 {
		t.Errorf("row 4 = %+v", r)
	}
	// index 15: call_expression, cursor supertypes.
	if r := rows[15]; r.Kind != "call_expression" || !reflect.DeepEqual(r.Supertypes, []string{"_expression"}) ||
		!reflect.DeepEqual(r.CursorSupertypes, []string{"_expression"}) {
		t.Errorf("row 15 = %+v", r)
	}
	// index 16: identifier, inherited field function (fieldId 13), cursor supertypes _expression.
	if r := rows[16]; r.Kind != "identifier" || r.FieldName != "function" || r.FieldID != 13 ||
		!r.FieldInherited || !reflect.DeepEqual(r.CursorSupertypes, []string{"_expression"}) {
		t.Errorf("row 16 = %+v", r)
	}
	// index 14: expression_statement, nested supertype chain inner->outer.
	if r := rows[14]; !reflect.DeepEqual(r.CursorSupertypes, []string{"_simple_statement", "_statement"}) ||
		!reflect.DeepEqual(r.Supertypes, []string{"_simple_statement"}) {
		t.Errorf("row 14 supertypes = %+v / %+v", r.Supertypes, r.CursorSupertypes)
	}
	// index 26: anonymous operator with field name operator.
	if r := rows[26]; r.Kind != "*" || r.Named || r.FieldName != "operator" || r.FieldID != 22 || r.FieldInherited {
		t.Errorf("row 26 = %+v", r)
	}
	// index 1: comment is an extra named node.
	if r := rows[1]; r.Kind != "comment" || !r.IsExtra || !r.Named {
		t.Errorf("row 1 = %+v", r)
	}
}

//nolint:gocognit // invalid-input node table.
func TestNodeErrorsAndMissingOnInvalidInputs(t *testing.T) {
	// invalid/01-truncated-token-eof.go: an ERROR node (extra) inside source_file.
	tr := loadNodeTestTree(t, "go/invalid/01-truncated-token-eof.go")
	defer tr.Release()
	root := tr.RootNode()
	if !root.HasError() || !tr.HasError() {
		t.Fatalf("root.HasError = %v, tree.HasError = %v, want true", root.HasError(), tr.HasError())
	}
	foundError := false
	// Walk with the cursor API instead of recursion (hostile trees are deep).
	cur := tree.NewTreeCursor(root)
	for {
		n := cur.CurrentNode()
		if n.IsError() {
			foundError = true
			if !n.IsExtra() || !n.HasError() || n.IsMissing() {
				t.Errorf("ERROR node flags: extra=%v hasError=%v missing=%v", n.IsExtra(), n.HasError(), n.IsMissing())
			}
			if n.StartByte() != 29 || n.EndByte() != 55 {
				t.Errorf("ERROR span = %d..%d, want 29..55", n.StartByte(), n.EndByte())
			}
		}
		if cur.GotoFirstChild() {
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
		}
		if !moved {
			break
		}
	}
	if !foundError {
		t.Errorf("no ERROR node found in invalid/01")
	}

	// invalid/02-missing-closing-brace.go: a MISSING "}" zero-width leaf at byte 88.
	tree2 := loadNodeTestTree(t, "go/invalid/02-missing-closing-brace.go")
	defer tree2.Release()
	foundMissing := false
	n, err := parity.WalkNodeTable(tree2, "invalid-02", func(r parity.NodeTableRow) error {
		if r.IsMissing {
			foundMissing = true
			if r.Kind != "}" || r.Named || !r.HasError || r.IsError ||
				r.StartByte != 88 || r.EndByte != 88 || r.StartRow != 8 || r.StartCol != 0 {
				t.Errorf("missing row = %+v", r)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !foundMissing {
		t.Errorf("no MISSING node found in invalid/02 (%d nodes)", n)
	}
}
