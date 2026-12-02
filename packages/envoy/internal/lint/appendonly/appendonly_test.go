package appendonly_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/appendonly"
)

// The Go half of the deleted TestNoStatementDeletesANodeOrATuple: each statement of the deleted
// scan's self-check, as a string a Go file holds, and its Go sample (a constant's, a local's, a
// formatted statement's and a ranged name's removal), with the plant at write.go; a parameter it
// cannot see, a package-level variable, a drop trigger, an update, a constant used again, a test
// file and the rule's own pattern are not reported.
func TestAStatementThatTakesARowOutOfTheStoreIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), appendonly.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/graphstore",
		"github.com/sjawhar/envoy/internal/dispatch/graphstore/schema")
}
