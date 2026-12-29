package treesitter_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/viridarius/treesitter"
)

// grammarArtifact loads the pinned Go grammar artifact used by the examples.
func grammarArtifact() ([]byte, error) {
	return os.ReadFile("testdata/grammar/go.tsgrammar")
}

// sliceInput is a minimal Input over a contiguous byte slice: it returns
// sub-slices of its own storage without copying.
type sliceInput struct {
	data []byte
}

func (in sliceInput) TotalBytes() int64 { return int64(len(in.data)) }

func (in sliceInput) Read(byteOffset int64, maxBytes int) ([]byte, error) {
	end := byteOffset + int64(maxBytes)
	if end > int64(len(in.data)) {
		end = int64(len(in.data))
	}
	return in.data[byteOffset:end], nil
}

// ExampleLoadLanguage shows loading a compiled grammar artifact, handling a
// version mismatch and constructing a parser with explicit limits.
func ExampleLoadLanguage() {
	artifact, err := grammarArtifact()
	if err != nil {
		fmt.Println("read:", err)
		return
	}

	lang, err := treesitter.LoadLanguage(artifact)
	if errors.Is(err, treesitter.ErrUnsupportedGrammarABI) {
		var abiErr *treesitter.GrammarABIError
		if errors.As(err, &abiErr) {
			fmt.Println("artifact ABI", abiErr.Actual, "supported:", abiErr.Min, "-", abiErr.Max)
		}
		return
	}
	if err != nil {
		fmt.Println("load:", err)
		return
	}

	parser, err := treesitter.NewParser(lang, treesitter.WithLimits(treesitter.Limits{MaxWorkOps: 5_000_000}))
	if err != nil {
		fmt.Println("parser:", err)
		return
	}

	tree, err := parser.Parse(context.Background(), []byte("package p\n"))
	if err != nil {
		fmt.Println("parse:", err)
		return
	}
	defer tree.Release()

	kind, err := tree.RootNode().Type(lang)
	if err != nil {
		fmt.Println("type:", err)
		return
	}
	fmt.Println("root:", kind)
	// Output: root: source_file
}

// ExampleParser_Parse shows parsing a complete document from bytes.
func ExampleParser_Parse() {
	artifact, err := grammarArtifact()
	if err != nil {
		fmt.Println("read:", err)
		return
	}
	lang, err := treesitter.LoadLanguage(artifact)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	parser, err := treesitter.NewParser(lang)
	if err != nil {
		fmt.Println("parser:", err)
		return
	}

	src := []byte("package main\n\nfunc main() { println(\"hi\") }\n")
	tree, err := parser.Parse(context.Background(), src)
	if err != nil {
		fmt.Println("parse:", err)
		return
	}
	defer tree.Release()

	root := tree.RootNode()
	if root.HasError() {
		fmt.Println("syntax errors in source")
		return
	}
	kind, err := root.Type(lang)
	if err != nil {
		fmt.Println("type:", err)
		return
	}
	fmt.Println(kind, root.StartByte(), root.EndByte())
	// Output: source_file 0 44
}

// ExampleParser_ParseInput shows parsing a document served by a chunked,
// random-access Input instead of a contiguous slice.
func ExampleParser_ParseInput() {
	artifact, err := grammarArtifact()
	if err != nil {
		fmt.Println("read:", err)
		return
	}
	lang, err := treesitter.LoadLanguage(artifact)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	parser, err := treesitter.NewParser(lang)
	if err != nil {
		fmt.Println("parser:", err)
		return
	}

	tree, err := parser.ParseInput(context.Background(), sliceInput{data: []byte("package main\n")})
	if err != nil {
		fmt.Println("parse:", err)
		return
	}
	defer tree.Release()
	fmt.Println(tree.RootNode().StartByte(), tree.RootNode().EndByte())
	// Output: 0 13
}

