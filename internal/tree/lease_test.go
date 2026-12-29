package tree

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/text"
)

func leaseEdit() InputEdit {
	return InputEdit{
		StartByte: 1, OldEndByte: 1, NewEndByte: 2,
		StartPoint: pt(0, 1), OldEndPoint: pt(0, 1), NewEndPoint: pt(0, 2),
	}
}

// TestForcedScheduleBeforeLockVsRelease exercises the §5 acquisition point (a):
// an acquisition paused before taking the writer mutex while Release completes
// (CAS, lock, drop, combined ownership zero, recycler put). Every acquisition
// must then observe the released flag under the mutex and return its exact
// released outcome without touching the idle arena; a later fresh acquisition
// takes and resets the arena.
//
//nolint:gocognit,nestif // forced-schedule test matrix for all acquisition operations and copy modes.
func TestForcedScheduleBeforeLockVsRelease(t *testing.T) {
	l := loadGrammar(t)
	ops := []struct {
		name string
		run  func(old *Tree, rec *Recycler) error
	}{
		{"Copy", func(old *Tree, _ *Recycler) error {
			if cp := old.Copy(); cp != nil {
				cp.Release()
				return errors.New("Copy succeeded on a released tree")
			}
			return nil
		}},
		{"Edit", func(old *Tree, _ *Recycler) error {
			if err := old.Edit(leaseEdit()); !errors.Is(err, ErrReleased) {
				return fmt.Errorf("Edit error = %w, want ErrReleased", err)
			}
			return nil
		}},
		{"EditAll", func(old *Tree, _ *Recycler) error {
			if err := old.EditAll(leaseEdit()); !errors.Is(err, ErrReleased) {
				return fmt.Errorf("EditAll error = %w, want ErrReleased", err)
			}
			return nil
		}},
		{"AcquireIncremental", func(old *Tree, rec *Recycler) error {
			if _, err := old.AcquireIncremental(rec); !errors.Is(err, ErrReleased) {
				return fmt.Errorf("AcquireIncremental error = %w, want ErrReleased", err)
			}
			return nil
		}},
	}
	for _, withCopy := range []bool{false, true} {
		for _, op := range ops {
			name := op.name
			if withCopy {
				name += "/liveCopy"
			}
			t.Run(name, func(t *testing.T) {
				rec := NewRecycler()
				old := makeTestTree(t, l, rec)
				arena := old.Arena()
				gen := arena.Gen()
				var liveCopy *Tree
				if withCopy {
					liveCopy = old.Copy()
					if liveCopy == nil {
						t.Fatal("Copy returned nil")
					}
				}
				entered := make(chan struct{})
				resume := make(chan struct{})
				var once sync.Once
				reset := SetTestYieldHook(func(p YieldPoint) {
					if p == YieldBeforeLock {
						once.Do(func() { close(entered); <-resume })
					}
				})
				defer reset()
				done := make(chan error, 1)
				go func() { done <- op.run(old, rec) }()
				<-entered
				old.Release()
				if withCopy {
					// The live copy's lease keeps the arena out of the recycler.
					if tl, ac := arena.Owners(); tl != 1 || ac != 0 {
						t.Errorf("owners with live copy = %d/%d, want 1/0", tl, ac)
					}
					if len(rec.Idle()) != 0 {
						t.Error("arena recycled while a copy is live")
					}
				} else {
					if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
						t.Errorf("owners after release = %d/%d, want 0/0", tl, ac)
					}
					idle := rec.Idle()
					if len(idle) != 1 || idle[0] != arena {
						t.Fatalf("released arena not in recycler: idle=%v", idle)
					}
				}
				close(resume)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if arena.Gen() != gen {
					t.Fatalf("released acquisition reset the arena: gen %d -> %d", gen, arena.Gen())
				}
				if withCopy {
					liveCopy.Release()
				}
				if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
					t.Fatalf("owners at end = %d/%d, want 0/0", tl, ac)
				}
				idle := rec.Idle()
				if len(idle) != 1 || idle[0] != arena {
					t.Fatalf("arena not returned to recycler: idle=%v", idle)
				}
				// A second acquisition takes and resets the arena cleanly.
				sess := rec.AcquireFresh()
				if sess.Arena() != arena {
					t.Fatal("recycler did not reuse the idle arena")
				}
				if arena.Gen() != gen+1 {
					t.Fatalf("acquired arena gen = %d, want %d", arena.Gen(), gen+1)
				}
				sess.FinishError(nil)
				if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
					t.Fatalf("owners after failed session = %d/%d, want 0/0", tl, ac)
				}
				if len(rec.Idle()) != 1 {
					t.Fatal("arena not returned after failed session")
				}
			})
		}
	}
}

