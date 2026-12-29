package parse

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/parity"
	"github.com/viridarius/treesitter/internal/text"
	"github.com/viridarius/treesitter/internal/tree"
)

func ck(t *testing.T, ok bool, f string, a ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(f, a...)
	}
}

func m6Parse(t *testing.T, p *Parser, src string) *tree.Tree {
	t.Helper()
	tr, err := p.Parse(context.Background(), bytesSource(src), nil)
	ck(t, err == nil, "Parse: %v", err)
	return tr
}

func m6Fresh(t *testing.T, l *lang.Language, src string) *tree.Tree {
	return m6Parse(t, New(l, nil), src)
}

func m6OwnersEq(a *tree.Arena, wantT, wantA uint32) bool {
	tl, ac := a.Owners()
	return tl == wantT && ac == wantA
}

func m6Idle(p *Parser) []*tree.Arena { return p.rec.Idle() }

func m6SHA(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func m6TableSHA(t *testing.T, tr *tree.Tree, caseID string) (string, int) {
	t.Helper()
	h := sha256.New()
	enc := json.NewEncoder(h)
	enc.SetEscapeHTML(false)
	n, err := parity.WalkNodeTable(tr, caseID, func(row parity.NodeTableRow) error { return enc.Encode(&row) })
	ck(t, err == nil, "WalkNodeTable: %v", err)
	return hex.EncodeToString(h.Sum(nil)), n
}

func m6SameFresh(t *testing.T, l *lang.Language, tr *tree.Tree, src string) {
	t.Helper()
	full := m6Fresh(t, l, src)
	defer full.Release()
	ck(t, tr.Sexp() == full.Sexp() && tr.Digest() == full.Digest(), "tree differs from fresh parse")
}

func TestM6AlternatingArenaReuse(t *testing.T) {
	l := loadGrammar(t)
	p := New(l, nil)
	tA := m6Parse(t, p, "package p\nfunc f() { x := 1 }\n")
	aA := tA.Arena()
	tB := m6Parse(t, p, "package q\nvar y = 2\n")
	ck(t, tB.Arena() != aA, "tree B reused arena A while tree A is live")
	aB, cpB := tB.Arena(), tB.Copy()
	bodyB, digB := tB.Sexp(), tB.Digest()
	tA.Release()
	tC := m6Parse(t, p, "package r\nconst z = 3\n")
	ck(t, tC.Arena() == aA && aA.Gen() == 2 && aB.Gen() == 1, "arena A not reused/reset: %p/%p gen %d/%d", tC.Arena(), aA, aA.Gen(), aB.Gen())
	ck(t, tB.Sexp() == bodyB && tB.Digest() == digB && cpB.Sexp() == bodyB && cpB.Digest() == digB, "tree B/copy changed on arena A reuse")
	d := p.DiagStats()
	ck(t, d.ArenasFresh == 2 && d.ArenasReused == 1 && d.Resets == 1, "diag fresh=%d reused=%d resets=%d", d.ArenasFresh, d.ArenasReused, d.Resets)
	m6SameFresh(t, l, tC, "package r\nconst z = 3\n")
	tB.Release()
	cpB.Release()
	tC.Release()
}

func TestM6Leases(t *testing.T) {
	l := loadGrammar(t)
	p := New(l, nil)
	t1 := m6Parse(t, p, "package p\nvar x = 1\n")
	a, want1 := t1.Arena(), t1.Sexp()
	cp := t1.Copy()
	tl, _ := a.Owners()
	ck(t, tl == 2, "leases after Copy = %d", tl)
	t1.Release()
	tl, _ = a.Owners()
	ck(t, tl == 1 && len(m6Idle(p)) == 0 && a.Gen() == 1, "leased arena cached/reset (leases %d)", tl)
	t2 := m6Parse(t, p, "package p\nvar y = 2\n")
	ck(t, t2.Arena() != a && cp.Sexp() == want1, "parser reused leased arena or copy broken")
	b := t2.Arena()
	t2.Release()
	idle := m6Idle(p)
	ck(t, len(idle) == 1 && idle[0] == b, "t2 release cache wrong")
	t2.Release()
	tl, _ = a.Owners()
	ck(t, tl == 1, "double Release changed leases: %d", tl)
	cp.Release()
	cp.Release()
	tl, _ = a.Owners()
	ck(t, tl == 0 && len(m6Idle(p)) == 2, "copy release leases=%d idle=%d", tl, len(m6Idle(p)))
	// error path cannot recycle an arena still leased by a tree
	pE := New(l, nil)
	old := m6Parse(t, pE, "package p\nvar z = 1\n")
	oldSexp, aa := old.Sexp(), old.Arena()
	lim := Limits{MaxWorkOps: 5, MaxNodes: 1 << 20}
	tr, err := New(l, &lim).Parse(context.Background(), bytesSource("package p\nvar z = 12\n"), old)
	ck(t, tr == nil && err != nil, "expected incremental cap error")
	tl, ac := aa.Owners()
	ck(t, tl == 1 && ac == 0 && len(m6Idle(pE)) == 0 && old.Sexp() == oldSexp, "incremental error recycled/corrupted arena")
	old.Release()
	tl, _ = aa.Owners()
	idle = m6Idle(pE)
	ck(t, tl == 0 && len(idle) == 1 && idle[0] == aa, "old release did not return arena")
	// bounded idle cache: the 3rd fully-unowned arena is evicted, chunks dropped
	p2 := New(l, nil)
	x1, x2, x3 := m6Parse(t, p2, "package a\n"), m6Parse(t, p2, "package b\n"), m6Parse(t, p2, "package c\n")
	ax1, ax2, ax3 := x1.Arena(), x2.Arena(), x3.Arena()
	ck(t, ax1 != ax2 && ax2 != ax3 && ax1 != ax3, "expected three distinct arenas")
	x1.Release()
	x2.Release()
	x3.Release()
	d := p2.DiagStats()
	ck(t, d.Evictions == 1 && d.CacheReturns == 2 && len(m6Idle(p2)) == 2, "eviction evict=%d returns=%d idle=%d", d.Evictions, d.CacheReturns, len(m6Idle(p2)))
	r1, s1, l1 := ax1.ChunkCounts()
	r2, s2, l2 := ax2.ChunkCounts()
	r3, s3, l3 := ax3.ChunkCounts()
	ck(t, r1 > 0 && s1 > 0 && r2 > 0 && r3 == 0 && s3 == 0 && l3 == 0, "eviction chunk retention/drop wrong: %d/%d/%d %d/%d/%d %d/%d/%d", r1, s1, l1, r2, s2, l2, r3, s3, l3)
	x4 := m6Parse(t, p2, "package d\n")
	ck(t, x4.Arena() == ax2 && x4.Arena().Gen() == 2, "idle arena not reused/reset after eviction")
	x4.Release()
}

func TestM6COWAndAliasingSnapshots(t *testing.T) {
	l := loadGrammar(t)
	// old-snapshot immutability + COW across Copy/Edit/incremental
	src := []byte("package p\nfunc f() int { return 1 }\n")
	base := m6Parse(t, New(l, nil), string(src))
	dig, cp := base.Digest(), base.Copy()
	edit, newText := makeEdit(src, len(src), len(src), "\n// tail\n")
	if err := cp.Edit(edit); err != nil {
		t.Fatalf("Edit: %v", err)
	}
	cpDig := cp.Digest()
	inc, err := New(l, nil).Parse(context.Background(), bytesSource(newText), cp)
	ck(t, err == nil, "incremental: %v", err)
	ck(t, base.Digest() == dig && cp.Digest() == cpDig, "old snapshot changed by Copy/Edit/incremental")
	full := m6Fresh(t, l, string(newText))
	ck(t, inc.Sexp() == full.Sexp(), "incremental sexp != full sexp")
	compareFullNodeRows(t, inc, full)
	inc.Release()
	full.Release()
	cp.Release()
	base.Release()
}

// --- forced-generation incremental parity -----------------------------------

type m6Step struct {
	startByte, oldEndByte, newEndByte                              uint32
	startRow, startCol, oldEndRow, oldEndCol, newEndRow, newEndCol uint32
	inserted                                                       string
	textSHA, sexpSHA, tableSHA                                     string
	nodes                                                          int
}

var m6Inc06Steps = []m6Step{
	{0, 0, 48, 0, 0, 0, 0, 5, 0, "package main\n\nfunc main() {\n\tprintln(\"hello\")\n}\n", "220455f9b5ce2dd79e65ded1f3285184fadcacb0e912ccb896bf910af864459d", "004630a23e914f750f3b2704720e51f8555fa24114bdd745b1adefede3c2a350", "454c48e4100ba5d966af29b0b9c75bfcdbfcea4a5a0930682eb3411d9cb0eba0", 24},
	{48, 48, 57, 5, 0, 5, 0, 7, 0, "\n// done\n", "d5d6885d8ec62b96cce45795e14a78f18a45a57f6e297fd7ba713fd78fd3238a", "5d0958e81248dec0e434716d9465a551f75199c8571931c1aa9bf92f2300dbc4", "73f106c0a3cf676e782b57a98322b581b295f26851b851e90b487082f834081b", 25},
	{0, 57, 66, 0, 0, 7, 0, 7, 0, "package main\n\nconst answer = 42\n\nfunc main() {\n\tprintln(answer)\n}\n", "42d0fc8f6e4a940a356166001fd6e15c017c44ba7825b8a91b5600e38e038be5", "d45fd1c6b19f737bb0053a9ba97a3fb394ce5e320988d989f5d268655a827b8c", "1b4a8596faf5675c32e6ca8f61147c17f80be1512fc7abfbfb500d11f3aec1ba", 28},
	{0, 66, 0, 0, 0, 7, 0, 0, 0, "", "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", "ab7679278e9f4248530c30cb2c0778d19d550428406f7a2d378a38c252402463", "a62b3dd79a3de8fbe5c0985314cc3ccdfbb0a0cd096bd703c6015420b39269c0", 1},
	{0, 0, 10, 0, 0, 0, 0, 1, 0, "package e\n", "dabb85650cccf55fe75ec3fa3668614bf32ed73ed64e890530c47bb02eb5e72c", "882657b9fe06e7279e9478981c7f1624607fe34287721f1c3d2cfc4f5bf71386", "01562e2cf1658a7fcc1f57555d04cc92f0175b2e5b292b43b4f8c334f92e5bcc", 4},
}

func m6ReleaseOrderCase(t *testing.T, l *lang.Language, incFirst bool) {
	t.Helper()
	pA, pB := New(l, nil), New(l, nil)
	src := []byte("package p\nvar x = 1\n")
	oldT := m6Parse(t, pA, string(src))
	cp := oldT.Copy()
	edit, newText := makeEdit(src, len(src), len(src), "\nvar y = 2\n")
	if err := cp.Edit(edit); err != nil {
		t.Fatalf("Edit: %v", err)
	}
	inc, err := pB.ParseWithStats(context.Background(), bytesSource(newText), cp, &ParseStats{})
	ck(t, err == nil && inc.Arena() == oldT.Arena() && cp.Arena() == oldT.Arena(), "incremental/copy escaped old arena: %v", err)
	a, lastP, otherP := oldT.Arena(), pB, pA
	if incFirst {
		inc.Release()
		cp.Release()
		oldT.Release()
		lastP, otherP = pA, pB
	} else {
		oldT.Release()
		cp.Release()
		inc.Release()
	}
	ck(t, len(m6Idle(lastP)) == 1 && m6Idle(lastP)[0] == a && len(m6Idle(otherP)) == 0, "per-Tree recycler destination lost (incFirst=%v)", incFirst)
	re := m6Parse(t, lastP, "package q\n")
	ck(t, re.Arena() == a && re.Arena().Gen() == 2, "recycler recipient did not reuse/reset arena")
	re.Release()
}

//nolint:gocognit // ported M6 incremental generation parity test.
func TestM6ForcedGenerationIncrementalParity(t *testing.T) {
	l := loadGrammar(t)
	p1, p2 := New(l, nil), New(l, nil)
	textBytes := []byte{}
	cur := m6Parse(t, p1, "")
	aA := cur.Arena()
	side := m6Parse(t, p1, "package side\nvar v = 1\n")
	ck(t, side.Arena() != aA, "side tree shares incremental arena")
	sideSexp, sideDig := side.Sexp(), side.Digest()
	oldSexpSHA, oldTableSHA, oldCase := m6Inc06Steps[3].sexpSHA, m6Inc06Steps[3].tableSHA, "inc/go-06#4"
	for k, st := range m6Inc06Steps {
		caseID := "inc/go-06#" + string(rune('1'+k))
		oldDig := cur.Digest()
		gotSexp := m6SHA([]byte(cur.Sexp()))
		gotTable, rows := m6TableSHA(t, cur, oldCase)
		ck(t, gotSexp == oldSexpSHA && gotTable == oldTableSHA, "step %d old oracle mismatch sexp=%s rows=%d", k+1, gotSexp, rows)
		cp := cur.Copy()
		if err := cp.Edit(tree.InputEdit{
			StartByte: st.startByte, OldEndByte: st.oldEndByte, NewEndByte: st.newEndByte,
			StartPoint:  text.Point{Row: st.startRow, Column: st.startCol},
			OldEndPoint: text.Point{Row: st.oldEndRow, Column: st.oldEndCol},
			NewEndPoint: text.Point{Row: st.newEndRow, Column: st.newEndCol},
		}); err != nil {
			t.Fatalf("step %d Edit: %v", k+1, err)
		}
		newText := make([]byte, 0, len(textBytes)-int(st.oldEndByte-st.startByte)+len(st.inserted))
		newText = append(append(append(newText, textBytes[:st.startByte]...), st.inserted...), textBytes[st.oldEndByte:]...)
		ck(t, m6SHA(newText) == st.textSHA && cur.Digest() == oldDig, "step %d text sha or old snapshot change", k+1)
		cpDig := cp.Digest()
		incP := p2
		if k%2 == 1 {
			incP = p1
		}
		var istats ParseStats
		inc, err := incP.ParseWithStats(context.Background(), bytesSource(newText), cp, &istats)
		ck(t, err == nil && cp.Digest() == cpDig && cur.Digest() == oldDig, "step %d incremental: %v / snapshot change", k+1, err)
		incTable, incRows := m6TableSHA(t, inc, caseID)
		ck(t, m6SHA([]byte(inc.Sexp())) == st.sexpSHA && incTable == st.tableSHA && incRows == st.nodes, "step %d inc oracle mismatch", k+1)
		full := m6Fresh(t, l, string(newText))
		fullTable, fullRows := m6TableSHA(t, full, caseID)
		ck(t, m6SHA([]byte(full.Sexp())) == st.sexpSHA && fullTable == st.tableSHA && fullRows == st.nodes, "step %d full oracle mismatch", k+1)
		full2 := m6Fresh(t, l, string(newText))
		ck(t, full2.Digest() == full.Digest(), "step %d fresh digest not deterministic", k+1)
		full2.Release()
		full.Release()
		if k%2 == 0 {
			cur.Release()
			cp.Release()
		} else {
			cp.Release()
			cur.Release()
		}
		tl, ac := aA.Owners()
		ck(t, tl == 1 && ac == 0, "step %d leases=%d active=%d want 1/0", k+1, tl, ac)
		cur, textBytes = inc, newText
		oldSexpSHA, oldTableSHA, oldCase = st.sexpSHA, st.tableSHA, caseID
	}
	ck(t, m6SHA(textBytes) == m6Inc06Steps[4].textSHA && side.Sexp() == sideSexp && side.Digest() == sideDig, "final text/side tree mismatch")
	side.Release()
	cur.Release()
	tl, _ := aA.Owners()
	idleP2 := m6Idle(p2)
	ck(t, tl == 0 && len(idleP2) == 1 && idleP2[0] == aA, "final arena not in last releaser recycler")
	reused := m6Parse(t, p2, "package after\nvar w = 4\n")
	ck(t, reused.Arena() == aA && reused.Arena().Gen() == 2, "forced-generation arena not reused/reset")
	m6SameFresh(t, l, reused, "package after\nvar w = 4\n")
	reused.Release()
	d := p2.DiagStats()
	ck(t, d.ArenasReused != 0 && d.Resets != 0, "reuse counters reused=%d resets=%d", d.ArenasReused, d.Resets)
	m6ReleaseOrderCase(t, l, true)
	m6ReleaseOrderCase(t, l, false)
	// post-error reuse + node/cursor observations + active-drop zero route
	pE := New(l, nil)
	baseSrc := "package p\nfunc f() int { return 1 }\n"
	oldE := m6Parse(t, pE, baseSrc)
	ae, oldESexp := oldE.Arena(), oldE.Sexp()
	lim := Limits{MaxWorkOps: 2, MaxNodes: 1 << 20}
	tr2, err := New(l, &lim).Parse(context.Background(), bytesSource(baseSrc+"\nvar later = 2\n"), oldE)
	ck(t, tr2 == nil && errors.Is(err, ErrWorkLimit), "incremental cap abort: %v %v", tr2, err)
	tl, ac := ae.Owners()
	ck(t, tl == 1 && ac == 0 && len(m6Idle(pE)) == 0 && oldE.Sexp() == oldESexp, "incremental cap error drain")
	oldE.Release()
	idle := m6Idle(pE)
	ck(t, len(idle) == 1 && idle[0] == ae, "arena not returned after old tree release")
	nextSrc := "package q\nfunc g(x int) int { return x + 1 }\n"
	next := m6Parse(t, pE, nextSrc)
	ck(t, next.Arena() == ae && ae.Gen() == 2, "post-error parse did not reuse/reset")
	m6SameFresh(t, l, next, nextSrc)
	root := next.RootNode()
	fn := root.NamedChild(1)
	ck(t, root.Type() == "source_file" && root.Parent().IsNull() && fn.Type() == "function_declaration" && fn.Parent().Type() == "source_file" && fn.ChildByFieldName("name").Type() == "identifier" && fn.PrevSibling().Type() == "package_clause" && fn.NextSibling().IsNull(), "post-error node navigation")
	cu := tree.NewTreeCursor(fn)
	ck(t, cu.CurrentNode().Equal(fn) && cu.GotoFirstChild() && cu.GotoParent() && cu.CurrentNode().Equal(fn), "post-error cursor round trip")
	next.Release()
	pFail := New(l, &Limits{MaxWorkOps: 3, MaxNodes: 1 << 20})
	trFail, errFail := pFail.Parse(context.Background(), bytesSource(baseSrc), nil)
	ck(t, trFail == nil && errors.Is(errFail, ErrWorkLimit), "full cap abort: %v %v", trFail, errFail)
	dFail, idleFF := pFail.DiagStats(), m6Idle(pFail)
	ck(t, dFail.CacheReturns == 1 && len(idleFF) == 1, "active-drop route returns=%d idle=%d", dFail.CacheReturns, len(idleFF))
	aF := idleFF[0]
	tl, ac = aF.Owners()
	ck(t, tl == 0 && ac == 0 && aF.Gen() == 1, "failed full parse left arena owned")
	pReuse := New(l, nil)
	pReuse.rec = pFail.rec
	tF := m6Parse(t, pReuse, baseSrc)
	ck(t, tF.Arena() == aF && aF.Gen() == 2, "parser did not reuse arena from active-drop route")
	tF.Release()
	// out-of-order multi-generation releases with a copy
	pG := New(l, nil)
	g1, g2, g3 := m6Parse(t, pG, "package a\n"), m6Parse(t, pG, "package b\n"), m6Parse(t, pG, "package c\n")
	ag1, ag2, ag3 := g1.Arena(), g2.Arena(), g3.Arena()
	ck(t, ag1 != ag2 && ag2 != ag3 && ag1 != ag3, "expected distinct arenas")
	cg1 := g1.Copy()
	g1.Release()
	ck(t, len(m6Idle(pG)) == 0, "arena with live copy cached")
	g2.Release()
	cg1.Release()
	g3.Release()
	dg := pG.DiagStats()
	r3, s3, l3 := ag3.ChunkCounts()
	ck(t, dg.Evictions == 1 && dg.CacheReturns == 2 && len(m6Idle(pG)) == 2 && r3 == 0 && s3 == 0 && l3 == 0, "out-of-order releases evict=%d returns=%d", dg.Evictions, dg.CacheReturns)
	g4Src := "package d\nvar q = 9\n"
	g4 := m6Parse(t, pG, g4Src)
	ck(t, g4.Arena() == ag1 || g4.Arena() == ag2, "reuse did not take idle generation")
	m6SameFresh(t, l, g4, g4Src)
	g4.Release()
}

// --- concurrency, lifecycle, recycler races ---------------------------------

type m6Res struct {
	tree *tree.Tree
	err  error
}

func m6Paused(p *Parser, old *tree.Tree, in []byte) (chan struct{}, chan struct{}, chan m6Res) {
	entered, release, out := make(chan struct{}), make(chan struct{}), make(chan m6Res, 1)
	var once sync.Once
	go func() {
		tr, err := p.ParseWithTrace(context.Background(), bytesSource(in), old, func(TokenInfo) {
			once.Do(func() { close(entered) })
			<-release
		})
		out <- m6Res{tr, err}
	}()
	return entered, release, out
}

func m6WaitPause(t *testing.T, entered chan struct{}, done chan m6Res) {
	t.Helper()
	select {
	case <-entered:
	case r := <-done:
		t.Fatalf("parse finished before trace callback: %v", r.err)
	}
}

func m6Touch(tr *tree.Tree) int {
	cur, n := tree.NewTreeCursor(tr.RootNode()), 0
	for {
		nd := cur.CurrentNode()
		_, _, _, _ = nd.Type(), nd.StartByte(), nd.EndByte(), nd.ChildCount()
		_, _, _ = nd.Parent().Type(), nd.NextSibling().Type(), nd.PrevSibling().Type()
		n++
		if cur.GotoFirstChild() {
			continue
		}
		moved := false
		for {
			if cur.GotoNextSibling() {
				moved = true
				break
			}
			if !cur.GotoParent() {
				break
			}
		}
		if !moved {
			return n
		}
	}
}

//nolint:gocognit // ported M6 lifecycle/concurrency test: exercises many schedule interleavings.
func TestM6ConcurrencyLifecycle(t *testing.T) {
	l := loadGrammar(t)
	src := []byte("package p\nfunc f() { x := 1 + 2 }\n")
	// (a) full parse paused in the trace callback
	p1 := New(l, nil)
	entered, release, done := m6Paused(p1, nil, src)
	m6WaitPause(t, entered, done)
	aa := p1.arena
	tl, ac := aa.Owners()
	d := p1.DiagStats()
	ck(t, aa != nil && tl == 0 && ac == 1 && d.CacheReturns == 0 && d.Resets == 0 && d.CacheTakes == 0, "paused full owners=%d/%d counters=%+v", tl, ac, d)
	other := New(l, nil)
	tOther, err := other.Parse(context.Background(), bytesSource("package q\n"), nil)
	ck(t, err == nil && tOther.Arena() != aa && m6OwnersEq(aa, 0, 1), "another parser took active-owned arena")
	tOther.Release()
	close(release)
	r := <-done
	ck(t, r.err == nil && m6OwnersEq(aa, 1, 0), "paused full err/owners: %v", r.err)
	full := m6Fresh(t, l, string(src))
	ck(t, r.tree.Sexp() == full.Sexp() && r.tree.Digest() == full.Digest(), "paused full result differs from fresh")
	full.Release()
	r.tree.Release()
	ck(t, m6OwnersEq(aa, 0, 0) && len(m6Idle(p1)) == 1 && m6Idle(p1)[0] == aa && p1.DiagStats().CacheReturns == 1 && p1.DiagStats().Resets == 0, "full arena disposition")
	// (b) excluded Tree.Release of the old tree while incremental parse holds active lease
	pOuter := New(l, nil)
	oldSrc := []byte("package p\nfunc f() { x := 1 }\n")
	oldBase := m6Parse(t, pOuter, string(oldSrc))
	aInc := oldBase.Arena()
	oldCP := oldBase.Copy()
	editB, incNew := makeEdit(oldSrc, 28, 28, " + 2 + 3")
	if err := oldCP.Edit(editB); err != nil {
		t.Fatalf("Edit: %v", err)
	}
	oldBase.Release()
	pInc := New(l, nil)
	entered2, release2, done2 := m6Paused(pInc, oldCP, incNew)
	m6WaitPause(t, entered2, done2)
	ck(t, m6OwnersEq(aInc, 1, 1), "paused incremental owners wrong")
	oldCP.Release()
	ck(t, m6OwnersEq(aInc, 0, 1) && len(m6Idle(pInc)) == 0 && len(m6Idle(pOuter)) == 0 && aInc.Gen() == 1, "arena returned/reset while active")
	close(release2)
	r2 := <-done2
	ck(t, r2.err == nil && m6OwnersEq(aInc, 1, 0), "paused inc err/owners: %v", r2.err)
	incFull := m6Fresh(t, l, string(incNew))
	ck(t, r2.tree.Sexp() == incFull.Sexp(), "paused incremental result differs from fresh")
	compareFullNodeRows(t, r2.tree, incFull)
	incFull.Release()
	r2.tree.Release()
	ck(t, m6OwnersEq(aInc, 0, 0) && len(m6Idle(pInc)) == 1 && m6Idle(pInc)[0] == aInc && len(m6Idle(pOuter)) == 0, "arena not returned to performing parser")
	reusedInc := m6Parse(t, pInc, "package z\n")
	ck(t, reusedInc.Arena() == aInc, "performing parser did not reuse arena")
	reusedInc.Release()
	// (b2) paused incremental error after old tree released: active-drop zero route
	pOuter3 := New(l, nil)
	oldEmpty := m6Parse(t, pOuter3, "")
	aErr := oldEmpty.Arena()
	emptyCP := oldEmpty.Copy()
	editE, emptyNew := makeEdit([]byte{}, 0, 0, "package e\n")
	if err := emptyCP.Edit(editE); err != nil {
		t.Fatalf("Edit: %v", err)
	}
	oldEmpty.Release()
	limPause := Limits{MaxWorkOps: 2, MaxNodes: 1 << 20}
	pInc3 := New(l, &limPause)
	entered3, release3, done3 := m6Paused(pInc3, emptyCP, emptyNew)
	m6WaitPause(t, entered3, done3)
	ck(t, m6OwnersEq(aErr, 1, 1), "paused error probe owners wrong")
	emptyCP.Release()
	close(release3)
	r3 := <-done3
	ck(t, r3.tree == nil && errors.Is(r3.err, ErrWorkLimit) && m6OwnersEq(aErr, 0, 0), "expected work-limit abort/owners: %v", r3.err)
	di := pInc3.DiagStats()
	ck(t, len(m6Idle(pInc3)) == 1 && m6Idle(pInc3)[0] == aErr && len(m6Idle(pOuter3)) == 0 && di.CacheReturns == 1 && di.Evictions == 0, "active-drop route destination/counters")
	pReuse3 := New(l, nil)
	pReuse3.rec = pInc3.rec
	postErr := m6Parse(t, pReuse3, "package z\nvar ok = 1\n")
	ck(t, postErr.Arena() == aErr && aErr.Gen() == 2, "arena not reset/reused after active-drop return")
	postErr.Release()
	// (c) concurrent Tree.Release of copies leaves the old lease; nothing returns/resets
	pBase := New(l, nil)
	baseC := m6Parse(t, pBase, string(src))
	ac2 := baseC.Arena()
	c1, c2 := baseC.Copy(), baseC.Copy()
	tl, _ = ac2.Owners()
	ck(t, tl == 3, "copy leases = %d", tl)
	var wgC sync.WaitGroup
	wgC.Add(2)
	go func() { defer wgC.Done(); c1.Release() }()
	go func() { defer wgC.Done(); c2.Release() }()
	wgC.Wait()
	tl, ac = ac2.Owners()
	ck(t, tl == 1 && ac == 0 && len(pBase.rec.Idle()) == 0 && ac2.Gen() == 1 && baseC.Sexp() != "", "copies release disturbed old tree")
	baseC.Release()
	ck(t, len(pBase.rec.Idle()) == 1 && pBase.rec.Idle()[0] == ac2, "old release did not return arena once")
	// race: old-tree reader walking unmodified snapshot while incremental parses write same arena
	raceSrc := []byte("package p\n\nfunc f(a int) int {\n\tx := a + 1\n\treturn x * 2\n}\n\nfunc g() { f(3) }\n")
	pReader := New(l, nil)
	snap := m6Parse(t, pReader, string(raceSrc))
	wantSexp, wantDig := snap.Sexp(), snap.Digest()
	writerP := New(l, nil)
	stop := make(chan struct{})
	var readerFail atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if m6Touch(snap) == 0 {
				readerFail.Store(true)
				return
			}
		}
	}()
	for i := 0; i < 8; i++ {
		cp := snap.Copy()
		edit, nt := makeEdit(raceSrc, len(raceSrc), len(raceSrc), "\n// c\n")
		if err := cp.Edit(edit); err != nil {
			t.Fatalf("Edit: %v", err)
		}
		inc, err := writerP.Parse(context.Background(), bytesSource(nt), cp)
		ck(t, err == nil && inc.Sexp() != "", "incremental under reader: %v", err)
		inc.Release()
		cp.Release()
	}
	close(stop)
	wg.Wait()
	ck(t, !readerFail.Load() && snap.Sexp() == wantSexp && snap.Digest() == wantDig, "old snapshot changed or reader failed")
	snap.Release()
	// Node/TreeCursor keep their Tree (and arena lease) alive
	var heldNode tree.Node
	var heldCur *tree.TreeCursor
	var heldArena *tree.Arena
	func() {
		tr := m6Parse(t, New(l, nil), "package p\nfunc f() {}\n")
		heldArena, heldNode, heldCur = tr.Arena(), tr.RootNode(), tree.NewTreeCursor(tr.RootNode())
		runtime.KeepAlive(tr)
	}()
	runtime.GC()
	runtime.GC()
	ck(t, heldNode.Tree() != nil && heldCur.Tree() == heldNode.Tree() && m6OwnersEq(heldArena, 1, 0) && heldNode.Type() == "source_file" && heldCur.CurrentNode().Equal(heldNode), "Node/Cursor lost Tree/lease or unusable")
	heldNode.Tree().Release()
	// recycler race gate: concurrent last Releases of different arenas sharing one recycler
	pR := New(l, nil)
	lr1, lr2, lr3 := m6Parse(t, pR, "package a\n"), m6Parse(t, pR, "package b\n"), m6Parse(t, pR, "package c\n")
	ra := []*tree.Arena{lr1.Arena(), lr2.Arena(), lr3.Arena()}
	ck(t, ra[0] != ra[1] && ra[1] != ra[2] && ra[0] != ra[2], "expected three arenas")
	start := make(chan struct{})
	var wgR sync.WaitGroup
	for _, tr := range []*tree.Tree{lr1, lr2, lr3} {
		wgR.Add(1)
		go func(tr *tree.Tree) { defer wgR.Done(); <-start; tr.Release() }(tr)
	}
	close(start)
	wgR.Wait()
	dd := pR.DiagStats()
	ck(t, dd.Evictions == 1 && dd.CacheReturns == 2 && len(m6Idle(pR)) == 2, "concurrent releases evict=%d returns=%d", dd.Evictions, dd.CacheReturns)
	inIdle := map[*tree.Arena]bool{}
	for _, a := range m6Idle(pR) {
		ck(t, !inIdle[a] && m6OwnersEq(a, 0, 0), "idle arena duplicated or owned")
		inIdle[a] = true
	}
	for _, a := range ra {
		rc, sc, lc := a.ChunkCounts()
		ck(t, inIdle[a] || (rc == 0 && sc == 0 && lc == 0), "evicted chunks not dropped")
	}
	reR := m6Parse(t, pR, "package d\n")
	ck(t, inIdle[reR.Arena()] && reR.Arena().Gen() == 2, "reuse after concurrent releases")
	reR.Release()
	// concurrent cache take/return with several Parsers sharing one recycler
	baseP := New(l, nil)
	workers := make([]*Parser, 4)
	for i := range workers {
		workers[i] = New(l, nil)
		workers[i].rec = baseP.rec
	}
	var wgW sync.WaitGroup
	var workerErrs atomic.Int32
	for _, w := range workers {
		wgW.Add(1)
		go func(w *Parser) {
			defer wgW.Done()
			for j := 0; j < 6; j++ {
				tr, err := w.Parse(context.Background(), bytesSource("package p\nvar x = 1\n"), nil)
				if err != nil || tr.Sexp() == "" {
					workerErrs.Add(1)
					return
				}
				tr.Release()
			}
		}(w)
	}
	wgW.Wait()
	dw, idleW := baseP.DiagStats(), m6Idle(baseP)
	ck(t, workerErrs.Load() == 0 && len(idleW) <= 2 && dw.CacheReturns-dw.CacheTakes == uint64(len(idleW)) && dw.CacheTakes != 0 && dw.ArenasFresh != 0, "shared recycler invariants")
	seenW := map[*tree.Arena]bool{}
	for _, a := range idleW {
		ck(t, !seenW[a] && m6OwnersEq(a, 0, 0), "shared recycler duplicate/owned arena")
		seenW[a] = true
	}
	if len(idleW) != 0 {
		a0, gen0 := idleW[len(idleW)-1], idleW[len(idleW)-1].Gen()
		tr := m6Parse(t, baseP, "package q\nvar y = 2\n")
		ck(t, tr.Arena() == a0 && tr.Arena().Gen() == gen0+1, "reuse after shared recycler did not reset")
		tr.Release()
	}
	m6ReleaseOrderCase(t, l, true)
	m6ReleaseOrderCase(t, l, false)
}

