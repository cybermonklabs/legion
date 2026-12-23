package formgate_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/formgate"
)

// A writer that opens an ask off the census (the plant in loadReviews, an update that
// writes state open, one over two lines from a parameter, a constant, an identifier a copy
// takes, a merge into asks, a copy statement into public.asks), a second caller of a person's
// review (directly, through a ledger, in a docs carry with no gate, through a ledger there, and a
// docs method of the name on another receiver), a second restore of withdrawn asks, a second
// builder of a reopen, a change literal, and a second setter of the form gate are reported; the
// censuses' own writers, changes, callers and setter, a statement that opens no ask, the code that
// passes a constant on, a plan review's write, a test file and the rule's own pattern are not.
func TestTheFormGateCensusesHoldTheCode(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), formgate.Analyzer,
		"github.com/sjawhar/envoy/cmd/dispatch",
		"github.com/sjawhar/envoy/cmd/dispatch-seed",
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/asks",
		"github.com/sjawhar/envoy/internal/dispatch/docs")
}
