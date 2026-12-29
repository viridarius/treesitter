package treesitter_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/viridarius/treesitter"
)

// loadGoLanguage loads the pinned Go grammar artifact for a test.
func loadGoLanguage(t *testing.T) *treesitter.Language {
	t.Helper()
	artifact, err := os.ReadFile("testdata/grammar/go.tsgrammar")
	if err != nil {
		t.Fatalf("read grammar artifact: %v", err)
	}
	lang, err := treesitter.LoadLanguage(artifact)
	if err != nil {
		t.Fatalf("LoadLanguage: %v", err)
	}
	return lang
}

// newGoParser builds a parser for lang with opts.
func newGoParser(t *testing.T, lang *treesitter.Language, opts ...treesitter.ParserOption) *treesitter.Parser {
	t.Helper()
	p, err := treesitter.NewParser(lang, opts...)
	if err != nil {
		t.Fatalf("NewParser: %v", err)
	}
	return p
}

// parseGo parses src with p and releases the tree at test cleanup.
func parseGo(t *testing.T, p *treesitter.Parser, src []byte) *treesitter.Tree {
	t.Helper()
	tree, err := p.Parse(context.Background(), src)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	t.Cleanup(tree.Release)
	return tree
}

// wantPrefix asserts err is non-nil and carries the package text prefix.
func wantPrefix(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	if !strings.HasPrefix(err.Error(), "treesitter: ") {
		t.Errorf("error text %q does not start with %q", err.Error(), "treesitter: ")
	}
}

// wantSentinel asserts that err carries prefix, matches sentinel via errors.Is
// and (when given) satisfies the optional check.
func wantSentinel(t *testing.T, err, sentinel error) {
	t.Helper()
	wantPrefix(t, err)
	if !errors.Is(err, sentinel) {
		t.Errorf("error %v does not match %v", err, sentinel)
	}
}

// wantPanicReleased runs fn and checks that it panics with an error matching
// ErrReleasedTree.
func wantPanicReleased(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Errorf("%s: did not panic", name)
			return
		}
		err, ok := r.(error)
		if !ok {
			t.Errorf("%s: panic value %T is not an error", name, r)
			return
		}
		if !errors.Is(err, treesitter.ErrReleasedTree) {
			t.Errorf("%s: panic error %v does not match ErrReleasedTree", name, err)
		}
	}()
	fn()
}

