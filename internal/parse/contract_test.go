package parse

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/lex"
	"github.com/viridarius/treesitter/internal/tree"
)

func readBytes(b []byte, byteOffset int64, maxBytes int) ([]byte, error) {
	if byteOffset < 0 || byteOffset >= int64(len(b)) || maxBytes < 1 {
		return nil, errors.New("read: out of range")
	}
	end := byteOffset + int64(maxBytes)
	if end > int64(len(b)) {
		end = int64(len(b))
	}
	return b[byteOffset:end], nil
}

// hookSource is a configurable lex.Source used by the §4 contract tests. The
// hooks let a test run host code at TotalBytes/Read boundaries (re-entrancy,
// panic, lock probe, cancellation, chunk-contract violations).
type hookSource struct {
	data       []byte
	total      int64
	useTotal   bool
	totalCalls atomic.Int32
	readCalls  atomic.Int32
	onTotal    func()
	onRead     func(byteOffset int64, maxBytes int) ([]byte, error)
}

func (s *hookSource) TotalBytes() int64 {
	s.totalCalls.Add(1)
	if s.onTotal != nil {
		s.onTotal()
	}
	if s.useTotal {
		return s.total
	}
	return int64(len(s.data))
}

func (s *hookSource) Read(byteOffset int64, maxBytes int) ([]byte, error) {
	s.readCalls.Add(1)
	if s.onRead != nil {
		return s.onRead(byteOffset, maxBytes)
	}
	return readBytes(s.data, byteOffset, maxBytes)
}

type parseResult struct {
	tr    *tree.Tree
	err   error
	panic any
}

func parseRecover(p *Parser, ctx context.Context, src lex.Source, old *tree.Tree) (res parseResult) {
	defer func() {
		if r := recover(); r != nil {
			res = parseResult{panic: r}
		}
	}()
	tr, err := p.Parse(ctx, src, old)
	return parseResult{tr: tr, err: err}
}

func timedParse(t *testing.T, p *Parser, ctx context.Context, src lex.Source, old *tree.Tree) (*tree.Tree, error) {
	t.Helper()
	ch := make(chan parseResult, 1)
	go func() {
		tr, err := p.Parse(ctx, src, old)
		ch <- parseResult{tr: tr, err: err}
	}()
	select {
	case r := <-ch:
		return r.tr, r.err
	case <-time.After(10 * time.Second):
		t.Fatal("Parse did not return (deadlock or leaked lock)")
		return nil, errors.New("Parse did not return")
	}
}

func waitCh(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timeout waiting for %s", what)
	}
}

// --- §4 reentrancy ----------------------------------------------------------

func TestParserBusyFromHostReadCallback(t *testing.T) {
	l := loadGrammar(t)
	outerText := "package p\nfunc f() { x := 1 }\n"
	p := New(l, nil)
	src := &hookSource{data: []byte(outerText)}
	var innerErr error
	var innerTree *tree.Tree
	var once sync.Once
	src.onRead = func(byteOffset int64, maxBytes int) ([]byte, error) {
		once.Do(func() {
			innerTree, innerErr = p.Parse(context.Background(), bytesSource("package q\n"), nil)
		})
		return readBytes(src.data, byteOffset, maxBytes)
	}
	tr, err := timedParse(t, p, context.Background(), src, nil)
	if err != nil {
		t.Fatalf("outer Parse: %v", err)
	}
	defer tr.Release()
	if innerTree != nil || !errors.Is(innerErr, ErrBusy) {
		t.Fatalf("reentrant Parse = (%v, %v), want (nil, ErrBusy)", innerTree, innerErr)
	}
	if got := src.totalCalls.Load(); got != 1 {
		t.Fatalf("reentrant Parse touched the source: TotalBytes calls = %d, want 1", got)
	}
	m6SameFresh(t, l, tr, outerText)
	// Busy flag cleared: the parser is reusable.
	next := m6Parse(t, p, outerText)
	defer next.Release()
	m6SameFresh(t, l, next, outerText)
}

func TestParserBusyFromTotalBytesCallback(t *testing.T) {
	l := loadGrammar(t)
	p := New(l, nil)
	src := &hookSource{data: []byte("package p\n")}
	var innerErr error
	src.onTotal = func() {
		var tr *tree.Tree
		tr, innerErr = p.Parse(context.Background(), bytesSource("package q\n"), nil)
		if tr != nil {
			tr.Release()
		}
	}
	tr, err := timedParse(t, p, context.Background(), src, nil)
	if err != nil {
		t.Fatalf("outer Parse: %v", err)
	}
	defer tr.Release()
	if !errors.Is(innerErr, ErrBusy) {
		t.Fatalf("reentrant Parse in TotalBytes = %v, want ErrBusy", innerErr)
	}
	if got := src.totalCalls.Load(); got != 1 {
		t.Fatalf("TotalBytes calls = %d, want 1", got)
	}
}

