package tree

import (
	"github.com/viridarius/treesitter/internal/lang"
)

// Session is one parse call's ownership of an arena (ADR-001 amendment §5):
// on creation the arena writer mutex is held and the arena carries one
// active-operation lease. The caller ends the session with exactly one of
// FinishSuccess (the active lease becomes the result Tree's lease in one
// atomic step) or FinishError (the active lease is dropped and, when the
// combined ownership reaches zero, the arena returns to the session's
// recycler after the mutex is released). A Session is not safe for concurrent
// use; the writer mutex may be released and reacquired through Arena's Lock
// and Unlock to run a host callback.
type Session struct {
	a        *Arena
	recycler *Recycler
	borrow   Handle
}

// AcquireFresh returns a Session on a locked arena taken from r's idle cache
// (reset, generation incremented) or freshly allocated, with one active
// operation lease. The returned arena's writer mutex is held.
func (r *Recycler) AcquireFresh() *Session {
	var a *Arena
	if idle := r.take(); idle != nil {
		a = idle
		a.mu.Lock()
		if a.owners.Load() != 0 {
			a.mu.Unlock()
			panic("tree: taken arena is not idle")
		}
		a.resetLocked() // reset only at zero combined count
		a.owners.Add(ownerActiveUnit)
		r.resetCount.Add(1)
	} else {
		a = r.newArena()
		a.owners.Add(ownerActiveUnit)
		a.mu.Lock()
	}
	return &Session{a: a, recycler: r}
}

// AcquireIncremental borrows t for an incremental parse. §5 ordering: the
// arena writer mutex is taken first, t's released flag is re-read under the
// mutex, and only then is an active-operation lease added and t's root
// retained; the returned Session holds the locked arena (BorrowedRoot is the
// retained root handle). On ErrReleased nothing was retained and the mutex is
// not held. r is the performing parser's recycler, used when the error path
// drops the last owner.
func (t *Tree) AcquireIncremental(r *Recycler) (*Session, error) {
	if t == nil {
		return nil, ErrNilTree
	}
	a := t.arena
	root := t.root
	if a == nil || root == 0 {
		return nil, ErrNilTree
	}
	yield(YieldBeforeLock)
	a.mu.Lock()
	released := t.released.Load()
	yield(YieldAfterRecheck)
	if released {
		a.mu.Unlock()
		return nil, ErrReleased
	}
	a.owners.Add(ownerActiveUnit)
	a.Retain(root)
	yield(YieldAfterAcquire)
	return &Session{a: a, recycler: r, borrow: root}, nil
}

// Arena returns the session's arena (the writer mutex is held exactly while
// the session owns it, except across an explicit Unlock/Lock host-callback
// window).
func (s *Session) Arena() *Arena { return s.a }

// BorrowedRoot returns the retained old-tree root handle (0 for a fresh
// session). The caller must release the parse's use of it through the arena
// before FinishSuccess/FinishError runs; the root retention then drops with
// the session's parse bookkeeping.
func (s *Session) BorrowedRoot() Handle { return s.borrow }

// FinishSuccess transfers the active lease to a new result Tree owning the
// arena (active -1, tree +1 in one atomic step), folds diagnostic counters
// and unlocks the writer mutex. The session must not be used afterwards.
func (s *Session) FinishSuccess(root Handle, language *lang.Language, diag *DiagStats) *Tree {
	a := s.a
	a.owners.Add(ownerTreeUnit - ownerActiveUnit)
	if diag != nil {
		a.addDiag(diag)
	}
	t := &Tree{root: root, language: language, arena: a, recycler: s.recycler}
	a.mu.Unlock()
	s.a = nil
	return t
}

// FinishError drops the active-operation lease, folds diagnostic counters,
// unlocks the writer mutex and returns the arena to the session's recycler
// when the combined ownership reached zero. The session must not be used
// afterwards.
func (s *Session) FinishError(diag *DiagStats) {
	a := s.a
	zero := a.owners.Add(ownerReleaseActive) == 0
	if diag != nil {
		a.addDiag(diag)
	}
	a.mu.Unlock()
	s.a = nil
	if zero && s.recycler != nil {
		s.recycler.put(a)
	}
}