// TestReleasedNodeMatrix covers every accessor class after Tree.Release.
func TestReleasedNodeMatrix(t *testing.T) {
	lang := loadGoLanguage(t)
	p := newGoParser(t, lang)
	tree, err := p.Parse(context.Background(), []byte("package main\n\nfunc f(a int) { g(a) }\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	root := tree.RootNode()
	fn := root.NamedChild(1)
	if fn.IsNull() {
		t.Fatal("expected function_declaration child")
	}
	cursor := treesitter.NewTreeCursor(root)
	if !cursor.GotoFirstChild() || !cursor.GotoNextSibling() || !cursor.GotoFirstChild() {
		t.Fatal("cursor setup failed")
	}
	descIdx := cursor.CurrentDescendantIndex()
	if descIdx == 0 {
		t.Fatal("expected non-zero descendant index")
	}
	startByte := root.StartByte()
	startPoint := root.StartPoint()
	sameRoot := tree.RootNode()

	tree.Release()

	// Pure value accessors still return.
	if root.IsNull() {
		t.Error("released root reported null")
	}
	if got := root.StartByte(); got != startByte {
		t.Errorf("StartByte after release = %d, want %d", got, startByte)
	}
	if got := root.StartPoint(); got != startPoint {
		t.Errorf("StartPoint after release = %v, want %v", got, startPoint)
	}
	if !root.Equal(sameRoot) {
		t.Error("Equal of two handles to the same occurrence after release = false")
	}
	if got := cursor.CurrentDescendantIndex(); got != descIdx {
		t.Errorf("CurrentDescendantIndex after release = %d, want %d", got, descIdx)
	}

	// Syntax-only storage-reading accessors panic with ErrReleasedTree.
	panics := []struct {
		name string
		fn   func()
	}{
		{"EndByte", func() { _ = root.EndByte() }},
		{"EndPoint", func() { _ = root.EndPoint() }},
		{"Named", func() { _ = root.Named() }},
		{"Anonymous", func() { _ = root.Anonymous() }},
		{"IsError", func() { _ = root.IsError() }},
		{"IsMissing", func() { _ = root.IsMissing() }},
		{"IsExtra", func() { _ = root.IsExtra() }},
		{"HasError", func() { _ = root.HasError() }},
		{"ChildCount", func() { _ = root.ChildCount() }},
		{"NamedChildCount", func() { _ = root.NamedChildCount() }},
		{"DescendantCount", func() { _ = root.DescendantCount() }},
		{"Child", func() { _ = root.Child(0) }},
		{"NamedChild", func() { _ = root.NamedChild(0) }},
		{"Parent", func() { _ = fn.Parent() }},
		{"NextSibling", func() { _ = root.NextSibling() }},
		{"NextNamedSibling", func() { _ = root.NextNamedSibling() }},
		{"PrevSibling", func() { _ = root.PrevSibling() }},
		{"PrevNamedSibling", func() { _ = root.PrevNamedSibling() }},
		{"Children", func() { _ = root.Children() }},
		{"NamedChildren", func() { _ = root.NamedChildren() }},
	}
	for _, tc := range panics {
		wantPanicReleased(t, tc.name, tc.fn)
	}

	// Language-dependent accessors return ErrReleasedTree.
	_, err = root.Type(lang)
	wantSentinel(t, err, treesitter.ErrReleasedTree)
	_, err = root.GrammarType(lang)
	wantSentinel(t, err, treesitter.ErrReleasedTree)
	_, err = root.FieldNameForChild(lang, 0)
	wantSentinel(t, err, treesitter.ErrReleasedTree)
	_, err = root.FieldNameForNamedChild(lang, 0)
	wantSentinel(t, err, treesitter.ErrReleasedTree)
	_, err = root.ChildByFieldName(lang, "name")
	wantSentinel(t, err, treesitter.ErrReleasedTree)
	_, err = root.ChildByFieldID(lang, 1)
	wantSentinel(t, err, treesitter.ErrReleasedTree)
	_, err = root.SExpr(lang)
	wantSentinel(t, err, treesitter.ErrReleasedTree)

	// Cursor storage-reading methods panic; field accessors return errors.
	cursorPanics := []struct {
		name string
		fn   func()
	}{
		{"GotoFirstChild", func() { _ = cursor.GotoFirstChild() }},
		{"GotoLastChild", func() { _ = cursor.GotoLastChild() }},
		{"GotoNextSibling", func() { _ = cursor.GotoNextSibling() }},
		{"GotoPreviousSibling", func() { _ = cursor.GotoPreviousSibling() }},
		{"GotoParent", func() { _ = cursor.GotoParent() }},
		{"CurrentNode", func() { _ = cursor.CurrentNode() }},
		{"CurrentDepth", func() { _ = cursor.CurrentDepth() }},
	}
	for _, tc := range cursorPanics {
		wantPanicReleased(t, "cursor."+tc.name, tc.fn)
	}
	_, err = cursor.CurrentFieldID(lang)
	wantSentinel(t, err, treesitter.ErrReleasedTree)
	_, err = cursor.CurrentFieldName(lang)
	wantSentinel(t, err, treesitter.ErrReleasedTree)

	// Reset and NewTreeCursor store the node without consulting storage.
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("Reset on a released tree panicked: %v", r)
			}
		}()
		cursor.Reset(root)
		_ = treesitter.NewTreeCursor(root)
	}()

	// Tree-level outcomes after release.
	if !tree.RootNode().IsNull() {
		t.Error("RootNode of a released tree is not null")
	}
	if tree.Copy() != nil {
		t.Error("Copy of a released tree is not nil")
	}
	tree.Release() // idempotent

	err = tree.Edit(treesitter.InputEdit{})
	wantSentinel(t, err, treesitter.ErrReleasedTree)
	err = tree.EditAll()
	wantSentinel(t, err, treesitter.ErrReleasedTree)
	_, err = tree.ChangedRanges(tree)
	wantSentinel(t, err, treesitter.ErrReleasedTree)
}

