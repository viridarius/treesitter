package treesitter_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/viridarius/treesitter"
)

// chunkedInput serves a snapshot in chunks of at most chunk bytes: a Read stops
// at the next chunk boundary, so the runtime sees short reads, repeated and
// backward reads and offsets inside multi-byte UTF-8 runes. It validates the
// request side of the Input contract on every call.
type chunkedInput struct {
	t       *testing.T
	data    []byte
	chunk   int
	totalFn func() int64
	readFn  func(in *chunkedInput, byteOffset int64, maxBytes int) ([]byte, error)

	reads  int
	totals int
}

func (in *chunkedInput) TotalBytes() int64 {
	in.totals++
	if in.totalFn != nil {
		return in.totalFn()
	}
	return int64(len(in.data))
}

func (in *chunkedInput) Read(byteOffset int64, maxBytes int) ([]byte, error) {
	in.reads++
	total := int64(len(in.data))
	if byteOffset < 0 || byteOffset >= total || maxBytes < 1 {
		if in.t != nil {
			in.t.Errorf("Read contract violation: byteOffset=%d maxBytes=%d total=%d", byteOffset, maxBytes, total)
		}
		return nil, fmt.Errorf("bad read request: offset %d max %d total %d", byteOffset, maxBytes, total)
	}
	if in.readFn != nil {
		return in.readFn(in, byteOffset, maxBytes)
	}
	return in.chunkSlice(byteOffset, maxBytes), nil
}

func (in *chunkedInput) chunkSlice(byteOffset int64, maxBytes int) []byte {
	n := int64(maxBytes)
	if rem := int64(len(in.data)) - byteOffset; n > rem {
		n = rem
	}
	if in.chunk > 0 {
		if boundary := int64(in.chunk) - byteOffset%int64(in.chunk); n > boundary {
			n = boundary
		}
	}
	return in.data[byteOffset : byteOffset+n]
}

// totalInput reports a fixed TotalBytes and fails the test if Read is called.
type totalInput struct {
	total int64
	reads int
}

func (in *totalInput) TotalBytes() int64 { return in.total }

func (in *totalInput) Read(_ int64, _ int) ([]byte, error) {
	in.reads++
	return nil, errors.New("Read must not be called")
}

// nodeSExpr returns n's S-expression, failing the test on error.
func nodeSExpr(t *testing.T, n treesitter.Node, lang *treesitter.Language) string {
	t.Helper()
	s, err := n.SExpr(lang)
	if err != nil {
		t.Fatalf("SExpr: %v", err)
	}
	return s
}

// nodeType returns n's type name, failing the test on error.
func nodeType(t *testing.T, n treesitter.Node, lang *treesitter.Language) string {
	t.Helper()
	kind, err := n.Type(lang)
	if err != nil {
		t.Fatalf("Type: %v", err)
	}
	return kind
}

// findNode returns the first node in the subtree at root for which match is
// true, or the null node.
func findNode(root treesitter.Node, match func(treesitter.Node) bool) treesitter.Node {
	stack := []treesitter.Node{root}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if match(n) {
			return n
		}
		var kids []treesitter.Node
		for child := range n.Children() {
			kids = append(kids, child)
		}
		for i := len(kids) - 1; i >= 0; i-- {
			stack = append(stack, kids[i])
		}
	}
	return treesitter.Node{}
}

const mainFuncSource = "package main\n\nfunc main() { println(\"hi\") }\n"

// parseMainFunc parses mainFuncSource and returns its language, tree, the
// function_declaration node, and its name and body field nodes.
func parseMainFunc(t *testing.T) (*treesitter.Language, *treesitter.Tree, treesitter.Node, treesitter.Node) {
	t.Helper()
	lang := loadGoLanguage(t)
	p := newGoParser(t, lang)
	tree := parseGo(t, p, []byte(mainFuncSource))
	fn := tree.RootNode().NamedChild(1)
	if kind := nodeType(t, fn, lang); kind != "function_declaration" {
		t.Fatalf("second child type = %q, want function_declaration", kind)
	}
	body, err := fn.ChildByFieldName(lang, "body")
	if err != nil || body.IsNull() {
		t.Fatalf("ChildByFieldName(body) = (%v, %v)", body, err)
	}
	return lang, tree, fn, body
}

func TestSliceParseAndWalk(t *testing.T) {
	lang := loadGoLanguage(t)
	p := newGoParser(t, lang)
	src := []byte(mainFuncSource)
	tree := parseGo(t, p, src)
	root := tree.RootNode()

	if root.IsNull() || root.HasError() {
		t.Fatal("unexpected null or erroneous root")
	}
	if kind := nodeType(t, root, lang); kind != "source_file" {
		t.Fatalf("root type = %q, want source_file", kind)
	}
	if gt, err := root.GrammarType(lang); err != nil || gt != "source_file" {
		t.Fatalf("root grammar type = (%q, %v)", gt, err)
	}
	wantSExpr := `(source_file (package_clause (package_identifier)) (function_declaration name: (identifier) parameters: (parameter_list) body: (block (statement_list (expression_statement (call_expression function: (identifier) arguments: (argument_list (interpreted_string_literal (interpreted_string_literal_content)))))))))`
	if got := nodeSExpr(t, root, lang); got != wantSExpr {
		t.Errorf("SExpr =\n  %s\nwant\n  %s", got, wantSExpr)
	}
	if root.StartByte() != 0 || root.EndByte() != uint32(len(src)) {
		t.Errorf("root span = [%d, %d), want [0, %d)", root.StartByte(), root.EndByte(), len(src))
	}
	if root.StartPoint() != (treesitter.Point{}) {
		t.Errorf("root start point = %v, want zero", root.StartPoint())
	}
	if root.NamedChildCount() != 2 || root.ChildCount() != 2 || root.DescendantCount() != 24 {
		t.Errorf("root counts = named %d all %d desc %d", root.NamedChildCount(), root.ChildCount(), root.DescendantCount())
	}
}

// TestSliceNodeChildren checks Children/NamedChildren iterators, indexed
// access and alias (Type vs GrammarType) resolution.
func TestSliceNodeChildren(t *testing.T) {
	lang := loadGoLanguage(t)
	p := newGoParser(t, lang)
	tree := parseGo(t, p, []byte(mainFuncSource))
	root := tree.RootNode()

	var all, named []treesitter.Node
	for child := range root.Children() {
		all = append(all, child)
	}
	for child := range root.NamedChildren() {
		named = append(named, child)
	}
	if len(all) != 2 || len(named) != 2 {
		t.Fatalf("iterated %d children / %d named", len(all), len(named))
	}
	for i := range all {
		if !all[i].Equal(root.Child(uint32(i))) {
			t.Errorf("Children[%d] differs from Child(%d)", i, i)
		}
		if !named[i].Equal(root.NamedChild(uint32(i))) {
			t.Errorf("NamedChildren[%d] differs from NamedChild(%d)", i, i)
		}
	}
	if !root.NamedChild(2).IsNull() {
		t.Error("out-of-range NamedChild is not null")
	}
	if kind := nodeType(t, root.NamedChild(0), lang); kind != "package_clause" {
		t.Errorf("first child type = %q", kind)
	}
	pkgIdent := root.NamedChild(0).NamedChild(0)
	if kind := nodeType(t, pkgIdent, lang); kind != "package_identifier" {
		t.Errorf("package identifier type = %q", kind)
	}
	if gt, err := pkgIdent.GrammarType(lang); err != nil || gt != "identifier" {
		t.Errorf("package identifier grammar type = (%q, %v), want identifier", gt, err)
	}
}

