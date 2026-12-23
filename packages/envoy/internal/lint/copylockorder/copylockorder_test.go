package copylockorder_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/copylockorder"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// The rule in the roots that hold each shape: the // want rows of the two main packages cmd/server
// and cmd/dispatch read the order through an if, a switch, a loop, a deferred call, a go
// statement, a function passed to a call, to time.AfterFunc, to the AfterFunc of the module's
// clock and of its fake, to the AfterFunc of a package AfterFuncPackages does not list and to a Go
// method, an interface call, a call through a variable and through a field, a literal, a branch
// that ends at its panic, an update of a pending row and a function that runs in a transaction of
// its own. The plant, a pending row cleared before the copy lock in docs' copiedAskSources, is
// reported by each of the three roots that hold docs, at docs' own line; a helper package no main
// package imports is reported by the test package that imports it, at the helper's line; and the
// same shape in that test's own _test.go file is not reported.
func TestEachRootReportsTheCopyLockTakenAfterAPendingRowOrAnEvent(t *testing.T) {
	t.Parallel()
	plant := "copylockorder: docs.copiedAskSources calls docs.lockProjectCopies, which takes the copy lock, after docs.clearSettlementPending, which takes a pending row (internal/dispatch/docs/docs.go:78:12)."
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), copylockorder.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/server", "github.com/sjawhar/envoy/cmd/dispatch", "github.com/sjawhar/envoy/internal/tested"),
		"cmd/dispatch: internal/dispatch/docs/docs.go:81: "+plant,
		"cmd/server: internal/dispatch/docs/docs.go:81: "+plant,
		"internal/tested [internal/tested.test]: internal/dispatch/docs/docs.go:81: "+plant,
		"internal/tested [internal/tested.test]: internal/helper/helper.go:10: copylockorder: helper.Settle calls docs.TakeCopyLock, which takes the copy lock, after docs.MarkPending, which takes a pending row (internal/helper/helper.go:9:6).",
	)
}
