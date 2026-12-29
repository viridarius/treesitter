// Package text defines the runtime's text coordinates and the span arithmetic
// shared by the lexer, tree, parser and query layers. It is a leaf package:
// it imports only the standard library and allocates nothing.
//
// The types mirror the C runtime v0.27.3 (length.h): Point is a TSPoint
// (zero-based row, byte column) and Length is a Length (byte count plus
// row/column extent). The wrapping add/sub rules are the C/M6 bit-for-bit
// semantics; the Checked helpers detect uint32 overflow where the public
// contract reports ErrRangeOverflow instead of wrapping silently.
package text

// Point is a position in a document: a zero-based row and a zero-based byte
// column within the row (C TSPoint).
type Point struct {
	Row    uint32
	Column uint32
}

// Length is a byte count plus a row/column extent (C Length, length.h).
type Length struct {
	Bytes  uint32
	Extent Point
}

// LengthZero returns the zero length (length_zero).
func LengthZero() Length { return Length{} }

// LengthUndefined returns the undefined-length sentinel LENGTH_UNDEFINED =
// {0, {0, 1}}, used for token ends that were never marked.
func LengthUndefined() Length {
	return Length{Bytes: 0, Extent: Point{Row: 0, Column: 1}}
}

// Undefined reports whether l is the undefined sentinel
// (length_is_undefined: bytes == 0 && column != 0).
func (l Length) Undefined() bool {
	return l.Bytes == 0 && l.Extent.Column != 0
}

// PointAdd mirrors point_add (length.h): a row-bearing b replaces a's row
// with the row sum and resets the column to b's column; a same-row b adds the
// columns. Arithmetic wraps like the C uint32 arithmetic.
func PointAdd(a, b Point) Point {
	if b.Row > 0 {
		return Point{Row: a.Row + b.Row, Column: b.Column}
	}
	return Point{Row: a.Row, Column: a.Column + b.Column}
}

// PointSub mirrors point_sub (length.h): a later-row a keeps a's column, a
// same-row subtraction subtracts columns and clamps at zero.
func PointSub(a, b Point) Point {
	if a.Row > b.Row {
		return Point{Row: a.Row - b.Row, Column: a.Column}
	}
	if a.Column >= b.Column {
		return Point{Row: 0, Column: a.Column - b.Column}
	}
	return Point{}
}

// LengthAdd mirrors length_add (length_add with point_add). It wraps on uint32
// overflow exactly like the C implementation; callers that must reject
// overflow use LengthAddChecked instead.
func LengthAdd(a, b Length) Length {
	return Length{Bytes: a.Bytes + b.Bytes, Extent: PointAdd(a.Extent, b.Extent)}
}

// LengthSub mirrors length_sub (length_sub with point_sub): byte and column
// underflow clamp at zero, identical to the C implementation.
func LengthSub(a, b Length) Length {
	return Length{Bytes: SatSubUint32(a.Bytes, b.Bytes), Extent: PointSub(a.Extent, b.Extent)}
}

// LengthSubSat mirrors length_saturating_sub (length.h): subtract only when
// a.Bytes is strictly greater than b.Bytes; otherwise return the zero Length.
func LengthSubSat(a, b Length) Length {
	if a.Bytes > b.Bytes {
		return LengthSub(a, b)
	}
	return LengthZero()
}

// AddUint32 returns a+b and reports whether the sum fits in uint32 (ok is
// false on overflow, with a zero sum).
func AddUint32(a, b uint32) (uint32, bool) {
	s := a + b
	if s < a {
		return 0, false
	}
	return s, true
}

// SubUint32 returns a-b and reports whether the subtraction is representable
// (ok is false when a < b, with a zero difference).
func SubUint32(a, b uint32) (uint32, bool) {
	if a < b {
		return 0, false
	}
	return a - b, true
}

// SatSubUint32 returns a-b, or 0 when a < b.
func SatSubUint32(a, b uint32) uint32 {
	if a < b {
		return 0
	}
	return a - b
}

// LengthAddChecked is LengthAdd with uint32 overflow detection: ok is false
// when the byte count, row or column sum would wrap, and the result is then
// the zero Length. On success the result equals LengthAdd(a, b).
func LengthAddChecked(a, b Length) (Length, bool) {
	bytes, ok := AddUint32(a.Bytes, b.Bytes)
	if !ok {
		return Length{}, false
	}
	if b.Extent.Row > 0 {
		row, ok := AddUint32(a.Extent.Row, b.Extent.Row)
		if !ok {
			return Length{}, false
		}
		return Length{Bytes: bytes, Extent: Point{Row: row, Column: b.Extent.Column}}, true
	}
	col, ok := AddUint32(a.Extent.Column, b.Extent.Column)
	if !ok {
		return Length{}, false
	}
	return Length{Bytes: bytes, Extent: Point{Row: a.Extent.Row, Column: col}}, true
}

// LengthSubChecked is LengthSub with underflow detection: ok is false when
// either the byte count or the column would underflow (the same conditions
// under which LengthSub clamps), and the result is then the zero Length. Row
// subtraction is only reached when a.Row > b.Row and cannot underflow.
func LengthSubChecked(a, b Length) (Length, bool) {
	bytes, ok := SubUint32(a.Bytes, b.Bytes)
	if !ok {
		return Length{}, false
	}
	if a.Extent.Row > b.Extent.Row {
		return Length{Bytes: bytes, Extent: Point{Row: a.Extent.Row - b.Extent.Row, Column: a.Extent.Column}}, true
	}
	col, ok := SubUint32(a.Extent.Column, b.Extent.Column)
	if !ok {
		return Length{}, false
	}
	return Length{Bytes: bytes, Extent: Point{Row: 0, Column: col}}, true
}
