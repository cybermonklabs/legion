package refs

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// itemIDs, which the ask, comment and message loaders bind as their uuid key, keeps each id in
// the canonical spelling a uuid is stored in and drops the rest, and hands back the very list it
// was passed where it drops nothing: nil for nil, as the loaders bound before it, which
// statement_timing_test.go's check that a loader binds the ids it was passed compares with
// reflect.DeepEqual, where an empty list it made itself would differ.
func TestItemIDsKeepsTheCanonicalUUIDsAndTheListItWasPassed(t *testing.T) {
	t.Parallel()
	if got := itemIDs(nil); got != nil {
		t.Errorf("itemIDs(nil) = %#v, want nil", got)
	}
	canonical := []string{"00000000-0000-4000-8000-000000000001", "7c9e6679-7425-40de-944b-e07fc1f90ae7"}
	if got := itemIDs(canonical); len(got) != 2 || &got[0] != &canonical[0] {
		t.Errorf("itemIDs of two canonical uuids = %#v, want the list it was passed", got)
	}
	mixed := []string{
		"00000000-0000-4000-8000-000000000001",
		"not-a-uuid",
		"7C9E6679-7425-40DE-944B-E07FC1F90AE7",
		"7c9e6679742540de944be07fc1f90ae7",
		"",
		"7c9e6679-7425-40de-944b-e07fc1f90ae7",
	}
	if got, want := itemIDs(mixed), []string{"00000000-0000-4000-8000-000000000001", "7c9e6679-7425-40de-944b-e07fc1f90ae7"}; !reflect.DeepEqual(got, want) {
		t.Errorf("itemIDs(%q) = %q, want %q", mixed, got, want)
	}
}

// Each loader the references read names its nodes with that changed beside its statements - an
// artifact's, an issue's, a comment's, a message's and an ask's - reads the store's row of each
// node it answers once, for the node's visibility and for its stored state and visibility alike
// (visibleStoredKind), and reads an item by its uuid key. Over the shape of the issue with the 2nd
// most 503s on production (linkedShape), each loader is called with the ids of its kind the read's
// two statements answer for bob, as Closure calls it, and its statement is explained under each
// plan-cache mode (explaintest.ExplainBuffered): the loops of every scan of graph_nodes, summed,
// are at most the rows the loader's scans of its own table read (the rows they answered and their
// filters removed), and no scan of comments, messages or asks reads an index of the id's text
// (comments_id_text and its siblings).
//
// Negative control: main 2847aebb's statement of each loader (refstest.Main2847aebbClosure),
// bound as that build bound it, fails the check under each mode: it probes graph_nodes' primary
// key twice for each node, once for the predicate (VisibleKind) and once for the stored node
// (storedNode), and reads an item by the text of its id.
func TestEachLoaderOfTheReadReadsTheStoresRowOfANodeOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedReferencesShape(t, database.Pool, "SHAPE-1", 1, linkedShape)
	who := recordedReader(t, database.Pool, model.Actor{Kind: "user", ID: "bob"})
	args := closureArgs("SHAPE-1", who)
	ids := map[string][]string{}
	seen := map[[2]string]bool{}
	for _, statement := range []string{linksOutQuery(), linksInQuery()} {
		rows, err := readLinkRows(ctx, database.Pool, statement, args)
		if err != nil {
			t.Fatalf("read the links of SHAPE-1: %v", err)
		}
		for _, row := range rows {
			if key := [2]string{row.kind, row.id}; !seen[key] {
				seen[key] = true
				ids[row.kind] = append(ids[row.kind], row.id)
			}
		}
	}
	frozen := refstest.Main2847aebbClosure(t)
	for _, loader := range []struct {
		kind, table, main string
		mainArgs          func(ids []string) []any
	}{
		{"artifact", "artifacts", frozen.ArtifactMany, func(ids []string) []any { return []any{ids, VisibilityArg(who)} }},
		{"issue", "issues", frozen.Issue, func(ids []string) []any { return []any{ids, VisibilityArg(who)} }},
		{"comment", "comments", frozen.Comment, func(ids []string) []any { return []any{ids, VisibilityArg(who)} }},
		{"message", "messages", frozen.Message, func(ids []string) []any { return []any{ids, VisibilityArg(who)} }},
		{"ask", "asks", frozen.Ask, func(ids []string) []any { return []any{ids, VisibilityArg(who)} }},
	} {
		if len(ids[loader.kind]) < 2 {
			t.Errorf("the read of SHAPE-1 answers %d nodes of kind %s, so its loader's read of many is not held", len(ids[loader.kind]), loader.kind)
			continue
		}
		recorder := &statementRecorder{Queryer: database.Pool}
		nodes := map[[2]string]resolvedNode{}
		if err := nodeRegistry[loader.kind].load(ctx, recorder, who, loader.kind, true, allScopes, ids[loader.kind], nodes); err != nil {
			t.Fatalf("load the %s nodes: %v", loader.kind, err)
		}
		if len(recorder.statements) != 1 {
			t.Fatalf("the %s loader sent %d statements, not one", loader.kind, len(recorder.statements))
		}
		head := explaintest.Statement{SQL: recorder.statements[0].sql, Args: recorder.statements[0].args}
		control := explaintest.Statement{SQL: loader.main, Args: loader.mainArgs(ids[loader.kind])}
		check := func(tb testing.TB, mode string, plan []explaintest.Node) {
			tb.Helper()
			read, probes := 0.0, 0.0
			var faults []string
			for _, node := range plan {
				if node.Relation == "graph_nodes" {
					probes += node.Loops
				}
				if node.Relation == loader.table {
					read += (node.Rows + node.RowsRemovedByFilter) * node.Loops
					if strings.HasSuffix(node.Index, "_id_text") {
						faults = append(faults, fmt.Sprintf("  %s reads %s by the text of its id", node.String(), loader.table))
					}
				}
			}
			if probes > read {
				faults = append(faults, fmt.Sprintf("  graph_nodes is read %.0f times for the %.0f rows of %s the statement reads", probes, read, loader.table))
			}
			if len(faults) > 0 {
				tb.Errorf("under %s the %s loader reads more than once per node:\n%s", mode, loader.kind, strings.Join(faults, "\n"))
			} else {
				t.Logf("under %s the %s loader reads graph_nodes %.0f times for the %.0f rows of %s it reads", mode, loader.kind, probes, read, loader.table)
			}
		}
		for _, mode := range explaintest.PlanCacheModes {
			check(t, mode, explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, database.Pool, head, mode, "json")))
			plan := explaintest.ExplainBuffered(t, ctx, database.Pool, control, mode, "json")
			explaintest.RequireControlFails(t, "main 2847aebb's "+loader.kind+" loader under "+mode, "the control",
				"a read of each node's row once from a read of it twice", plan,
				func(tb testing.TB) { check(tb, mode, explaintest.Nodes(t, plan)) })
		}
	}
}
