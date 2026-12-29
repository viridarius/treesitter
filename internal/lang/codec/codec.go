// Package codec implements the versioned grammar artifact envelope and the
// compact binary table codec used by the treesitter runtime.
//
// # Envelope v1
//
// A grammar artifact is one binary envelope. All integers are little-endian;
// the preamble is version-independent so an artifact written in a future
// format version can be recognized and classified before its layout is
// understood:
//
//	offset  size  field
//	0       4     magic            ASCII "TSGR"
//	4       4     FormatVersion    uint32 (1)
//	8       8     TotalSize        uint64, length of the whole artifact in bytes
//	16      4     ABIVersion       uint32, grammar ABI the tables implement
//	20      2     UpstreamSHALen   uint16
//	22      n     UpstreamSHA      UTF-8 provenance bytes (n = UpstreamSHALen)
//	+       2     GeneratorLen     uint16
//	+       m     GeneratorVersion UTF-8 generator/runtime version bytes
//	+       32    Digest           SHA-256 of the uncompressed table payload
//	+       4     PayloadLen       uint32, length of the compressed payload
//	+       k     Payload          gzip stream of the table payload (k = PayloadLen)
//
// TotalSize must equal the input length, so trailing bytes are rejected. The
// gzip stream is written deterministically (zero ModTime, empty Name/Comment,
// OS 255) so Encode is byte-identical across runs and platforms.
//
// # Table payload
//
// The uncompressed payload is the compact table blob: magic "TSLG", a blob
// version, the decoded Language tables in declaration order (uvarints, zigzag
// for signed values), and a trailing CRC-32/IEEE of everything before it
// (big-endian). The envelope Digest covers the whole blob including its CRC.
//
// # Error classes and validation order
//
// Decode validates in this order and reports the first failing class:
//
//  1. framing, magic, size limits, truncation, trailing bytes, digest
//     mismatch, or any table validation failure -> KindMalformed;
//  2. a well-formed envelope whose format version is not FormatVersion ->
//     KindFormat (Expected = FormatVersion, Actual = header value);
//  3. a well-formed v1 envelope whose header ABI is outside [MinABI, MaxABI]
//     -> KindABI (Min, Max, Actual);
//  4. header and payload ABI disagreement, or any malformed table -> KindMalformed.
//
// The format-version check runs before the v1 header is parsed because an
// artifact of another format version uses a different layout; only the
// version-independent preamble (magic and TotalSize) is validated first. For a
// v1 artifact the envelope is considered well-formed only after its digest is
// verified, so ABI errors are reported for intact envelopes only.
//
// Every length and count is validated against the remaining payload and the
// explicit caps below before any allocation, and every cross-table reference
// is validated after decoding. Decode copies everything into new tables and
// never references the input slice.
package codec

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"time"

	"github.com/viridarius/treesitter/internal/lang"
)

// errPrefix is the common prefix of codec error messages.
const errPrefix = "grammar codec"

const (
	magic = "TSGR"

	// preambleSize is the version-independent envelope preamble:
	// magic (4) + FormatVersion (4) + TotalSize (8).
	preambleSize = 16

	// FormatVersion is the artifact format version Encode writes and the only
	// version Decode reads.
	FormatVersion uint32 = 1

	// MinABI and MaxABI bound the grammar ABI versions the runtime implements.
	// S2 implements ABI 15 only (the pinned Go grammar); S4b widens MinABI to
	// 14 for the Python and TypeScript grammars.
	MinABI uint32 = 15

	// MaxABI is the highest grammar ABI version the runtime and envelope accept.
	MaxABI uint32 = 15

	// GeneratorVersion is the default generator/runtime version recorded by
	// cmd/treesitter-grammar when -generator-version is not given.
	GeneratorVersion = "1.0.0"

	// MaxArtifactSize caps the whole compressed envelope.
	MaxArtifactSize = 64 << 20

	// MaxPayloadSize caps the uncompressed table payload after gzip decoding.
	MaxPayloadSize = 64 << 20

	// MaxDecodedBytes caps the total memory charged to decoded table slices and
	// strings (conservative element-size estimates), so a crafted artifact stays
	// proportional to its validated, bounded content.
	MaxDecodedBytes = 128 << 20

	// MaxActionSlots caps the parse-actions slot array, which is indexed by slot
	// numbers that empty entries can skip over at one byte per entry.
	MaxActionSlots = 1 << 20

	// MaxMetadataString caps the provenance strings in the envelope header.
	MaxMetadataString = 256
)

// Provenance records where a grammar artifact came from. UpstreamSHA is the
// upstream grammar commit (or other pin identifier); GeneratorVersion is the
// grammar generator version that produced the artifact.
type Provenance struct {
	UpstreamSHA      string
	GeneratorVersion string
}

// ErrorKind classifies a codec error for the public facade:
// KindMalformed maps to ErrInvalidGrammar, KindFormat to
// ErrUnsupportedGrammarFormat, and KindABI to ErrUnsupportedGrammarABI.
type ErrorKind uint8