// TestSliceNodeFields checks field names and field-based child lookup.
func TestSliceNodeFields(t *testing.T) {
	lang, _, fn, bodyNode := parseMainFunc(t)

	fields := []string{"", "name", "parameters", "body", ""}
	for i, want := range fields {
		got, err := fn.FieldNameForChild(lang, uint32(i))
		if err != nil {
			t.Fatalf("FieldNameForChild(%d): %v", i, err)
		}
		if got != want {
			t.Errorf("FieldNameForChild(%d) = %q, want %q", i, got, want)
		}
	}
	namedFields := []string{"name", "parameters", "body", ""}
	for i, want := range namedFields {
		got, err := fn.FieldNameForNamedChild(lang, uint32(i))
		if err != nil {
			t.Fatalf("FieldNameForNamedChild(%d): %v", i, err)
		}
		if got != want {
			t.Errorf("FieldNameForNamedChild(%d) = %q, want %q", i, got, want)
		}
	}
	nameNode, err := fn.ChildByFieldName(lang, "name")
	if err != nil || nameNode.IsNull() {
		t.Fatalf("ChildByFieldName(name) = (%v, %v)", nameNode, err)
	}
	if kind := nodeType(t, nameNode, lang); kind != "identifier" {
		t.Errorf("name field type = %q", kind)
	}
	if kind := nodeType(t, bodyNode, lang); kind != "block" {
		t.Errorf("body field type = %q", kind)
	}
	missing, err := fn.ChildByFieldName(lang, "no_such_field")
	if err != nil || !missing.IsNull() {
		t.Errorf("ChildByFieldName(no_such_field) = (%v, %v)", missing, err)
	}
}

// wantMove asserts that a cursor move succeeded.
func wantMove(t *testing.T, moved bool, op string) {
	t.Helper()
	if !moved {
		t.Fatalf("%s returned false", op)
	}
}

// TestSliceCursorNavigation checks cursor movement, depth and descendant index.
func TestSliceCursorNavigation(t *testing.T) {
	lang, tree, fn, bodyNode := parseMainFunc(t)
	root := tree.RootNode()
	cur := treesitter.NewTreeCursor(fn)

	if cur.CurrentDescendantIndex() != 0 || cur.CurrentDepth() != 0 {
		t.Fatalf("fresh cursor index=%d depth=%d", cur.CurrentDescendantIndex(), cur.CurrentDepth())
	}
	if !cur.CurrentNode().Equal(fn) {
		t.Fatal("cursor CurrentNode differs from Reset node")
	}
	wantMove(t, cur.GotoFirstChild(), "GotoFirstChild")
	if kind := nodeType(t, cur.CurrentNode(), lang); kind != "func" {
		t.Errorf("first child type = %q, want func", kind)
	}
	if !cur.CurrentNode().Anonymous() || cur.CurrentNode().Named() {
		t.Error("func keyword should be anonymous and not named")
	}
	if cur.CurrentDepth() != 1 {
		t.Errorf("child depth = %d, want 1", cur.CurrentDepth())
	}
	for range 3 {
		wantMove(t, cur.GotoNextSibling(), "GotoNextSibling")
	}
	if !cur.CurrentNode().Equal(bodyNode) {
		t.Error("sibling navigation did not reach the block")
	}
	if cur.CurrentDescendantIndex() == 0 {
		t.Error("descendant index should change after moves")
	}
	wantMove(t, cur.GotoParent(), "GotoParent")
	if !cur.CurrentNode().Equal(fn) {
		t.Fatal("GotoParent did not return to function_declaration")
	}
	wantMove(t, cur.GotoLastChild(), "GotoLastChild")
	if !cur.CurrentNode().Equal(bodyNode) {
		t.Error("GotoLastChild did not reach the block")
	}
	wantMove(t, cur.GotoParent(), "GotoParent back to function_declaration")
	if cur.GotoParent() {
		t.Error("GotoParent at the starting node should return false")
	}
	cur.Reset(root)
	if !cur.CurrentNode().Equal(root) || cur.CurrentDepth() != 0 || cur.CurrentDescendantIndex() != 0 {
		t.Error("Reset did not reposition the cursor at the root")
	}
}

// wantCursorField asserts the cursor's current field name.
func wantCursorField(t *testing.T, cur *treesitter.TreeCursor, lang *treesitter.Language, want string) {
	t.Helper()
	got, err := cur.CurrentFieldName(lang)
	if err != nil || got != want {
		t.Errorf("CurrentFieldName = (%q, %v), want %q", got, err, want)
	}
}

// TestSliceCursorFieldAccessors checks cursor field id/name accessors and
// their agreement with Node.ChildByFieldID.
func TestSliceCursorFieldAccessors(t *testing.T) {
	lang, _, fn, bodyNode := parseMainFunc(t)
	nameNode, err := fn.ChildByFieldName(lang, "name")
	if err != nil || nameNode.IsNull() {
		t.Fatalf("ChildByFieldName(name) = (%v, %v)", nameNode, err)
	}
	cur := treesitter.NewTreeCursor(fn)
	if !cur.GotoFirstChild() || !cur.GotoNextSibling() || !cur.CurrentNode().Equal(nameNode) {
		t.Fatal("cursor did not reach the name identifier")
	}
	wantCursorField(t, cur, lang, "name")
	fieldID, err := cur.CurrentFieldID(lang)
	if err != nil || fieldID == 0 {
		t.Fatalf("CurrentFieldID = (%d, %v), want non-zero", fieldID, err)
	}
	byID, err := fn.ChildByFieldID(lang, fieldID)
	if err != nil || !byID.Equal(cur.CurrentNode()) {
		t.Errorf("ChildByFieldID(%d) = (%v, %v), want the current node", fieldID, byID, err)
	}
	if !cur.GotoNextSibling() {
		t.Fatal("GotoNextSibling failed from name")
	}
	wantCursorField(t, cur, lang, "parameters")
	if !cur.GotoNextSibling() {
		t.Fatal("GotoNextSibling failed from parameters")
	}
	wantCursorField(t, cur, lang, "body")
	if !cur.CurrentNode().Equal(bodyNode) {
		t.Error("sibling navigation did not reach the block")
	}
	if !cur.GotoParent() || !cur.GotoLastChild() || !cur.GotoPreviousSibling() {
		t.Fatal("cursor did not move back to the parameter list")
	}
	wantCursorField(t, cur, lang, "parameters")
}

