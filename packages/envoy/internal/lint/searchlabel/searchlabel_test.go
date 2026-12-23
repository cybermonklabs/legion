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

// A move is reported: the control's planted update across lines in capitals, an update of each
// table's owner column (with an alias, an as alias, only, a schema), one split between two
// constants, one outside any function, one beside an allowed writer in its file, and a set(...)
// call naming a guarded column. An allowed writer's move, in a function or outside any, an
// insert, an update of another column or of a table outside Columns, a read, a column only
// another table's label reads, a column written after returning, a set(...) call of another
// column, of no literal or naming a guarded column in a later argument, and a test file's move
// and set(...) call are not.
func TestAMoveOfAnItemOrItsOwnerIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), newAnalyzer(testAllowed), apiPackage, docsPackage)
}
