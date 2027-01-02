package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The check of a batch of candidates (checkRead) answers, of the whole read's rows, those whose
// keys the batch names, whatever the source's kind: over the arms' seed, a source of each arm
// of graph_edges that points at an issue (newReferencedByArmsFixture), and a document's
// changed_by_run into the issue, which the view names by the document's ref_key and the batch by
// its uuid (edgeFrom), the check of every candidate answers the rows of the whole read, which
// sends no batch. The check names its sources twice, on other_id and on the view's own from_id
// (fromOneOf): a test of from_id that leaves out the document's ref_key drops its changed_by_run
// row.
func TestTheCheckOfEverySourceKindAnswersTheWholeReadsRows(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByArmsFixture(t)
	seed := beginReferencedBySeed(t, fixture.database)
	document, refKey := seed.document("ACME-3", "run-md", seed.at(20))
	seed.storeNode("artifact", refKey, "ACME", seed.at(20))
	seed.storeTuple("artifact", refKey, graphstore.TupleChangedByRun, "issue", fixture.issue, seed.at(20))
	seed.commit()
	ctx := context.Background()
	query := referencedByQueryFor(fixture.issue, ReferencedByDetails, referencedByBob)
	candidates, err := readReferencedByCandidates(ctx, fixture.database.Pool, candidatesStatement(), fixture.issue)
	if err != nil {
		t.Fatalf("read the candidates: %v", err)
	}
	keys := make([]inEdgeKey, len(candidates))
	for index, candidate := range candidates {
		keys[index] = candidate.key
	}
	whole := checkedRows(t, ctx, fixture, query, nil)
	run := fmt.Sprintf("%s artifact %s", graphstore.TupleChangedByRun, document)
	if !slices.Contains(whole, run) {
		t.Fatalf("the document's changed_by_run, %s, is no row of the whole read: %v", run, whole)
	}
	if got := checkedRows(t, ctx, fixture, query, keys); !slices.Equal(got, whole) {
		t.Errorf("the check of every candidate answers\n  %v\nthe whole read answers\n  %v", got, whole)
	}
}

// A comment and an ask that stand under an issue in its conversation tree do so by a part_of that
// graph_edges renders out of neither, so the candidate read leaves both out: a page would read each
// one only to drop it, and an issue can hold many. The lens and the constraint that stand under the
// issue stay candidates, since the view lists them.
func TestAPlaceInTheConversationTreeIsNoReferencedByCandidate(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByArmsFixture(t)
	seed := beginReferencedBySeed(t, fixture.database)
	for minute := range 3 {
		comment, ask := seed.comment(fixture.issue, nil, seed.at(20+minute)), seed.ask(fixture.issue, seed.at(20+minute))
		seed.storeTuple("comment", comment, graphstore.TuplePartOf, "issue", fixture.issue, seed.at(20+minute))
		seed.storeTuple("ask", ask, graphstore.TuplePartOf, "issue", fixture.issue, seed.at(20+minute))
	}
	seed.commit()
	candidates, err := readReferencedByCandidates(context.Background(), fixture.database.Pool, candidatesStatement(), fixture.issue)
	if err != nil {
		t.Fatalf("read the candidates: %v", err)
	}
	var placed []string
	for _, candidate := range candidates {
		if candidate.key.kind == graphstore.TuplePartOf {
			placed = append(placed, candidate.key.fromKind)
		}
	}
	slices.Sort(placed)
	if want := []string{graphstore.KindConstraint, graphstore.KindLens}; !slices.Equal(placed, want) {
		t.Errorf("the candidates that stand under the issue are out of %v, want %v", placed, want)
	}
}

func checkedRows(t *testing.T, ctx context.Context, fixture referencedByArmsFixture, query ReferencedByQuery, only []inEdgeKey) []string {
	t.Helper()
	edges, err := resolveEdges(ctx, fixture.database.Pool, referencedByBob.actor(), Query{
		Origins: query.Origins, Direction: "in", Kind: "issue", ID: query.Issue, list: checkRead(only),
	})
	if err != nil {
		t.Fatalf("read the rows of %d named edges: %v", len(only), err)
	}
	rows := make([]string, len(edges))
	for index, edge := range edges {
		rows[index] = fmt.Sprintf("%s %s %s", edge.Kind, edge.Node.Kind, edge.Node.ID)
	}
	slices.Sort(rows)
	return rows
}

