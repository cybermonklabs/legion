package refs

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var edgeEndAliases = []string{
	"source_document", "source_block", "source_component", "source_result", "source_item", "source_node", "clause_issue", "owner_document",
}

// TestARequestReadsWhatIsAtAnEdgesEndByItsKey holds each read of an issue, and each read of an access rule
// (edgeEndAliases), to an index search by the row's key, under the row policies of a request.
//
// Control: pass each rule the edge's end itself in sourceReadable, or compare a rule's column with the computed
// key itself in place of sourceKey's column, and the inbound reads walk a whole table once for each edge.
func TestARequestReadsWhatIsAtAnEdgesEndByItsKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	request := storetest.Request(t, database)
	keys := explaintest.NewIndexKeys(database.Pool)
	const person = "bob@example.com"
	reader := model.BrowserActor(person)
	reader.Viewer = &model.Viewer{Person: person, Sees: []string{"SEEN"}}
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: person, Sees: []string{"SEEN"}})
	item := uuid.NewString()
	readAs := map[string]bool{}
	for _, read := range []Query{
		{Kind: "issue", ID: "SEEN-1"},
		{Kind: "artifact", ID: item},
		{Kind: "artifact", ID: item, WholeDocuments: true},
		{Kind: "comment", ID: item},
		{Kind: "ask", ID: item},
		{Kind: "message", ID: item},
		{Kind: graphstore.KindLens, ID: item},
	} {
		for _, direction := range []string{"in", "out"} {
			read.Direction = direction
			subject := fmt.Sprintf("the edges %s of a %s (whole documents %t)", direction, read.Kind, read.WholeDocuments)
			planned := 0
			for _, statement := range explaintest.BatchedBy(t, func(tx pgx.Tx) error {
				_, err := readEdgeRows(ctx, tx, reader, read)
				return err
			}) {
				if !strings.Contains(statement.SQL, EdgesTag) {
					continue
				}
				planned++
				plan := explaintest.AnalyzedPlanUnder(t, ctx, request.Pool, statement.SQL, []string{"set local enable_seqscan = off",
					"set local enable_bitmapscan = off", "set local enable_hashjoin = off", "set local enable_mergejoin = off"}, statement.Args...)
				issues := 0
				for _, node := range explaintest.Nodes(t, plan) {
					if node.Relation == "issues" || strings.HasPrefix(node.Index, "issues_") {
						issues++
						if !strings.Contains(node.IndexCond, "(key = ") && !strings.Contains(node.IndexCond, "(parent_key = ") {
							t.Errorf("%s read issues by %s with the condition %q, want its key or its parent's", subject, node, node.IndexCond)
						}
					}
					alias := planAlias(node)
					if node.Relation == "" || !slices.Contains(edgeEndAliases, alias) {
						continue
					}
					readAs[alias] = true
					if fault := unkeyedRead(t, keys, node); fault != "" {
						t.Errorf("%s: %s", subject, fault)
					}
					if alias == "source_node" && !condNamesID.MatchString(node.IndexCond) {
						t.Errorf("%s read %s with the condition %q, want the node's kind and id", subject, node, node.IndexCond)
					}
				}
				if issues == 0 {
					t.Errorf("%s are checked against no issue", subject)
				}
			}
			if planned != 1 {
				t.Errorf("%s are read by %d statements, want one", subject, planned)
			}
		}
	}
	for _, alias := range edgeEndAliases {
		if !readAs[alias] {
			t.Errorf("no plan reads a table as %s, so the test holds no read of that rule's", alias)
		}
	}
}