func TestSliceParseInputChunked(t *testing.T) {
	lang := loadGoLanguage(t)
	p := newGoParser(t, lang)
	src := []byte("package p\n\nvar s = \"héllo 😀\"\n")
	full := parseGo(t, p, src)
	wantSExpr := nodeSExpr(t, full.RootNode(), lang)

	for _, chunk := range []int{1, 2, 3, 5, 7} {
		in := &chunkedInput{t: t, data: src, chunk: chunk}
		tree, err := p.ParseInput(context.Background(), in)
		if err != nil {
			t.Fatalf("chunk=%d ParseInput: %v", chunk, err)
		}
		if got := nodeSExpr(t, tree.RootNode(), lang); got != wantSExpr {
			t.Errorf("chunk=%d SExpr mismatch:\n got %s\nwant %s", chunk, got, wantSExpr)
		}
		if tree.RootNode().EndByte() != uint32(len(src)) {
			t.Errorf("chunk=%d root end = %d, want %d", chunk, tree.RootNode().EndByte(), len(src))
		}
		if in.reads == 0 {
			t.Errorf("chunk=%d: no Read calls observed", chunk)
		}
		if in.totals != 1 {
			t.Errorf("chunk=%d: TotalBytes called %d times, want 1", chunk, in.totals)
		}
		tree.Release()
	}

	// ParseIncrementalInput with a chunked reader matches the full parse of the
	// new text and reports the structural change.
	oldText := []byte("package p\nvar a = 1\n")
	newText := []byte("package p\n// x\nvar a = 1\n")
	old := parseGo(t, p, oldText)
	edit := treesitter.InputEdit{
		StartByte: 10, OldEndByte: 10, NewEndByte: 15,
		StartPoint:  treesitter.Point{Row: 1, Column: 0},
		OldEndPoint: treesitter.Point{Row: 1, Column: 0},
		NewEndPoint: treesitter.Point{Row: 2, Column: 0},
	}
	if err := old.Edit(edit); err != nil {
		t.Fatalf("Edit: %v", err)
	}
	inc, err := p.ParseIncrementalInput(context.Background(), &chunkedInput{t: t, data: newText, chunk: 2}, old)
	if err != nil {
		t.Fatalf("ParseIncrementalInput: %v", err)
	}
	defer inc.Release()
	fullNew := parseGo(t, p, newText)
	if got, want := nodeSExpr(t, inc.RootNode(), lang), nodeSExpr(t, fullNew.RootNode(), lang); got != want {
		t.Errorf("incremental SExpr mismatch:\n got %s\nwant %s", got, want)
	}
	ranges, err := old.ChangedRanges(inc)
	if err != nil {
		t.Fatalf("ChangedRanges: %v", err)
	}
	wantRange := treesitter.Range{StartByte: 10, EndByte: 14, StartPoint: treesitter.Point{Row: 1}, EndPoint: treesitter.Point{Row: 1, Column: 4}}
	if len(ranges) != 1 || ranges[0] != wantRange {
		t.Errorf("ChangedRanges = %v, want [%v]", ranges, wantRange)
	}
}

func TestSliceEditsAndChangedRanges(t *testing.T) {
	lang := loadGoLanguage(t)
	p := newGoParser(t, lang)

	// Structural edit: insert a comment line; incremental parse equals a full
	// parse and ChangedRanges reports the comment range.
	oldText := []byte("package p\nvar a = 1\n")
	newText := []byte("package p\n// x\nvar a = 1\n")
	old := parseGo(t, p, oldText)
	insert := treesitter.InputEdit{
		StartByte: 10, OldEndByte: 10, NewEndByte: 15,
		StartPoint:  treesitter.Point{Row: 1, Column: 0},
		OldEndPoint: treesitter.Point{Row: 1, Column: 0},
		NewEndPoint: treesitter.Point{Row: 2, Column: 0},
	}
	if err := old.Edit(insert); err != nil {
		t.Fatalf("Edit: %v", err)
	}
	inc, err := p.ParseIncremental(context.Background(), newText, old)
	if err != nil {
		t.Fatalf("ParseIncremental: %v", err)
	}
	defer inc.Release()
	full := parseGo(t, p, newText)
	if got, want := nodeSExpr(t, inc.RootNode(), lang), nodeSExpr(t, full.RootNode(), lang); got != want {
		t.Errorf("incremental parse differs from full parse:\n got %s\nwant %s", got, want)
	}
	ranges, err := old.ChangedRanges(inc)
	if err != nil {
		t.Fatalf("ChangedRanges: %v", err)
	}
	wantRange := treesitter.Range{StartByte: 10, EndByte: 14, StartPoint: treesitter.Point{Row: 1}, EndPoint: treesitter.Point{Row: 1, Column: 4}}
	if len(ranges) != 1 || ranges[0] != wantRange {
		t.Errorf("ChangedRanges = %v, want [%v]", ranges, wantRange)
	}

	// Leaf-only edit: replacing a number literal leaves the structure
	// unchanged, so no changed ranges are reported (C parity).
	leafOld := parseGo(t, p, []byte("package main\n\nvar x = 1\n"))
	leafEdit := treesitter.InputEdit{
		StartByte: 22, OldEndByte: 23, NewEndByte: 24,
		StartPoint:  treesitter.Point{Row: 2, Column: 8},
		OldEndPoint: treesitter.Point{Row: 2, Column: 9},
		NewEndPoint: treesitter.Point{Row: 2, Column: 10},
	}
	if err := leafOld.Edit(leafEdit); err != nil {
		t.Fatalf("leaf Edit: %v", err)
	}
	leafNew, err := p.ParseIncremental(context.Background(), []byte("package main\n\nvar x = 42\n"), leafOld)
	if err != nil {
		t.Fatalf("leaf ParseIncremental: %v", err)
	}
	defer leafNew.Release()
	leafRanges, err := leafOld.ChangedRanges(leafNew)
	if err != nil {
		t.Fatalf("leaf ChangedRanges: %v", err)
	}
	if len(leafRanges) != 0 {
		t.Errorf("leaf-only edit reported ranges %v", leafRanges)
	}

	// EditAll: sequential edits in post-preceding-edit coordinates.
	ea := parseGo(t, p, []byte("package main\n"))
	edits := []treesitter.InputEdit{
		{
			StartByte: 0, OldEndByte: 0, NewEndByte: 10,
			StartPoint: treesitter.Point{}, OldEndPoint: treesitter.Point{},
			NewEndPoint: treesitter.Point{Row: 1, Column: 0},
		},
		{
			StartByte: 18, OldEndByte: 22, NewEndByte: 21,
			StartPoint:  treesitter.Point{Row: 1, Column: 8},
			OldEndPoint: treesitter.Point{Row: 1, Column: 12},
			NewEndPoint: treesitter.Point{Row: 1, Column: 11},
		},
	}
	if err := ea.EditAll(edits...); err != nil {
		t.Fatalf("EditAll: %v", err)
	}
	if got := ea.RootNode().EndByte(); got != 22 {
		t.Errorf("EditAll root end = %d, want 22", got)
	}
	if err := ea.EditAll(); err != nil {
		t.Errorf("EditAll() with no edits = %v, want nil", err)
	}

	// Invalid edits are rejected and leave the tree unchanged.
	bad := parseGo(t, p, []byte("package main\n"))
	before := bad.RootNode().EndByte()
	err = bad.Edit(treesitter.InputEdit{StartByte: 5, OldEndByte: 3})
	wantSentinel(t, err, treesitter.ErrInvalidEdit)
	err = bad.Edit(treesitter.InputEdit{StartByte: 0, OldEndByte: 99})
	wantSentinel(t, err, treesitter.ErrInvalidEdit)
	err = bad.EditAll(
		treesitter.InputEdit{StartByte: 0, OldEndByte: 0, NewEndByte: 1, NewEndPoint: treesitter.Point{Column: 1}},
		treesitter.InputEdit{StartByte: 20, OldEndByte: 20, NewEndByte: 20, StartPoint: treesitter.Point{Row: 1}, OldEndPoint: treesitter.Point{Row: 1}, NewEndPoint: treesitter.Point{Row: 1}},
	)
	wantSentinel(t, err, treesitter.ErrInvalidEdit)
	overflow := treesitter.InputEdit{
		StartByte: 0, OldEndByte: 0, NewEndByte: math.MaxUint32,
		StartPoint:  treesitter.Point{},
		OldEndPoint: treesitter.Point{},
		NewEndPoint: treesitter.Point{Row: math.MaxUint32, Column: math.MaxUint32},
	}
	err = bad.Edit(overflow)
	wantSentinel(t, err, treesitter.ErrRangeOverflow)
	if got := bad.RootNode().EndByte(); got != before {
		t.Errorf("failed edits changed root end from %d to %d", before, got)
	}
}