const (
	// KindMalformed reports a malformed artifact: framing, digest, size or cap
	// violation, truncation, trailing bytes, or table validation failure.
	KindMalformed ErrorKind = iota

	// KindFormat reports a well-formed envelope written in a format version
	// this runtime does not read.
	KindFormat

	// KindABI reports a well-formed artifact whose grammar ABI is outside the
	// supported range.
	KindABI
)

// Error is the typed error returned by Encode and Decode. Kind classifies it;
// Expected, Actual, Min and Max carry the format/ABI details; Msg describes a
// malformed artifact; Err wraps an underlying cause when one exists.
type Error struct {
	Kind     ErrorKind
	Expected uint32
	Actual   uint32
	Min      uint32
	Max      uint32
	Msg      string
	Err      error
}

// Error implements the error interface.
func (e *Error) Error() string {
	switch e.Kind {
	case KindFormat:
		return fmt.Sprintf("%s: unsupported artifact format version %d (expected %d): regenerate the artifact with a matching grammar compiler or upgrade the grammar module and runtime together",
			errPrefix, e.Actual, e.Expected)
	case KindABI:
		return fmt.Sprintf("%s: artifact ABI %d is outside the supported range [%d, %d]: use a grammar artifact built for a supported ABI or upgrade the runtime",
			errPrefix, e.Actual, e.Min, e.Max)
	case KindMalformed:
		if e.Err != nil {
			return fmt.Sprintf("%s: malformed artifact: %s: %v", errPrefix, e.Msg, e.Err)
		}
		if e.Msg != "" {
			return errPrefix + ": malformed artifact: " + e.Msg
		}
		return errPrefix + ": malformed artifact"
	default:
		return errPrefix + ": error"
	}
}

// Unwrap returns the wrapped cause, if any.
func (e *Error) Unwrap() error { return e.Err }

func malformed(format string, args ...any) *Error {
	return &Error{Kind: KindMalformed, Msg: fmt.Sprintf(format, args...)}
}

func malformedWrap(err error, msg string) *Error {
	return &Error{Kind: KindMalformed, Msg: msg, Err: err}
}

func checkABI(abi uint32) error {
	if abi < MinABI || abi > MaxABI {
		return &Error{Kind: KindABI, Min: MinABI, Max: MaxABI, Actual: abi}
	}
	return nil
}

// Encode validates l and p, serializes the compact tables, and wraps them in a
// v1 envelope. The output is deterministic: the same language and provenance
// always produce byte-identical artifacts.
func Encode(l *lang.Language, p Provenance) ([]byte, error) {
	if l == nil {
		return nil, malformed("encode: nil language")
	}
	if err := checkABI(l.ABIVersion); err != nil {
		return nil, err
	}
	if len(p.UpstreamSHA) > MaxMetadataString {
		return nil, malformed("upstream SHA length %d exceeds limit %d", len(p.UpstreamSHA), MaxMetadataString)
	}
	if len(p.GeneratorVersion) > MaxMetadataString {
		return nil, malformed("generator version length %d exceeds limit %d", len(p.GeneratorVersion), MaxMetadataString)
	}
	if err := validate(l); err != nil {
		return nil, err
	}
	raw := marshalTables(l)
	payload, err := gzipPayload(raw)
	if err != nil {
		return nil, malformedWrap(err, "encode: gzip payload")
	}
	headerSize := preambleSize + 4 + 2 + len(p.UpstreamSHA) + 2 + len(p.GeneratorVersion) + sha256.Size + 4
	total := headerSize + len(payload)
	if total > MaxArtifactSize {
		return nil, malformed("artifact size %d exceeds limit %d", total, MaxArtifactSize)
	}
	digest := sha256.Sum256(raw)
	out := make([]byte, 0, total)
	out = append(out, magic...)
	out = binary.LittleEndian.AppendUint32(out, FormatVersion)
	out = binary.LittleEndian.AppendUint64(out, uint64(total))
	out = binary.LittleEndian.AppendUint32(out, l.ABIVersion)
	out = appendMetadataString(out, p.UpstreamSHA)
	out = appendMetadataString(out, p.GeneratorVersion)
	out = append(out, digest[:]...)
	//nolint:gosec // len(payload) <= total <= MaxArtifactSize, so it fits uint32.
	out = binary.LittleEndian.AppendUint32(out, uint32(len(payload)))
	out = append(out, payload...)
	return out, nil
}

func appendMetadataString(out []byte, s string) []byte {
	//nolint:gosec // callers bound len(s) to MaxMetadataString, which fits uint16.
	out = binary.LittleEndian.AppendUint16(out, uint16(len(s)))
	return append(out, s...)
}

// header is the parsed v1 envelope header.
type header struct {
	abi          uint32
	digest       [sha256.Size]byte
	payloadLen   uint32
	payloadStart int
}

