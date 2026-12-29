package treesitter

import (
	"errors"
	"fmt"
)

// Sentinel errors. Returned errors wrap these values, so test for them with
// errors.Is; typed errors carry details and are matched with errors.As.
var (
	// ErrLanguageMismatch reports that a *Language argument is nil, is the zero
	// Language, or is not the language identity recorded by the operand (its
	// Tree, Node or TreeCursor). Language identity is the pointer returned by
	// LoadLanguage.
	ErrLanguageMismatch = errors.New("treesitter: language mismatch")

	// ErrNilTree reports a nil *Tree (or zero Tree) operand where a tree is
	// required.
	ErrNilTree = errors.New("treesitter: nil tree")

	// ErrReleasedTree reports an operand whose Tree has already been released.
	// Operations that return an error wrap it; syntax-only Node accessors that
	// would read the released tree's storage panic with a value matching it.
	ErrReleasedTree = errors.New("treesitter: tree released")

	// ErrInvalidEdit reports an InputEdit that violates the edit preconditions:
	// start after old end, start point after old end point, an old end beyond the
	// tree's byte length, or inconsistent sequential edits in EditAll. The tree
	// is left unchanged.
	ErrInvalidEdit = errors.New("treesitter: invalid edit")

	// ErrRangeOverflow reports checked arithmetic overflow in a span or edit, or
	// an input document larger than math.MaxUint32 bytes.
	ErrRangeOverflow = errors.New("treesitter: range overflow")

	// ErrWorkLimit reports that a parse exceeded Limits.MaxWorkOps.
	ErrWorkLimit = errors.New("treesitter: work limit exceeded")

	// ErrNodeLimit reports that a parse exceeded Limits.MaxNodes.
	ErrNodeLimit = errors.New("treesitter: node limit exceeded")

	// ErrParserBusy reports a parse call on a Parser that is already executing a
	// parse call: re-entered from a host callback, or used concurrently from
	// another goroutine. The outer parse is unaffected.
	ErrParserBusy = errors.New("treesitter: parser is busy")

	// ErrInvalidOption reports an option value that is not valid.
	ErrInvalidOption = errors.New("treesitter: invalid option")

	// ErrInvalidInput reports a nil Input, a negative Input.TotalBytes, or an
	// Input.Read result that violates the chunk contract: an empty chunk before
	// TotalBytes, more bytes than requested, or more than TotalBytes-byteOffset.
	ErrInvalidInput = errors.New("treesitter: invalid input")

	// ErrInvalidGrammar reports a malformed grammar artifact: bad framing or
	// digest, length or count overflow, or a table validation failure. It is not
	// used for a well-formed artifact of an unsupported format or ABI.
	ErrInvalidGrammar = errors.New("treesitter: invalid grammar")

	// ErrUnsupportedGrammarFormat classifies a well-formed grammar artifact whose
	// format version this runtime does not read. Returned errors also carry a
	// *GrammarFormatError reachable with errors.As.
	ErrUnsupportedGrammarFormat = errors.New("treesitter: unsupported grammar format")

	// ErrUnsupportedGrammarABI classifies a well-formed grammar artifact whose
	// grammar ABI this runtime does not implement. Returned errors also carry a
	// *GrammarABIError reachable with errors.As.
	ErrUnsupportedGrammarABI = errors.New("treesitter: unsupported grammar ABI")

	// ErrExternalScannerRequired reports a grammar that declares external tokens
	// without a bound external scanner factory.
	ErrExternalScannerRequired = errors.New("treesitter: external scanner required")
)

// GrammarFormatError reports a well-formed grammar artifact written in a format
// version this runtime does not read. It matches ErrUnsupportedGrammarFormat
// with errors.Is; the expected and actual versions are available with
// errors.As. Regenerate the artifact from the same grammar pin with the matching
// grammar compiler, or upgrade the grammar module and runtime together.
type GrammarFormatError struct {
	Expected uint32 // artifact format version this runtime reads
	Actual   uint32 // format version recorded in the artifact header
}

// Error implements the error interface.
func (e *GrammarFormatError) Error() string {
	return fmt.Sprintf("%s: artifact format version %d, expected %d: regenerate the artifact with a matching grammar compiler or upgrade the grammar module and runtime together",
		ErrUnsupportedGrammarFormat, e.Actual, e.Expected)
}

// Unwrap returns ErrUnsupportedGrammarFormat.
func (e *GrammarFormatError) Unwrap() error { return ErrUnsupportedGrammarFormat }

// GrammarABIError reports a well-formed grammar artifact whose grammar ABI is
// outside the range this runtime implements. It matches ErrUnsupportedGrammarABI
// with errors.Is; the supported range and the actual ABI are available with
// errors.As. Use a grammar artifact built for a supported ABI, or upgrade the
// runtime.
type GrammarABIError struct {
	Min    uint32 // lowest grammar ABI this runtime implements
	Max    uint32 // highest grammar ABI this runtime implements
	Actual uint32 // grammar ABI recorded in the artifact header
}

// Error implements the error interface.
func (e *GrammarABIError) Error() string {
	return fmt.Sprintf("%s: artifact ABI %d is outside the supported range [%d, %d]: use a grammar artifact built for a supported ABI or upgrade the runtime",
		ErrUnsupportedGrammarABI, e.Actual, e.Min, e.Max)
}

// Unwrap returns ErrUnsupportedGrammarABI.
func (e *GrammarABIError) Unwrap() error { return ErrUnsupportedGrammarABI }