func TestParserBusyConcurrentGoroutine(t *testing.T) {
	l := loadGrammar(t)
	text := "package p\nfunc f() { x := 1 }\n"
	p := New(l, nil)
	src := &hookSource{data: []byte(text)}
	entered, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	src.onRead = func(byteOffset int64, maxBytes int) ([]byte, error) {
		once.Do(func() {
			close(entered)
			<-resume
		})
		return readBytes(src.data, byteOffset, maxBytes)
	}
	done := make(chan parseResult, 1)
	go func() {
		tr, err := p.Parse(context.Background(), src, nil)
		done <- parseResult{tr: tr, err: err}
	}()
	waitCh(t, entered, "host Read")
	tr2, err2 := p.Parse(context.Background(), bytesSource("package q\n"), nil)
	if tr2 != nil || !errors.Is(err2, ErrBusy) {
		t.Fatalf("concurrent Parse = (%v, %v), want (nil, ErrBusy)", tr2, err2)
	}
	close(resume)
	var r parseResult
	select {
	case r = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("outer Parse did not finish")
	}
	if r.err != nil || r.tr == nil {
		t.Fatalf("outer Parse = (%v, %v)", r.tr, r.err)
	}
	defer r.tr.Release()
	m6SameFresh(t, l, r.tr, text)
}

// --- §4 host callback unlocks and panic cleanup -----------------------------

func TestHostReadRunsWithArenaLockReleased(t *testing.T) {
	l := loadGrammar(t)
	base := "package p\nfunc f() { x := 1 + 2 }\n"
	newText := base + "var after = 3\n"
	edit, _ := makeEdit([]byte(base), len(base), len(base), "var after = 3\n")
	p := New(l, nil)
	old := m6Parse(t, p, base)
	if err := old.Edit(edit); err != nil {
		t.Fatalf("Edit: %v", err)
	}
	arena := old.Arena()
	oldSexp := old.Sexp()
	var probed bool
	var probeErr error
	src := &hookSource{data: []byte(newText)}
	var once sync.Once
	src.onRead = func(byteOffset int64, maxBytes int) ([]byte, error) {
		once.Do(func() {
			probed = true
			// Direct lock probe: if the arena writer mutex were held across the
			// host callback this would deadlock.
			arena.Lock()
			arena.Unlock() //nolint:gocritic,staticcheck // intentional lock/unlock probe: the arena mutex must be free in a host callback.
			cp := old.Copy()
			if cp == nil {
				probeErr = errors.New("old.Copy() returned nil inside host Read")
			} else {
				if cp.Sexp() != oldSexp {
					probeErr = fmt.Errorf("copy sexp = %q, want %q", cp.Sexp(), oldSexp)
				}
				cp.Release()
			}
		})
		return readBytes(src.data, byteOffset, maxBytes)
	}
	tr, err := timedParse(t, p, context.Background(), src, old)
	if err != nil {
		t.Fatalf("incremental Parse: %v", err)
	}
	if !probed {
		t.Fatal("host Read probe did not run")
	}
	if probeErr != nil {
		t.Fatal(probeErr)
	}
	defer tr.Release()
	defer old.Release()
	m6SameFresh(t, l, tr, newText)
	if got := old.Sexp(); got != oldSexp {
		t.Fatalf("old tree changed by incremental parse: %q", got)
	}
}

func TestHostReadPanicCleanup(t *testing.T) {
	l := loadGrammar(t)
	text := "package p\nfunc f() { x := 1 + 2 }\n"
	sentinel := errors.New("host read panic")
	p := New(l, nil)
	src := &hookSource{data: []byte(text)}
	src.onRead = func(int64, int) ([]byte, error) { panic(sentinel) }
	res := parseRecover(p, context.Background(), src, nil)
	if res.panic != sentinel { //nolint:errorlint // exact panic value identity is the contract assertion.
		t.Fatalf("recovered panic = %v, want %v", res.panic, sentinel)
	}
	if res.tr != nil || res.err != nil {
		t.Fatalf("Parse result after panic = (%v, %v), want (nil, nil)", res.tr, res.err)
	}
	idle := m6Idle(p)
	if len(idle) != 1 {
		t.Fatalf("idle arenas after panic = %d, want 1", len(idle))
	}
	arena := idle[0]
	if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
		t.Fatalf("arena owners after panic = %d/%d, want 0/0", tl, ac)
	}
	gen := arena.Gen()
	// Busy flag cleared, mutex released, transient handles drained: the next
	// parse on the same Parser matches a fresh Parser and reuses the arena.
	tr, err := timedParse(t, p, context.Background(), bytesSource(text), nil)
	if err != nil {
		t.Fatalf("parse after host panic: %v", err)
	}
	if len(m6Idle(p)) != 0 {
		t.Fatal("parse after panic did not take the idle arena")
	}
	if tr.Arena() != arena || arena.Gen() != gen+1 {
		t.Fatalf("parse after panic did not reuse/reset arena: same=%v gen=%d want %d", tr.Arena() == arena, arena.Gen(), gen+1)
	}
	m6SameFresh(t, l, tr, text)
	tr.Release()
	if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
		t.Fatalf("owners after result release = %d/%d, want 0/0", tl, ac)
	}
	if len(m6Idle(p)) != 1 || m6Idle(p)[0] != arena {
		t.Fatal("arena not returned after result release")
	}
}