func TestSliceCopyReleaseIndependence(t *testing.T) {
	lang := loadGoLanguage(t)
	p := newGoParser(t, lang)
	text := []byte("package p\nvar a = 1\n")
	tree := parseGo(t, p, text)
	originalSExpr := nodeSExpr(t, tree.RootNode(), lang)

	copyTree := tree.Copy()
	if copyTree == nil {
		t.Fatal("Copy returned nil")
	}
	if copyTree.RootNode().Equal(tree.RootNode()) {
		t.Error("Copy root equals original root; Equal must compare snapshot identity")
	}
	if !copyTree.RootNode().Equal(copyTree.RootNode()) {
		t.Error("Copy root not equal to itself")
	}

	// Editing the original never changes the copy.
	edit := treesitter.InputEdit{
		StartByte: 10, OldEndByte: 10, NewEndByte: 15,
		StartPoint:  treesitter.Point{Row: 1, Column: 0},
		OldEndPoint: treesitter.Point{Row: 1, Column: 0},
		NewEndPoint: treesitter.Point{Row: 2, Column: 0},
	}
	if err := tree.Edit(edit); err != nil {
		t.Fatalf("Edit original: %v", err)
	}
	if got := nodeSExpr(t, copyTree.RootNode(), lang); got != originalSExpr {
		t.Errorf("copy changed after editing original:\n got %s\nwant %s", got, originalSExpr)
	}

	newTree, err := p.ParseIncremental(context.Background(), []byte("package p\n// x\nvar a = 1\n"), tree)
	if err != nil {
		t.Fatalf("ParseIncremental: %v", err)
	}
	defer newTree.Release()

	// Releasing the original leaves both the copy and the incremental result live.
	tree.Release()
	if got := nodeSExpr(t, copyTree.RootNode(), lang); got != originalSExpr {
		t.Errorf("copy broke after releasing original: %s", got)
	}
	if got := nodeSExpr(t, newTree.RootNode(), lang); got == originalSExpr || got == "" {
		t.Errorf("incremental tree broke after releasing old: %s", got)
	}

	// Editing the copy never changes the incremental result.
	copyEdit := treesitter.InputEdit{StartByte: 0, OldEndByte: 0, NewEndByte: 0}
	if err := copyTree.Edit(copyEdit); err != nil {
		t.Fatalf("Edit copy: %v", err)
	}
	before := nodeSExpr(t, newTree.RootNode(), lang)
	copyInsert := treesitter.InputEdit{
		StartByte: 0, OldEndByte: 0, NewEndByte: 3,
		NewEndPoint: treesitter.Point{Column: 3},
	}
	if err := copyTree.Edit(copyInsert); err != nil {
		t.Fatalf("Edit copy insert: %v", err)
	}
	if got := nodeSExpr(t, newTree.RootNode(), lang); got != before {
		t.Error("editing the copy changed the incremental tree")
	}
	copyTree.Release()

	// A released old tree is rejected by incremental parse.
	_, err = p.ParseIncremental(context.Background(), []byte("package p\n"), tree)
	wantSentinel(t, err, treesitter.ErrReleasedTree)
	_, err = p.ParseIncrementalInput(context.Background(), &chunkedInput{t: t, data: []byte("package p\n")}, tree)
	wantSentinel(t, err, treesitter.ErrReleasedTree)
}

func TestSliceLimitsAndContext(t *testing.T) {
	lang := loadGoLanguage(t)
	src := []byte("package main\n")

	workLimited := newGoParser(t, lang, treesitter.WithLimits(treesitter.Limits{MaxWorkOps: 1}))
	_, err := workLimited.Parse(context.Background(), src)
	wantSentinel(t, err, treesitter.ErrWorkLimit)

	nodeLimited := newGoParser(t, lang, treesitter.WithLimits(treesitter.Limits{MaxNodes: 1}))
	_, err = nodeLimited.Parse(context.Background(), src)
	wantSentinel(t, err, treesitter.ErrNodeLimit)

	// A zero-field Limits value selects the defaults and succeeds.
	defaults := newGoParser(t, lang, treesitter.WithLimits(treesitter.Limits{}))
	parseGo(t, defaults, src)
	explicit := newGoParser(t, lang, treesitter.WithLimits(treesitter.Limits{MaxWorkOps: 5_000_000}))
	parseGo(t, explicit, src)

	// Pre-canceled context: error wraps ctx.Err before any input callback.
	p := newGoParser(t, lang)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	in := &chunkedInput{t: t, data: src}
	_, err = p.ParseInput(canceled, in)
	wantSentinel(t, err, context.Canceled)
	if !errors.Is(err, canceled.Err()) {
		t.Errorf("error %v does not wrap ctx.Err()", err)
	}
	if in.reads != 0 || in.totals != 0 {
		t.Errorf("pre-canceled parse called TotalBytes %d times and Read %d times", in.totals, in.reads)
	}
	_, err = p.Parse(canceled, src)
	wantSentinel(t, err, context.Canceled)
	_, err = p.ParseIncremental(canceled, src, nil)
	wantSentinel(t, err, context.Canceled)
	_, err = p.ParseIncrementalInput(canceled, &chunkedInput{t: t, data: src}, nil)
	wantSentinel(t, err, context.Canceled)

	// Deadline already exceeded.
	deadline, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	_, err = p.Parse(deadline, src)
	wantSentinel(t, err, context.DeadlineExceeded)

	// Cancellation observed from a Read callback.
	cancelCtx, cancelRead := context.WithCancel(context.Background())
	cancelIn := &chunkedInput{t: t, data: src, chunk: 4}
	cancelIn.readFn = func(in *chunkedInput, byteOffset int64, maxBytes int) ([]byte, error) {
		cancelRead()
		return in.chunkSlice(byteOffset, maxBytes), nil
	}
	_, err = p.ParseInput(cancelCtx, cancelIn)
	wantSentinel(t, err, context.Canceled)
	if !errors.Is(err, cancelCtx.Err()) {
		t.Errorf("error %v does not wrap ctx.Err()", err)
	}

	// Partial parse after cancellation never yields a tree.
	if cancelIn.reads == 0 {
		t.Error("expected at least one Read before cancellation")
	}
}

func TestSliceNilContextPanics(t *testing.T) {
	lang := loadGoLanguage(t)
	p := newGoParser(t, lang)
	var ctx context.Context // nil context, to check the documented panic
	calls := map[string]func(){
		"Parse":                 func() { _, _ = p.Parse(ctx, []byte("package p\n")) },
		"ParseIncremental":      func() { _, _ = p.ParseIncremental(ctx, []byte("package p\n"), nil) },
		"ParseInput":            func() { _, _ = p.ParseInput(ctx, &chunkedInput{data: []byte("package p\n")}) },
		"ParseIncrementalInput": func() { _, _ = p.ParseIncrementalInput(ctx, &chunkedInput{data: []byte("package p\n")}, nil) },
	}
	for name, fn := range calls {
		func() {
			defer func() {
				if r := recover(); r != "treesitter: nil context" {
					t.Errorf("%s panic = %v, want %q", name, r, "treesitter: nil context")
				}
			}()
			fn()
		}()
	}
}