// TestNullNodeValues covers the zero Node value conventions.
func TestNullNodeValues(t *testing.T) {
	var null treesitter.Node

	if !null.IsNull() {
		t.Fatal("zero Node is not null")
	}
	if null.StartByte() != 0 || null.StartPoint() != (treesitter.Point{}) {
		t.Error("null node span is not zero")
	}
	if null.EndByte() != 0 || null.EndPoint() != (treesitter.Point{}) {
		t.Error("null node end span is not zero")
	}
	if null.Named() || null.Anonymous() || null.IsError() || null.IsMissing() || null.IsExtra() || null.HasError() {
		t.Error("null node flags are not all false")
	}
	if null.ChildCount() != 0 || null.NamedChildCount() != 0 || null.DescendantCount() != 0 {
		t.Error("null node counts are not zero")
	}
	if !null.Child(0).IsNull() || !null.NamedChild(0).IsNull() || !null.Parent().IsNull() {
		t.Error("null node navigation returned a non-null node")
	}
	if !null.NextSibling().IsNull() || !null.PrevSibling().IsNull() ||
		!null.NextNamedSibling().IsNull() || !null.PrevNamedSibling().IsNull() {
		t.Error("null node sibling navigation returned a non-null node")
	}
	for child := range null.Children() {
		t.Errorf("null Children yielded %v", child)
	}
	for child := range null.NamedChildren() {
		t.Errorf("null NamedChildren yielded %v", child)
	}
	if !null.Equal(treesitter.Node{}) {
		t.Error("zero Node is not equal to zero Node")
	}
	if null.Equal(treesitter.Node{}) != true {
		t.Error("unexpected null equality result")
	}
}

// TestNullNodeLanguageAccessors checks that language-dependent accessors on
// the null node return zero values and a nil error without consulting lang.
func TestNullNodeLanguageAccessors(t *testing.T) {
	lang := loadGoLanguage(t)
	var zero treesitter.Language
	var null treesitter.Node
	langs := []*treesitter.Language{nil, &zero, lang}

	stringAccessors := map[string]func(*treesitter.Language) (string, error){
		"Type":        null.Type,
		"GrammarType": null.GrammarType,
		"FieldNameForChild": func(l *treesitter.Language) (string, error) {
			return null.FieldNameForChild(l, 0)
		},
		"FieldNameForNamedChild": func(l *treesitter.Language) (string, error) {
			return null.FieldNameForNamedChild(l, 0)
		},
		"SExpr": null.SExpr,
	}
	for name, fn := range stringAccessors {
		for _, l := range langs {
			if s, err := fn(l); s != "" || err != nil {
				t.Errorf("null %s = (%q, %v), want (\"\", nil)", name, s, err)
			}
		}
	}

	nodeAccessors := map[string]func(*treesitter.Language) (treesitter.Node, error){
		"ChildByFieldName": func(l *treesitter.Language) (treesitter.Node, error) {
			return null.ChildByFieldName(l, "name")
		},
		"ChildByFieldID": func(l *treesitter.Language) (treesitter.Node, error) {
			return null.ChildByFieldID(l, 1)
		},
	}
	for name, fn := range nodeAccessors {
		for _, l := range langs {
			if n, err := fn(l); !n.IsNull() || err != nil {
				t.Errorf("null %s = (%v, %v), want (null, nil)", name, n, err)
			}
		}
	}
}

// TestNullNodeCursor covers a cursor on a null node and a nil receiver.
func TestNullNodeCursor(t *testing.T) {
	var null treesitter.Node
	cursor := treesitter.NewTreeCursor(null)
	checkNullCursor(t, "null cursor", cursor)
	cursor.Reset(treesitter.Node{})
	if !cursor.CurrentNode().IsNull() {
		t.Error("cursor after Reset to null is not null")
	}

	var nilCursor *treesitter.TreeCursor
	checkNullCursor(t, "nil cursor", nilCursor)
	nilCursor.Reset(null) // no panic
}

// checkNullCursor asserts the null-node cursor contract: null CurrentNode, no
// moves, zero depth and descendant index, zero field accessors with nil error.
func checkNullCursor(t *testing.T, name string, c *treesitter.TreeCursor) {
	t.Helper()
	if !c.CurrentNode().IsNull() {
		t.Errorf("%s CurrentNode is not null", name)
	}
	if c.GotoFirstChild() || c.GotoLastChild() || c.GotoNextSibling() || c.GotoPreviousSibling() || c.GotoParent() {
		t.Errorf("%s moved", name)
	}
	if c.CurrentDepth() != 0 || c.CurrentDescendantIndex() != 0 {
		t.Errorf("%s has non-zero depth or index", name)
	}
	if id, err := c.CurrentFieldID(nil); id != 0 || err != nil {
		t.Errorf("%s CurrentFieldID = (%d, %v)", name, id, err)
	}
	if field, err := c.CurrentFieldName(nil); field != "" || err != nil {
		t.Errorf("%s CurrentFieldName = (%q, %v)", name, field, err)
	}
}

