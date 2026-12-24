package searchlabel

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

const (
	apiPackage  = "github.com/sjawhar/envoy/internal/dispatch/api"
	docsPackage = "github.com/sjawhar/envoy/internal/dispatch/docs"
)

var testAllowed = map[string]string{
	"internal/dispatch/docs/decision_restore.go: issueRestore.moveRows": "an ask moves to a block of its own issue's spec",
	"internal/dispatch/api/issues.go: relabelledKey":                    "a move outside any function, named by its value",
}

// If this test fails because it is brittle, delete it.
func TestAMoveOfAnItemOrItsOwnerIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), newAnalyzer(testAllowed), apiPackage, docsPackage)
}