func TestSliceInputContractAndErrors(t *testing.T) {
	lang := loadGoLanguage(t)
	p := newGoParser(t, lang)
	ctx := context.Background()
	src := []byte("package p\n")

	// Nil Input.
	_, err := p.ParseInput(ctx, nil)
	wantSentinel(t, err, treesitter.ErrInvalidInput)
	_, err = p.ParseIncrementalInput(ctx, nil, nil)
	wantSentinel(t, err, treesitter.ErrInvalidInput)

	// Negative and oversized TotalBytes: no Read may happen.
	neg := &totalInput{total: -1}
	_, err = p.ParseInput(ctx, neg)
	wantSentinel(t, err, treesitter.ErrInvalidInput)
	if neg.reads != 0 {
		t.Errorf("negative TotalBytes performed %d Read calls", neg.reads)
	}
	huge := &totalInput{total: int64(math.MaxUint32) + 1}
	_, err = p.ParseInput(ctx, huge)
	wantSentinel(t, err, treesitter.ErrRangeOverflow)
	if huge.reads != 0 {
		t.Errorf("oversized TotalBytes performed %d Read calls", huge.reads)
	}

	// Chunk-contract violations.
	violations := map[string]func(in *chunkedInput, byteOffset int64, maxBytes int) ([]byte, error){
		"empty": func(*chunkedInput, int64, int) ([]byte, error) { return []byte{}, nil },
		"nil":   func(*chunkedInput, int64, int) ([]byte, error) { return nil, nil },
		"over": func(_ *chunkedInput, _ int64, maxBytes int) ([]byte, error) {
			return make([]byte, maxBytes+1), nil
		},
	}
	for name, fn := range violations {
		in := &chunkedInput{t: t, data: src, readFn: fn}
		_, err = p.ParseInput(ctx, in)
		wantSentinel(t, err, treesitter.ErrInvalidInput)
		if in.reads == 0 {
			t.Errorf("%s: expected at least one Read call", name)
		}
	}

	// Host reader error is wrapped and reaches errors.Is.
	hostErr := errors.New("host read failure")
	in := &chunkedInput{t: t, data: src, readFn: func(*chunkedInput, int64, int) ([]byte, error) {
		return nil, hostErr
	}}
	_, err = p.ParseInput(ctx, in)
	wantPrefix(t, err)
	if !errors.Is(err, hostErr) {
		t.Errorf("error %v does not wrap the host error", err)
	}

	// Context error takes precedence over a host error observed together.
	precCtx, cancelPrec := context.WithCancel(context.Background())
	prec := &chunkedInput{t: t, data: src, readFn: func(*chunkedInput, int64, int) ([]byte, error) {
		cancelPrec()
		return nil, hostErr
	}}
	_, err = p.ParseInput(precCtx, prec)
	wantSentinel(t, err, context.Canceled)
	if errors.Is(err, hostErr) {
		t.Error("context error should take precedence over the host error")
	}

	// A panicking Read propagates, and the next parse on the same parser is clean.
	boom := errors.New("boom")
	panicked := false
	panicking := &chunkedInput{t: t, data: src, readFn: func(*chunkedInput, int64, int) ([]byte, error) {
		panicked = true
		panic(boom)
	}}
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_, _ = p.ParseInput(ctx, panicking)
	}()
	if err, ok := recovered.(error); !ok || !errors.Is(err, boom) {
		t.Fatalf("recovered panic = %v, want %v", recovered, boom)
	}
	if !panicked {
		t.Fatal("panicking Read was never called")
	}
	after := parseGo(t, p, src)
	fresh := parseGo(t, newGoParser(t, lang), src)
	if got, want := nodeSExpr(t, after.RootNode(), lang), nodeSExpr(t, fresh.RootNode(), lang); got != want {
		t.Errorf("parser state after host panic differs:\n got %s\nwant %s", got, want)
	}

	// Re-entering Parse from Read returns ErrParserBusy; the outer parse completes.
	var busyInner error
	var busyTree *treesitter.Tree
	reentrant := &chunkedInput{t: t, data: src}
	reentrant.readFn = func(in *chunkedInput, byteOffset int64, maxBytes int) ([]byte, error) {
		busyTree, busyInner = p.Parse(ctx, []byte("package q\n"))
		return in.chunkSlice(byteOffset, maxBytes), nil
	}
	outer, err := p.ParseInput(ctx, reentrant)
	if err != nil {
		t.Fatalf("outer ParseInput: %v", err)
	}
	outer.Release()
	wantSentinel(t, busyInner, treesitter.ErrParserBusy)
	if busyTree != nil {
		t.Error("busy inner parse returned a tree")
	}

	// Re-entering Parse from TotalBytes also returns ErrParserBusy.
	var busyTotalErr error
	busyTotal := &chunkedInput{t: t, data: src}
	busyTotal.totalFn = func() int64 {
		_, busyTotalErr = p.Parse(ctx, []byte("package q\n"))
		return int64(len(src))
	}
	outer2, err := p.ParseInput(ctx, busyTotal)
	if err != nil {
		t.Fatalf("outer ParseInput with re-entrant TotalBytes: %v", err)
	}
	outer2.Release()
	wantSentinel(t, busyTotalErr, treesitter.ErrParserBusy)
}

func TestSliceTreeErrors(t *testing.T) {
	lang := loadGoLanguage(t)
	lang2 := loadGoLanguage(t)
	p := newGoParser(t, lang)
	ctx := context.Background()

	// Nil and zero Tree wrappers behave as empty operands.
	var nilTree *treesitter.Tree
	if !nilTree.RootNode().IsNull() {
		t.Error("nil Tree RootNode is not null")
	}
	if nilTree.Copy() != nil {
		t.Error("nil Tree Copy is not nil")
	}
	nilTree.Release()
	wantSentinel(t, nilTree.Edit(treesitter.InputEdit{}), treesitter.ErrNilTree)
	wantSentinel(t, nilTree.EditAll(), treesitter.ErrNilTree)
	_, err := nilTree.ChangedRanges(nil)
	wantSentinel(t, err, treesitter.ErrNilTree)

	var zeroTree treesitter.Tree
	if !zeroTree.RootNode().IsNull() {
		t.Error("zero Tree RootNode is not null")
	}
	if zeroTree.Copy() != nil {
		t.Error("zero Tree Copy is not nil")
	}
	zeroTree.Release()
	wantSentinel(t, zeroTree.Edit(treesitter.InputEdit{}), treesitter.ErrNilTree)
	wantSentinel(t, zeroTree.EditAll(treesitter.InputEdit{}), treesitter.ErrNilTree)
	_, err = zeroTree.ChangedRanges(nil)
	wantSentinel(t, err, treesitter.ErrNilTree)

	// Incremental parse: nil old is a full parse; a non-nil zero Tree wrapper is
	// ErrNilTree.
	full, err := p.ParseIncremental(ctx, []byte("package p\n"), nil)
	if err != nil {
		t.Fatalf("ParseIncremental(nil old): %v", err)
	}
	full.Release()
	typedNilFull, err := p.ParseIncremental(ctx, []byte("package p\n"), nilTree)
	if err != nil {
		t.Fatalf("ParseIncremental(typed nil old): %v", err)
	}
	typedNilFull.Release()
	_, err = p.ParseIncremental(ctx, []byte("package p\n"), &zeroTree)
	wantSentinel(t, err, treesitter.ErrNilTree)

	// ChangedRanges nil and zero operands.
	tree := parseGo(t, p, []byte("package p\n"))
	_, err = tree.ChangedRanges(nil)
	wantSentinel(t, err, treesitter.ErrNilTree)
	_, err = tree.ChangedRanges(&zeroTree)
	wantSentinel(t, err, treesitter.ErrNilTree)

	// ChangedRanges across language identities.
	otherLangParser := newGoParser(t, lang2)
	other := parseGo(t, otherLangParser, []byte("package p\n"))
	_, err = tree.ChangedRanges(other)
	wantSentinel(t, err, treesitter.ErrLanguageMismatch)

	// Same tree: no ranges, nil error.
	ranges, err := tree.ChangedRanges(tree)
	if err != nil || len(ranges) != 0 {
		t.Errorf("ChangedRanges(self) = (%v, %v), want (nil, nil)", ranges, err)
	}
}