// TestNullTreeTraversalResults checks that traversal results that find nothing
// are the null node and that null nodes never equal live nodes.
func TestNullTreeTraversalResults(t *testing.T) {
	lang := loadGoLanguage(t)
	p := newGoParser(t, lang)
	tree := parseGo(t, p, []byte("package p\n"))
	root := tree.RootNode()
	if !root.Parent().IsNull() || !root.Child(99).IsNull() {
		t.Error("traversal on a live tree returned a non-null node where none exists")
	}
	if !root.Equal(tree.RootNode()) {
		t.Error("root is not Equal to a re-fetched root of the same tree")
	}
	if root.Child(0).Equal(treesitter.Node{}) {
		t.Error("non-null child equals the null node")
	}
	if !root.Child(99).Equal(treesitter.Node{}) {
		t.Error("null child is not equal to the zero Node")
	}
}

// TestLanguageAndOptionValidation covers identity checks and option errors.
func TestLanguageAndOptionValidation(t *testing.T) {
	lang1 := loadGoLanguage(t)
	lang2 := loadGoLanguage(t)
	if lang1 == lang2 {
		t.Fatal("two LoadLanguage calls returned the same identity")
	}
	var zero treesitter.Language

	if _, err := treesitter.NewParser(nil); err == nil {
		t.Fatal("NewParser(nil) succeeded")
	} else {
		wantSentinel(t, err, treesitter.ErrLanguageMismatch)
	}
	if _, err := treesitter.NewParser(&zero); err == nil {
		t.Fatal("NewParser(zero Language) succeeded")
	} else {
		wantSentinel(t, err, treesitter.ErrLanguageMismatch)
	}
	if _, err := treesitter.NewParser(new(treesitter.Language)); err == nil {
		t.Fatal("NewParser(new Language) succeeded")
	} else {
		wantSentinel(t, err, treesitter.ErrLanguageMismatch)
	}
	if _, err := treesitter.NewParser(lang1, nil); err == nil {
		t.Fatal("NewParser with a nil option succeeded")
	} else {
		wantSentinel(t, err, treesitter.ErrInvalidOption)
	}

	p1 := newGoParser(t, lang1)
	p2 := newGoParser(t, lang2)
	tree := parseGo(t, p1, []byte("package p\nvar a = 1\n"))
	root := tree.RootNode()

	// Language-dependent node accessors reject foreign, nil and unloaded
	// languages.
	for _, l := range []*treesitter.Language{lang2, nil, &zero} {
		_, err := root.Type(l)
		wantSentinel(t, err, treesitter.ErrLanguageMismatch)
		_, err = root.GrammarType(l)
		wantSentinel(t, err, treesitter.ErrLanguageMismatch)
		_, err = root.FieldNameForChild(l, 0)
		wantSentinel(t, err, treesitter.ErrLanguageMismatch)
		_, err = root.FieldNameForNamedChild(l, 0)
		wantSentinel(t, err, treesitter.ErrLanguageMismatch)
		_, err = root.ChildByFieldName(l, "name")
		wantSentinel(t, err, treesitter.ErrLanguageMismatch)
		_, err = root.ChildByFieldID(l, 1)
		wantSentinel(t, err, treesitter.ErrLanguageMismatch)
		_, err = root.SExpr(l)
		wantSentinel(t, err, treesitter.ErrLanguageMismatch)
	}
	cursor := treesitter.NewTreeCursor(root)
	if _, err := cursor.CurrentFieldID(lang2); err == nil {
		t.Error("cursor CurrentFieldID accepted a foreign language")
	} else {
		wantSentinel(t, err, treesitter.ErrLanguageMismatch)
	}
	if _, err := cursor.CurrentFieldName(&zero); err == nil {
		t.Error("cursor CurrentFieldName accepted an unloaded language")
	} else {
		wantSentinel(t, err, treesitter.ErrLanguageMismatch)
	}

	// Incremental parse rejects an old tree of another language identity.
	_, err := p2.ParseIncremental(context.Background(), []byte("package p\nvar a = 1\n"), tree)
	wantSentinel(t, err, treesitter.ErrLanguageMismatch)
	_, err = p2.ParseIncrementalInput(context.Background(), &chunkedInput{data: []byte("package p\nvar a = 1\n"), chunk: 4}, tree)
	wantSentinel(t, err, treesitter.ErrLanguageMismatch)

	// ChangedRanges rejects trees of different language identities.
	other := parseGo(t, p2, []byte("package p\nvar a = 1\n"))
	_, err = tree.ChangedRanges(other)
	wantSentinel(t, err, treesitter.ErrLanguageMismatch)
}
