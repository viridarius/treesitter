package parse

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/lang/codec"
	"github.com/viridarius/treesitter/internal/tree"
)

// bytesSource is an in-memory lex.Source for tests.
type bytesSource []byte

// TotalBytes returns the byte length of the source.
func (b bytesSource) TotalBytes() int64 { return int64(len(b)) }

// Read returns bytes starting at byteOffset, clamped to the requested length.
func (b bytesSource) Read(byteOffset int64, maxBytes int) ([]byte, error) {
	if byteOffset < 0 || byteOffset >= int64(len(b)) || maxBytes < 1 {
		return nil, os.ErrInvalid
	}
	end := byteOffset + int64(maxBytes)
	if end > int64(len(b)) {
		end = int64(len(b))
	}
	return b[byteOffset:end], nil
}

func repoRoot() string { return filepath.Join("..", "..") }

func loadGrammar(t *testing.T) *lang.Language {
	t.Helper()
	path := filepath.Join(repoRoot(), "testdata", "grammar", "go.tsgrammar")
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

func corpusPath(rel string) string {
	return filepath.Join(repoRoot(), "docs", "dev", "spike", "corpus", filepath.FromSlash(rel))
}

// readCorpus reads a private spike corpus fixture; when the private corpus is
// absent (a public checkout / CI) the calling test is skipped.
func readCorpus(t *testing.T, rel string) []byte {
	t.Helper()
	path := corpusPath(rel)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("private spike corpus unavailable at %s: %v", path, err)
	}
	return data
}

// parseText parses text with a fresh parser.
func parseText(t *testing.T, l *lang.Language, text string) *tree.Tree {
	t.Helper()
	tr, err := New(l, nil).Parse(context.Background(), bytesSource(text), nil)
	if err != nil {
		t.Fatalf("Parse(%q): %v", text, err)
	}
	return tr
}