// ExampleParser_ParseIncremental shows an edit applied to the old snapshot,
// incremental re-parsing and changed-range reporting. Inserting a comment line
// changes the parse structure, so ChangedRanges reports the comment's range in
// the edited-old / new-document coordinate space.
func ExampleParser_ParseIncremental() {
	artifact, err := grammarArtifact()
	if err != nil {
		fmt.Println("read:", err)
		return
	}
	lang, err := treesitter.LoadLanguage(artifact)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	parser, err := treesitter.NewParser(lang)
	if err != nil {
		fmt.Println("parser:", err)
		return
	}

	oldTree, err := parser.Parse(context.Background(), []byte("package p\nvar a = 1\n"))
	if err != nil {
		fmt.Println("parse:", err)
		return
	}
	defer oldTree.Release()

	// The adapter inserts "// x\n" (5 bytes) at byte 10: one InputEdit in
	// pre-edit coordinates, points computed from its own line index.
	edit := treesitter.InputEdit{
		StartByte:   10,
		OldEndByte:  10,
		NewEndByte:  15,
		StartPoint:  treesitter.Point{Row: 1, Column: 0},
		OldEndPoint: treesitter.Point{Row: 1, Column: 0},
		NewEndPoint: treesitter.Point{Row: 2, Column: 0},
	}
	if err := oldTree.Edit(edit); err != nil {
		fmt.Println("edit:", err)
		return
	}

	newTree, err := parser.ParseIncremental(context.Background(), []byte("package p\n// x\nvar a = 1\n"), oldTree)
	if err != nil {
		fmt.Println("incremental:", err)
		return
	}
	defer newTree.Release()

	ranges, err := oldTree.ChangedRanges(newTree)
	if err != nil {
		fmt.Println("changed:", err)
		return
	}
	fmt.Println(len(ranges), ranges[0])
	// Output: 1 {10 14 {1 0} {1 4}}
}

// ExampleTree_EditAll shows several edits applied atomically: each edit is in
// the coordinates of the text after the preceding edits.
func ExampleTree_EditAll() {
	artifact, err := grammarArtifact()
	if err != nil {
		fmt.Println("read:", err)
		return
	}
	lang, err := treesitter.LoadLanguage(artifact)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	parser, err := treesitter.NewParser(lang)
	if err != nil {
		fmt.Println("parser:", err)
		return
	}
	tree, err := parser.Parse(context.Background(), []byte("package main\n"))
	if err != nil {
		fmt.Println("parse:", err)
		return
	}
	defer tree.Release()

	edits := []treesitter.InputEdit{
		// Insert "// header\n" at the start of the document.
		{
			StartByte: 0, OldEndByte: 0, NewEndByte: 10,
			StartPoint: treesitter.Point{}, OldEndPoint: treesitter.Point{},
			NewEndPoint: treesitter.Point{Row: 1, Column: 0},
		},
		// In the text after the first edit, replace "main" (bytes 18..22) with "app".
		{
			StartByte: 18, OldEndByte: 22, NewEndByte: 21,
			StartPoint:  treesitter.Point{Row: 1, Column: 8},
			OldEndPoint: treesitter.Point{Row: 1, Column: 12},
			NewEndPoint: treesitter.Point{Row: 1, Column: 11},
		},
	}
	if err := tree.EditAll(edits...); err != nil {
		fmt.Println("edit:", err)
		return
	}
	fmt.Println(tree.RootNode().EndByte())
	// Output: 22
}

// ExampleNewTreeCursor shows a depth-first walk with a reusable cursor.
func ExampleNewTreeCursor() {
	artifact, err := grammarArtifact()
	if err != nil {
		fmt.Println("read:", err)
		return
	}
	lang, err := treesitter.LoadLanguage(artifact)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	parser, err := treesitter.NewParser(lang)
	if err != nil {
		fmt.Println("parser:", err)
		return
	}
	tree, err := parser.Parse(context.Background(), []byte("package main\n\nfunc f() {}\n"))
	if err != nil {
		fmt.Println("parse:", err)
		return
	}
	defer tree.Release()

	cur := treesitter.NewTreeCursor(tree.RootNode())
	for {
		node := cur.CurrentNode()
		kind, err := node.Type(lang)
		if err != nil {
			fmt.Println("type:", err)
			return
		}
		fmt.Println(strings.Repeat("  ", int(cur.CurrentDepth())) + kind)
		if cur.GotoFirstChild() {
			continue
		}
		for !cur.GotoNextSibling() {
			if !cur.GotoParent() {
				return
			}
		}
	}
	// Output:
	// source_file
	//   package_clause
	//     package
	//     package_identifier
	//   function_declaration
	//     func
	//     identifier
	//     parameter_list
	//       (
	//       )
	//     block
	//       {
	//       }
}

// ExampleNode_NamedChildren shows ranging over the named children of a node.
func ExampleNode_NamedChildren() {
	artifact, err := grammarArtifact()
	if err != nil {
		fmt.Println("read:", err)
		return
	}
	lang, err := treesitter.LoadLanguage(artifact)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	parser, err := treesitter.NewParser(lang)
	if err != nil {
		fmt.Println("parser:", err)
		return
	}
	tree, err := parser.Parse(context.Background(), []byte("package main\n\nfunc f() {}\n"))
	if err != nil {
		fmt.Println("parse:", err)
		return
	}
	defer tree.Release()

	for child := range tree.RootNode().NamedChildren() {
		kind, err := child.Type(lang)
		if err != nil {
			fmt.Println("type:", err)
			return
		}
		fmt.Println(kind, child.StartPoint().Row)
	}
	// Output:
	// package_clause 0
	// function_declaration 2
}
