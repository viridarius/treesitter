package parse

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/viridarius/treesitter/internal/text"
	"github.com/viridarius/treesitter/internal/tree"
)

func changedEdit(doc []byte, start, oldEnd int, insert string) (tree.InputEdit, []byte) {
	return makeEdit(doc, start, oldEnd, insert)
}

func rangeAt(sb, eb, sr, sc, er, ec uint32) tree.Range {
	return tree.Range{
		StartByte:  sb,
		EndByte:    eb,
		StartPoint: text.Point{Row: sr, Column: sc},
		EndPoint:   text.Point{Row: er, Column: ec},
	}
}

func assertRanges(t *testing.T, got, want []tree.Range) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("changed ranges = %#v, want %#v", got, want)
	}
}

// C oracle (lib/src/get_changed_ranges.c, v0.27.3) reports only structural
// differences: a leaf whose symbol and size are unchanged yields no range even
// when its bytes differ, and the trailing total-size difference is appended
// only when the root sizes differ.
func TestChangedRangesLeafOnlyEditsMatchC(t *testing.T) {
	l := loadGrammar(t)

	oldText := []byte("abc")
	oldTree := parseText(t, l, string(oldText))
	defer oldTree.Release()
	edit, newText := changedEdit(oldText, 1, 1, "X")
	if err := oldTree.Edit(edit); err != nil {
		t.Fatalf("Edit: %v", err)
	}
	newTree := parseText(t, l, string(newText))
	defer newTree.Release()
	ranges, err := oldTree.ChangedRanges(newTree)
	if err != nil {
		t.Fatalf("ChangedRanges: %v", err)
	}
	// C oracle: "abc" + insert X@1, old edited vs new parsed -> n=0.
	assertRanges(t, ranges, nil)

	// Unedited old tree of size 3 vs new tree of size 4: C reports the trailing
	// size difference [3..4].
	oldUnedited := parseText(t, l, string(oldText))
	defer oldUnedited.Release()
	ranges, err = oldUnedited.ChangedRanges(newTree)
	if err != nil {
		t.Fatalf("ChangedRanges unedited: %v", err)
	}
	assertRanges(t, ranges, []tree.Range{rangeAt(3, 4, 0, 3, 0, 4)})

	// Two in-place leaf replacements ("1"->"42", "2"->"99"): C oracle n=0.
	base := []byte("package p\nvar a = 1\nvar b = 2\n")
	e1, t1 := changedEdit(base, bytes.Index(base, []byte("= 1"))+2, bytes.Index(base, []byte("= 1"))+3, "42")
	e2, t2 := changedEdit(t1, bytes.Index(t1, []byte("= 2"))+2, bytes.Index(t1, []byte("= 2"))+3, "99")
	oldRep := parseText(t, l, string(base))
	defer oldRep.Release()
	if err := oldRep.EditAll(e1, e2); err != nil {
		t.Fatalf("EditAll: %v", err)
	}
	newRep := parseText(t, l, string(t2))
	defer newRep.Release()
	ranges, err = oldRep.ChangedRanges(newRep)
	if err != nil {
		t.Fatalf("ChangedRanges replacements: %v", err)
	}
	assertRanges(t, ranges, nil)

	// Same-length identifier rename: C oracle n=0.
	oldRen := parseText(t, l, "package p\nvar abc = 1\n")
	defer oldRen.Release()
	renEdit, renText := changedEdit([]byte("package p\nvar abc = 1\n"), 15, 16, "X")
	if err := oldRen.Edit(renEdit); err != nil {
		t.Fatalf("Edit rename: %v", err)
	}
	newRen := parseText(t, l, string(renText))
	defer newRen.Release()
	ranges, err = oldRen.ChangedRanges(newRen)
	if err != nil {
		t.Fatalf("ChangedRanges rename: %v", err)
	}
	assertRanges(t, ranges, nil)
}

