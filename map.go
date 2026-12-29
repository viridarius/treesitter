package treesitter

import (
	"context"
	"errors"
	"fmt"

	"github.com/viridarius/treesitter/internal/parse"
	"github.com/viridarius/treesitter/internal/tree"
)

// checkContext panics on a nil context (documented) and reports an already-done
// context before any input validation or host callback. The returned error
// wraps ctx.Err() and carries the package text prefix.
func checkContext(ctx context.Context) error {
	if ctx == nil {
		panic("treesitter: nil context")
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("treesitter: parse: context: %w", err)
	}
	return nil
}

// mapErr maps the internal sentinel errors onto the public sentinels while
// preserving the full wrapped chain: errors.Is reaches both the public sentinel
// and any cause (a context error or a host reader sentinel), and errors.As
// reaches typed host errors. Every returned error's text starts with the
// package prefix.
func mapErr(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, tree.ErrReleased):
		return fmt.Errorf("%w: %w", ErrReleasedTree, err)
	case errors.Is(err, tree.ErrNilTree):
		return fmt.Errorf("%w: %w", ErrNilTree, err)
	case errors.Is(err, tree.ErrInvalidEdit):
		return fmt.Errorf("%w: %w", ErrInvalidEdit, err)
	case errors.Is(err, tree.ErrRangeOverflow):
		return fmt.Errorf("%w: %w", ErrRangeOverflow, err)
	case errors.Is(err, tree.ErrLanguageMismatch):
		return fmt.Errorf("%w: %w", ErrLanguageMismatch, err)
	case errors.Is(err, parse.ErrWorkLimit):
		return fmt.Errorf("%w: %w", ErrWorkLimit, err)
	case errors.Is(err, parse.ErrNodeLimit):
		return fmt.Errorf("%w: %w", ErrNodeLimit, err)
	case errors.Is(err, parse.ErrBusy):
		return fmt.Errorf("%w: %w", ErrParserBusy, err)
	default:
		return fmt.Errorf("treesitter: %w", err)
	}
}