// TestForcedScheduleReleaseCasBeforeLock exercises point (c): Release has set
// the released flag and is paused before its lock; acquisitions run against
// the same arena while the old lease is still held. They must observe the
// flag under the mutex and leave the arena untouched.
func TestForcedScheduleReleaseCasBeforeLock(t *testing.T) {
	l := loadGrammar(t)
	rec := NewRecycler()
	old := makeTestTree(t, l, rec)
	arena := old.Arena()
	gen := arena.Gen()
	atLock := make(chan struct{})
	resume := make(chan struct{})
	var once sync.Once
	reset := SetTestYieldHook(func(p YieldPoint) {
		if p == YieldBeforeReleaseLock {
			once.Do(func() { close(atLock); <-resume })
		}
	})
	defer reset()
	relDone := make(chan struct{})
	go func() { defer close(relDone); old.Release() }()
	<-atLock

	if cp := old.Copy(); cp != nil {
		t.Error("Copy acquired an arena after the released CAS")
	}
	if err := old.Edit(leaseEdit()); !errors.Is(err, ErrReleased) {
		t.Errorf("Edit error = %v, want ErrReleased", err)
	}
	if err := old.EditAll(leaseEdit()); !errors.Is(err, ErrReleased) {
		t.Errorf("EditAll error = %v, want ErrReleased", err)
	}
	if _, err := old.AcquireIncremental(rec); !errors.Is(err, ErrReleased) {
		t.Errorf("AcquireIncremental error = %v, want ErrReleased", err)
	}
	if tl, ac := arena.Owners(); tl != 1 || ac != 0 {
		t.Errorf("acquisitions changed ownership while Release was paused: %d/%d", tl, ac)
	}
	close(resume)
	<-relDone
	if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
		t.Fatalf("owners after Release = %d/%d, want 0/0", tl, ac)
	}
	old.Release() // idempotent
	if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
		t.Fatalf("second Release changed ownership: %d/%d", tl, ac)
	}
	idle := rec.Idle()
	if len(idle) != 1 || idle[0] != arena || arena.Gen() != gen {
		t.Fatalf("arena disposition wrong: idle=%v gen=%d (want %d)", idle, arena.Gen(), gen)
	}
	sess := rec.AcquireFresh()
	if sess.Arena() != arena || arena.Gen() != gen+1 {
		t.Fatal("arena not reused/reset after release")
	}
	sess.FinishError(nil)
}

