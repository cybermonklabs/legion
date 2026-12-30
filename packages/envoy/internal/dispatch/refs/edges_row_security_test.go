package refs

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// Control: compare issues.key with the edge's end itself in issueSourceReadable, and the inbound
// reads walk every issue once for each edge.
func TestARequestReadsTheIssueAtAnEdgesEndByItsKey(t *testing.T) {
	t.Parallel()
	request := storetest.Request(t, storetest.Open(t))
	const person = "bob@example.com"
	reader := model.BrowserActor(person)
	reader.Viewer = &model.Viewer{Person: person, Sees: []string{"SEEN"}}
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: person, Sees: []string{"SEEN"}})
	item := uuid.NewString()
	for _, read := range []Query{
		{Kind: "issue", ID: "SEEN-1"},
		{Kind: "artifact", ID: item},
		{Kind: "artifact", ID: item, WholeDocuments: true},
		{Kind: "comment", ID: item},
		{Kind: "ask", ID: item},
		{Kind: "message", ID: item},
	} {
		for _, direction := range []string{"in", "out"} {
			read.Direction = direction
			planned := 0
			for _, statement := range explaintest.BatchedBy(t, func(tx pgx.Tx) error {
				_, err := readEdgeRows(ctx, tx, reader, read)
				return err
			}) {
				if !strings.Contains(statement.SQL, EdgesTag) {
					continue
				}
				planned++
				plan := explaintest.AnalyzedPlanUnder(t, ctx, request.Pool, statement.SQL,
					[]string{"set local enable_seqscan = off", "set local enable_hashjoin = off", "set local enable_mergejoin = off"}, statement.Args...)
				reads := 0
				for _, node := range explaintest.Nodes(t, plan) {
					if (node.Relation != "issues" || node.Type == "Bitmap Heap Scan") && !strings.HasPrefix(node.Index, "issues_") {
						continue
					}
					reads++
					if !strings.Contains(node.IndexCond, "(key = ") && !strings.Contains(node.IndexCond, "(parent_key = ") {
						t.Errorf("the edges %s of a %s (whole documents %t) read issues by %s with the condition %q, want its key or its parent's",
							direction, read.Kind, read.WholeDocuments, node, node.IndexCond)
					}
				}
				if reads == 0 {
					t.Errorf("the edges %s of a %s (whole documents %t) are checked against no issue", direction, read.Kind, read.WholeDocuments)
				}
			}
			if planned != 1 {
				t.Errorf("the edges %s of a %s are read by %d statements, want one", direction, read.Kind, planned)
			}
		}
	}
}
