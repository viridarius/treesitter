// Package lex is the S2 lexer driver of the treesitter runtime port: a
// concrete Lexer over a chunked random-access Source (UTF-8 decode with an
// ASCII fast path) and the evaluator for the extracted ts_lex /
// ts_lex_keywords DFAs.
//
// The driver follows lib/src/lexer.c of the pinned C runtime v0.27.3 with the
// single default included range, but the whole-buffer input of the M6 spike is
// replaced by a fixed-size lookahead window over a Source: the source is never
// materialized, every Read asks for at most WindowSize bytes and only with
// 0 <= byteOffset < TotalBytes and maxBytes >= 1, and anything the lexer keeps
// is copied into its own window buffer before the next Read. Multi-byte UTF-8
// code points split across Read boundaries are reassembled; Point.Column stays
// the byte column of the C runtime.
package lex

import (
	"errors"
	"fmt"
	"math"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/text"
)

// DecodeError is TS_DECODE_ERROR (U_SENTINEL, -1).
const DecodeError int32 = -1

// ByteOrderMark is the Unicode BOM code point skipped at byte 0 by
// ts_lexer_start (lexer.c:27,438-443).
const ByteOrderMark int32 = 0xFEFF

// WindowSize is the fixed lookahead window: the lexer never holds more than
// this many source bytes and never asks a Source for more than this many bytes
// in one Read call.
const WindowSize = 4096

// Source is the lexer's chunked, random-access view of one document snapshot.
// It is the internal form of the public Input contract: TotalBytes is the
// immutable snapshot length in bytes (0 <= TotalBytes <= math.MaxUint32, which
// the public adapter validates), and Read returns the bytes at byteOffset of
// length 1..min(maxBytes, TotalBytes-byteOffset). The returned slice is valid
// only until the next Read call; the lexer copies everything it keeps.
type Source interface {
	// TotalBytes returns the immutable length of the snapshot in bytes.
	TotalBytes() int64
	// Read returns bytes starting at byteOffset, at most maxBytes of them.
	Read(byteOffset int64, maxBytes int) ([]byte, error)
}

var (
	errSourceInvalidLength = errors.New("lex: source TotalBytes is out of range")
	errSourceNoProgress    = errors.New("lex: source returned no bytes below TotalBytes")
	errSourceOverRead      = errors.New("lex: source returned more bytes than requested")
	errBadReadRequest      = errors.New("lex: internal read request outside the source")
)

// Lexer is the concrete lexer state (lexer.c Lexer with the TSLexer callbacks
// folded in). The source is fixed for the lexer's lifetime until SetInput.
type Lexer struct {
	src    Source
	total  uint32 // validated source length; 0 when the source is nil or invalid
	srcErr error  // sticky source error; once set the lexer reports EOF

	// Fixed lookahead window: win[:winLen] holds copied source bytes at
	// [winStart, winStart+winLen). hasChunk mirrors the C `chunk != NULL`.
	win      []byte
	winStart uint32
	winLen   uint32
	hasChunk bool

	// eofFlag mirrors current_included_range_index == included_range_count.
	eofFlag bool

	currentPosition    text.Length
	tokenStartPosition text.Length
	tokenEndPosition   text.Length

	lookahead     int32
	lookaheadSize uint32
	resultSymbol  lang.Symbol

	didGetColumn bool
	columnValue  uint32
	columnValid  bool
}

// New returns a lexer positioned at byte 0 of src (ts_lexer_init +
// ts_lexer_set_input with the default included range). A nil Source behaves as
// an empty source.
func New(src Source) *Lexer {
	l := &Lexer{win: make([]byte, WindowSize)}
	l.setSource(src)
	l.gotoPosition(text.Length{})
	return l
}

func (l *Lexer) setSource(src Source) {
	l.src = src
	l.srcErr = nil
	l.total = 0
	if src == nil {
		return
	}
	n := src.TotalBytes()
	if n < 0 || n > math.MaxUint32 {
		l.srcErr = fmt.Errorf("%w: %d", errSourceInvalidLength, n)
		return
	}
	l.total = uint32(n)
}

