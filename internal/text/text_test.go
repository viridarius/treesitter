package text

import (
	"math"
	"testing"
)

func TestLengthSentinels(t *testing.T) {
	if got := LengthZero(); got != (Length{}) || got.Undefined() {
		t.Errorf("LengthZero() = %+v, want zero non-undefined", got)
	}
	u := LengthUndefined()
	want := Length{Bytes: 0, Extent: Point{Row: 0, Column: 1}}
	if u != want {
		t.Errorf("LengthUndefined() = %+v, want %+v", u, want)
	}
	if !u.Undefined() {
		t.Error("LengthUndefined().Undefined() = false, want true")
	}
	cases := []struct {
		l    Length
		want bool
	}{
		{Length{}, false},
		{Length{Bytes: 1, Extent: Point{Row: 0, Column: 1}}, false},
		{Length{Bytes: 0, Extent: Point{Row: 1, Column: 0}}, false},
		{Length{Bytes: 0, Extent: Point{Row: 0, Column: 3}}, true},
		{Length{Bytes: 0, Extent: Point{Row: 2, Column: 1}}, true},
		{Length{Bytes: 2, Extent: Point{Row: 0, Column: 1}}, false},
	}
	for _, c := range cases {
		if got := c.l.Undefined(); got != c.want {
			t.Errorf("%+v.Undefined() = %v, want %v", c.l, got, c.want)
		}
	}
}

func TestPointAddSub(t *testing.T) {
	addCases := []struct {
		a, b, want Point
	}{
		{Point{0, 0}, Point{0, 0}, Point{0, 0}},
		{Point{1, 5}, Point{0, 3}, Point{1, 8}},
		{Point{1, 5}, Point{2, 3}, Point{3, 3}}, // row-bearing b resets column to b's
		{Point{0, 7}, Point{1, 0}, Point{1, 0}},
	}
	for _, c := range addCases {
		if got := PointAdd(c.a, c.b); got != c.want {
			t.Errorf("PointAdd(%+v, %+v) = %+v, want %+v", c.a, c.b, got, c.want)
		}
	}
	subCases := []struct {
		a, b, want Point
	}{
		{Point{0, 0}, Point{0, 0}, Point{0, 0}},
		{Point{1, 8}, Point{0, 3}, Point{1, 8}}, // a later row keeps its column (C point_sub)
		{Point{3, 8}, Point{1, 2}, Point{2, 8}}, // later-row a keeps its column
		{Point{0, 2}, Point{0, 5}, Point{0, 0}}, // column clamps at zero
		{Point{1, 4}, Point{2, 0}, Point{0, 4}}, // earlier row: column comparison runs
		{Point{1, 1}, Point{2, 5}, Point{0, 0}},
	}
	for _, c := range subCases {
		if got := PointSub(c.a, c.b); got != c.want {
			t.Errorf("PointSub(%+v, %+v) = %+v, want %+v", c.a, c.b, got, c.want)
		}
	}
}

func TestLengthAddSub(t *testing.T) {
	addCases := []struct {
		a, b, want Length
	}{
		{LengthZero(), LengthZero(), LengthZero()},
		{Length{Bytes: 3, Extent: Point{0, 3}}, Length{Bytes: 5, Extent: Point{0, 5}}, Length{Bytes: 8, Extent: Point{0, 8}}},
		{Length{Bytes: 3, Extent: Point{0, 3}}, Length{Bytes: 5, Extent: Point{2, 4}}, Length{Bytes: 8, Extent: Point{2, 4}}},
		{Length{Bytes: 1, Extent: Point{1, 2}}, Length{Bytes: 2, Extent: Point{1, 0}}, Length{Bytes: 3, Extent: Point{2, 0}}},
		{LengthUndefined(), Length{Bytes: 2, Extent: Point{0, 2}}, Length{Bytes: 2, Extent: Point{0, 3}}},
	}
	for _, c := range addCases {
		if got := LengthAdd(c.a, c.b); got != c.want {
			t.Errorf("LengthAdd(%+v, %+v) = %+v, want %+v", c.a, c.b, got, c.want)
		}
	}

	subCases := []struct {
		a, b, want Length
	}{
		{Length{Bytes: 8, Extent: Point{0, 8}}, Length{Bytes: 3, Extent: Point{0, 3}}, Length{Bytes: 5, Extent: Point{0, 5}}},
		{Length{Bytes: 5, Extent: Point{2, 4}}, Length{Bytes: 2, Extent: Point{1, 1}}, Length{Bytes: 3, Extent: Point{1, 4}}},
		{Length{Bytes: 2, Extent: Point{0, 2}}, Length{Bytes: 5, Extent: Point{0, 5}}, LengthZero()},
		{LengthZero(), LengthUndefined(), LengthZero()},
	}
	for _, c := range subCases {
		if got := LengthSub(c.a, c.b); got != c.want {
			t.Errorf("LengthSub(%+v, %+v) = %+v, want %+v", c.a, c.b, got, c.want)
		}
	}
}