// TestForcedScheduleAfterAcquireVsRelease exercises point (d): an acquisition
// paused after installing its lease and root retain (holding the writer mutex)
// while Release performs its CAS and blocks on the mutex. Release must not
// reach zero ownership, and the acquired result stays valid.
//
//nolint:gocognit // forced-schedule test matrix for Copy/Edit/AcquireIncremental at point (d).
func TestForcedScheduleAfterAcquireVsRelease(t *testing.T) {
	l := loadGrammar(t)

	t.Run("Copy", func(t *testing.T) {
		rec := NewRecycler()
		old := makeTestTree(t, l, rec)
		arena := old.Arena()
		acquired, resume, releaseAtLock := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var acqOnce, relOnce sync.Once
		reset := SetTestYieldHook(func(p YieldPoint) {
			switch p {
			case YieldAfterAcquire:
				acqOnce.Do(func() { close(acquired); <-resume })
			case YieldBeforeReleaseLock:
				relOnce.Do(func() { close(releaseAtLock) })
			default:
			}
		})
		defer reset()
		var cp *Tree
		done := make(chan struct{})
		go func() { defer close(done); cp = old.Copy() }()
		<-acquired
		relDone := make(chan struct{})
		go func() { defer close(relDone); old.Release() }()
		<-releaseAtLock
		close(resume)
		<-done
		<-relDone
		if cp == nil {
			t.Fatal("Copy returned nil")
		}
		if tl, ac := arena.Owners(); tl != 1 || ac != 0 {
			t.Fatalf("owners after old release = %d/%d, want 1/0", tl, ac)
		}
		if len(rec.Idle()) != 0 {
			t.Fatal("arena recycled while the copy is live")
		}
		if cp.RootNode().Type() != "source_file" {
			t.Fatalf("copy root = %q", cp.RootNode().Type())
		}
		cp.Release()
		if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
			t.Fatalf("owners after copy release = %d/%d, want 0/0", tl, ac)
		}
		if idle := rec.Idle(); len(idle) != 1 || idle[0] != arena {
			t.Fatalf("arena not returned: idle=%v", idle)
		}
	})

	t.Run("Edit", func(t *testing.T) {
		rec := NewRecycler()
		old := makeTestTree(t, l, rec)
		arena := old.Arena()
		acquired, resume, releaseAtLock := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var acqOnce, relOnce sync.Once
		reset := SetTestYieldHook(func(p YieldPoint) {
			switch p {
			case YieldAfterAcquire:
				acqOnce.Do(func() { close(acquired); <-resume })
			case YieldBeforeReleaseLock:
				relOnce.Do(func() { close(releaseAtLock) })
			default:
			}
		})
		defer reset()
		var editErr error
		done := make(chan struct{})
		go func() { defer close(done); editErr = old.Edit(leaseEdit()) }()
		<-acquired
		relDone := make(chan struct{})
		go func() { defer close(relDone); old.Release() }()
		<-releaseAtLock
		close(resume)
		<-done
		<-relDone
		if editErr != nil {
			t.Fatalf("Edit = %v, want nil", editErr)
		}
		if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
			t.Fatalf("owners after edit+release = %d/%d, want 0/0", tl, ac)
		}
		if idle := rec.Idle(); len(idle) != 1 || idle[0] != arena {
			t.Fatalf("arena not returned: idle=%v", idle)
		}
		// The arena is reusable: a fresh tree is built without corruption.
		nt := makeTestTree(t, l, rec)
		if nt.Sexp() != "(source_file (identifier) (identifier))" {
			t.Fatalf("arena corrupted after edit/release race: %q", nt.Sexp())
		}
		nt.Release()
	})

	t.Run("AcquireIncremental", func(t *testing.T) {
		rec := NewRecycler()
		old := makeTestTree(t, l, rec)
		arena := old.Arena()
		acquired, resume, releaseAtLock := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var acqOnce, relOnce sync.Once
		reset := SetTestYieldHook(func(p YieldPoint) {
			switch p {
			case YieldAfterAcquire:
				acqOnce.Do(func() { close(acquired); <-resume })
			case YieldBeforeReleaseLock:
				relOnce.Do(func() { close(releaseAtLock) })
			default:
			}
		})
		defer reset()
		var resTree *Tree
		var opErr error
		done := make(chan struct{})
		go func() {
			defer close(done)
			sess, err := old.AcquireIncremental(rec)
			if err != nil {
				opErr = err
				return
			}
			a := sess.Arena()
			sym := l.SymbolForName("identifier", true)
			ln1 := text.Length{Bytes: 1, Extent: text.Point{Row: 0, Column: 1}}
			leaf := a.NewLeaf(l, sym, text.LengthZero(), ln1, 0, 1, false, false, false, false)
			root := a.NewNode(l, l.SymbolForName("source_file", true), []Handle{leaf}, 0)
			a.Release(sess.BorrowedRoot())
			resTree = sess.FinishSuccess(root, l, nil)
		}()
		<-acquired
		relDone := make(chan struct{})
		go func() { defer close(relDone); old.Release() }()
		<-releaseAtLock
		close(resume)
		<-done
		<-relDone
		if opErr != nil {
			t.Fatalf("AcquireIncremental: %v", opErr)
		}
		if resTree == nil {
			t.Fatal("nil result tree")
		}
		if tl, ac := arena.Owners(); tl != 1 || ac != 0 {
			t.Fatalf("owners after incremental result = %d/%d, want 1/0", tl, ac)
		}
		if got, want := resTree.Sexp(), "(source_file (identifier))"; got != want {
			t.Fatalf("result sexp = %q, want %q", got, want)
		}
		resTree.Release()
		if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
			t.Fatalf("owners after result release = %d/%d, want 0/0", tl, ac)
		}
		if idle := rec.Idle(); len(idle) != 1 || idle[0] != arena {
			t.Fatalf("arena not returned: idle=%v", idle)
		}
	})
}