// Err returns the first source error observed by the lexer, if any. After a
// source error the lexer reports lookahead EOF and performs no further reads.
func (l *Lexer) Err() error { return l.srcErr }

// SetInput swaps the source and resets the lexer to byte 0 so a reused lexer
// starts the new input cleanly (the parser uses a fresh lexer per parse; this
// API is kept for reused-parser/incremental paths). Column data and the token
// span state are cleared along with the position.
func (l *Lexer) SetInput(src Source) {
	l.setSource(src)
	l.clearChunk()
	l.invalidateColumnData()
	l.tokenStartPosition = text.Length{}
	l.tokenEndPosition = text.LengthUndefined()
	l.resultSymbol = 0
	l.gotoPosition(text.Length{})
}

func (l *Lexer) clearChunk() {
	l.hasChunk = false
	l.winLen = 0
	l.winStart = 0
}

// fail records the first source error and puts the lexer in its EOF state.
func (l *Lexer) fail(err error) {
	if l.srcErr == nil {
		l.srcErr = err
	}
	l.clearChunk()
	l.eofFlag = true
	l.lookahead = 0
	l.lookaheadSize = 1
}

// readAt performs one bounded Read and validates the chunk contract. The
// returned slice is only valid until the next Read on the source; callers copy
// it immediately.
//
//nolint:gosec // maxBytes is clamped to the remaining bytes, so the conversions fit int and are non-negative.
func (l *Lexer) readAt(byteOffset uint32, maxBytes int) ([]byte, bool) {
	if l.srcErr != nil {
		return nil, false
	}
	if l.src == nil || maxBytes < 1 || uint64(byteOffset) >= uint64(l.total) {
		l.fail(fmt.Errorf("%w: offset %d maxBytes %d total %d", errBadReadRequest, byteOffset, maxBytes, l.total))
		return nil, false
	}
	if maxBytes > WindowSize {
		maxBytes = WindowSize
	}
	if remaining := uint64(l.total) - uint64(byteOffset); uint64(maxBytes) > remaining {
		maxBytes = int(remaining)
	}
	chunk, err := l.src.Read(int64(byteOffset), maxBytes)
	if err != nil {
		l.fail(fmt.Errorf("lex: source read at byte %d: %w", byteOffset, err))
		return nil, false
	}
	if len(chunk) == 0 {
		l.fail(fmt.Errorf("%w at byte %d (total %d)", errSourceNoProgress, byteOffset, l.total))
		return nil, false
	}
	if len(chunk) > maxBytes {
		l.fail(fmt.Errorf("%w at byte %d: got %d, requested %d", errSourceOverRead, byteOffset, len(chunk), maxBytes))
		return nil, false
	}
	return chunk, true
}

// getChunk fetches a fresh window starting at the current position. It mirrors
// ts_lexer__get_chunk: a request at or beyond the end of the source enters the
// EOF state, and a source failure sets the sticky error and EOF.
//
//nolint:gosec // maxBytes and chunk length are bounded by WindowSize and the remaining source bytes.
func (l *Lexer) getChunk() {
	p := l.currentPosition.Bytes
	l.clearChunk()
	l.winStart = p
	if l.srcErr != nil || p >= l.total {
		l.winLen = 0
		l.eofFlag = true
		l.hasChunk = false
		return
	}
	remaining := uint64(l.total) - uint64(p)
	maxBytes := WindowSize
	if uint64(maxBytes) > remaining {
		maxBytes = int(remaining)
	}
	chunk, ok := l.readAt(p, maxBytes)
	if !ok {
		return
	}
	copy(l.win, chunk)
	l.winStart = p
	l.winLen = uint32(len(chunk))
	l.hasChunk = true
	l.eofFlag = false
}