func TestHostReadPanicCleanupIncremental(t *testing.T) {
	l := loadGrammar(t)
	base := "package p\nfunc f() { x := 1 + 2 }\n"
	text := base + "var after = 3\n"
	edit, _ := makeEdit([]byte(base), len(base), len(base), "var after = 3\n")
	pOld := New(l, nil)
	old := m6Parse(t, pOld, base)
	if err := old.Edit(edit); err != nil {
		t.Fatalf("Edit: %v", err)
	}
	oldSexp, oldDigest := old.Sexp(), old.Digest()
	oldArena := old.Arena()
	sentinel := errors.New("host read panic incremental")
	p := New(l, nil)
	src := &hookSource{data: []byte(text)}
	src.onRead = func(int64, int) ([]byte, error) { panic(sentinel) }
	res := parseRecover(p, context.Background(), src, old)
	if res.panic != sentinel { //nolint:errorlint // exact panic value identity is the contract assertion.
		t.Fatalf("recovered panic = %v, want %v", res.panic, sentinel)
	}
	if old.Released() {
		t.Fatal("old tree released by panic cleanup")
	}
	if old.Sexp() != oldSexp || old.Digest() != oldDigest {
		t.Fatal("old tree changed by aborted incremental parse")
	}
	if tl, ac := oldArena.Owners(); tl != 1 || ac != 0 {
		t.Fatalf("owners after panic = %d/%d, want 1/0 (old lease kept, active lease dropped)", tl, ac)
	}
	if len(pOld.rec.Idle()) != 0 {
		t.Fatal("arena recycled while old tree is live")
	}
	// The old tree stays usable and independently releasable.
	next, err := timedParse(t, p, context.Background(), bytesSource(text), old)
	if err != nil {
		t.Fatalf("parse after panic: %v", err)
	}
	m6SameFresh(t, l, next, text)
	next.Release()
	old.Release()
	if tl, ac := oldArena.Owners(); tl != 0 || ac != 0 {
		t.Fatalf("owners at end = %d/%d, want 0/0", tl, ac)
	}
	if idle := pOld.rec.Idle(); len(idle) != 1 || idle[0] != oldArena {
		t.Fatal("arena not returned to its recycler")
	}
}

// --- context cancellation and source errors ---------------------------------

type cancelAtCtx struct {
	context.Context
	at    int32
	calls atomic.Int32
}

func (c *cancelAtCtx) Err() error {
	if c.calls.Add(1) >= c.at {
		return context.Canceled
	}
	return nil
}

func TestContextAlreadyDoneWinsBeforeAnyCheck(t *testing.T) {
	l := loadGrammar(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := New(l, nil)
	src := &hookSource{data: []byte("package p\nfunc f() { x := 1 }\n")}
	tr, err := p.Parse(ctx, src, nil)
	if tr != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("Parse = (%v, %v), want (nil, context.Canceled)", tr, err)
	}
	if src.totalCalls.Load() != 0 || src.readCalls.Load() != 0 {
		t.Fatalf("source called at done context: TotalBytes=%d Read=%d", src.totalCalls.Load(), src.readCalls.Load())
	}
	if len(m6Idle(p)) != 0 {
		t.Fatal("arena allocated or taken for a done context")
	}
	// Incremental: old untouched, no acquisition.
	old := m6Parse(t, p, "package p\n")
	oldSexp := old.Sexp()
	oldT, oldA := old.Arena().Owners()
	src2 := &hookSource{data: []byte("package p\nfunc f() {}\n")}
	tr, err = p.Parse(ctx, src2, old)
	if tr != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("incremental Parse = (%v, %v), want (nil, context.Canceled)", tr, err)
	}
	if src2.totalCalls.Load() != 0 || src2.readCalls.Load() != 0 {
		t.Fatalf("incremental source called at done context: %d/%d", src2.totalCalls.Load(), src2.readCalls.Load())
	}
	gotT, gotA := old.Arena().Owners()
	if old.Released() || old.Sexp() != oldSexp || gotT != oldT || gotA != oldA {
		t.Fatal("old tree touched by canceled incremental parse")
	}
	old.Release()
	next := m6Parse(t, p, "package p\n")
	next.Release()
}

func TestContextCancelMidParseBetweenSteps(t *testing.T) {
	l := loadGrammar(t)
	text := "package p\nfunc f() { x := 1; y := 2; z := 3 }\n"
	p := New(l, nil)
	ctx := &cancelAtCtx{Context: context.Background(), at: 6}
	var stats ParseStats
	tr, err := p.ParseWithStats(ctx, bytesSource(text), nil, &stats)
	if tr != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("Parse = (%v, %v), want (nil, context.Canceled)", tr, err)
	}
	if stats.WorkOps == 0 {
		t.Fatal("parse aborted before any work op; cancellation was not mid-parse")
	}
	idle := m6Idle(p)
	if len(idle) != 1 {
		t.Fatalf("idle arenas after cancel = %d, want 1", len(idle))
	}
	if tl, ac := idle[0].Owners(); tl != 0 || ac != 0 {
		t.Fatalf("owners after cancel = %d/%d, want 0/0", tl, ac)
	}
	// Parser reusable; arena reuse resets cleanly.
	next := m6Parse(t, p, text)
	m6SameFresh(t, l, next, text)
	next.Release()
}

