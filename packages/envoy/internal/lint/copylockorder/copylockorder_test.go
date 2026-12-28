package copylockorder_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/copylockorder"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/linttest"
)

// If this test fails because it is brittle, delete it.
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
