// Package rectest gives each test of a rewritten package a record of its own.
//
// A rewriter puts [Start] first in the body of every test and fuzz target, and takes over each
// subtest registration with [Run]. Start takes the registration of the package the test belongs
// to, which is what names the package in the test's record; a subtest takes its package from the
// record of the test around it. An example function takes no testing value, so it can hold no
// record and runs whatever a decision says about the tests beside it.
//
// This package is linked into test targets alone. The hook that holds the records,
// github.com/sjawhar/legion/tools/incremental/gotests/reusego/rechook, is linked into every rewritten package and
// imports no testing code.
package rectest

import (
	"testing"

	"github.com/sjawhar/legion/tools/incremental/gotests/reusego/rechook"
)

// Start gives t a record of its own, holding every declaration that runs from here until t and
// its cleanups are done, and in the goroutines they start. The record ends in a cleanup
// registered now, before any the test registers later and so running after all of them: a
// declaration a cleanup runs is in the record, and a failure a cleanup causes is in the result.
// Once t is done, the record of the test around it, where there is one, is the record again.
//
// p is the registration of the package the test belongs to, and nil for a subtest. Start must be
// called from the goroutine the testing package runs t on, which is the goroutine of the test's
// own body.
func Start(p *rechook.Pkg, t testing.TB) {
	t.Cleanup(rechook.Enter(p, t.Name(), func() rechook.Result {
		switch {
		case t.Failed():
			return rechook.Fail
		case t.Skipped():
			return rechook.Skip
		default:
			return rechook.Pass
		}
	}))
}

// Run registers and runs a subtest with a record of its own, and otherwise does what t.Run does,
// including what it reports, the file and line it reports it at, and when it returns.
//
// Both functions Run puts between the test and its subtest are helpers, because the testing
// package looks past a helper for the line to report, up through the call that registered the
// subtest.
func Run(t *testing.T, name string, f func(*testing.T)) bool {
	t.Helper()
	return t.Run(name, func(t *testing.T) {
		t.Helper()
		Start(nil, t)
		f(t)
	})
}
