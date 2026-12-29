package treesitter

import (
	"errors"
	"fmt"

	internallang "github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/lang/codec"
	"github.com/viridarius/treesitter/internal/tree"
)

// Language is an immutable grammar loaded from a compiled artifact.
//
// A Language is opaque: its tables are internal and validated at load. Its
// identity is the *Language pointer returned by LoadLanguage — two loads of the
// same bytes produce two distinct identities, and every language-dependent
// operation requires the identity that owns its operand (the tree, node or
// cursor). Share one Language value; the grammars module caches a single
// instance per grammar. A nil or zero Language is not a usable language.
//
// A Language is safe for concurrent use by parsers.
type Language struct {
	_ [0]func()

	internal *internallang.Language
}

// LoadLanguage decodes a compiled grammar artifact and returns the immutable
// Language it describes.
//
// LoadLanguage copies or decodes everything it needs into runtime-owned tables;
// the returned Language never references data, so the caller may reuse or
// discard the slice immediately. The artifact is untrusted input: every length
// and count is validated before allocation, and no artifact can cause a panic
// or an allocation not proportional to its validated, bounded content.
//
// Errors (test with errors.Is and errors.As):
//
//   - ErrInvalidGrammar: malformed artifact — bad framing or digest, length or
//     count overflow, or a table validation failure.
//   - ErrUnsupportedGrammarFormat, with *GrammarFormatError (Expected, Actual):
//     a well-formed artifact whose format version this runtime does not read.
//   - ErrUnsupportedGrammarABI, with *GrammarABIError (Min, Max, Actual): a
//     well-formed artifact whose grammar ABI this runtime does not implement.
//   - ErrExternalScannerRequired: the grammar declares external tokens but no
//     external scanner factory is bound to the language.
//
// A format or ABI mismatch means the artifact was built for a different runtime
// format or ABI: regenerate it from the same grammar pin with the matching
// grammar compiler, or upgrade the grammar module and runtime together.
func LoadLanguage(data []byte) (*Language, error) {
	l, err := codec.Decode(data)
	if err != nil {
		var ce *codec.Error
		if errors.As(err, &ce) {
			switch ce.Kind {
			case codec.KindFormat:
				return nil, &GrammarFormatError{Expected: ce.Expected, Actual: ce.Actual}
			case codec.KindABI:
				return nil, &GrammarABIError{Min: ce.Min, Max: ce.Max, Actual: ce.Actual}
			default:
				// KindMalformed (and any unknown kind) is a malformed artifact.
				return nil, fmt.Errorf("%w: %w", ErrInvalidGrammar, err)
			}
		}
		return nil, fmt.Errorf("%w: %w", ErrInvalidGrammar, err)
	}
	if l.ExternalTokenCount > 0 {
		return nil, fmt.Errorf("%w: grammar declares %d external token(s) and no external scanner is bound",
			ErrExternalScannerRequired, l.ExternalTokenCount)
	}
	return &Language{internal: l}, nil
}

// checkLanguage validates lang against the internal language identity of t,
// which the caller has already confirmed is live. A nil or unloaded Language
// and an identity mismatch are both reported as ErrLanguageMismatch.
func checkLanguage(t *tree.Tree, lang *Language) error {
	if lang == nil || lang.internal == nil {
		return fmt.Errorf("%w: nil or unloaded language", ErrLanguageMismatch)
	}
	if lang.internal != t.Language() {
		return fmt.Errorf("%w: language does not match the operand's tree", ErrLanguageMismatch)
	}
	return nil
}
