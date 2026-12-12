// Package testcleanup registers a test's cleanup so that the test stops holding what the cleanup
// captured once the cleanup has run.
//
// A test's own t.Cleanup does not: testing runs a cleanup by shortening the test's slice of them
// (common.runCleanup, `c.cleanups = c.cleanups[:last]`), which leaves the closure in the slice's
// backing array, and it keeps a parallel test's *T in its parent's list of parallel subtests until
// every one of them has ended. For a top-level parallel test that parent is the test binary's root,
// so a finished test's cleanups, and the service, document or connection each one captured, stay
// live until the binary's last parallel test ends.
//
// Add wraps the cleanup in one that drops its reference to it once it has run, so the closure
// testing keeps holds nothing. It is an ordinary package rather than a _test.go file because Go
// cannot share test-only code across packages.
package testcleanup

import (
	"sync"
	"testing"
)

// Add registers f with tb's active Scope, or otherwise to run when tb and its subtests end,
// and drops the registration's reference to f once it has run.
func Add(tb testing.TB, f func()) {
	cleanup := func() {
		run := f
		f = nil
		run()
	}
	scopes.Lock()
	if scope := scopes.byTest[tb]; scope != nil {
		scope.steps = append(scope.steps, cleanup)
		scopes.Unlock()
		return
	}
	scopes.Unlock()
	tb.Cleanup(cleanup)
}

// Scope makes subsequent Add calls for tb belong to a shorter lifetime, without a subtest
// that -run can omit. The returned drain runs its cleanups last first, including nested scopes
// and registrations made during cleanup, once. It also runs when tb ends if not drained earlier.
// Defer the drain so that setup failure or runtime.Goexit cannot leave its resources open.
// Scope does not cancel tb's context; a fixture with its own lifetime cancels it before draining.
func Scope(tb testing.TB) func() {
	tb.Helper()
	scope := &cleanupScope{test: tb}
	Add(tb, scope.drain)
	scopes.Lock()
	if scopes.byTest == nil {
		scopes.byTest = make(map[testing.TB]*cleanupScope)
	}
	scope.parent = scopes.byTest[tb]
	scopes.byTest[tb] = scope
	scopes.Unlock()
	return scope.drain
}

type cleanupScope struct {
	test     testing.TB
	parent   *cleanupScope
	steps    []func()
	draining bool
	closed   bool
}

var scopes struct {
	sync.Mutex
	byTest map[testing.TB]*cleanupScope
}

func (scope *cleanupScope) drain() {
	scopes.Lock()
	if scope.closed || scope.draining {
		scopes.Unlock()
		return
	}
	for inner := scopes.byTest[scope.test]; inner != scope; inner = inner.parent {
		if inner.draining {
			scopes.Unlock()
			return
		}
	}
	scope.draining = true
	scopes.Unlock()
	// A cleanup can leave through Goexit or panic before the loop reaches its remaining steps.
	defer func() {
		scopes.Lock()
		scope.draining = false
		scopes.Unlock()
		scope.drain()
	}()
	for {
		scopes.Lock()
		if inner := scopes.byTest[scope.test]; inner != scope {
			scopes.Unlock()
			inner.drain()
			continue
		}
		last := len(scope.steps) - 1
		if last < 0 {
			if scope.parent == nil {
				delete(scopes.byTest, scope.test)
			} else {
				scopes.byTest[scope.test] = scope.parent
			}
			scope.test, scope.parent, scope.steps = nil, nil, nil
			scope.closed = true
			scopes.Unlock()
			return
		}
		step := scope.steps[last]
		scope.steps[last] = nil
		scope.steps = scope.steps[:last]
		scopes.Unlock()
		step()
	}
}