// ensureLookaheadBytes extends the window with bytes from the source until it
// holds at least need bytes at position p (need is at most 4 and at most the
// bytes remaining in the source). The window is rebased onto p when appending
// would exceed WindowSize.
//
//nolint:gosec // offsets and lengths are bounded by total <= MaxUint32 and WindowSize.
func (l *Lexer) ensureLookaheadBytes(p, need uint32) {
	for {
		off := p - l.winStart
		avail := l.winLen - off
		if avail >= need {
			return
		}
		if int(l.winLen)+int(need-avail) > WindowSize {
			copy(l.win, l.win[off:l.winLen])
			l.winStart = p
			l.winLen = avail
		}
		end := uint64(l.winStart) + uint64(l.winLen)
		if end >= uint64(l.total) {
			return
		}
		remaining := uint64(l.total) - end
		maxBytes := WindowSize - int(l.winLen)
		if uint64(maxBytes) > remaining {
			maxBytes = int(remaining)
		}
		chunk, ok := l.readAt(uint32(end), maxBytes)
		if !ok {
			return
		}
		copy(l.win[l.winLen:], chunk)
		l.winLen += uint32(len(chunk))
	}
}

// decodeUTF8 mirrors ICU U8_NEXT as used by ts_decode_utf8 (unicode/utf8.h):
// strict validation of overlong forms, surrogates and the 0x10FFFF limit; an
// ill-formed sequence yields TS_DECODE_ERROR (-1). The exact byte count the
// macro returns on error is irrelevant to the lexer because get_lookahead
// forces lookahead_size = 1 for any decode error (lexer.c:140-142).
//
//nolint:gocognit,gocyclo,cyclop // ported M6 UTF-8 decoder: one branch per byte-range validity form, kept identical for parity.
func decodeUTF8(b []byte) (int32, uint32) {
	n := len(b)
	if n == 0 {
		return 0, 1
	}
	b0 := b[0]
	if b0 < 0x80 {
		return int32(b0), 1
	}
	if b0 >= 0xC2 && b0 <= 0xDF {
		if n >= 2 {
			t1 := b[1]
			if t1 >= 0x80 && t1 <= 0xBF {
				return int32(b0&0x1F)<<6 | int32(t1&0x3F), 2
			}
		}
		return DecodeError, 1
	}
	if b0 >= 0xE0 && b0 <= 0xEF {
		if n >= 2 {
			t1 := b[1]
			var ok bool
			switch b0 {
			case 0xE0:
				ok = t1 >= 0xA0 && t1 <= 0xBF
			case 0xED:
				ok = t1 >= 0x80 && t1 <= 0x9F
			default:
				ok = t1 >= 0x80 && t1 <= 0xBF
			}
			if ok && n >= 3 && b[2] >= 0x80 && b[2] <= 0xBF {
				return int32(b0&0x0F)<<12 | int32(t1&0x3F)<<6 | int32(b[2]&0x3F), 3
			}
		}
		return DecodeError, 1
	}
	if b0 >= 0xF0 && b0 <= 0xF4 {
		if n >= 2 {
			t1 := b[1]
			var ok bool
			switch b0 {
			case 0xF0:
				ok = t1 >= 0x90 && t1 <= 0xBF
			case 0xF4:
				ok = t1 >= 0x80 && t1 <= 0x8F
			default:
				ok = t1 >= 0x80 && t1 <= 0xBF
			}
			if ok && n >= 4 && b[2] >= 0x80 && b[2] <= 0xBF && b[3] >= 0x80 && b[3] <= 0xBF {
				return int32(b0&0x07)<<18 | int32(t1&0x3F)<<12 | int32(b[2]&0x3F)<<6 | int32(b[3]&0x3F), 4
			}
		}
		return DecodeError, 1
	}
	return DecodeError, 1
}

