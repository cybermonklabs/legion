package issuetree

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestTheTreeFindsWhatIsPlacedUnderEachParentByTheIndexIntoANode(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	source := NewStoreSource(database.Pool, "TREE-1", model.Actor{Kind: "user", ID: "alice"}, model.Viewer{})
	parents := source.arguments([]Position{{Kind: "comment", ID: "a"}, {Kind: "block", ID: "b"}})
	noTableScan := []explaintest.Statement{{SQL: "set local enable_seqscan = off"}}
	for name, statement := range map[string]explaintest.Statement{
		"count": {SQL: countTreeSource, Args: parents},
		"read":  {SQL: readTreeSource, Args: append(parents[:len(parents):len(parents)], MaxChildren)},
	} {
		for _, mode := range explaintest.PlanCacheModes {
			t.Run(name+"/"+mode, func(t *testing.T) {
				plan := explaintest.ExplainAfter(t, t.Context(), database.Pool, noTableScan, statement, mode, "json")
				for _, scan := range explaintest.IndexScans(t, plan) {
					if scan.Index == "graph_tuples_as_of_in" && strings.Contains(scan.Cond, "to_id") {
						return
					}
				}
				t.Errorf("no scan of graph_tuples_as_of_in finds the tuples into a parent by its id:\n%s", plan)
			})
		}
	}
}