// TestForcedScheduleAfterAcquireWithLiveCopy is the point (d) schedule with a
// second live Copy: Release of the old tree drops only its own lease.
func TestForcedScheduleAfterAcquireWithLiveCopy(t *testing.T) {
	l := loadGrammar(t)
	rec := NewRecycler()
	old := makeTestTree(t, l, rec)
	arena := old.Arena()
	live := old.Copy()
	acquired, resume, releaseAtLock := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var acqOnce, relOnce sync.Once
	reset := SetTestYieldHook(func(p YieldPoint) {
		switch p {
		case YieldAfterAcquire:
			acqOnce.Do(func() { close(acquired); <-resume })
		case YieldBeforeReleaseLock:
			relOnce.Do(func() { close(releaseAtLock) })
		default:
		}
	})
	defer reset()
	var cp *Tree
	done := make(chan struct{})
	go func() { defer close(done); cp = old.Copy() }()
	<-acquired
	relDone := make(chan struct{})
	go func() { defer close(relDone); old.Release() }()
	<-releaseAtLock
	close(resume)
	<-done
	<-relDone
	if cp == nil {
		t.Fatal("Copy returned nil")
	}
	if tl, ac := arena.Owners(); tl != 2 || ac != 0 {
		t.Fatalf("owners after second Copy + old release = %d/%d, want 2/0", tl, ac)
	}
	cp.Release()
	live.Release()
	if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
		t.Fatalf("owners at end = %d/%d, want 0/0", tl, ac)
	}
	if idle := rec.Idle(); len(idle) != 1 || idle[0] != arena {
		t.Fatalf("arena not returned: idle=%v", idle)
	}
}

// recheckAcqResult is the settled outcome of one §5 acquisition operation in
// the point-(b) schedule tests.
type recheckAcqResult struct {
	err    error
	cp     *Tree
	tree   *Tree
	digest string
}

type recheckAcqOp struct {
	name string
	run  func(old *Tree, rec *Recycler) recheckAcqResult
}

func recheckAcqOps(l *lang.Language) []recheckAcqOp {
	return []recheckAcqOp{
		{"Copy", func(old *Tree, _ *Recycler) recheckAcqResult {
			return recheckAcqResult{cp: old.Copy()}
		}},
		{"Edit", func(old *Tree, _ *Recycler) recheckAcqResult {
			err := old.Edit(leaseEdit())
			digest := ""
			if err == nil {
				digest = old.Digest()
			}
			return recheckAcqResult{err: err, digest: digest}
		}},
		{"EditAll", func(old *Tree, _ *Recycler) recheckAcqResult {
			err := old.EditAll(leaseEdit())
			digest := ""
			if err == nil {
				digest = old.Digest()
			}
			return recheckAcqResult{err: err, digest: digest}
		}},
		{"AcquireIncremental", func(old *Tree, rec *Recycler) recheckAcqResult {
			sess, err := old.AcquireIncremental(rec)
			if err != nil {
				return recheckAcqResult{err: err}
			}
			a := sess.Arena()
			sym := l.SymbolForName("identifier", true)
			ln1 := text.Length{Bytes: 1, Extent: text.Point{Row: 0, Column: 1}}
			leaf := a.NewLeaf(l, sym, text.LengthZero(), ln1, 0, 1, false, false, false, false)
			root := a.NewNode(l, l.SymbolForName("source_file", true), []Handle{leaf}, 0)
			a.Release(sess.BorrowedRoot())
			return recheckAcqResult{tree: sess.FinishSuccess(root, l, nil)}
		}},
	}
}

// cleanupRecheckResult releases the tree a successful acquisition produced.
func cleanupRecheckResult(res recheckAcqResult) {
	if res.cp != nil {
		res.cp.Release()
	}
	if res.tree != nil {
		res.tree.Release()
	}
}

