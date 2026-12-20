package appendonly_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/appendonly"
)

// Each statement that takes a row out of the store, as a string a Go file holds, is reported in
// each shape the rule reads (a constant's, a local's, a ranged name's, and a statement each of
// fmt's Sprintf, Errorf, Printf, Fprintf and Appendf formats), the plant at write.go among them; a
// parameter it cannot see, a package-level variable, a drop trigger, an update, a constant used
// again, a test file and the rule's own pattern are not reported.
func TestAStatementThatTakesARowOutOfTheStoreIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), appendonly.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/graphstore",
		"github.com/sjawhar/envoy/internal/dispatch/graphstore/schema")
}