// getLookahead mirrors ts_lexer__get_lookahead (lexer.c:106-143), extended to
// reassemble a code point split across window and Read boundaries.
func (l *Lexer) getLookahead() {
	p := l.currentPosition.Bytes
	if !l.hasChunk || p >= l.total || p < l.winStart || p-l.winStart >= l.winLen {
		l.lookaheadSize = 1
		l.lookahead = 0
		return
	}
	off := p - l.winStart
	if l.win[off] < 0x80 {
		l.lookahead = int32(l.win[off])
		l.lookaheadSize = 1
		return
	}
	need := uint32(4)
	if rem := l.total - p; rem < need {
		need = rem
	}
	if l.winLen-off < need {
		l.ensureLookaheadBytes(p, need)
		if l.srcErr != nil {
			return
		}
		if !l.hasChunk || p < l.winStart || p-l.winStart >= l.winLen {
			l.lookaheadSize = 1
			l.lookahead = 0
			return
		}
		off = p - l.winStart
	}
	cp, sz := decodeUTF8(l.win[off:l.winLen])
	l.lookahead = cp
	if cp == DecodeError {
		l.lookaheadSize = 1
	} else {
		l.lookaheadSize = sz
	}
}

func (l *Lexer) setColumnData(v uint32) {
	l.columnValid = true
	l.columnValue = v
}

func (l *Lexer) incrementColumnData() {
	if l.columnValid {
		l.columnValue++
	}
}

func (l *Lexer) invalidateColumnData() {
	l.columnValid = false
	l.columnValue = 0
}

// gotoPosition mirrors ts_lexer_goto (lexer.c:145-200) for the single default
// included range [0, UINT32_MAX).
func (l *Lexer) gotoPosition(position text.Length) {
	if position.Bytes != l.currentPosition.Bytes {
		l.invalidateColumnData()
	}
	l.currentPosition = position
	// The default range always starts at byte 0 and ends at UINT32_MAX, so it
	// is found for every position; a position at or before byte 0 snaps to 0.
	if l.currentPosition.Bytes == 0 {
		l.currentPosition = text.Length{}
	}
	l.eofFlag = false
	if l.hasChunk && (l.currentPosition.Bytes < l.winStart ||
		l.currentPosition.Bytes >= l.winStart+l.winLen) {
		l.clearChunk()
	}
	l.lookaheadSize = 0
	l.lookahead = 0
}

// Reset mirrors ts_lexer_reset: no work when the byte position is unchanged.
func (l *Lexer) Reset(position text.Length) {
	if position.Bytes != l.currentPosition.Bytes {
		l.gotoPosition(position)
	}
}

// doAdvance mirrors ts_lexer__do_advance (lexer.c:207-257).
//
//nolint:nestif // ported M6 lexer advance: spike-verified logic kept identical for parity.
func (l *Lexer) doAdvance(skip bool) {
	if l.lookaheadSize != 0 {
		if l.lookahead == '\n' {
			l.currentPosition.Extent.Row++
			l.currentPosition.Extent.Column = 0
			l.setColumnData(0)
		} else {
			isBOM := l.currentPosition.Bytes == 0 && l.lookahead == ByteOrderMark
			if !isBOM {
				l.incrementColumnData()
			}
			l.currentPosition.Extent.Column += l.lookaheadSize
		}
		l.currentPosition.Bytes += l.lookaheadSize
	}
	if skip {
		l.tokenStartPosition = l.currentPosition
	}
	if l.currentPosition.Bytes < l.winStart ||
		l.currentPosition.Bytes >= l.winStart+l.winLen {
		l.getChunk()
	}
	l.getLookahead()
}

// Advance mirrors ts_lexer__advance (lexer.c:261-293): no-op at EOF (no
// chunk), ASCII fast path within the window, otherwise doAdvance.
func (l *Lexer) Advance(skip bool) {
	if !l.hasChunk {
		return
	}
	nextPosition := l.currentPosition.Bytes + 1
	winEnd := l.winStart + l.winLen
	if l.lookaheadSize == 1 &&
		l.lookahead != '\n' &&
		nextPosition >= l.winStart &&
		nextPosition < winEnd {
		nextByte := l.win[nextPosition-l.winStart]
		if nextByte < 0x80 {
			l.incrementColumnData()
			l.currentPosition.Bytes++
			l.currentPosition.Extent.Column++
			if skip {
				l.tokenStartPosition = l.currentPosition
			}
			l.lookahead = int32(nextByte)
			return
		}
	}
	l.doAdvance(skip)
}