// The check of a batch reads at most one of the store's tuples for each source it names: over the
// probe fixture (seedBlockRefProbe), whose issue 1,700 blocks mention by a tuple of the store each,
// the scans of graph_tuples in the check of a batch of 32 of those blocks answer from 1 to 32 tuples,
// in the plan Postgres builds for the statement's values and in its generic plan. A check that
// reads the issue's whole tuple arm answers all 1,700.
func TestTheCheckReadsTheTuplesOfTheSourcesItNames(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedBlockRefProbe(t, ctx, database.Pool)
	who := model.Actor{Kind: "user", ID: "alice", Viewer: &model.Viewer{Person: "alice", Open: true, Sees: []string{"PROBE"}}}
	candidates, err := readReferencedByCandidates(ctx, database.Pool, candidatesStatement(), "PROBE-1")
	if err != nil {
		t.Fatalf("read the candidates: %v", err)
	}
	keys := make([]inEdgeKey, 0, referencedByFirstChecks)
	for _, candidate := range candidates {
		if candidate.key.fromKind == BlockNodeKind && len(keys) < referencedByFirstChecks {
			keys = append(keys, candidate.key)
		}
	}
	argument, err := readerAccess(who)
	if err != nil {
		t.Fatalf("read the reader's access: %v", err)
	}
	sql, args, err := edgeRowsStatement(who, argument, Query{Direction: "in", Kind: "issue", ID: "PROBE-1", list: checkRead(keys)})
	if err != nil {
		t.Fatalf("write the check's statement: %v", err)
	}
	statement := explaintest.Statement{SQL: sql + edgeRowsOrder, Args: args}
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
		scanned := 0.0
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Relation == "graph_tuples" && node.Alias == "tuple" {
				scanned += node.Rows * node.Loops
			}
		}
		if scanned == 0 || scanned > float64(len(keys)) {
			t.Errorf("under %s the tuple arm's scan of graph_tuples answers %.0f tuples for a batch of %d sources; want some, and at most one each:\n%s",
				mode, scanned, len(keys), explaintest.Outline(t, plan))
		}
	}
}

// The check of a batch searches the links that refs stores by the sources it names. The test takes away the index of refs by
// its target, which leaves the one that starts with the source: a check that excepts documents from the test of its sources
// then reads every link that a document holds.
func TestTheCheckSearchesTheStoredLinksByTheSourcesItNames(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByArmsFixture(t)
	ctx, who := context.Background(), referencedByBob.actor()
	candidates, err := readReferencedByCandidates(ctx, fixture.database.Pool, candidatesStatement(), fixture.issue)
	if err != nil {
		t.Fatalf("read the candidates: %v", err)
	}
	keys := make([]inEdgeKey, len(candidates))
	for index, candidate := range candidates {
		keys[index] = candidate.key
	}
	argument, err := readerAccess(who)
	if err != nil {
		t.Fatalf("read the reader's access: %v", err)
	}
	sql, args, err := edgeRowsStatement(who, argument, Query{Direction: "in", Kind: "issue", ID: fixture.issue, list: checkRead(keys)})
	if err != nil {
		t.Fatalf("write the check's statement: %v", err)
	}
	bySourceAlone := []explaintest.Statement{{SQL: "drop index refs_to"}, {SQL: "set local enable_seqscan = off"}}
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainAfter(t, ctx, fixture.database.Pool, bySourceAlone, explaintest.Statement{SQL: sql + edgeRowsOrder, Args: args}, mode, "json")
		searches := 0
		for _, scan := range explaintest.IndexScans(t, plan) {
			if !strings.HasPrefix(scan.Index, "refs_") {
				continue
			}
			searches++
			if !strings.Contains(scan.Cond, "from_id = ANY") {
				t.Errorf("under %s the check searches %s by %q, want by the sources of its batch", mode, scan.Index, scan.Cond)
			}
		}
		if searches == 0 {
			t.Errorf("under %s the check searches no index of refs:\n%s", mode, explaintest.Outline(t, plan))
		}
	}
}