// Decode validates and decodes a grammar artifact into an immutable Language.
// The returned Language never references data. See the package documentation
// for the envelope layout, validation order and error classes.
func Decode(data []byte) (*lang.Language, error) {
	if len(data) > MaxArtifactSize {
		return nil, malformed("artifact size %d exceeds limit %d", len(data), MaxArtifactSize)
	}
	if len(data) < preambleSize {
		return nil, malformed("artifact truncated: %d bytes, need at least %d", len(data), preambleSize)
	}
	if string(data[:4]) != magic {
		return nil, malformed("bad artifact magic %q", data[:4])
	}
	version := binary.LittleEndian.Uint32(data[4:8])
	total := binary.LittleEndian.Uint64(data[8:16])
	if total != uint64(len(data)) {
		return nil, malformed("artifact total size %d does not match input length %d", total, len(data))
	}
	if version != FormatVersion {
		return nil, &Error{Kind: KindFormat, Expected: FormatVersion, Actual: version}
	}
	h, err := parseHeaderV1(data)
	if err != nil {
		return nil, err
	}
	payload := data[h.payloadStart : h.payloadStart+int(h.payloadLen)]
	raw, err := decompressPayload(payload)
	if err != nil {
		return nil, err
	}
	if digest := sha256.Sum256(raw); digest != h.digest {
		return nil, malformed("artifact content digest mismatch")
	}
	if err := checkABI(h.abi); err != nil {
		return nil, err
	}
	l, err := unmarshalTables(raw)
	if err != nil {
		return nil, err
	}
	if l.ABIVersion != h.abi {
		return nil, malformed("header ABI %d disagrees with payload ABI %d", h.abi, l.ABIVersion)
	}
	return l, nil
}

func parseHeaderV1(data []byte) (*header, error) {
	h := &header{}
	pos := preambleSize
	if len(data) < pos+4 {
		return nil, malformed("artifact truncated in v1 header")
	}
	h.abi = binary.LittleEndian.Uint32(data[pos : pos+4])
	pos += 4
	// The provenance strings are validated for framing and caps; the S2 API
	// exposes only the decoded Language, so their values are not retained.
	var err error
	if pos, err = skipMetadataString(data, pos, "upstream SHA"); err != nil {
		return nil, err
	}
	if pos, err = skipMetadataString(data, pos, "generator version"); err != nil {
		return nil, err
	}
	if len(data) < pos+sha256.Size+4 {
		return nil, malformed("artifact truncated in v1 header")
	}
	copy(h.digest[:], data[pos:pos+sha256.Size])
	pos += sha256.Size
	h.payloadLen = binary.LittleEndian.Uint32(data[pos : pos+4])
	pos += 4
	h.payloadStart = pos
	//nolint:gosec // pos <= len(data) after the truncation checks above, so the difference is non-negative.
	if uint64(h.payloadLen) != uint64(len(data)-pos) {
		return nil, malformed("payload length %d does not match remaining %d bytes", h.payloadLen, len(data)-pos)
	}
	return h, nil
}

func skipMetadataString(data []byte, pos int, what string) (int, error) {
	if len(data) < pos+2 {
		return 0, malformed("artifact truncated in %s header", what)
	}
	n := int(binary.LittleEndian.Uint16(data[pos : pos+2]))
	pos += 2
	if n > MaxMetadataString {
		return 0, malformed("%s length %d exceeds limit %d", what, n, MaxMetadataString)
	}
	if len(data) < pos+n {
		return 0, malformed("artifact truncated in %s header", what)
	}
	return pos + n, nil
}

func decompressPayload(payload []byte) ([]byte, error) {
	if len(payload) == 0 {
		return nil, malformed("empty artifact payload")
	}
	br := bytes.NewReader(payload)
	zr, err := gzip.NewReader(br)
	if err != nil {
		return nil, malformedWrap(err, "gzip header")
	}
	zr.Multistream(false)
	raw, rerr := readAllLimit(zr, MaxPayloadSize)
	cerr := zr.Close()
	if rerr != nil {
		return nil, malformedWrap(rerr, "gzip payload")
	}
	if cerr != nil {
		return nil, malformedWrap(cerr, "gzip payload close")
	}
	if br.Len() != 0 {
		return nil, malformed("payload has %d trailing bytes after the gzip stream", br.Len())
	}
	return raw, nil
}

func readAllLimit(r io.Reader, limit int) ([]byte, error) {
	out, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(out) > limit {
		return nil, fmt.Errorf("payload exceeds %d bytes", limit)
	}
	return out, nil
}

// gzipPayload compresses raw deterministically: zero ModTime, empty Name and
// Comment, OS 255.
func gzipPayload(raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	w, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	if err != nil {
		return nil, err
	}
	w.ModTime = time.Time{}
	w.Name = ""
	w.Comment = ""
	w.Extra = nil
	w.OS = 255
	if _, err := w.Write(raw); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