func TestSliceGrammarErrors(t *testing.T) {
	artifact, err := os.ReadFile("testdata/grammar/go.tsgrammar")
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	mutate := func(fn func([]byte)) []byte {
		data := append([]byte(nil), artifact...)
		fn(data)
		return data
	}

	// Format version at bytes 4..7.
	formatData := mutate(func(b []byte) {
		b[4], b[5], b[6], b[7] = 2, 0, 0, 0
	})
	_, err = treesitter.LoadLanguage(formatData)
	wantPrefix(t, err)
	if !errors.Is(err, treesitter.ErrUnsupportedGrammarFormat) {
		t.Errorf("format error %v does not match ErrUnsupportedGrammarFormat", err)
	}
	if errors.Is(err, treesitter.ErrInvalidGrammar) || errors.Is(err, treesitter.ErrUnsupportedGrammarABI) {
		t.Errorf("format error %v classified as another class", err)
	}
	var formatErr *treesitter.GrammarFormatError
	if !errors.As(err, &formatErr) {
		t.Fatalf("format error %v is not *GrammarFormatError", err)
	}
	if formatErr.Expected != 1 || formatErr.Actual != 2 {
		t.Errorf("GrammarFormatError = %+v, want Expected=1 Actual=2", formatErr)
	}

	// ABI at bytes 16..19.
	abiData := mutate(func(b []byte) {
		b[16], b[17], b[18], b[19] = 16, 0, 0, 0
	})
	_, err = treesitter.LoadLanguage(abiData)
	wantPrefix(t, err)
	if !errors.Is(err, treesitter.ErrUnsupportedGrammarABI) {
		t.Errorf("ABI error %v does not match ErrUnsupportedGrammarABI", err)
	}
	if errors.Is(err, treesitter.ErrInvalidGrammar) || errors.Is(err, treesitter.ErrUnsupportedGrammarFormat) {
		t.Errorf("ABI error %v classified as another class", err)
	}
	var abiErr *treesitter.GrammarABIError
	if !errors.As(err, &abiErr) {
		t.Fatalf("ABI error %v is not *GrammarABIError", err)
	}
	if abiErr.Min != 15 || abiErr.Max != 15 || abiErr.Actual != 16 {
		t.Errorf("GrammarABIError = %+v, want Min=15 Max=15 Actual=16", abiErr)
	}

	// Malformed classes: truncated, bad magic, wrong total size, corrupt payload.
	truncated := append([]byte(nil), artifact[:20]...)
	malformed := map[string][]byte{
		"truncated":   truncated,
		"bad magic":   mutate(func(b []byte) { b[0] = 'X' }),
		"bad size":    mutate(func(b []byte) { b[8] ^= 0xFF }),
		"bad payload": mutate(func(b []byte) { b[len(b)-1] ^= 0xFF }),
	}
	for name, data := range malformed {
		_, err := treesitter.LoadLanguage(data)
		wantPrefix(t, err)
		if !errors.Is(err, treesitter.ErrInvalidGrammar) {
			t.Errorf("%s: error %v does not match ErrInvalidGrammar", name, err)
		}
		if errors.Is(err, treesitter.ErrUnsupportedGrammarFormat) || errors.Is(err, treesitter.ErrUnsupportedGrammarABI) {
			t.Errorf("%s: malformed artifact classified as format or ABI", name)
		}
	}

	// Empty input is malformed.
	_, err = treesitter.LoadLanguage(nil)
	wantSentinel(t, err, treesitter.ErrInvalidGrammar)
}

// TestSliceExternalScannerRequired is skipped: the public API has no grammar
// encoder, and the pinned Go grammar declares no external tokens, so an
// artifact with external tokens cannot be built from public packages alone.
// The ErrExternalScannerRequired path is covered by internal codec tests that
// construct a language with ExternalTokenCount > 0.
func TestSliceExternalScannerRequired(t *testing.T) {
	t.Skip("no public way to build a grammar artifact with external tokens; see internal/lang/codec tests")
}

func TestSliceErrorRecoveryAndFlags(t *testing.T) {
	lang := loadGoLanguage(t)
	p := newGoParser(t, lang)

	// Malformed source is not an error: the root reports HasError and the tree
	// contains ERROR or MISSING nodes.
	tree := parseGo(t, p, []byte("package p\nvar = \n"))
	root := tree.RootNode()
	if !root.HasError() {
		t.Fatal("root.HasError() = false for malformed source")
	}
	errNode := findNode(root, func(n treesitter.Node) bool { return n.IsError() || n.IsMissing() })
	if errNode.IsNull() {
		t.Error("no ERROR or MISSING node found in a malformed tree")
	}

	// Comments are extra nodes; keywords are anonymous.
	commentTree := parseGo(t, p, []byte("package p\n// note\nvar a = 1\n"))
	comment := findNode(commentTree.RootNode(), func(n treesitter.Node) bool {
		kind, err := n.Type(lang)
		return err == nil && kind == "comment"
	})
	if comment.IsNull() {
		t.Fatal("comment node not found")
	}
	if !comment.IsExtra() || !comment.Named() {
		t.Error("comment node should be named and extra")
	}
	keyword := findNode(commentTree.RootNode(), func(n treesitter.Node) bool {
		return n.Anonymous()
	})
	if keyword.IsNull() {
		t.Error("no anonymous keyword node found")
	}

	// Newline and tab formatting still forms a valid tree.
	_ = nodeSExpr(t, parseGo(t, p, []byte("package p\n")).RootNode(), lang)
}

func TestSliceParserReuseAfterErrors(t *testing.T) {
	lang := loadGoLanguage(t)
	p := newGoParser(t, lang)
	ctx := context.Background()
	src := []byte("package main\n")

	// A failed edit validation does not affect the parser; a later parse works.
	if _, err := p.Parse(ctx, src); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	tree := parseGo(t, p, src)
	if err := tree.Edit(treesitter.InputEdit{StartByte: 10, OldEndByte: 5}); err == nil {
		t.Fatal("expected ErrInvalidEdit")
	}
	again := parseGo(t, p, src)
	if got, want := nodeSExpr(t, again.RootNode(), lang), nodeSExpr(t, tree.RootNode(), lang); got != want {
		t.Errorf("parse after failed edit differs:\n got %s\nwant %s", got, want)
	}

	// The parser stays usable after a source-error parse and produces the same
	// tree as a fresh parser.
	hostErr := errors.New("source failure")
	bad := &chunkedInput{t: t, data: src, readFn: func(*chunkedInput, int64, int) ([]byte, error) {
		return nil, hostErr
	}}
	if _, err := p.ParseInput(ctx, bad); !errors.Is(err, hostErr) {
		t.Fatalf("source error = %v", err)
	}
	fresh := newGoParser(t, lang)
	got := parseGo(t, p, src)
	want := parseGo(t, fresh, src)
	if strings.TrimSpace(nodeSExpr(t, got.RootNode(), lang)) != strings.TrimSpace(nodeSExpr(t, want.RootNode(), lang)) {
		t.Error("parser after source error differs from a fresh parser")
	}
}

