package parse

import (
	"context"
	"fmt"

	"github.com/viridarius/treesitter/internal/lex"
	"github.com/viridarius/treesitter/internal/tree"
)

// unlockedSource is the lex.Source seen by the lexer during a parse. Every
// host callback (Read) runs with the arena writer mutex released: Read
// unlocks the arena, calls the inner source and re-locks on return, including
// while a panic unwinds, so the mutex is restored before the panic reaches the
// parse cleanup and no runtime lock is ever held across host code (ADR-001
// amendment §4). TotalBytes is answered from the value cached before the
// arena was acquired, so the host sees at most one TotalBytes call and only
// outside the engine lock.
//
// Host code must not write the arena the parse is working on: a parse callback
// may read an unrelated snapshot Tree but must not Edit or incrementally parse
// into the tree being parsed (documented trust boundary, rev 4 §2.6).
type unlockedSource struct {
	a     *tree.Arena
	ctx   context.Context
	inner lex.Source
	total int64
}

// TotalBytes returns the cached snapshot length (never calls host code).
func (s *unlockedSource) TotalBytes() int64 { return s.total }

// Read runs the host Read with the arena writer mutex released and enforces
// context precedence: a context done before or during the read, or observed
// together with a reader error, is reported as the error wrapping ctx.Err().
func (s *unlockedSource) Read(byteOffset int64, maxBytes int) ([]byte, error) {
	s.a.Unlock()
	defer s.a.Lock()
	if err := s.ctx.Err(); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	chunk, err := s.inner.Read(byteOffset, maxBytes)
	if err != nil {
		if cerr := s.ctx.Err(); cerr != nil {
			return nil, fmt.Errorf("parse: %w", cerr)
		}
		return nil, err
	}
	if cerr := s.ctx.Err(); cerr != nil {
		return nil, fmt.Errorf("parse: %w", cerr)
	}
	return chunk, nil
}
