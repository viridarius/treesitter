package tree

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/lang/codec"
	"github.com/viridarius/treesitter/internal/text"
)

func loadGrammar(t *testing.T) *lang.Language {
	t.Helper()
	path := filepath.Join("..", "..", "testdata", "grammar", "go.tsgrammar")
	blob, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read grammar artifact %s: %v", path, err)
	}
	l, err := codec.Decode(blob)
	if err != nil {
		t.Fatalf("decode grammar artifact %s: %v", path, err)
	}
	return l
}

// makeTestTree builds a small leased tree of two 1-byte leaves under a
// source_file root (total size 2 bytes) in a fresh recycled arena.
func makeTestTree(t *testing.T, l *lang.Language, rec *Recycler) *Tree {
	t.Helper()
	s := rec.AcquireFresh()
	a := s.Arena()
	sym := l.SymbolForName("identifier", true)
	ln1 := text.Length{Bytes: 1, Extent: text.Point{Row: 0, Column: 1}}
	leaf1 := a.NewLeaf(l, sym, text.LengthZero(), ln1, 0, 1, false, false, false, false)
	leaf2 := a.NewLeaf(l, sym, text.LengthZero(), ln1, 0, 1, false, false, false, false)
	root := a.NewNode(l, l.SymbolForName("source_file", true), []Handle{leaf1, leaf2}, 0)
	return s.FinishSuccess(root, l, nil)
}