func TestContextCancelAtReadBoundary(t *testing.T) {
	l := loadGrammar(t)
	text := "package p\nfunc f() { x := 1; y := 2; z := 3 }\n"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := New(l, nil)
	src := &hookSource{data: []byte(text)}
	var once sync.Once
	src.onRead = func(byteOffset int64, maxBytes int) ([]byte, error) {
		once.Do(cancel)
		return readBytes(src.data, byteOffset, maxBytes)
	}
	tr, err := p.Parse(ctx, src, nil)
	if tr != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("Parse = (%v, %v), want (nil, context.Canceled)", tr, err)
	}
	if idle := m6Idle(p); len(idle) != 1 {
		t.Fatalf("idle arenas = %d, want 1", len(idle))
	} else if tl, ac := idle[0].Owners(); tl != 0 || ac != 0 {
		t.Fatalf("owners = %d/%d, want 0/0", tl, ac)
	}
	// Same boundary with an incremental parse keeps old untouched.
	base := "package p\nfunc f() { x := 1; y := 2; z := 3 }\n"
	newText := base + "var after = 4\n"
	inEdit, _ := makeEdit([]byte(base), len(base), len(base), "var after = 4\n")
	old := m6Parse(t, p, base)
	if err := old.Edit(inEdit); err != nil {
		t.Fatalf("Edit: %v", err)
	}
	oldSexp := old.Sexp()
	t0, a0 := old.Arena().Owners()
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	src2 := &hookSource{data: []byte(newText)}
	once = sync.Once{}
	src2.onRead = func(byteOffset int64, maxBytes int) ([]byte, error) {
		once.Do(cancel2)
		return readBytes(src2.data, byteOffset, maxBytes)
	}
	tr, err = p.Parse(ctx2, src2, old)
	if tr != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("incremental Parse = (%v, %v), want (nil, context.Canceled)", tr, err)
	}
	if old.Released() || old.Sexp() != oldSexp {
		t.Fatal("old tree changed by canceled incremental parse")
	}
	t1, a1 := old.Arena().Owners()
	if t1 != t0 || a1 != a0 {
		t.Fatalf("old owners after cancel = %d/%d, want %d/%d", t1, a1, t0, a0)
	}
	if tl, ac := old.Arena().Owners(); tl != 1 || ac != 0 {
		t.Fatalf("owners after incremental cancel = %d/%d, want 1/0", tl, ac)
	}
	old.Release()
}

func TestContextPrecedenceOverReaderError(t *testing.T) {
	l := loadGrammar(t)
	hostErr := errors.New("host read failure")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := New(l, nil)
	src := &hookSource{data: []byte("package p\nfunc f() { x := 1 }\n")}
	var once sync.Once
	src.onRead = func(int64, int) ([]byte, error) {
		once.Do(cancel)
		return nil, hostErr
	}
	tr, err := p.Parse(ctx, src, nil)
	if tr != nil {
		t.Fatalf("Parse returned tree with context+reader error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want errors.Is context.Canceled", err)
	}
	if errors.Is(err, hostErr) {
		t.Fatalf("error = %v, want context error precedence over reader error", err)
	}
	if idle := m6Idle(p); len(idle) != 1 {
		t.Fatalf("idle arenas = %d, want 1", len(idle))
	}
	next := m6Parse(t, p, "package p\n")
	next.Release()
}