// Start mirrors ts_lexer_start (lexer.c:430-445).
//
//nolint:nestif // ported M6 lexer start: spike-verified logic kept identical for parity.
func (l *Lexer) Start() {
	l.tokenStartPosition = l.currentPosition
	l.tokenEndPosition = text.LengthUndefined()
	l.resultSymbol = 0
	l.didGetColumn = false
	if !l.EOF() {
		if l.winLen == 0 {
			l.getChunk()
		}
		if l.lookaheadSize == 0 {
			l.getLookahead()
		}
		if l.currentPosition.Bytes == 0 {
			if l.lookahead == ByteOrderMark {
				l.Advance(true)
			}
			l.setColumnData(0)
		}
	}
}

// MarkEnd mirrors ts_lexer__mark_end (lexer.c:297-319) for one range.
func (l *Lexer) MarkEnd() {
	l.tokenEndPosition = l.currentPosition
}

// Finish mirrors ts_lexer_finish (lexer.c:447-472).
func (l *Lexer) Finish(lookaheadEndByte *uint32) {
	if l.tokenEndPosition.Undefined() {
		l.MarkEnd()
	}
	if l.tokenEndPosition.Bytes < l.tokenStartPosition.Bytes {
		l.tokenStartPosition = l.tokenEndPosition
	}
	cur := l.currentPosition.Bytes + 1
	if l.lookahead == DecodeError {
		cur += 4
	}
	if cur > *lookaheadEndByte {
		*lookaheadEndByte = cur
	}
}

// GetColumn mirrors ts_lexer__get_column (lexer.c:321-351).
func (l *Lexer) GetColumn() uint32 {
	l.didGetColumn = true
	if !l.columnValid {
		goalByte := l.currentPosition.Bytes
		startOfCol := text.Length{
			Bytes:  l.currentPosition.Bytes - l.currentPosition.Extent.Column,
			Extent: text.Point{Row: l.currentPosition.Extent.Row, Column: 0},
		}
		l.gotoPosition(startOfCol)
		l.setColumnData(0)
		l.getChunk()
		if !l.EOF() {
			l.getLookahead()
			for l.currentPosition.Bytes < goalByte && !l.EOF() && l.hasChunk {
				l.doAdvance(false)
				if l.EOF() {
					break
				}
			}
		}
	}
	return l.columnValue
}

// EOF mirrors ts_lexer__eof: current_included_range_index == count.
func (l *Lexer) EOF() bool { return l.eofFlag }

// Lookahead returns the current code point (0 at EOF, -1 on a decode error).
func (l *Lexer) Lookahead() int32 { return l.lookahead }

// LookaheadSize returns the byte size of the current lookahead (1 on decode
// error).
func (l *Lexer) LookaheadSize() uint32 { return l.lookaheadSize }

// ResultSymbol returns the accepted symbol set by the DFA.
func (l *Lexer) ResultSymbol() lang.Symbol { return l.resultSymbol }

// SetResultSymbol sets the accepted symbol (ts_parser__lex sets it directly
// in the error-at-EOF path).
func (l *Lexer) SetResultSymbol(s lang.Symbol) { l.resultSymbol = s }

// CurrentPosition returns the lexer's current Length.
func (l *Lexer) CurrentPosition() text.Length { return l.currentPosition }

// TokenStartPosition returns the token start Length.
func (l *Lexer) TokenStartPosition() text.Length { return l.tokenStartPosition }

// TokenEndPosition returns the token end Length.
func (l *Lexer) TokenEndPosition() text.Length { return l.tokenEndPosition }

// DidGetColumn reports whether get_column was called since Start.
func (l *Lexer) DidGetColumn() bool { return l.didGetColumn }
