package tree

// YieldPoint identifies a synchronization point of the lease-acquisition /
// Release ordering (ADR-001 amendment §5) where a test may switch goroutines
// deterministically.
type YieldPoint uint8

const (
	// YieldBeforeLock is point (a): an acquisition is about to take the arena
	// writer mutex.
	YieldBeforeLock YieldPoint = iota
	// YieldAfterRecheck is point (b): an acquisition holds the writer mutex and
	// has just re-read the tree's released flag.
	YieldAfterRecheck
	// YieldBeforeReleaseLock is point (c): Release has set the released flag
	// (CAS) and is about to take the writer mutex.
	YieldBeforeReleaseLock
	// YieldAfterAcquire is point (d): an acquisition holds the writer mutex and
	// has installed its lease and root retain (or applied its edit), and is
	// about to release the mutex or hand the locked arena to the parse session.
	YieldAfterAcquire
)

// testYieldHook is invoked at each YieldPoint by the §5 acquisition and Release
// paths. It is nil in production; same-module tests install a hook through
// SetTestYieldHook to force adversarial schedules. Tests using it must not run
// in parallel with each other.
var testYieldHook func(YieldPoint)

func yield(p YieldPoint) {
	if testYieldHook != nil {
		testYieldHook(p)
	}
}

// SetTestYieldHook installs a deterministic yield hook for the §5 ordering
// tests and returns a function that restores the previous hook. It is internal
// test support only: production code never calls it, and the hook is nil by
// default.
func SetTestYieldHook(hook func(YieldPoint)) (reset func()) {
	prev := testYieldHook
	testYieldHook = hook
	return func() { testYieldHook = prev }
}