func TestChangedRangesStructuralChangesMatchC(t *testing.T) {
	l := loadGrammar(t)
	cases := []struct {
		name    string
		oldText string
		start   int
		oldEnd  int
		insert  string
		want    []tree.Range
	}{
		{
			name:    "insert comment line",
			oldText: "package p\nvar a = 1\n",
			start:   10,
			oldEnd:  10,
			insert:  "// x\n",
			// C oracle: [10..14](1,0)-(1,4).
			want: []tree.Range{rangeAt(10, 14, 1, 0, 1, 4)},
		},
		{
			name:    "append statement",
			oldText: "package p\n",
			start:   10,
			oldEnd:  10,
			insert:  "var a = 1\n",
			// C oracle: [10..19](1,0)-(1,9).
			want: []tree.Range{rangeAt(10, 19, 1, 0, 1, 9)},
		},
		{
			name:    "nested insertion in function body",
			oldText: "package p\n\nfunc f() {\n\tx := 1\n}\n",
			start:   strings.Index("package p\n\nfunc f() {\n\tx := 1\n}\n", "\tx := 1\n") + len("\tx := 1\n"),
			oldEnd:  strings.Index("package p\n\nfunc f() {\n\tx := 1\n}\n", "\tx := 1\n") + len("\tx := 1\n"),
			insert:  "\ty := 2\n",
			// C oracle: [31..37](4,1)-(4,7) — the inserted statement without
			// leading tab padding or trailing newline.
			want: []tree.Range{rangeAt(31, 37, 4, 1, 4, 7)},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			oldBytes := []byte(tc.oldText)
			edit, newText := changedEdit(oldBytes, tc.start, tc.oldEnd, tc.insert)
			oldTree := parseText(t, l, tc.oldText)
			defer oldTree.Release()
			if err := oldTree.Edit(edit); err != nil {
				t.Fatalf("Edit: %v", err)
			}
			newTree := parseText(t, l, string(newText))
			defer newTree.Release()
			ranges, err := oldTree.ChangedRanges(newTree)
			if err != nil {
				t.Fatalf("ChangedRanges: %v", err)
			}
			assertRanges(t, ranges, tc.want)
		})
	}
}

// The ranges are reported in edited-old / new-document coordinates, not in
// pre-edit coordinates: an insertion before existing text shifts the reported
// span to the new offsets.
func TestChangedRangesUseEditedOldCoordinates(t *testing.T) {
	l := loadGrammar(t)
	oldText := []byte("package p\nvar a = 1\n")
	oldTree := parseText(t, l, string(oldText))
	defer oldTree.Release()
	edit, newText := changedEdit(oldText, 0, 0, "// x\n")
	if err := oldTree.Edit(edit); err != nil {
		t.Fatalf("Edit: %v", err)
	}
	newTree := parseText(t, l, string(newText))
	defer newTree.Release()
	ranges, err := oldTree.ChangedRanges(newTree)
	if err != nil {
		t.Fatalf("ChangedRanges: %v", err)
	}
	if len(ranges) == 0 {
		t.Fatal("prepended comment was not reported")
	}
	// C oracle: [0..5](0,0)-(1,0) — the comment plus its line break, in
	// new-document coordinates.
	assertRanges(t, ranges, []tree.Range{rangeAt(0, 5, 0, 0, 1, 0)})
}

func TestChangedRangesIdenticalAndSameTree(t *testing.T) {
	l := loadGrammar(t)
	a := parseText(t, l, "package p\nvar x = 1\n")
	b := parseText(t, l, "package p\nvar x = 1\n")
	defer a.Release()
	defer b.Release()
	ranges, err := a.ChangedRanges(b)
	if err != nil {
		t.Fatalf("ChangedRanges identical: %v", err)
	}
	if ranges != nil {
		t.Fatalf("identical trees changed ranges = %v, want nil", ranges)
	}
	ranges, err = a.ChangedRanges(a)
	if err != nil || ranges != nil {
		t.Fatalf("same tree = %v, %v; want nil, nil", ranges, err)
	}
}

func TestChangedRangesSyntaxAndErrors(t *testing.T) {
	l1 := loadGrammar(t)
	l2 := loadGrammar(t)
	ta := parseText(t, l1, "package a\n")
	tb := parseText(t, l1, "package b\n")
	defer ta.Release()
	defer tb.Release()
	ranges, err := ta.ChangedRanges(tb)
	if err != nil {
		t.Fatalf("ChangedRanges: %v", err)
	}
	for _, r := range ranges {
		if r.StartPoint.Row > r.EndPoint.Row ||
			(r.StartPoint.Row == r.EndPoint.Row && r.StartPoint.Column > r.EndPoint.Column) {
			t.Errorf("range %+v has end point before start point", r)
		}
	}
	tc := parseText(t, l2, "package a\n")
	defer tc.Release()
	if _, err := ta.ChangedRanges(tc); !errors.Is(err, tree.ErrLanguageMismatch) {
		t.Fatalf("foreign language tree = %v, want ErrLanguageMismatch", err)
	}
	var nilTree *tree.Tree
	if _, err := nilTree.ChangedRanges(ta); !errors.Is(err, tree.ErrNilTree) {
		t.Fatalf("nil receiver = %v, want ErrNilTree", err)
	}
	if _, err := ta.ChangedRanges(nil); !errors.Is(err, tree.ErrNilTree) {
		t.Fatalf("nil operand = %v, want ErrNilTree", err)
	}
}