// checkRecheckSettled verifies the arena once old.Release and the acquisition
// have settled: expected owners, a valid acquisition result when one was
// produced, then full release into the recycler and a clean reuse (gen + 1).
func checkRecheckSettled(t *testing.T, rec *Recycler, arena *Arena, gen uint32, liveCopy *Tree, res recheckAcqResult, wantOwners uint32) {
	t.Helper()
	if got := arena.Gen(); got != gen {
		t.Fatalf("arena gen changed: %d -> %d", gen, got)
	}
	if tl, ac := arena.Owners(); tl != wantOwners || ac != 0 {
		t.Fatalf("owners = %d/%d, want %d/0", tl, ac, wantOwners)
	}
	if res.cp != nil && res.cp.RootNode().Type() != "source_file" {
		t.Fatalf("copy root = %q", res.cp.RootNode().Type())
	}
	if res.tree != nil && res.tree.Sexp() != "(source_file (identifier))" {
		t.Fatalf("incremental result sexp = %q", res.tree.Sexp())
	}
	cleanupRecheckResult(res)
	if liveCopy != nil {
		if liveCopy.RootNode().Type() != "source_file" {
			t.Fatal("live copy damaged")
		}
		liveCopy.Release()
	}
	if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
		t.Fatalf("owners after releasing results = %d/%d, want 0/0", tl, ac)
	}
	idle := rec.Idle()
	if len(idle) != 1 || idle[0] != arena {
		t.Fatalf("arena not returned to recycler: idle=%v", idle)
	}
	sess := rec.AcquireFresh()
	if sess.Arena() != arena || arena.Gen() != gen+1 {
		t.Fatalf("recycler reuse wrong: same arena=%v gen=%d want %d", sess.Arena() == arena, arena.Gen(), gen+1)
	}
	sess.FinishError(nil)
	if tl, ac := arena.Owners(); tl != 0 || ac != 0 {
		t.Fatalf("owners after fresh session = %d/%d, want 0/0", tl, ac)
	}
}

// awaitYieldPoint waits for a hook signal of a point-(b) schedule. If the
// acquisition finishes without ever reaching the point (a mutation that drops
// the under-lock recheck or its yield), or stalls, the test fails fast instead
// of blocking the suite.
func awaitYieldPoint(t *testing.T, ch <-chan struct{}, resCh <-chan recheckAcqResult, what string) {
	t.Helper()
	select {
	case <-ch:
	case res := <-resCh:
		t.Fatalf("acquisition finished before reaching %s (err=%v copy=%v tree=%v)", what, res.err, res.cp != nil, res.tree != nil)
	case <-time.After(5 * time.Second):
		t.Fatalf("acquisition did not reach %s within 5s", what)
	}
}

