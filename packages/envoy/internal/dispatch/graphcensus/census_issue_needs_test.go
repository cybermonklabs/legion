package graphcensus

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// issueNeedsKind is the census's kind of an issue's dependencies.
const issueNeedsKind = "issue_needs"

// censusNeeds is the needs tuple out of the issue node from to the node of kind toKind at to,
// asserting or retracting, written by this file's fixture at the sentinel.
func censusNeeds(from, toKind, to string, asserted bool, at time.Time) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: graphstore.KindIssue, FromID: from, Kind: graphstore.TupleNeeds, ToKind: toKind, ToID: to,
		At: at, Who: censusWriter, SourceEvent: graphstore.NoEvent, Asserted: asserted,
	}
}

// The census holds each blocked_by row of issue_links to the needs tuple its issue's node states
// now, triple by triple, both ways.
//
// A store that holds no row and no tuple of the kind agrees: the kind reads empty, prints that
// nothing of it is written yet, and is no kind the census names unpopulated. Without emptyAgrees
// the census would refuse every store nothing of the kind was written to.
//
// Over NEED-1 to NEED-10, a store whose only row, NEED-1 waiting on NEED-2, its tuple states, beside
// a dependency of NEED-3 on NEED-4 asserted then retracted and holding no row, a plan task's needs
// between two block nodes and a needs out of NEED-1 to a block, reads one row, one tuple and no
// difference: a retracted dependency is absent on both sides, and the needs of other ends are no
// part of the kind. A census that read every needs tuple out of an issue, whatever its far end,
// would read the needs to a block as a tuple no row projects.
//
// Then each defect reads at its row or its tuple: a row of NEED-5 no tuple states; a tuple of NEED-6
// no row projects; NEED-7's dependency stated toward NEED-3 while its row names NEED-2, which reads
// as both; a row of NEED-8 whose tuple was retracted, which reads as a row no tuple states; a row of
// NEED-9, which has no node; and a row of NEED-10, whose node is gone, whose tuple no holder reads.
func TestNeedsCensus(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	issue := func(number int) string { return "NEED-" + strconv.Itoa(number) }

	empty := storeCensusOf(t, database)
	var printed strings.Builder
	empty.Write(&printed)
	kind := censusKind(t, empty, issueNeedsKind)
	if !kind.Triples || !kind.EmptyAgrees || !kind.Empty() || kind.RowDifferences != 0 || kind.NodeDifferences != 0 {
		t.Errorf("the census of an empty store reads %+v for %s, want an empty kind held triple by triple that may be empty", kind, issueNeedsKind)
	}
	if slices.Contains(empty.Unpopulated(), issueNeedsKind) {
		t.Errorf("the census of an empty store names %s among the kinds that checked no row (%v): a store nothing of it was written to is no refusal",
			issueNeedsKind, empty.Unpopulated())
	}
	if line := "census: store kind=" + issueNeedsKind + " holds no row and no tuple: nothing of it is written yet, which is no refusal\n"; !strings.Contains(printed.String(), line) {
		t.Errorf("the census of an empty store prints no line %q:\n%s", line, printed.String())
	}

	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('NEED', 'Needs', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'NEED-' || n, 'NEED', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U' from generate_series(1, 10) n;
		insert into issue_links (issue_key, kind, target_key) values ('NEED-1', 'blocked_by', 'NEED-2');
	`); err != nil {
		t.Fatalf("write the issues and their one dependency: %v", err)
	}
	now := time.Now().UTC()
	var nodes []graphstore.Node
	for number := 1; number <= 10; number++ {
		if number == 9 {
			continue
		}
		node := graphstore.IssueNode(issue(number), "NEED", censusWriter, now)
		if number == 10 {
			node.State = graphstore.StateGone
		}
		nodes = append(nodes, node)
	}
	const planTask, otherTask = "need-plan-md#t1", "need-plan-md#t2"
	writeTestTuples(t, database, nodes, []graphstore.Tuple{
		censusNeeds(issue(1), graphstore.KindIssue, issue(2), true, now),
		censusNeeds(issue(3), graphstore.KindIssue, issue(4), true, now),
		censusNeeds(issue(3), graphstore.KindIssue, issue(4), false, now),
		{
			FromKind: refs.BlockNodeKind, FromID: planTask, Kind: graphstore.TupleNeeds, ToKind: refs.BlockNodeKind, ToID: otherTask,
			At: now, Who: censusWriter, SourceEvent: graphstore.NoEvent, Asserted: true,
		},
		censusNeeds(issue(1), refs.BlockNodeKind, planTask, true, now),
	})

	populated := storeCensusOf(t, database)
	kind = censusKind(t, populated, issueNeedsKind)
	if kind.Rows != 1 || kind.Nodes != 1 || kind.RowDifferences != 0 || kind.NodeDifferences != 0 || kind.Empty() {
		t.Errorf("the census of the agreeing dependencies reads %d row(s), %d tuple(s) and %d and %d difference(s) (%+v %+v), want one row, one tuple and none",
			kind.Rows, kind.Nodes, kind.RowDifferences, kind.NodeDifferences, kind.ReportedRows, kind.ReportedNodes)
	}
	if slices.Contains(populated.Unpopulated(), issueNeedsKind) {
		t.Errorf("the census of the agreeing dependencies names %s among the kinds that checked no row (%v)", issueNeedsKind, populated.Unpopulated())
	}

	writeTestTuples(t, database, nil, []graphstore.Tuple{
		censusNeeds(issue(6), graphstore.KindIssue, issue(2), true, now),
		censusNeeds(issue(7), graphstore.KindIssue, issue(3), true, now),
		censusNeeds(issue(8), graphstore.KindIssue, issue(2), true, now),
		censusNeeds(issue(8), graphstore.KindIssue, issue(2), false, now),
		censusNeeds(issue(10), graphstore.KindIssue, issue(2), true, now),
	})
	if _, err := database.Pool.Exec(ctx, `
		insert into issue_links (issue_key, kind, target_key)
		select 'NEED-' || n, 'blocked_by', 'NEED-2' from unnest(array[5, 7, 8, 9, 10]) n
	`); err != nil {
		t.Fatalf("write the rows of the defective dependencies: %v", err)
	}
	defective := storeCensusOf(t, database)
	kind = censusKind(t, defective, issueNeedsKind)
	if kind.Rows != 6 || kind.Nodes != 3 || kind.RowDifferences != 5 || kind.NodeDifferences != 2 {
		t.Errorf("the census of the defective dependencies reads %d row(s), %d tuple(s) and %d and %d difference(s) (%+v %+v), want 6 rows, 3 tuples, 5 rows no tuple states and 2 tuples no row projects",
			kind.Rows, kind.Nodes, kind.RowDifferences, kind.NodeDifferences, kind.ReportedRows, kind.ReportedNodes)
	}
	for _, want := range []Difference{
		{Cause: "a row no tuple states", At: "issue_link NEED-5 needs -> issue NEED-2"},
		{Cause: "a row no tuple states", At: "issue_link NEED-7 needs -> issue NEED-2"},
		{Cause: "a row no tuple states", At: "issue_link NEED-8 needs -> issue NEED-2"},
		{Cause: "the row names a node the store does not hold", At: "issue_link NEED-9 needs -> issue NEED-2"},
		{Cause: "the row names a node the store holds gone", At: "issue_link NEED-10 needs -> issue NEED-2"},
	} {
		if !slices.Contains(kind.ReportedRows, want) {
			t.Errorf("the census reads %+v at the rows, and not %+v", kind.ReportedRows, want)
		}
	}
	for _, want := range []Difference{
		{Cause: "a tuple no row projects", At: "issue:NEED-6 needs -> issue:NEED-2"},
		{Cause: "a tuple no row projects", At: "issue:NEED-7 needs -> issue:NEED-3"},
	} {
		if !slices.Contains(kind.ReportedNodes, want) {
			t.Errorf("the census reads %+v at the tuples, and not %+v", kind.ReportedNodes, want)
		}
	}
	if !defective.Refused() {
		t.Errorf("the census of the defective dependencies passes, want it refused")
	}
}
