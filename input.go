package treesitter

// Input is an immutable, random-access view of one document snapshot served to
// the chunked parse entry points (Parser.ParseInput, Parser.ParseIncrementalInput).
//
// The runtime reads the document through Read at arbitrary byte offsets —
// repeated and backward reads are normal (lookahead, re-lexing, column
// computation) — mirroring tree-sitter's TSInput.read. It never materializes the
// whole source: only a fixed-size lookahead window and chunk-local storage are
// buffered, so large documents stream through the reader — including documents
// that are one long token, such as a single comment or raw string.
//
// # Contract
//
//   - TotalBytes is the snapshot length in bytes and must stay constant for the
//     whole parse call. A negative value is rejected at parse start with
//     ErrInvalidInput and a value larger than math.MaxUint32 with
//     ErrRangeOverflow; both checks run before any Read.
//   - The runtime calls Read only with 0 <= byteOffset < TotalBytes and
//     maxBytes >= 1. Read is never called with a zero length, and never at or
//     beyond TotalBytes (that is known EOF from TotalBytes).
//   - byteOffset is arbitrary and non-monotonic: reads may repeat or move
//     backward, and a read may start in the middle of a multi-byte UTF-8 rune
//     (at a continuation byte). Read returns raw bytes at that offset; the
//     runtime reassembles UTF-8 code points across reads and chunks.
//   - A compliant Read returns a slice whose first byte is byteOffset, with
//     length between 1 and min(maxBytes, TotalBytes-byteOffset). It may return
//     fewer bytes than requested without copying; returning a sub-slice of the
//     host's own storage is the intended zero-copy form.
//   - The returned slice is valid only until the next Read call on the same
//     Input. The runtime copies anything it keeps past that point, and retains
//     neither the Input nor any chunk after the parse call returns.
//   - An empty slice with a nil error below TotalBytes, a slice longer than
//     maxBytes, or a slice longer than TotalBytes-byteOffset is a contract
//     violation reported as ErrInvalidInput. Any other non-nil error is a reader
//     failure returned wrapped; when a context error and a reader error are both
//     observed, the context error takes precedence.
//   - An implementation should clamp maxBytes to TotalBytes-byteOffset with a
//     checked subtraction (byteOffset+maxBytes can overflow).
//   - Read is host code and must return promptly; blocking inside Read blocks
//     the parse call. Read is called with no runtime lock held and must not
//     mutate the tree being parsed.
type Input interface {
	// TotalBytes returns the immutable length of the snapshot in bytes.
	TotalBytes() int64
	// Read returns bytes of the snapshot starting at byteOffset, at most
	// maxBytes of them, or a non-nil error.
	Read(byteOffset int64, maxBytes int) ([]byte, error)
}