// TestOccurrenceIdentityCrossArena covers the non-oracle parts of the M6
// occurrence-identity test: equal numeric heap handles in two arenas are never
// conflated, cross-arena structural compare works, and shared subtrees in two
// trees are distinct occurrences.
func TestOccurrenceIdentityCrossArena(t *testing.T) {
	l := loadGrammar(t)
	buildLeafArena := func(sym lang.Symbol) (*tree.Tree, tree.Handle) {
		rec := tree.NewRecycler()
		s := rec.AcquireFresh()
		a := s.Arena()
		h := a.NewLeaf(l, sym,
			text.Length{Bytes: 255, Extent: text.Point{Row: 0, Column: 255}},
			text.Length{Bytes: 1, Extent: text.Point{Row: 0, Column: 1}}, 0, 1, false, false, false, false)
		ck(t, !h.IsInline(), "forced heap leaf became inline")
		return s.FinishSuccess(h, l, nil), h
	}
	idSym, intSym := l.SymbolForName("identifier", true), l.SymbolForName("int_literal", true)
	t1, h1 := buildLeafArena(idSym)
	t2, h2 := buildLeafArena(intSym)
	ck(t, h1 == h2, "expected equal numeric heap handles at index 0: %d %d", h1, h2)
	ck(t, !tree.SubtreeIsEquivalent(t1.Arena(), h1, t2.Arena(), h2) && tree.SubtreeCompare(t1.Arena(), h1, t2.Arena(), h2) != 0, "cross-arena equal numeric handles conflated as equal content")
	ck(t, !t1.RootNode().Equal(t2.RootNode()) && t1.RootNode().Type() != t2.RootNode().Type(), "cross-arena tree/occurrence conflation")
	t3, h3 := buildLeafArena(idSym)
	ck(t, tree.SubtreeIsEquivalent(t1.Arena(), h1, t3.Arena(), h3) && tree.SubtreeCompare(t1.Arena(), h1, t3.Arena(), h3) == 0, "cross-arena structural compare of equal content failed")
	t1.Release()
	t2.Release()
	t3.Release()

	// Occurrence equality: a Copy has the same spans and types but is a
	// different tree snapshot (never Equal); two occurrences sharing an
	// immutable subtree at different positions in one tree are distinct; the
	// zero Node is null and equal only to another null node.
	src := []byte("package p\nvar _ = []int{1,1,1}\n")
	base := m6Parse(t, New(l, nil), string(src))
	cp := base.Copy()
	bn, cn := m6VisibleNodes(base), m6VisibleNodes(cp)
	crossEqual := 0
	for i := range bn {
		for j := range cn {
			if bn[i].Equal(cn[j]) {
				crossEqual++
			}
		}
	}
	ck(t, crossEqual == 0, "a Copy node compared Equal to the original tree's node")
	for i := range bn {
		for j := i + 1; j < len(bn); j++ {
			if bn[i].Equal(bn[j]) {
				t.Fatalf("two distinct occurrences compared Equal (%q at %d..%d)", bn[i].Type(), bn[i].StartByte(), bn[i].EndByte())
			}
		}
	}
	ck(t, bn[0].Equal(bn[0]), "a node must equal itself") //nolint:gocritic // self-equality is the contract under test.
	var nullA, nullB tree.Node
	ck(t, nullA.IsNull() && nullA.Equal(nullB) && !nullA.Equal(bn[0]) && !bn[0].Equal(nullA), "null node equality contract")
	cp.Release()
	base.Release()
}

func m6VisibleNodes(tr *tree.Tree) []tree.Node {
	root := tr.RootNode()
	if root.IsNull() {
		return nil
	}
	var out []tree.Node
	cur := tree.NewTreeCursor(root)
	for {
		out = append(out, cur.CurrentNode())
		if cur.GotoFirstChild() {
			continue
		}
		moved := false
		for {
			if cur.GotoNextSibling() {
				moved = true
				break
			}
			if !cur.GotoParent() {
				break
			}
		}
		if !moved {
			break
		}
	}
	return out
}
