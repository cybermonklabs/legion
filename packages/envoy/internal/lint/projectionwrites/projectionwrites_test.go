package projectionwrites

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

const (
	mainFile = "cmd/server/main.go"
	copyFile = "internal/dispatch/store/moved_posts_copy.go"
)

var census = Census{
	RuntimeTableSites: []RuntimeTableSite{
		{Function: Function{mainFile, "main.pinAnchors"}, Verb: "update", Table: "table", Tables: []string{"comments"}, Sets: []string{"the anchor's block_id key"}},
		{Function: Function{mainFile, "main.runtime"}, Verb: "insert into", Table: `"notes"`},
		{Function: Function{mainFile, "main.blocksAt"}, Verb: "delete from", Table: "table", Tables: []string{"document_blocks"}},
		{Function: Function{mainFile, "main.misSet"}, Verb: "update", Table: "table", Tables: []string{"comments"}, Sets: []string{"the anchor's block_id key"}},
		{Function: Function{mainFile, "main.staleSite"}, Verb: "update", Table: "table"},
		{Function: Function{mainFile, "main.goneSite"}, Verb: "update", Table: "table"},
	},
	CommentsRowWriters: []Function{
		{mainFile, "main.listedComments"}, {mainFile, "main.staleWriter"}, {mainFile, "main.goneWriter"},
		{copyFile, "store.tryCopyMovedPostsBatch"}, {copyFile, "store.copyByHand"},
	},
	CoveredAbove: []Covered{{
		Writer:  Function{"internal/dispatch/refs/refs.go", "refs.queueStamp"},
		Caller:  Function{"internal/dispatch/api/api.go", "api.*server.answerCommentDelivery"},
		Through: "refs.QueueStamp",
	}},
	UnstatedWriters: []Unstated{
		{Writer: Function{copyFile, "store.tryCopyMovedPostsBatch"}, Reason: "the copy's batch, whose rows the census counts apart"},
		{Writer: Function{mainFile, "main.uncovered"}, Reason: "a writer CommentsRowWriters does not name"},
	},
}

var roots = []string{"github.com/sjawhar/envoy/cmd/server", "github.com/sjawhar/envoy/internal/dispatch/refs", "github.com/sjawhar/envoy/internal/tested"}

// If this test fails because it is brittle, delete it.
func TestEveryHeldWriteIsCoveredByAStoreWrite(t *testing.T) {
	t.Parallel()
	helper := "internal/tested [internal/tested.test]: internal/helper/helper.go:7: projectionwrites: "
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), newAnalyzer(census), linttest.Elsewhere, roots...),
		"cmd/server: "+copyFile+":36: projectionwrites: insert into comments inside store.copyByHand, which no store write reaches",
		helper+"delete from comments inside helper.PlantedCommentPurge, which no store write reaches",
		helper+"internal/helper/helper.go#helper.PlantedCommentPurge makes, unmakes or sets a projected column of a comments row (delete from comments at line 7), and it is none of the 5 writers of comments the rule names",
	)
}
