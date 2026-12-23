package projectionwrites

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

const mainFile = "cmd/server/main.go"

var census = Census{
	RuntimeTableSites: []RuntimeTableSite{
		{Function: Function{mainFile, "main.pinAnchors"}, Verb: "update", Table: "table", Tables: []string{"comments"}, Sets: []string{"the anchor's block_id key"}},
		{Function: Function{mainFile, "main.runtime"}, Verb: "insert into", Table: `"notes"`},
		{Function: Function{mainFile, "main.blocksAt"}, Verb: "delete from", Table: "table", Tables: []string{"document_blocks"}},
		{Function: Function{mainFile, "main.misSet"}, Verb: "update", Table: "table", Tables: []string{"comments"}, Sets: []string{"the anchor's block_id key"}},
		{Function: Function{mainFile, "main.staleSite"}, Verb: "update", Table: "table"},
		{Function: Function{mainFile, "main.goneSite"}, Verb: "update", Table: "table"},
	},
	CommentsRowWriters: []Function{{mainFile, "main.listedComments"}, {mainFile, "main.staleWriter"}, {mainFile, "main.goneWriter"}},
	CoveredAbove: []Covered{{
		Writer:  Function{"internal/dispatch/refs/refs.go", "refs.queueStamp"},
		Caller:  Function{"internal/dispatch/api/api.go", "api.*server.answerCommentDelivery"},
		Through: "refs.QueueStamp",
	}},
}

var roots = []string{"github.com/sjawhar/envoy/cmd/server", "github.com/sjawhar/envoy/internal/dispatch/refs", "github.com/sjawhar/envoy/internal/tested"}

// The // want rows of the main package cmd/server hold each branch (an insert, a delete, an update
// of a projected column, an unreadable set list and assignment, an anchor's artifact_id key, a
// write in a literal, a write whose table is built at run time unnamed, named and held, named with
// other sets, and stale, a format's verb that names the table through an explicit index and one
// after a verb whose width a star takes, a format's verb whose index fmt refuses and one past the
// last argument, which name no table, and a writer of comments unlisted and stale), and its allowed
// forms (a write a store write covers, directly, through a call and through a literal, an update of
// no projected column or of an anchor key its tuple does not state, a read, prose after a write's
// head, and a named runtime site that reaches no projected table). The plant, a purge of a comments
// row in a test helper, is reported twice by the test package that imports it, at the helper's
// line; the same shape in that test's own _test.go file is not. refs' queueStamp, which
// CoveredAbove names, is reported by no root: the test package of refs takes it as covered, and the
// main package sees api's answerCommentDelivery cover it.
func TestEveryHeldWriteIsCoveredByAStoreWrite(t *testing.T) {
	t.Parallel()
	helper := "internal/tested [internal/tested.test]: internal/helper/helper.go:7: projectionwrites: "
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), newAnalyzer(census), linttest.Elsewhere, roots...),
		helper+"delete from comments inside helper.PlantedCommentPurge, which no store write reaches",
		helper+"internal/helper/helper.go#helper.PlantedCommentPurge makes, unmakes or sets a projected column of a comments row (delete from comments at line 7), and it is none of the 3 writers of comments the rule names",
	)
}