func TestLengthSubSat(t *testing.T) {
	a := Length{Bytes: 5, Extent: Point{0, 5}}
	b := Length{Bytes: 3, Extent: Point{0, 3}}
	if got := LengthSubSat(a, b); got != (Length{Bytes: 2, Extent: Point{0, 2}}) {
		t.Errorf("LengthSubSat(5,3) = %+v", got)
	}
	// Equal byte counts return the zero Length, not LengthSub (strict >).
	eq := Length{Bytes: 3, Extent: Point{1, 2}}
	if got := LengthSubSat(eq, Length{Bytes: 3, Extent: Point{0, 3}}); got != (Length{}) {
		t.Errorf("LengthSubSat(equal) = %+v, want zero", got)
	}
	if got := LengthSubSat(b, a); got != (Length{}) {
		t.Errorf("LengthSubSat(3,5) = %+v, want zero", got)
	}
}

func TestUint32CheckedArithmetic(t *testing.T) {
	addCases := []struct {
		a, b, want uint32
		ok         bool
	}{
		{0, 0, 0, true},
		{1, 2, 3, true},
		{math.MaxUint32, 0, math.MaxUint32, true},
		{math.MaxUint32 - 1, 1, math.MaxUint32, true},
		{math.MaxUint32, 1, 0, false},
		{math.MaxUint32 / 2, math.MaxUint32/2 + 2, 0, false},
	}
	for _, c := range addCases {
		got, ok := AddUint32(c.a, c.b)
		if got != c.want || ok != c.ok {
			t.Errorf("AddUint32(%d, %d) = %d, %v; want %d, %v", c.a, c.b, got, ok, c.want, c.ok)
		}
	}

	subCases := []struct {
		a, b, want uint32
		ok         bool
	}{
		{0, 0, 0, true},
		{5, 3, 2, true},
		{3, 5, 0, false},
		{0, 1, 0, false},
		{math.MaxUint32, math.MaxUint32, 0, true},
		{math.MaxUint32, 0, math.MaxUint32, true},
	}
	for _, c := range subCases {
		got, ok := SubUint32(c.a, c.b)
		if got != c.want || ok != c.ok {
			t.Errorf("SubUint32(%d, %d) = %d, %v; want %d, %v", c.a, c.b, got, ok, c.want, c.ok)
		}
	}

	satCases := []struct {
		a, b, want uint32
	}{
		{0, 0, 0},
		{5, 3, 2},
		{3, 5, 0},
		{math.MaxUint32, 1, math.MaxUint32 - 1},
	}
	for _, c := range satCases {
		if got := SatSubUint32(c.a, c.b); got != c.want {
			t.Errorf("SatSubUint32(%d, %d) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestLengthCheckedArithmetic(t *testing.T) {
	// Non-overflow results equal the wrapping helpers.
	okCases := []struct {
		a, b Length
	}{
		{LengthZero(), LengthZero()},
		{Length{Bytes: 3, Extent: Point{0, 3}}, Length{Bytes: 5, Extent: Point{0, 5}}},
		{Length{Bytes: 3, Extent: Point{0, 3}}, Length{Bytes: 5, Extent: Point{2, 4}}},
	}
	for _, c := range okCases {
		got, ok := LengthAddChecked(c.a, c.b)
		if !ok || got != LengthAdd(c.a, c.b) {
			t.Errorf("LengthAddChecked(%+v, %+v) = %+v, %v; want %+v, true", c.a, c.b, got, ok, LengthAdd(c.a, c.b))
		}
	}
	// Overflow in bytes.
	if got, ok := LengthAddChecked(Length{Bytes: math.MaxUint32, Extent: Point{0, 1}}, Length{Bytes: 1, Extent: Point{0, 1}}); ok || got != (Length{}) {
		t.Errorf("LengthAddChecked byte overflow = %+v, %v; want zero, false", got, ok)
	}
	// Overflow in row (b carries a row).
	if got, ok := LengthAddChecked(Length{Extent: Point{Row: math.MaxUint32}}, Length{Bytes: 1, Extent: Point{Row: 1, Column: 1}}); ok || got != (Length{}) {
		t.Errorf("LengthAddChecked row overflow = %+v, %v; want zero, false", got, ok)
	}
	// Overflow in column (same row).
	if got, ok := LengthAddChecked(Length{Extent: Point{Column: math.MaxUint32}}, Length{Bytes: 1, Extent: Point{Column: 1}}); ok || got != (Length{}) {
		t.Errorf("LengthAddChecked column overflow = %+v, %v; want zero, false", got, ok)
	}

	subCases := []struct {
		a, b Length
		want Length
		ok   bool
	}{
		{Length{Bytes: 8, Extent: Point{0, 8}}, Length{Bytes: 3, Extent: Point{0, 3}}, Length{Bytes: 5, Extent: Point{0, 5}}, true},
		{Length{Bytes: 5, Extent: Point{2, 4}}, Length{Bytes: 2, Extent: Point{1, 1}}, Length{Bytes: 3, Extent: Point{1, 4}}, true},
		{Length{Bytes: 2, Extent: Point{0, 2}}, Length{Bytes: 5, Extent: Point{0, 5}}, Length{}, false},
		{Length{Bytes: 5, Extent: Point{0, 2}}, Length{Bytes: 2, Extent: Point{0, 5}}, Length{}, false},
	}
	for _, c := range subCases {
		got, ok := LengthSubChecked(c.a, c.b)
		if got != c.want || ok != c.ok {
			t.Errorf("LengthSubChecked(%+v, %+v) = %+v, %v; want %+v, %v", c.a, c.b, got, ok, c.want, c.ok)
		}
	}
}