//nolint:gocognit // contract matrix test: one subtest per input-failure channel.
func TestSourceErrorPropagationAndContractViolations(t *testing.T) {
	l := loadGrammar(t)
	text := "package p\nfunc f() { x := 1 + 2 }\n"
	t.Run("host sentinel wrapped", func(t *testing.T) {
		hostErr := errors.New("host read failure")
		p := New(l, nil)
		src := &hookSource{data: []byte(text)}
		src.onRead = func(int64, int) ([]byte, error) { return nil, hostErr }
		tr, err := p.Parse(context.Background(), src, nil)
		if tr != nil || !errors.Is(err, hostErr) {
			t.Fatalf("Parse = (%v, %v), want (nil, errors.Is hostErr)", tr, err)
		}
		if idle := m6Idle(p); len(idle) != 1 {
			t.Fatalf("idle arenas = %d, want 1", len(idle))
		} else if tl, ac := idle[0].Owners(); tl != 0 || ac != 0 {
			t.Fatalf("owners = %d/%d, want 0/0", tl, ac)
		}
		next := m6Parse(t, p, text)
		next.Release()
	})
	t.Run("empty chunk below total", func(t *testing.T) {
		p := New(l, nil)
		src := &hookSource{data: []byte(text)}
		src.onRead = func(int64, int) ([]byte, error) { return nil, nil }
		tr, err := p.Parse(context.Background(), src, nil)
		if tr != nil || err == nil {
			t.Fatalf("Parse = (%v, %v), want error", tr, err)
		}
		if len(m6Idle(p)) != 1 {
			t.Fatalf("idle arenas = %d, want 1", len(m6Idle(p)))
		}
		next := m6Parse(t, p, text)
		next.Release()
	})
	t.Run("over-read chunk", func(t *testing.T) {
		p := New(l, nil)
		src := &hookSource{data: []byte(text)}
		src.onRead = func(_ int64, maxBytes int) ([]byte, error) {
			return make([]byte, maxBytes+1), nil
		}
		tr, err := p.Parse(context.Background(), src, nil)
		if tr != nil || err == nil {
			t.Fatalf("Parse = (%v, %v), want error", tr, err)
		}
		if len(m6Idle(p)) != 1 {
			t.Fatalf("idle arenas = %d, want 1", len(m6Idle(p)))
		}
		next := m6Parse(t, p, text)
		next.Release()
	})
	t.Run("negative total", func(t *testing.T) {
		p := New(l, nil)
		src := &hookSource{data: []byte(text), useTotal: true, total: -1}
		tr, err := p.Parse(context.Background(), src, nil)
		if tr != nil || err == nil {
			t.Fatalf("Parse = (%v, %v), want error", tr, err)
		}
		if src.readCalls.Load() != 0 {
			t.Fatalf("Read called %d times for negative TotalBytes", src.readCalls.Load())
		}
		if len(m6Idle(p)) != 1 {
			t.Fatalf("idle arenas = %d, want 1", len(m6Idle(p)))
		}
		next := m6Parse(t, p, text)
		next.Release()
	})
	t.Run("oversized total", func(t *testing.T) {
		p := New(l, nil)
		src := &hookSource{data: []byte(text), useTotal: true, total: math.MaxUint32 + 1}
		tr, err := p.Parse(context.Background(), src, nil)
		if tr != nil || err == nil {
			t.Fatalf("Parse = (%v, %v), want error", tr, err)
		}
		if src.readCalls.Load() != 0 {
			t.Fatalf("Read called %d times for oversized TotalBytes", src.readCalls.Load())
		}
		if len(m6Idle(p)) != 1 {
			t.Fatalf("idle arenas = %d, want 1", len(m6Idle(p)))
		}
		next := m6Parse(t, p, text)
		next.Release()
	})
	t.Run("incremental source error preserves old", func(t *testing.T) {
		hostErr := errors.New("incremental read failure")
		newText := text + "var after = 5\n"
		inEdit, _ := makeEdit([]byte(text), len(text), len(text), "var after = 5\n")
		pOld := New(l, nil)
		old := m6Parse(t, pOld, text)
		if err := old.Edit(inEdit); err != nil {
			t.Fatalf("Edit: %v", err)
		}
		oldSexp := old.Sexp()
		p := New(l, nil)
		src := &hookSource{data: []byte(newText)}
		src.onRead = func(int64, int) ([]byte, error) { return nil, hostErr }
		tr, err := p.Parse(context.Background(), src, old)
		if tr != nil || !errors.Is(err, hostErr) {
			t.Fatalf("Parse = (%v, %v), want (nil, hostErr)", tr, err)
		}
		if src.readCalls.Load() == 0 {
			t.Fatal("incremental parse did not read the source")
		}
		if old.Released() || old.Sexp() != oldSexp {
			t.Fatal("old tree changed by failed incremental parse")
		}
		if tl, ac := old.Arena().Owners(); tl != 1 || ac != 0 {
			t.Fatalf("owners = %d/%d, want 1/0", tl, ac)
		}
		old.Release()
	})
}

// --- §1.4 incremental language/nil/released validation ----------------------

func TestParseIncrementalOldTreeValidation(t *testing.T) {
	l1 := loadGrammar(t)
	l2 := loadGrammar(t)
	text := "package p\nvar a = 1\n"
	old := m6Parse(t, New(l1, nil), text)
	oldSexp := old.Sexp()
	p := New(l2, nil)
	tr, err := p.Parse(context.Background(), bytesSource(text), old)
	if tr != nil || !errors.Is(err, tree.ErrLanguageMismatch) {
		t.Fatalf("foreign old = (%v, %v), want (nil, ErrLanguageMismatch)", tr, err)
	}
	if old.Released() || old.Sexp() != oldSexp {
		t.Fatal("old tree changed by rejected incremental parse")
	}
	if tl, ac := old.Arena().Owners(); tl != 1 || ac != 0 {
		t.Fatalf("old owners = %d/%d, want 1/0", tl, ac)
	}
	if len(m6Idle(p)) != 0 {
		t.Fatal("arena touched for rejected foreign old tree")
	}
	// Zero internal tree -> ErrNilTree; released old -> ErrReleased.
	if tr, err := p.Parse(context.Background(), bytesSource(text), &tree.Tree{}); tr != nil || !errors.Is(err, tree.ErrNilTree) {
		t.Fatalf("zero old = (%v, %v), want (nil, ErrNilTree)", tr, err)
	}
	old.Release()
	if tr, err := p.Parse(context.Background(), bytesSource(text), old); tr != nil || !errors.Is(err, tree.ErrReleased) {
		t.Fatalf("released old = (%v, %v), want (nil, ErrReleased)", tr, err)
	}
	// nil old is a documented full parse.
	full := m6Parse(t, p, text)
	full.Release()
}