// TestForcedScheduleAfterRecheckVsRelease covers the mandatory §5 acquisition
// point (b): an acquisition holds the writer mutex and has just re-read the
// tree's released flag. Two deterministic schedules are forced for every
// acquisition operation (Copy, Edit, EditAll, AcquireIncremental), with and
// without a live Copy:
//
//   - releaseQueued: the acquisition paused at (b) has read released == false
//     while a competing Release sets the flag (CAS) and blocks on the mutex;
//     the acquisition must then install its ownership before Release can drop
//     the old lease, so the arena never reaches zero under it and the result
//     (copy, applied edit, incremental session result) stays valid.
//   - releasedBeforeRecheck: the acquisition reaches (b) with released == true
//     (the competing Release set the flag first) and must install nothing and
//     return its exact released outcome.
//
// Each schedule ends with the arena returned to the recycler and reused with
// generation + 1.
//
//nolint:gocognit,nestif // forced-schedule matrix keeps both point-(b) schedules and all ops together for auditability.
func TestForcedScheduleAfterRecheckVsRelease(t *testing.T) {
	l := loadGrammar(t)
	ops := recheckAcqOps(l)

	for _, op := range ops {
		for _, withCopy := range []bool{false, true} {
			name := op.name + "/releaseQueued"
			if withCopy {
				name += "/liveCopy"
			}
			t.Run(name, func(t *testing.T) {
				rec := NewRecycler()
				old := makeTestTree(t, l, rec)
				arena := old.Arena()
				gen := arena.Gen()
				beforeDigest := old.Digest()
				wantInitial := uint32(1)
				var liveCopy *Tree
				if withCopy {
					wantInitial = 2
					liveCopy = old.Copy()
					if liveCopy == nil {
						t.Fatal("live Copy returned nil")
					}
				}
				entered := make(chan struct{})
				resume := make(chan struct{})
				releaseAtLock := make(chan struct{})
				var bOnce, cOnce sync.Once
				reset := SetTestYieldHook(func(p YieldPoint) {
					switch p {
					case YieldAfterRecheck:
						bOnce.Do(func() { close(entered); <-resume })
					case YieldBeforeReleaseLock:
						cOnce.Do(func() { close(releaseAtLock) })
					default:
					}
				})
				defer reset()

				resCh := make(chan recheckAcqResult, 1)
				go func() { resCh <- op.run(old, rec) }()
				awaitYieldPoint(t, entered, resCh, "point (b)")
				if tl, ac := arena.Owners(); tl != wantInitial || ac != 0 {
					t.Fatalf("owners at (b) = %d/%d, want %d/0", tl, ac, wantInitial)
				}
				relDone := make(chan struct{})
				go func() { defer close(relDone); old.Release() }()
				<-releaseAtLock
				// Release set the flag and waits on the mutex the acquisition
				// holds: the old lease is still counted and nothing new is owned.
				if tl, ac := arena.Owners(); tl != wantInitial || ac != 0 {
					t.Fatalf("owners with Release queued = %d/%d, want %d/0", tl, ac, wantInitial)
				}
				close(resume)
				res := <-resCh
				<-relDone

				wantOwners := uint32(0)
				if withCopy {
					wantOwners = 1
				}
				switch op.name {
				case "Copy":
					if res.cp == nil {
						t.Fatal("Copy returned nil after observing released == false at (b)")
					}
					wantOwners++
				case "Edit", "EditAll":
					if res.err != nil {
						t.Fatalf("%s = %v, want nil", op.name, res.err)
					}
					if res.digest == "" || res.digest == beforeDigest {
						t.Fatalf("%s did not apply while paused at (b)", op.name)
					}
				case "AcquireIncremental":
					if res.err != nil {
						t.Fatalf("AcquireIncremental = %v, want nil", res.err)
					}
					if res.tree == nil {
						t.Fatal("AcquireIncremental returned no tree")
					}
					wantOwners++
				default:
					t.Fatalf("unknown op %q", op.name)
				}
				checkRecheckSettled(t, rec, arena, gen, liveCopy, res, wantOwners)
			})
		}
	}

	for _, op := range ops {
		for _, withCopy := range []bool{false, true} {
			name := op.name + "/releasedBeforeRecheck"
			if withCopy {
				name += "/liveCopy"
			}
			if op.name == "Edit" || op.name == "EditAll" {
				t.Run(name, func(t *testing.T) {
					// Edit and EditAll check the released flag once before the
					// lock; park the operation at point (a) after that check, let
					// Release complete, then resume so the under-lock recheck at
					// (b) observes released == true.
					rec := NewRecycler()
					old := makeTestTree(t, l, rec)
					arena := old.Arena()
					gen := arena.Gen()
					var liveCopy *Tree
					if withCopy {
						liveCopy = old.Copy()
						if liveCopy == nil {
							t.Fatal("live Copy returned nil")
						}
					}
					atA, resumeA := make(chan struct{}), make(chan struct{})
					atB, resumeB := make(chan struct{}), make(chan struct{})
					var aOnce, bOnce sync.Once
					reset := SetTestYieldHook(func(p YieldPoint) {
						switch p {
						case YieldBeforeLock:
							aOnce.Do(func() { close(atA); <-resumeA })
						case YieldAfterRecheck:
							bOnce.Do(func() { close(atB); <-resumeB })
						default:
						}
					})
					defer reset()

					resCh := make(chan recheckAcqResult, 1)
					go func() { resCh <- op.run(old, rec) }()
					<-atA
					old.Release()
					wantOwners := uint32(0)
					if withCopy {
						wantOwners = 1
					}
					if tl, ac := arena.Owners(); tl != wantOwners || ac != 0 {
						t.Fatalf("owners after Release = %d/%d, want %d/0", tl, ac, wantOwners)
					}
					close(resumeA)
					awaitYieldPoint(t, atB, resCh, "point (b)")
					// The under-lock recheck observed released == true: nothing
					// was retained, leased or edited.
					if tl, ac := arena.Owners(); tl != wantOwners || ac != 0 {
						t.Fatalf("owners at (b) with released true = %d/%d, want %d/0", tl, ac, wantOwners)
					}
					if arena.Gen() != gen {
						t.Fatalf("arena reset before (b) returned: gen %d -> %d", gen, arena.Gen())
					}
					idle := rec.Idle()
					if withCopy {
						if len(idle) != 0 {
							t.Fatal("arena recycled while live copy exists")
						}
					} else if len(idle) != 1 || idle[0] != arena {
						t.Fatalf("released arena not idle at (b): idle=%v", idle)
					}
					close(resumeB)
					res := <-resCh
					if !errors.Is(res.err, ErrReleased) {
						t.Fatalf("%s at (b) error = %v, want ErrReleased", op.name, res.err)
					}
					if res.cp != nil || res.tree != nil || res.digest != "" {
						t.Fatalf("%s released outcome produced a result", op.name)
					}
					checkRecheckSettled(t, rec, arena, gen, liveCopy, res, wantOwners)
				})
				continue
			}
			t.Run(name, func(t *testing.T) {
				// Copy and AcquireIncremental have no pre-lock released shortcut:
				// park Release between its CAS and the mutex (point c); the
				// acquisition then takes the free mutex, rechecks released == true
				// and pauses at (b) before installing anything.
				rec := NewRecycler()
				old := makeTestTree(t, l, rec)
				arena := old.Arena()
				gen := arena.Gen()
				wantInitial := uint32(1)
				var liveCopy *Tree
				if withCopy {
					wantInitial = 2
					liveCopy = old.Copy()
					if liveCopy == nil {
						t.Fatal("live Copy returned nil")
					}
				}
				atC, resumeC := make(chan struct{}), make(chan struct{})
				atB, resumeB := make(chan struct{}), make(chan struct{})
				var cOnce, bOnce sync.Once
				reset := SetTestYieldHook(func(p YieldPoint) {
					switch p {
					case YieldBeforeReleaseLock:
						cOnce.Do(func() { close(atC); <-resumeC })
					case YieldAfterRecheck:
						bOnce.Do(func() { close(atB); <-resumeB })
					default:
					}
				})
				defer reset()

				relDone := make(chan struct{})
				go func() { defer close(relDone); old.Release() }()
				<-atC
				if tl, ac := arena.Owners(); tl != wantInitial || ac != 0 {
					t.Fatalf("owners after Release CAS = %d/%d, want %d/0", tl, ac, wantInitial)
				}
				resCh := make(chan recheckAcqResult, 1)
				go func() { resCh <- op.run(old, rec) }()
				awaitYieldPoint(t, atB, resCh, "point (b)")
				// Recheck observed released == true while holding the mutex;
				// the old lease is still counted (Release is parked before its
				// lock) and the acquisition installed nothing.
				if tl, ac := arena.Owners(); tl != wantInitial || ac != 0 {
					t.Fatalf("owners at (b) with released true = %d/%d, want %d/0", tl, ac, wantInitial)
				}
				close(resumeB)
				res := <-resCh
				if op.name == "Copy" {
					if res.cp != nil {
						t.Fatal("Copy acquired after the released CAS")
					}
				} else {
					if !errors.Is(res.err, ErrReleased) {
						t.Fatalf("AcquireIncremental = %v, want ErrReleased", res.err)
					}
					if res.tree != nil {
						t.Fatal("AcquireIncremental returned a tree after the released CAS")
					}
				}
				close(resumeC)
				<-relDone
				wantOwners := uint32(0)
				if withCopy {
					wantOwners = 1
				}
				checkRecheckSettled(t, rec, arena, gen, liveCopy, res, wantOwners)
			})
		}
	}
}
