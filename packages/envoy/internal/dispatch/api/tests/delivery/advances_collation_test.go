//go:build testhooks

package delivery_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	punctuatedPriority = "ci-fixes"
	letteredPriority   = "cicd"
	originPriority     = "docs"
)

func requireADeploymentsOrderOfPriorityIDs(t *testing.T, database *store.Store) {
	t.Helper()
	var lettersFirst bool
	if err := database.Pool.QueryRow(t.Context(), `select min(id) = $1 from graph_nodes where kind = 'priority' and id in ($1, $2)`,
		letteredPriority, punctuatedPriority).Scan(&lettersFirst); err != nil {
		t.Fatalf("compare the two ids under the collation of the graph: %v", err)
	}
	if !lettersFirst {
		testdb.SkipOutsideCI(t, "this server's databases sort %q before %q, as the bytes do. The test needs production's collation en_US.UTF-8, which weighs punctuation last, an order the Go merge of the advances lists does not follow",
			punctuatedPriority, letteredPriority)
	}
}

func TestAdvancesListEachPriorityOnceHoweverTheDatabaseCollatesTheIDs(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "COLL")
	for _, id := range []string{punctuatedPriority, letteredPriority, originPriority} {
		apitest.CreateTestPriority(t, handler, map[string]any{"id": id, "title": id}, "alice")
	}
	requireADeploymentsOrderOfPriorityIDs(t, database)
	parent := apitest.SeedPriorityIssue(t, handler, "COLL", "The parent stating both", "", "",
		[]string{punctuatedPriority, letteredPriority})
	child := apitest.SeedPriorityIssue(t, handler, "COLL", "The child stating two", "backlog", parent,
		[]string{punctuatedPriority, originPriority})

	want := map[string][]string{
		parent: {punctuatedPriority + " own", letteredPriority + " own"},
		child:  {punctuatedPriority + " own", letteredPriority + " inherited", originPriority + " own"},
	}
	for key, entries := range want {
		if got := apitest.AdvanceEntries(apitest.ReadIssue(t, handler, key, "alice").Advances); !slices.Equal(got, entries) {
			t.Errorf("the read of %s says it advances %v, want %v", key, got, entries)
		}
	}
	for _, target := range []string{
		"advances=any",
		"advances=" + punctuatedPriority,
		"advances=" + letteredPriority,
	} {
		for key, entries := range want {
			if got := apitest.AdvanceEntries(apitest.ListedIssue(t, handler, target, key).Advances); !slices.Equal(got, entries) {
				t.Errorf("%s says %s advances %v, want %v", target, key, got, entries)
			}
		}
	}
	body := apitest.ReadPriorities(t, handler, "")
	if got, entries := apitest.AdvanceEntries(apitest.BacklogRow(t, body, child).Advances), want[child]; !slices.Equal(got, entries) {
		t.Errorf("the backlog-or-icebox list says %s advances %v, want %v", child, got, entries)
	}
}