// TestParseIncrementalReleaseBetweenAcquireChecks forces a Release between the
// optimistic released check and the root/arena classification in
// acquireSession (REVIEW-006 delta F3). A racing Release must surface as
// tree.ErrReleased, never tree.ErrNilTree, and leave the arena recyclable; a
// zero tree still yields tree.ErrNilTree.
func TestParseIncrementalReleaseBetweenAcquireChecks(t *testing.T) {
	l := loadGrammar(t)
	doc := "package p\n"
	p := New(l, nil)
	// Zero old stays ErrNilTree with no hook involved.
	if tr, err := p.Parse(context.Background(), bytesSource(doc), &tree.Tree{}); tr != nil || !errors.Is(err, tree.ErrNilTree) {
		t.Fatalf("zero old = (%v, %v), want (nil, tree.ErrNilTree)", tr, err)
	}
	old := m6Parse(t, p, doc)
	arena := old.Arena()
	gen := arena.Gen()
	fired := false
	testAcquireOldHook = func() {
		if !fired {
			fired = true
			old.Release() // Release CAS lands between Released() and Root()
		}
	}
	defer func() { testAcquireOldHook = nil }()

	tr, err := p.Parse(context.Background(), bytesSource(doc), old)
	if !fired {
		t.Fatal("acquire hook did not run")
	}
	if tr != nil || !errors.Is(err, tree.ErrReleased) {
		t.Fatalf("Parse with Release between checks = (%v, %v), want (nil, tree.ErrReleased)", tr, err)
	}
	if errors.Is(err, tree.ErrNilTree) {
		t.Fatal("racing Release misclassified as ErrNilTree")
	}
	testAcquireOldHook = nil
	if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
		t.Fatalf("owners after released outcome = %d/%d, want 0/0", tl, ac)
	}
	if idle := m6Idle(p); len(idle) != 1 || idle[0] != arena || arena.Gen() != gen {
		t.Fatalf("arena disposition wrong: idle=%d gen=%d want %d", len(idle), arena.Gen(), gen)
	}
	next, err := timedParse(t, p, context.Background(), bytesSource(doc), nil)
	if err != nil {
		t.Fatalf("parse after released outcome: %v", err)
	}
	if next.Arena() != arena || arena.Gen() != gen+1 {
		t.Fatalf("recycler reuse failed: same=%v gen=%d want %d", next.Arena() == arena, arena.Gen(), gen+1)
	}
	m6SameFresh(t, l, next, doc)
	next.Release()
}

// --- §5 parse-level forced schedules, loops and red-proof target ------------

//nolint:gocognit,nestif // forced-schedule test: explicit phase assertions for both copy modes.
func TestParseForcedScheduleBeforeLockVsRelease(t *testing.T) {
	l := loadGrammar(t)
	base := "package p\nvar a = 1\n"
	baseBytes := []byte(base)
	edit, newText := makeEdit(baseBytes, len(baseBytes), len(baseBytes), "var b = 2\n")
	for _, withCopy := range []bool{false, true} {
		name := "noCopy"
		if withCopy {
			name += "/liveCopy"
		}
		t.Run(name, func(t *testing.T) {
			p := New(l, nil)
			old := m6Parse(t, p, base)
			arena := old.Arena()
			gen := arena.Gen()
			var liveCopy *tree.Tree
			if withCopy {
				liveCopy = old.Copy()
				if liveCopy == nil {
					t.Fatal("Copy returned nil")
				}
			}
			if err := old.Edit(edit); err != nil {
				t.Fatalf("Edit: %v", err)
			}
			entered, resume := make(chan struct{}), make(chan struct{})
			var once sync.Once
			reset := tree.SetTestYieldHook(func(pt tree.YieldPoint) {
				if pt == tree.YieldBeforeLock {
					once.Do(func() { close(entered); <-resume })
				}
			})
			defer reset()
			done := make(chan parseResult, 1)
			go func() {
				tr, err := p.Parse(context.Background(), bytesSource(string(newText)), old)
				done <- parseResult{tr: tr, err: err}
			}()
			waitCh(t, entered, "AcquireIncremental before lock")
			old.Release()
			if withCopy {
				if tl, ac := arena.Owners(); tl != 1 || ac != 0 || len(m6Idle(p)) != 0 {
					t.Fatalf("after old release with copy: owners=%d/%d idle=%d", tl, ac, len(m6Idle(p)))
				}
			} else {
				if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
					t.Fatalf("after old release: owners=%d/%d, want 0/0", tl, ac)
				}
				if idle := m6Idle(p); len(idle) != 1 || idle[0] != arena {
					t.Fatalf("arena not returned to recycler: idle=%d", len(idle))
				}
			}
			close(resume)
			var r parseResult
			select {
			case r = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("incremental Parse did not finish")
			}
			if r.tr != nil || !errors.Is(r.err, tree.ErrReleased) {
				t.Fatalf("incremental Parse = (%v, %v), want (nil, tree.ErrReleased)", r.tr, r.err)
			}
			if withCopy {
				if tl, ac := arena.Owners(); tl != 1 || ac != 0 {
					t.Fatalf("owners after released acquisition = %d/%d, want 1/0", tl, ac)
				}
				liveCopy.Release()
			}
			if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
				t.Fatalf("owners at end = %d/%d, want 0/0", tl, ac)
			}
			if arena.Gen() != gen {
				t.Fatalf("released acquisition reset the arena: gen %d -> %d", gen, arena.Gen())
			}
			if idle := m6Idle(p); len(idle) != 1 || idle[0] != arena {
				t.Fatalf("arena not in recycler: idle=%d", len(idle))
			}
			// Recycler reuse: a second parse takes and resets the idle arena.
			next, err := timedParse(t, p, context.Background(), bytesSource(string(newText)), nil)
			if err != nil {
				t.Fatalf("parse after release race: %v", err)
			}
			if next.Arena() != arena || arena.Gen() != gen+1 {
				t.Fatalf("recycler did not reuse/reset arena: same=%v gen=%d want %d", next.Arena() == arena, arena.Gen(), gen+1)
			}
			m6SameFresh(t, l, next, string(newText))
			next.Release()
			if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
				t.Fatalf("owners after use = %d/%d, want 0/0", tl, ac)
			}
		})
	}
}

