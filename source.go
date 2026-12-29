package treesitter

import (
	"fmt"
	"math"
)

// maxInputBytes is the largest document size the runtime addresses with uint32
// byte offsets (math.MaxUint32 bytes).
const maxInputBytes = int64(math.MaxUint32)

// bytesSource adapts a contiguous byte slice to the internal lex.Source
// interface without copying: Read returns sub-slices of the caller's slice.
type bytesSource struct {
	data []byte
}

// TotalBytes returns the length of the wrapped slice.
func (s *bytesSource) TotalBytes() int64 { return int64(len(s.data)) }

// Read returns a sub-slice of the wrapped bytes starting at byteOffset. The
// lexer only requests offsets below TotalBytes with maxBytes >= 1; the clamp
// keeps the result inside the slice in every case.
func (s *bytesSource) Read(byteOffset int64, maxBytes int) ([]byte, error) {
	if byteOffset < 0 || byteOffset >= int64(len(s.data)) || maxBytes < 1 {
		return nil, fmt.Errorf("%w: read request offset %d max %d for a %d-byte source",
			ErrInvalidInput, byteOffset, maxBytes, len(s.data))
	}
	n := int64(maxBytes)
	if remaining := int64(len(s.data)) - byteOffset; n > remaining {
		n = remaining
	}
	return s.data[byteOffset : byteOffset+n], nil
}

// inputSource adapts a public Input to the internal lex.Source contract. The
// facade calls TotalBytes once in newInputSource and rejects an invalid length
// there, before any limit is derived, any session is acquired or any Read is
// attempted; the engine's own TotalBytes call reads the captured snapshot
// length. Read enforces the chunk contract on every result.
type inputSource struct {
	in    Input
	total int64
}

// TotalBytes returns the snapshot length captured by newInputSource.
func (s *inputSource) TotalBytes() int64 { return s.total }

// Read delegates to the host Input and validates the returned chunk against
// the Input contract. A host error is wrapped so errors.Is reaches the host's
// sentinel; context precedence is handled by the parse engine.
func (s *inputSource) Read(byteOffset int64, maxBytes int) ([]byte, error) {
	if byteOffset < 0 || byteOffset >= s.total || maxBytes < 1 {
		return nil, fmt.Errorf("%w: internal read request offset %d max %d for a %d-byte input",
			ErrInvalidInput, byteOffset, maxBytes, s.total)
	}
	remaining := s.total - byteOffset
	data, err := s.in.Read(byteOffset, maxBytes)
	if err != nil {
		return nil, fmt.Errorf("input read at byte %d: %w", byteOffset, err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("%w: Read returned no bytes at byte %d of the %d-byte input",
			ErrInvalidInput, byteOffset, s.total)
	}
	if len(data) > maxBytes {
		return nil, fmt.Errorf("%w: Read returned %d bytes at byte %d, more than the %d requested",
			ErrInvalidInput, len(data), byteOffset, maxBytes)
	}
	if int64(len(data)) > remaining {
		return nil, fmt.Errorf("%w: Read returned %d bytes at byte %d, past the %d-byte input end",
			ErrInvalidInput, len(data), byteOffset, s.total)
	}
	return data, nil
}