// TestSliceEditOverflowRejected pins REVIEW-006 P2-1 at the public boundary:
// Edit and atomic EditAll reject point arithmetic that would wrap uint32 with
// ErrRangeOverflow and leave the tree unchanged.
//
//nolint:gocognit // public overflow matrix keeps the cases and atomic batch together.
func TestSliceEditOverflowRejected(t *testing.T) {
	lang := loadGoLanguage(t)
	ctx := context.Background()
	p := newGoParser(t, lang)

	cases := []struct {
		name string
		src  string
		end  treesitter.Point
		edit treesitter.InputEdit
	}{
		{
			name: "column overflow",
			src:  "package p",
			end:  treesitter.Point{Row: 0, Column: 9},
			edit: treesitter.InputEdit{
				StartByte: 0, OldEndByte: 0, NewEndByte: 1,
				StartPoint: treesitter.Point{}, OldEndPoint: treesitter.Point{},
				NewEndPoint: treesitter.Point{Row: 0, Column: math.MaxUint32},
			},
		},
		{
			name: "row overflow",
			src:  "package p\n",
			end:  treesitter.Point{Row: 1, Column: 0},
			edit: treesitter.InputEdit{
				StartByte: 0, OldEndByte: 0, NewEndByte: 1,
				StartPoint: treesitter.Point{}, OldEndPoint: treesitter.Point{},
				NewEndPoint: treesitter.Point{Row: math.MaxUint32, Column: 0},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr, err := p.Parse(ctx, []byte(tc.src))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			defer tr.Release()
			root := tr.RootNode()
			beforeByte, beforePoint := root.EndByte(), root.EndPoint()
			if beforePoint != tc.end {
				t.Fatalf("fixture end point = %+v, want %+v", beforePoint, tc.end)
			}
			if err := tr.Edit(tc.edit); !errors.Is(err, treesitter.ErrRangeOverflow) {
				t.Errorf("Edit error = %v, want ErrRangeOverflow", err)
			}
			after := tr.RootNode()
			if after.EndByte() != beforeByte || after.EndPoint() != beforePoint {
				t.Errorf("failed Edit changed root end from (%d,%+v) to (%d,%+v)",
					beforeByte, beforePoint, after.EndByte(), after.EndPoint())
			}
			if err := tr.EditAll(tc.edit); !errors.Is(err, treesitter.ErrRangeOverflow) {
				t.Errorf("EditAll error = %v, want ErrRangeOverflow", err)
			}
			after = tr.RootNode()
			if after.EndByte() != beforeByte || after.EndPoint() != beforePoint {
				t.Errorf("failed EditAll changed root end from (%d,%+v) to (%d,%+v)",
					beforeByte, beforePoint, after.EndByte(), after.EndPoint())
			}
		})
	}

	// EditAll is atomic: a valid comment insertion followed by an overflowing
	// insertion leaves the tree exactly as it was.
	tr, err := p.Parse(ctx, []byte("package p\nvar a = 1\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	defer tr.Release()
	root := tr.RootNode()
	beforeByte, beforePoint := root.EndByte(), root.EndPoint()
	beforeSExpr := nodeSExpr(t, root, lang)
	validInsert := treesitter.InputEdit{
		StartByte: 10, OldEndByte: 10, NewEndByte: 15,
		StartPoint:  treesitter.Point{Row: 1, Column: 0},
		OldEndPoint: treesitter.Point{Row: 1, Column: 0},
		NewEndPoint: treesitter.Point{Row: 2, Column: 0},
	}
	overflowInsert := treesitter.InputEdit{
		StartByte: 0, OldEndByte: 0, NewEndByte: 1,
		StartPoint: treesitter.Point{}, OldEndPoint: treesitter.Point{},
		NewEndPoint: treesitter.Point{Row: 0, Column: math.MaxUint32},
	}
	if err := tr.EditAll(validInsert, overflowInsert); !errors.Is(err, treesitter.ErrRangeOverflow) {
		t.Fatalf("EditAll(valid, overflow) error = %v, want ErrRangeOverflow", err)
	}
	after := tr.RootNode()
	if after.EndByte() != beforeByte || after.EndPoint() != beforePoint {
		t.Errorf("failed EditAll changed root end from (%d,%+v) to (%d,%+v)",
			beforeByte, beforePoint, after.EndByte(), after.EndPoint())
	}
	if got := nodeSExpr(t, after, lang); got != beforeSExpr {
		t.Errorf("failed EditAll changed tree:\n got %s\nwant %s", got, beforeSExpr)
	}
	if err := tr.Edit(validInsert); err != nil {
		t.Fatalf("valid Edit after failed EditAll: %v", err)
	}
}

// TestSliceInputLengthErrorsPrecedeParseLimits pins REVIEW-006 P2-2: an invalid
// Input.TotalBytes fails at parse start with its length error, even under
// restrictive limits that would fail a real parse, with no Read call; an
// already-canceled context still wins and calls no host method.
//
//nolint:gocognit // length/entry-point matrix keeps all cases together.
func TestSliceInputLengthErrorsPrecedeParseLimits(t *testing.T) {
	lang := loadGoLanguage(t)
	ctx := context.Background()
	limited := newGoParser(t, lang, treesitter.WithLimits(treesitter.Limits{MaxWorkOps: 1, MaxNodes: 1}))
	normal := newGoParser(t, lang)
	liveOld, err := normal.Parse(ctx, []byte("package p\n"))
	if err != nil {
		t.Fatalf("Parse live old: %v", err)
	}
	defer liveOld.Release()

	// Control: the restrictive limits do trigger on a valid parse.
	if _, err := limited.Parse(ctx, []byte("package p\n")); !errors.Is(err, treesitter.ErrWorkLimit) && !errors.Is(err, treesitter.ErrNodeLimit) {
		t.Fatalf("control parse error = %v, want a limit error", err)
	}

	lengthCases := []struct {
		name  string
		total int64
		want  error
	}{
		{"negative", -1, treesitter.ErrInvalidInput},
		{"oversized", int64(math.MaxUint32) + 1, treesitter.ErrRangeOverflow},
	}
	for _, tc := range lengthCases {
		t.Run(tc.name+"/fresh", func(t *testing.T) {
			in := &totalInput{total: tc.total}
			tr, err := limited.ParseInput(ctx, in)
			if tr != nil {
				tr.Release()
			}
			wantSentinel(t, err, tc.want)
			if in.reads != 0 {
				t.Errorf("Read calls = %d, want 0", in.reads)
			}
		})
		t.Run(tc.name+"/incremental-nil-old", func(t *testing.T) {
			in := &totalInput{total: tc.total}
			tr, err := limited.ParseIncrementalInput(ctx, in, nil)
			if tr != nil {
				tr.Release()
			}
			wantSentinel(t, err, tc.want)
			if in.reads != 0 {
				t.Errorf("Read calls = %d, want 0", in.reads)
			}
		})
		t.Run(tc.name+"/incremental-live-old", func(t *testing.T) {
			in := &totalInput{total: tc.total}
			tr, err := limited.ParseIncrementalInput(ctx, in, liveOld)
			if tr != nil {
				tr.Release()
			}
			wantSentinel(t, err, tc.want)
			if in.reads != 0 {
				t.Errorf("Read calls = %d, want 0", in.reads)
			}
			if liveOld.RootNode().IsNull() {
				t.Error("failed incremental input parse invalidated the old tree")
			}
		})
	}

	// An already-done context wins over the length error and touches no host
	// method.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	cancelIn := &chunkedInput{t: t, data: []byte("package p\n"), totalFn: func() int64 { return -1 }}
	tr, err := limited.ParseInput(canceled, cancelIn)
	if tr != nil {
		tr.Release()
	}
	wantSentinel(t, err, context.Canceled)
	if cancelIn.totals != 0 || cancelIn.reads != 0 {
		t.Errorf("canceled ParseInput touched the host input: TotalBytes=%d Read=%d", cancelIn.totals, cancelIn.reads)
	}
	tr, err = limited.ParseIncrementalInput(canceled, cancelIn, liveOld)
	if tr != nil {
		tr.Release()
	}
	wantSentinel(t, err, context.Canceled)
	if cancelIn.totals != 0 || cancelIn.reads != 0 {
		t.Errorf("canceled ParseIncrementalInput touched the host input: TotalBytes=%d Read=%d", cancelIn.totals, cancelIn.reads)
	}
}

// TestSliceBusyPrecedesOperandValidation pins REVIEW-006 P2-3: while a parse is
// running, any parse entry on the same Parser returns ErrParserBusy before any
// operand validation or host callback; only an already-done context wins.
func TestSliceBusyPrecedesOperandValidation(t *testing.T) {
	lang := loadGoLanguage(t)
	ctx := context.Background()
	p := newGoParser(t, lang)

	liveOld, err := p.Parse(ctx, []byte("package p\n"))
	if err != nil {
		t.Fatalf("Parse live old: %v", err)
	}
	defer liveOld.Release()
	releasedOld, err := p.Parse(ctx, []byte("package p\n"))
	if err != nil {
		t.Fatalf("Parse released old: %v", err)
	}
	releasedOld.Release()
	otherLangOld, err := newGoParser(t, loadGoLanguage(t)).Parse(ctx, []byte("package p\n"))
	if err != nil {
		t.Fatalf("Parse other-language old: %v", err)
	}
	defer otherLangOld.Release()
	zeroOld := &treesitter.Tree{}
	canceled, cancel := context.WithCancel(ctx)
	cancel()

	probeIn := &chunkedInput{t: t, data: []byte("package q\n"), chunk: 2}
	outer := &chunkedInput{t: t, data: []byte("package p\n"), chunk: 4}
	reentered := false
	outer.readFn = func(in *chunkedInput, byteOffset int64, maxBytes int) ([]byte, error) {
		if reentered {
			return in.chunkSlice(byteOffset, maxBytes), nil
		}
		reentered = true
		checks := []struct {
			name string
			fn   func() (*treesitter.Tree, error)
			want error
		}{
			{"Parse", func() (*treesitter.Tree, error) { return p.Parse(ctx, []byte("package q\n")) }, treesitter.ErrParserBusy},
			{"ParseIncremental/zero-old", func() (*treesitter.Tree, error) {
				return p.ParseIncremental(ctx, []byte("package q\n"), zeroOld)
			}, treesitter.ErrParserBusy},
			{"ParseIncremental/released-old", func() (*treesitter.Tree, error) {
				return p.ParseIncremental(ctx, []byte("package q\n"), releasedOld)
			}, treesitter.ErrParserBusy},
			{"ParseIncremental/other-language-old", func() (*treesitter.Tree, error) {
				return p.ParseIncremental(ctx, []byte("package q\n"), otherLangOld)
			}, treesitter.ErrParserBusy},
			{"ParseInput/nil-input", func() (*treesitter.Tree, error) {
				return p.ParseInput(ctx, nil)
			}, treesitter.ErrParserBusy},
			{"ParseIncrementalInput/chunked-zero-old", func() (*treesitter.Tree, error) {
				return p.ParseIncrementalInput(ctx, probeIn, zeroOld)
			}, treesitter.ErrParserBusy},
			{"ParseIncrementalInput/chunked-live-old", func() (*treesitter.Tree, error) {
				return p.ParseIncrementalInput(ctx, probeIn, liveOld)
			}, treesitter.ErrParserBusy},
			{"ParseIncrementalInput/nil-input-zero-old", func() (*treesitter.Tree, error) {
				return p.ParseIncrementalInput(ctx, nil, zeroOld)
			}, treesitter.ErrParserBusy},
			// An already-done context is the one rule that wins over busy.
			{"Parse-canceled", func() (*treesitter.Tree, error) {
				return p.Parse(canceled, []byte("package q\n"))
			}, context.Canceled},
			{"ParseIncrementalInput-canceled", func() (*treesitter.Tree, error) {
				return p.ParseIncrementalInput(canceled, probeIn, zeroOld)
			}, context.Canceled},
		}
		for _, c := range checks {
			tr, err := c.fn()
			if tr != nil {
				tr.Release()
				t.Errorf("%s returned a tree while the parser was busy", c.name)
			}
			if !errors.Is(err, c.want) {
				t.Errorf("%s error = %v, want %v", c.name, err, c.want)
			}
		}
		if probeIn.totals != 0 || probeIn.reads != 0 {
			t.Errorf("busy incremental input calls touched the host input: TotalBytes=%d Read=%d", probeIn.totals, probeIn.reads)
		}
		return in.chunkSlice(byteOffset, maxBytes), nil
	}
	outerTree, err := p.ParseInput(ctx, outer)
	if err != nil {
		t.Fatalf("outer ParseInput: %v", err)
	}
	defer outerTree.Release()
	if !reentered {
		t.Fatal("the outer Read callback never ran the re-entrant checks")
	}
	fresh := parseGo(t, newGoParser(t, lang), []byte("package p\n"))
	if got, want := nodeSExpr(t, outerTree.RootNode(), lang), nodeSExpr(t, fresh.RootNode(), lang); got != want {
		t.Errorf("outer parse disturbed by re-entrant calls:\n got %s\nwant %s", got, want)
	}
	again := parseGo(t, p, []byte("package p\n"))
	if got, want := nodeSExpr(t, again.RootNode(), lang), nodeSExpr(t, fresh.RootNode(), lang); got != want {
		t.Errorf("parser unusable after outer parse:\n got %s\nwant %s", got, want)
	}
}

// TestSliceRacingParseIncrementalOutcome pins the REVIEW-006 delta F3 fix: an
// incremental parse racing a concurrent Release of the old tree must return
// either a valid tree or ErrReleasedTree, never ErrNilTree, for both
// ParseIncremental and ParseIncrementalInput (ADR-001 amendment §5 observable
// outcomes).
//
//nolint:gocognit // loop keeps both entry points and outcome classification together.
func TestSliceRacingParseIncrementalOutcome(t *testing.T) {
	lang := loadGoLanguage(t)
	ctx := context.Background()
	src := []byte("package p\n")
	const iterations = 4000
	for _, chunked := range []bool{false, true} {
		name := "bytes"
		if chunked {
			name = "input"
		}
		t.Run(name, func(t *testing.T) {
			p := newGoParser(t, lang)
			valid, released := 0, 0
			for i := 0; i < iterations; i++ {
				old, err := p.Parse(ctx, src)
				if err != nil {
					t.Fatalf("iteration %d: Parse: %v", i, err)
				}
				type result struct {
					tr  *treesitter.Tree
					err error
				}
				start := make(chan struct{})
				done := make(chan result, 1)
				releaseDone := make(chan struct{})
				go func() {
					<-start
					if chunked {
						tr, err := p.ParseIncrementalInput(ctx, &chunkedInput{data: src}, old)
						done <- result{tr, err}
						return
					}
					tr, err := p.ParseIncremental(ctx, src, old)
					done <- result{tr, err}
				}()
				go func() {
					<-start
					old.Release()
					close(releaseDone)
				}()
				close(start)
				res := <-done
				<-releaseDone
				switch {
				case res.err == nil:
					if res.tr == nil {
						t.Fatalf("iteration %d: nil tree with nil error", i)
					}
					valid++
					res.tr.Release()
				case errors.Is(res.err, treesitter.ErrReleasedTree):
					if res.tr != nil {
						res.tr.Release()
						t.Fatalf("iteration %d: tree returned together with ErrReleasedTree", i)
					}
					released++
				default:
					if res.tr != nil {
						res.tr.Release()
					}
					t.Fatalf("iteration %d: racing ParseIncremental outcome = %v, want a valid tree or ErrReleasedTree", i, res.err)
				}
			}
			t.Logf("%s: iterations=%d valid=%d released=%d", name, iterations, valid, released)
		})
	}
}