//nolint:gocognit // forced-schedule test: explicit phase assertions for both copy modes.
func TestParseForcedScheduleAfterAcquireVsRelease(t *testing.T) {
	l := loadGrammar(t)
	base := "package p\nvar a = 1\n"
	baseBytes := []byte(base)
	edit, newText := makeEdit(baseBytes, len(baseBytes), len(baseBytes), "var b = 2\n")
	for _, withCopy := range []bool{false, true} {
		name := "noCopy"
		if withCopy {
			name += "/liveCopy"
		}
		t.Run(name, func(t *testing.T) {
			p := New(l, nil)
			old := m6Parse(t, p, base)
			arena := old.Arena()
			gen := arena.Gen()
			var liveCopy *tree.Tree
			if withCopy {
				liveCopy = old.Copy()
				if liveCopy == nil {
					t.Fatal("Copy returned nil")
				}
			}
			if err := old.Edit(edit); err != nil {
				t.Fatalf("Edit: %v", err)
			}
			acquired, resume, releaseAtLock := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var acqOnce, relOnce sync.Once
			reset := tree.SetTestYieldHook(func(pt tree.YieldPoint) {
				switch pt {
				case tree.YieldAfterAcquire:
					acqOnce.Do(func() { close(acquired); <-resume })
				case tree.YieldBeforeReleaseLock:
					relOnce.Do(func() { close(releaseAtLock) })
				default:
				}
			})
			defer reset()
			done := make(chan parseResult, 1)
			go func() {
				tr, err := p.Parse(context.Background(), bytesSource(string(newText)), old)
				done <- parseResult{tr: tr, err: err}
			}()
			waitCh(t, acquired, "AcquireIncremental after acquire")
			wantTrees := uint32(1)
			if withCopy {
				wantTrees++
			}
			if tl, ac := arena.Owners(); tl != wantTrees || ac != 1 {
				t.Fatalf("owners while paused after acquire = %d/%d, want %d/1", tl, ac, wantTrees)
			}
			relDone := make(chan struct{})
			go func() { defer close(relDone); old.Release() }()
			waitCh(t, releaseAtLock, "Release CAS before lock")
			if !old.Released() {
				t.Fatal("Release did not set released flag")
			}
			select {
			case <-relDone:
				t.Fatal("Release finished while parse held the arena mutex")
			default:
			}
			close(resume)
			var r parseResult
			select {
			case r = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("incremental Parse did not finish")
			}
			waitCh(t, relDone, "Release completion")
			if r.err != nil || r.tr == nil {
				t.Fatalf("incremental Parse = (%v, %v), want tree, nil", r.tr, r.err)
			}
			if r.tr.Arena() != arena {
				t.Fatal("incremental result did not reuse the old arena")
			}
			m6SameFresh(t, l, r.tr, string(newText))
			wantTrees = 1
			if withCopy {
				wantTrees++
			}
			if tl, ac := arena.Owners(); tl != wantTrees || ac != 0 {
				t.Fatalf("owners after parse+release = %d/%d, want %d/0", tl, ac, wantTrees)
			}
			if len(m6Idle(p)) != 0 {
				t.Fatal("arena recycled while result tree or copy is live")
			}
			if withCopy {
				liveCopy.Release()
			}
			r.tr.Release()
			if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
				t.Fatalf("owners at end = %d/%d, want 0/0", tl, ac)
			}
			if idle := m6Idle(p); len(idle) != 1 || idle[0] != arena || arena.Gen() != gen {
				t.Fatalf("arena disposition wrong: idle=%d gen=%d want %d", len(idle), arena.Gen(), gen)
			}
			next, err := timedParse(t, p, context.Background(), bytesSource(string(newText)), nil)
			if err != nil {
				t.Fatalf("parse after use: %v", err)
			}
			if next.Arena() != arena || arena.Gen() != gen+1 {
				t.Fatal("recycler did not reuse/reset arena")
			}
			m6SameFresh(t, l, next, string(newText))
			next.Release()
		})
	}
}

func editTail(base []byte, tail string) (tree.InputEdit, []byte) {
	return makeEdit(base, len(base), len(base), tail)
}

// TestLeaseAdversarialLoops runs ParseIncremental, Copy and Edit against the
// final Release under both forced schedules (before lock and after acquire),
// with and without another live Copy, and checks recycler reuse after every
// iteration (no resurrection, no panic, exact outcomes, clean next parse).
func TestLeaseAdversarialLoops(t *testing.T) {
	l := loadGrammar(t)
	base := "package p\nvar a = 1\n"
	baseBytes := []byte(base)
	parseEdit, parseNew := editTail(baseBytes, "var b = 2\n")
	copyEdit, _ := editTail(baseBytes, "var c = 3\n")
	ops := []string{"ParseIncremental", "Copy", "Edit"}
	schedules := []string{"beforeLock", "afterAcquire"}
	for rep := 0; rep < 2; rep++ {
		for _, op := range ops {
			for _, sched := range schedules {
				for _, withCopy := range []bool{false, true} {
					name := fmt.Sprintf("%s/%s/noCopy/r%d", op, sched, rep)
					if withCopy {
						name = fmt.Sprintf("%s/%s/liveCopy/r%d", op, sched, rep)
					}
					t.Run(name, func(t *testing.T) {
						runLeaseIteration(t, l, base, parseEdit, string(parseNew), copyEdit, op, sched, withCopy)
					})
				}
			}
		}
	}
}

//nolint:gocognit // adversarial lease loop iteration: schedule/op matrix assertions.
func runLeaseIteration(
	t *testing.T,
	l *lang.Language,
	base string,
	parseEdit tree.InputEdit,
	parseNew string,
	copyEdit tree.InputEdit,
	op, sched string,
	withCopy bool,
) {
	t.Helper()
	p := New(l, nil)
	old := m6Parse(t, p, base)
	arena := old.Arena()
	gen := arena.Gen()
	oldSexp := old.Sexp()
	var extra *tree.Tree
	if withCopy {
		extra = old.Copy()
		if extra == nil {
			t.Fatal("Copy returned nil")
		}
	}
	if op == "ParseIncremental" {
		if err := old.Edit(parseEdit); err != nil {
			t.Fatalf("Edit: %v", err)
		}
	}
	entered, resume, releaseAtLock := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var enterOnce, relOnce sync.Once
	reset := tree.SetTestYieldHook(func(pt tree.YieldPoint) {
		switch sched {
		case "beforeLock":
			if pt == tree.YieldBeforeLock {
				enterOnce.Do(func() { close(entered); <-resume })
			}
		default:
			switch pt {
			case tree.YieldAfterAcquire:
				enterOnce.Do(func() { close(entered); <-resume })
			case tree.YieldBeforeReleaseLock:
				relOnce.Do(func() { close(releaseAtLock) })
			default:
			}
		}
	})
	defer reset()

	type opOut struct {
		tr  *tree.Tree
		err error
	}
	runOp := func() opOut {
		switch op {
		case "ParseIncremental":
			tr, err := p.Parse(context.Background(), bytesSource(parseNew), old)
			return opOut{tr, err}
		case "Copy":
			return opOut{tr: old.Copy()}
		default:
			return opOut{err: old.Edit(copyEdit)}
		}
	}
	done := make(chan opOut, 1)
	go func() { done <- runOp() }()
	waitCh(t, entered, "operation yield point")

	var relDone chan struct{}
	if sched == "beforeLock" {
		old.Release()
		close(resume)
	} else {
		relDone = make(chan struct{})
		go func() { defer close(relDone); old.Release() }()
		waitCh(t, releaseAtLock, "Release CAS before lock")
		close(resume)
	}
	var out opOut
	select {
	case out = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("operation did not finish")
	}
	if relDone != nil {
		waitCh(t, relDone, "Release completion")
	}
	if !old.Released() {
		t.Fatal("old tree not released")
	}
	switch {
	case sched == "beforeLock":
		switch op {
		case "ParseIncremental":
			if out.tr != nil || !errors.Is(out.err, tree.ErrReleased) {
				t.Fatalf("ParseIncremental = (%v, %v), want (nil, ErrReleased)", out.tr, out.err)
			}
		case "Copy":
			if out.tr != nil || out.err != nil {
				t.Fatalf("Copy = (%v, %v), want (nil, nil)", out.tr, out.err)
			}
		default:
			if !errors.Is(out.err, tree.ErrReleased) {
				t.Fatalf("Edit = %v, want ErrReleased", out.err)
			}
		}
	case op == "ParseIncremental":
		if out.err != nil || out.tr == nil {
			t.Fatalf("ParseIncremental = (%v, %v), want tree, nil", out.tr, out.err)
		}
		m6SameFresh(t, l, out.tr, parseNew)
	case op == "Copy":
		if out.err != nil || out.tr == nil {
			t.Fatalf("Copy = (%v, %v), want copy, nil", out.tr, out.err)
		}
		if out.tr.Sexp() != oldSexp {
			t.Fatalf("copy sexp = %q, want %q", out.tr.Sexp(), oldSexp)
		}
	default:
		if out.err != nil {
			t.Fatalf("Edit = %v, want nil", out.err)
		}
	}
	if extra != nil {
		extra.Release()
	}
	if out.tr != nil {
		out.tr.Release()
	}
	if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
		t.Fatalf("owners after iteration = %d/%d, want 0/0", tl, ac)
	}
	if idle := m6Idle(p); len(idle) != 1 || idle[0] != arena || arena.Gen() != gen {
		t.Fatalf("arena disposition wrong: idle=%d gen=%d want %d", len(idle), arena.Gen(), gen)
	}
	next, err := timedParse(t, p, context.Background(), bytesSource(base), nil)
	if err != nil {
		t.Fatalf("parse after iteration: %v", err)
	}
	if next.Arena() != arena || arena.Gen() != gen+1 {
		t.Fatalf("recycler reuse failed: same=%v gen=%d want %d", next.Arena() == arena, arena.Gen(), gen+1)
	}
	m6SameFresh(t, l, next, base)
	next.Release()
}

var _ lex.Source = (*hookSource)(nil)
