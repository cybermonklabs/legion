package docs

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// movedKind is a kind of row a child moved into the store, as a row of graph_edges shows it.
// projects names the projection row of the kind, as the store's tuple arm does: a document_blocks
// row for block, a block_refs row for block_ref, and a comments, asks or ask_followers row for
// comment, ask and ask_follower. That row decides whether the store or the old arm over its table
// answers the edge. renders is, for the rows of comments and of asks, the edge kind, which is what
// tells their kinds apart.
type movedKind struct{ projects, renders string }

func (k movedKind) String() string {
	if k.renders == "" {
		return k.projects
	}
	return k.projects + " " + k.renders
}

// documentMovedKinds are the kinds the child that built the node store moved: a block's part_of
// its document, a block's links, and a comment's anchor and owner.
var documentMovedKinds = []movedKind{{"block", ""}, {"block_ref", ""}, {"comment", "anchored_to"}, {"comment", "owned_by"}}

// askMovedKinds are the kinds this change moved: an ask's anchor and owner, and its followers.
var askMovedKinds = []movedKind{{"ask", "anchored_to"}, {"ask", "owned_by"}, {"ask_follower", "followed_by"}}

// graphEdgeRow is one row of graph_edges, every column of it, as both readings compare them: the
// time an edge carries and the write that caused it are part of the row, so an arm that answered
// the right pair at the wrong moment, or with no sequence, fails here.
type graphEdgeRow struct {
	fromKind, fromID, kind, toKind, toID string
	createdAt                            time.Time
	sourceSeq                            *int64
}

func (r graphEdgeRow) String() string {
	seq := "no source_seq"
	if r.sourceSeq != nil {
		seq = fmt.Sprintf("source_seq %d", *r.sourceSeq)
	}
	return fmt.Sprintf("%s at %s, %s", r.edge(), r.createdAt.UTC().Format(time.RFC3339Nano), seq)
}

// edge is the row's pair and kind without its time and cause: what a row deleted or written
// again is looked for by, since a row written again is dated by its own write.
func (r graphEdgeRow) edge() graphEdge {
	return graphEdge{r.fromKind, r.fromID, r.kind, r.toKind, r.toID}
}

// graphEdge is one edge of graph_edges by its two ends and its kind.
type graphEdge struct{ fromKind, fromID, kind, toKind, toID string }

func (e graphEdge) String() string {
	return fmt.Sprintf("%s %s -%s-> %s %s", e.fromKind, e.fromID, e.kind, e.toKind, e.toID)
}

// previousGraphEdges is the view of the release before this one, created beside graph_edges over
// the same tables from that release's own statement (previousGraphEdgesMigration), so each reading
// of this test holds graph_edges to what that release reads over the same rows.
const previousGraphEdges = "previous_graph_edges"

// previousCountedEdges is what the previous release's count statement reads in each reading
// (requireBacklinkCountsAsThePreviousRelease): previousGraphEdges, and beside it the rows of the
// class `store` graph_edges answers (storeClass), which that release has no arm for and which
// readGraphEdges holds to exactly the rows the fixture stated. Over it the count is that release's
// over every row it reads, and the store's own relations counted as the view counts them.
const previousCountedEdges = "previous_counted_graph_edges"

// previousGraphEdgesMigration is the migration that last stated graph_edges before this child.
const previousGraphEdgesMigration = "../store/migrations/20261105014808_comments_answers.up.sql"

// The view answers each row exactly once, from the arm the row itself decides, and reads what the
// view of the release before this one reads over the same rows, before the backfill, after it,
// and after a rollback.
//
// Every reading reads the whole view, the previous release's view over the same rows, and the
// whole view again with every tuple of the store taken away, in a transaction rolled back: the
// rows the view still answers then are its old arms', and the rows it loses are the store's. The
// rows of the class `store` (storeClass), the relations the store holds with no projection row
// behind them, which no arm of the previous release answers, are set apart first: one tuple of
// each such kind, and a part_of out of a lens, which the fixture states, and in every reading
// exactly those, in the whole view and from the store alike. The rest of the whole view must equal
// the previous release's, row for row with each row's time and causing write. Each row of a moved
// kind the previous release reads is answered from exactly one side, decided by its own projection
// row: the old arms answer exactly the rows of each of the four kinds whose row carries no node,
// and the store exactly those whose row carries it and nothing else, so it answers no edge whose
// row is gone or names no node. Every reading counts as well: for every node kind its arm table
// declares, refs.BacklinkCounts must answer what the previous release's count statement answers
// over that release's view and the rows of the class `store` beside it, at every id of the kind an
// edge of that view, a tuple or a block reference points at and at one id nothing points at.
//
// The readings, in order. Before the backfill, one document's rows and the comments name no node
// beside documents the index wrote, and the old arms answer rows of each of the four kinds. After
// the backfill every row is stamped, the old arms answer no row of the four kinds and the store
// answers every one, and the whole view is the reading before it. A comment and a block reference
// then written as the previous release writes them, naming no node, come from their old arms. Then
// the rollback: a stamped block row, a stamped block reference and a stamped comment deleted with
// no retraction, as a build of the previous release deletes them, are answered from neither side;
// a second stamped block row and block reference deleted and written again naming no node are
// answered once each, from the old arm. The store census then reports a difference for each of the
// three deleted rows, which is what the release that deletes an old arm reads first.
//
// Last, the announcement: a build of the previous release announced itself naming only its
// commit, and once every live process serves this build its announcement lists the kinds the
// store renders (refs.TupleKinds), while the earlier one lists none.
func TestGraphEdgesLosesEveryArmOverAMovedKind(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()

	moved := documentMovedKinds
	createPreviousGraphEdges(t, database)

	fixture := seedGraphEdgeFixture(t, database, service)
	// The rows of one document are put back in the shape the release before this one left
	// them in, so the old arms answer rows of their own while the store answers the rest.
	unwriteTheStoreOfADocument(t, database, graphEdgeLegacyRefKey)
	requireTheIndexStampedTheOtherDocuments(t, database)
	before := readGraphEdges(t, database, "before the backfill", moved, fixture.stored)
	// The store answers the stamped rows of the other two documents, so the reading's comparison
	// of the store's rows is over rows and not over two empty sets. The rows of its class `store`
	// are held to the fixture apart, so they are no such row.
	if stamped, _ := splitStoreClass(before.fromStore); len(stamped) == 0 {
		t.Errorf("the store answers no row before the backfill, so its comparison with the stamped rows proves nothing")
	}
	projected := before.view
	projectedCounts := before.counts
	// The old arms answer rows of each of the four kinds before the backfill, so finding none after
	// it is the per-row test at work and not an arm with nothing to say.
	for index, kind := range moved {
		t.Logf("the old arms answer %d %s rows before the backfill", len(before.old[index]), kind)
		if len(before.old[index]) == 0 {
			t.Errorf("the old arms answer no %s row before the backfill, so finding none after it would prove nothing", kind)
		}
	}

	report, err := graphcensus.Backfill(ctx, database, io.Discard)
	if err != nil {
		t.Fatalf("backfill the store: %v", err)
	}
	for _, kind := range report.Kinds {
		t.Logf("backfill kind=%s rows=%d nodes=%d tuples=%d remaining=%d complete=%t",
			kind.Kind, kind.Rows, kind.Nodes, kind.Tuples, kind.Remaining, kind.Complete)
		if !kind.Complete {
			t.Fatalf("the backfill left %s with rows that name no node: %#v", kind.Kind, kind)
		}
	}
	after := readGraphEdges(t, database, "after the backfill", moved, fixture.stored)
	stored := after.view
	for index, kind := range moved {
		if rows := after.old[index]; len(rows) != 0 {
			t.Errorf("the old arms answer %d %s rows once every row of their table names a node, want none: the store answers them now",
				len(rows), kind)
		}
	}

	if len(projected) == 0 {
		t.Fatal("the view answers no row before the backfill, so this test would prove nothing")
	}
	t.Logf("the view answers %d rows before the backfill and %d after it:\n  %s",
		len(projected), len(stored), strings.Join(edgeShapes(projected), "\n  "))
	requireEveryMovedKind(t, projected)
	requireSameEdges(t, "the backfill", "the view answers it before the backfill", projected, "the view answers it after the backfill", stored)
	// Each reading held its counts to the previous release's count over the rows that release
	// reads, and those rows are the same on both sides of the backfill, so the counts after it are
	// the counts before it. A count map that holds nothing compares equal to another that holds
	// nothing, so the kinds the four kinds point at must each be counted at all.
	for _, kind := range []string{"artifact", "issue", refs.BlockNodeKind} {
		if len(projectedCounts[kind]) == 0 {
			t.Errorf("the %s backlink counts before the backfill are empty, so their comparison proves nothing", kind)
		}
	}
	// followed_by is an ask's, which TestTheAsksArmsAnswerEachRowOnce writes; from_ask and
	// decided_by are a decision block's, which the typed-node pass writes.
	requireTheStoreRendersTheList(t, after.fromStore, graphstore.TupleFollowedBy, "from_ask", graphstore.TupleDecidedBy)

	// Pods of the previous release write beside this one, during a roll or after a rollback.
	written := writeAsThePreviousRelease(t, database, fixture)
	beside := readGraphEdges(t, database, "beside rows the previous release wrote", moved, fixture.stored)
	for _, edge := range written {
		requireAnsweredOnceByItsOldArm(t, "a row the previous release wrote", beside, moved, edge)
	}

	// The rollback.
	deleted, rewritten := rollBackAsThePreviousRelease(t, database, fixture)
	rolledBack := readGraphEdges(t, database, "after the rollback", moved, fixture.stored)
	for _, edge := range deleted {
		if view, old, fromStore := rolledBack.answering(edge); view != 0 || fromStore != 0 || slices.ContainsFunc(old, func(n int) bool { return n != 0 }) {
			t.Errorf("after the rollback the view answers the deleted row %s %d times (the old arms %v, the store %d), want neither: a build of the previous release deleted it",
				edge, view, old, fromStore)
		}
	}
	for _, edge := range rewritten {
		requireAnsweredOnceByItsOldArm(t, "a row the previous release deleted and wrote again", rolledBack, moved, edge)
	}
	requireTheCensusReportsEachDeletedRow(t, takeStoreCensus(t, database), deleted)

	requireTheAnnouncementListsTheArmsKinds(t, database)
}

// createPreviousGraphEdges creates previousGraphEdges from the statement of the migration that
// last stated graph_edges before this child, over the same tables, so that what the release
// before this one reads can be read beside what this one reads, and previousCountedEdges beside it.
func createPreviousGraphEdges(t *testing.T, database *store.Store) {
	t.Helper()
	migration, err := os.ReadFile(previousGraphEdgesMigration)
	if err != nil {
		t.Fatalf("read the previous release's view: %v", err)
	}
	const statement = "create or replace view graph_edges "
	_, view, found := strings.Cut(string(migration), statement)
	if !found {
		t.Fatalf("%s states no %q", previousGraphEdgesMigration, statement)
	}
	if _, err := database.Pool.Exec(context.Background(), "create view "+previousGraphEdges+" "+view); err != nil {
		t.Fatalf("create the previous release's view: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `create view `+previousCountedEdges+` as
		select from_kind, from_id, kind, to_kind, to_id from `+previousGraphEdges+`
		union all
		select from_kind, from_id, kind, to_kind, to_id from graph_edges
		where kind in (`+store.QuoteLiterals(storeClassKinds)+`)
		   or (kind in (`+store.QuoteLiterals(storeClassOwnKinds)+`) and from_kind in (`+store.QuoteLiterals(storeClassSources)+`))`); err != nil {
		t.Fatalf("create the previous release's view with the class store beside it: %v", err)
	}
}

// graphEdgesReading is one reading of the view: the whole view, the previous release's view over
// the same rows, the rows of each moved kind the old arms answer, in the order of the kinds the
// reading was taken with, the rows the store answers, and refs.BacklinkCounts for every node kind
// its arm table declares, kind by kind.
type graphEdgesReading struct {
	view, previous []graphEdgeRow
	old            [][]graphEdgeRow
	fromStore      []graphEdgeRow
	counts         map[string]map[string]int
}

// answering is how often the reading answers edge: from the whole view, from the old arms of each
// moved kind and from the store.
func (r graphEdgesReading) answering(edge graphEdge) (view int, old []int, fromStore int) {
	count := func(rows []graphEdgeRow) int {
		n := 0
		for _, row := range rows {
			if row.edge() == edge {
				n++
			}
		}
		return n
	}
	old = make([]int, len(r.old))
	for index, rows := range r.old {
		old[index] = count(rows)
	}
	return count(r.view), old, count(r.fromStore)
}

// readGraphEdges takes one reading and fails unless every row was answered from the side its own
// projection row decides: the whole view equals the previous release's over the same rows, the old
// arms answer exactly the rows of each moved kind whose row carries no node, and the store exactly
// the rows of the moved kinds whose row carries it. The rows of the class `store` (storeClass),
// which the previous release has no arm for, are set apart from the whole view and from the
// store's rows first and held, in both, to exactly the rows the fixture stated of them (stored).
// It fails as well unless this build's backlink counts are the previous release's over the same
// rows (requireBacklinkCountsAsThePreviousRelease).
func readGraphEdges(t *testing.T, database *store.Store, stage string, moved []movedKind, stored []graphEdgeRow) graphEdgesReading {
	t.Helper()
	reading := graphEdgesReading{
		view:     graphEdgeRows(t, database.Pool, "graph_edges"),
		previous: graphEdgeRows(t, database.Pool, previousGraphEdges),
		old:      make([][]graphEdgeRow, len(moved)),
	}
	view, viewStored := splitStoreClass(reading.view)
	requireSameEdges(t, stage, "graph_edges answers it", view, "the previous release's view reads it", reading.previous)
	requireSameEdges(t, stage+", the store class", "graph_edges answers it", viewStored, "the fixture states it", stored)
	withoutTheStore := graphEdgesWithoutTheStore(t, database)
	reading.fromStore = storeRows(t, stage, reading.view, withoutTheStore)
	fromStore, storeStored := splitStoreClass(reading.fromStore)
	requireSameEdges(t, stage+", the store class", "the store answers it", storeStored, "the fixture states it", stored)
	for _, row := range withoutTheStore {
		if index, ok := movedKindOf(moved, row); ok {
			reading.old[index] = append(reading.old[index], row)
		}
	}
	unmarked := make([][]graphEdgeRow, len(moved))
	var marked []graphEdgeRow
	for _, row := range reading.previous {
		index, ok := movedKindOf(moved, row)
		if !ok {
			continue
		}
		if carriesItsNode(t, database, moved[index], row) {
			marked = append(marked, row)
		} else {
			unmarked[index] = append(unmarked[index], row)
		}
	}
	for index, kind := range moved {
		requireSameEdges(t, fmt.Sprintf("%s, %s", stage, kind),
			"the old arms answer it", reading.old[index], "the previous release reads it from a row of its table that carries no node", unmarked[index])
	}
	requireSameEdges(t, stage,
		"the store answers it", fromStore, "the previous release reads it from a row that carries its node", marked)
	reading.counts = requireBacklinkCountsAsThePreviousRelease(t, database, stage)
	return reading
}

// graphEdgesWithoutTheStore is the whole of graph_edges read with every tuple of the store taken
// away, in a transaction that is rolled back. The rows the view keeps are those of the old arms
// and of the arms over kinds no child has moved, and the rows it loses are the store's.
func graphEdgesWithoutTheStore(t *testing.T, database *store.Store) []graphEdgeRow {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of graph_edges without the store: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `delete from graph_tuples`); err != nil {
		t.Fatalf("take the store's tuples away: %v", err)
	}
	return graphEdgeRows(t, tx, "graph_edges")
}

// storeRows is each row of view as many more times as view answers it than without, the same view
// read with the store's tuples taken away, does. Taking the tuples away can only lose rows, so a
// row without answers more often than view fails the reading.
func storeRows(t *testing.T, stage string, view, without []graphEdgeRow) []graphEdgeRow {
	t.Helper()
	left := edgeCounts(without)
	var stored []graphEdgeRow
	for _, row := range view {
		if key := row.String(); left[key] > 0 {
			left[key]--
			continue
		}
		stored = append(stored, row)
	}
	for _, key := range slices.Sorted(maps.Keys(left)) {
		if left[key] > 0 {
			t.Errorf("%s: %q: graph_edges answers it %d more times with the store's tuples taken away than with them", stage, key, left[key])
		}
	}
	return stored
}

// movedKindOf is the moved kind of row's edge, as an index of moved, and false for an edge of a
// kind no child moved. A block's edge is a document_blocks row's when it is the part_of to its
// document, and a block_refs row's otherwise; a comment's anchored_to and owned_by are each a
// kind of comments, an ask's each a kind of asks, and an ask's followed_by a kind of
// ask_followers.
func movedKindOf(moved []movedKind, row graphEdgeRow) (int, bool) {
	membership := row.kind == "part_of" && row.toKind == "artifact"
	for index, kind := range moved {
		switch {
		case kind.projects == "block" && row.fromKind == refs.BlockNodeKind && membership,
			kind.projects == "block_ref" && row.fromKind == refs.BlockNodeKind && !membership,
			kind.projects == "comment" && row.fromKind == "comment" && row.kind == kind.renders,
			kind.projects == "ask" && row.fromKind == graphstore.KindAsk && row.kind == kind.renders,
			kind.projects == "ask_follower" && row.fromKind == graphstore.KindAsk && row.kind == kind.renders:
			return index, true
		}
	}
	return 0, false
}

// storeClass is whether row is one the store's arms answer as the class `store` (migration
// 20261126050002, kept by 20261126050007 and 20261206174111): a relation the store holds with no
// projection row behind it, of a kind changed_by_run, has_kind, triggered_by, constrained_by or
// prevented_by out of any node, or part_of or authored_by out of an interaction, a lens, a finding
// of a lens (the lens_block the arm after the tuple arm writes it as), a risk or a constraint. It
// is the migration's own rule, read over a row: a row it leaves out - a comment's authored_by, a
// block's part_of its parent - that the view answers is held to the previous release's reading,
// which answers none of them.
func storeClass(row graphEdgeRow) bool {
	return slices.Contains(storeClassKinds, row.kind) ||
		slices.Contains(storeClassOwnKinds, row.kind) && slices.Contains(storeClassSources, row.fromKind)
}

// The rule storeClass reads, in three lists, so the view previousCountedEdges creates holds the
// same rows: the kinds of the class out of any node, and the two kinds of it out of the sources
// that follow them alone.
var (
	storeClassKinds = []string{
		graphstore.TupleChangedByRun, graphstore.TupleHasKind, graphstore.TupleTriggeredBy,
		graphstore.TupleConstrainedBy, graphstore.TuplePreventedBy,
	}
	storeClassOwnKinds = []string{graphstore.TuplePartOf, graphstore.TupleAuthoredBy}
	storeClassSources  = []string{
		graphstore.KindInteraction, graphstore.KindLens, graphstore.KindLensBlock, graphstore.KindRisk, graphstore.KindConstraint,
	}
)

// splitStoreClass is rows without the rows of the class `store`, and those rows apart.
func splitStoreClass(rows []graphEdgeRow) (rest, stored []graphEdgeRow) {
	for _, row := range rows {
		if storeClass(row) {
			stored = append(stored, row)
		} else {
			rest = append(rest, row)
		}
	}
	return rest, stored
}

// carriesItsNode reads whether the projection row behind row, in the table of its moved kind,
// carries its node: the marker that decides whether the old arm or the store answers the row.
func carriesItsNode(t *testing.T, database *store.Store, kind movedKind, row graphEdgeRow) bool {
	t.Helper()
	var statement string
	args := []any{row.fromID}
	switch kind.projects {
	case "block":
		statement = `select node_kind is not null from document_blocks where node_id = $1`
	case "block_ref":
		statement = `select node_kind is not null from block_refs where from_node = $1 and kind = $2 and to_kind = $3 and to_id = $4`
		args = append(args, row.kind, row.toKind, row.toID)
	case "comment":
		statement = `select node_kind is not null from comments where id = $1::uuid`
	case "ask":
		statement = `select node_kind is not null from asks where id = $1::uuid`
	case "ask_follower":
		statement = `select node_kind is not null from ask_followers where ask_id = $1::uuid and session_id = $2`
		args = append(args, row.toID)
	}
	var marked bool
	if err := database.Pool.QueryRow(context.Background(), statement, args...).Scan(&marked); err != nil {
		t.Fatalf("read the %s row behind %s: %v", kind.projects, row, err)
	}
	return marked
}

// requireAnsweredOnceByItsOldArm fails unless the reading answers edge once, from the old arm of
// its kind, and not from the store.
func requireAnsweredOnceByItsOldArm(t *testing.T, what string, reading graphEdgesReading, moved []movedKind, edge graphEdge) {
	t.Helper()
	index, ok := movedKindOf(moved, graphEdgeRow{fromKind: edge.fromKind, fromID: edge.fromID, kind: edge.kind, toKind: edge.toKind, toID: edge.toID})
	if !ok {
		t.Fatalf("%s, %s, is of no moved kind", what, edge)
	}
	view, old, fromStore := reading.answering(edge)
	if view != 1 || old[index] != 1 || fromStore != 0 {
		t.Errorf("%s, %s, is answered %d times by the view, %d by the old arm of %s and %d by the store; want once, from that arm alone",
			what, edge, view, old[index], moved[index], fromStore)
	}
}

// requireEveryMovedKind fails unless the fixture filled each of the four arms this change moves,
// so the comparison below cannot pass over a seed that holds none of them. A pointer is counted
// by its own kind, serves, which is what a block[] attribute of the shipped block schema is
// named, and the link at the retyped block is in neither reading, which is why one pointer
// stands here and two are stored.
func requireEveryMovedKind(t *testing.T, rows []graphEdgeRow) {
	t.Helper()
	held := map[string]int{}
	for _, row := range rows {
		held[row.fromKind+" -"+row.kind+"-> "+row.toKind]++
	}
	for _, shape := range []string{
		"block -part_of-> artifact",
		"block -mentions-> issue",
		"block -serves-> block",
		"comment -anchored_to-> artifact",
		"comment -owned_by-> artifact",
	} {
		if held[shape] == 0 {
			t.Fatalf("the fixture left %q out of the view, so the comparison would prove nothing about that arm:\n  %s",
				shape, strings.Join(edgeShapes(rows), "\n  "))
		}
	}
}

// requireTheStoreRendersTheList fails unless every kind the store answers is one of
// refs.TupleKinds, a block's part_of to its document read as the in_document it renders, and every
// kind of that list but the pointer kinds the fixture writes none of and the kinds in unwritten,
// which another test's fixture writes, is answered: the store renders the list the announcement
// carries and nothing else. The list holds authored_by and part_of for the class `store`, so the
// tuples of those kinds the fixture holds out of other nodes - a comment's authored_by, a block's
// part_of its parent - are kept out of the store's rows by the reading itself, which holds every
// row outside that class to the previous release's (readGraphEdges).
func requireTheStoreRendersTheList(t *testing.T, rows []graphEdgeRow, unwritten ...string) {
	t.Helper()
	list := refs.TupleKinds()
	answered := map[string]int{}
	for _, row := range rows {
		kind := row.kind
		if row.fromKind == refs.BlockNodeKind && kind == "part_of" && row.toKind == "artifact" {
			kind = refs.TupleInDocument
		}
		answered[kind]++
		if !slices.Contains(list, kind) {
			t.Errorf("the store answers %s, of the kind %s, which refs.TupleKinds %v does not list", row, kind, list)
		}
	}
	pointers := pmdoc.LinkKinds()
	for _, kind := range list {
		if answered[kind] == 0 && !slices.Contains(unwritten, kind) && (!slices.Contains(pointers, kind) || kind == "serves") {
			t.Errorf("the store answers no %s edge, which refs.TupleKinds lists and the fixture writes: %v", kind, answered)
		}
	}
	t.Logf("the store renders %v, out of the list %v", answered, list)
}

// edgeShapes is how many rows the view answers of each (from_kind, kind, to_kind), sorted: what
// a reader of a failure needs to see which arm the two readings disagree over.
func edgeShapes(rows []graphEdgeRow) []string {
	held := map[string]int{}
	for _, row := range rows {
		held[row.fromKind+" -"+row.kind+"-> "+row.toKind]++
	}
	shapes := make([]string, 0, len(held))
	for shape, count := range held {
		shapes = append(shapes, fmt.Sprintf("%s: %d", shape, count))
	}
	slices.Sort(shapes)
	return shapes
}

// requireSameEdges fails with every row one reading answers a different number of times from the
// other, both ways, so a run names each difference rather than the first: a row only one holds,
// and a row one answers twice, which an arm left answering beside the store's own does and a
// reading that only asked whether a row is there would miss. leftSays and rightSays say what each
// reading does with a row, written over "it".
func requireSameEdges(t *testing.T, stage, leftSays string, left []graphEdgeRow, rightSays string, right []graphEdgeRow) {
	t.Helper()
	leftCounts, rightCounts := edgeCounts(left), edgeCounts(right)
	for _, row := range slices.Sorted(maps.Keys(leftCounts)) {
		if over, under := leftCounts[row], rightCounts[row]; over != under {
			t.Errorf("%s: %q: %s %d times, and %s %d times", stage, row, leftSays, over, rightSays, under)
		}
	}
	for _, row := range slices.Sorted(maps.Keys(rightCounts)) {
		if leftCounts[row] == 0 {
			t.Errorf("%s: %q: %s 0 times, and %s %d times", stage, row, leftSays, rightSays, rightCounts[row])
		}
	}
	if len(left) != len(right) {
		t.Errorf("%s: %d rows where %s, and %d where %s", stage, len(left), leftSays, len(right), rightSays)
	}
}

// edgeCounts is how many times a reading answers each row.
func edgeCounts(rows []graphEdgeRow) map[string]int {
	counts := make(map[string]int, len(rows))
	for _, row := range rows {
		counts[row.String()]++
	}
	return counts
}

// graphEdgeRows is the whole of view, every column of every row, read through q.
func graphEdgeRows(t *testing.T, q Queryer, view string) []graphEdgeRow {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select from_kind, from_id, kind, to_kind, to_id, created_at, source_seq from `+view+`
		order by from_kind, from_id, kind, to_kind, to_id, created_at, source_seq
	`)
	if err != nil {
		t.Fatalf("read %s: %v", view, err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (graphEdgeRow, error) {
		var edge graphEdgeRow
		err := row.Scan(&edge.fromKind, &edge.fromID, &edge.kind, &edge.toKind, &edge.toID, &edge.createdAt, &edge.sourceSeq)
		return edge, err
	})
	if err != nil {
		t.Fatalf("scan %s: %v", view, err)
	}
	return read
}

// backlinkTargets is every id of kind that an edge of the previous release's view, a tuple or a
// block reference points at when it is read, sorted, and one id nothing points at, which must be
// absent from every answer. The tuples and the block references are read beside the view because
// each can point where the view does not: a tuple outlives the row a build of the previous
// release deleted, and a pointer at a block retyped out of its allowed types is listed by no arm,
// so a count that answered either would rise at an id no edge of the view names.
func backlinkTargets(t *testing.T, database *store.Store, kind string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select to_id from `+previousGraphEdges+` where to_kind = $1
		union select to_id from graph_tuples where to_kind = $1
		union select to_id from block_refs where to_kind = $1
		order by to_id
	`, kind)
	if err != nil {
		t.Fatalf("read the %s ids an edge, a tuple or a block reference points at: %v", kind, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the %s ids an edge, a tuple or a block reference points at: %v", kind, err)
	}
	return append(ids, "nothing-points-at-this")
}

// requireBacklinkCountsAsThePreviousRelease fails unless refs.BacklinkCounts answers, for every
// node kind its arm table declares and at every id backlinkTargets reads for that kind, what the
// previous release's count statement (refstest.ViewBacklinkCountSQL) answers over
// previousCountedEdges, naming the reading, the kind, the id and both counts at each id the two
// differ at. It answers this build's counts, kind by kind.
func requireBacklinkCountsAsThePreviousRelease(t *testing.T, database *store.Store, stage string) map[string]map[string]int {
	t.Helper()
	// The arm table declares a kind for each node kind the registry resolves and for no other, so
	// its kinds are the node kinds this build reads, the list refs binds where the statement
	// binds $3, read from refstest's copy of the table's keys, which refs' own test holds to it.
	kinds := refstest.BacklinkKinds()
	counts := make(map[string]map[string]int, len(kinds))
	for _, kind := range kinds {
		ids := backlinkTargets(t, database, kind)
		count, err := refs.BacklinkCounts(context.Background(), database.Pool, model.Actor{}, kind, ids, nil)
		if err != nil {
			t.Fatalf("%s: count %s backlinks: %v", stage, kind, err)
		}
		previous := refstest.ViewBacklinkCounts(t, database.Pool, previousCountedEdges, kind, ids, kinds, nil)
		if !maps.Equal(count, previous) {
			named := false
			for _, id := range ids {
				if count[id] != previous[id] {
					named = true
					t.Errorf("%s: refs.BacklinkCounts counts %d at the %s %s, and the previous release's count statement over %s counts %d",
						stage, count[id], kind, id, previousCountedEdges, previous[id])
				}
			}
			// Both answer only ids they were asked about, and never a zero, so this is reached
			// only by an answer neither statement can give; it is reported whole rather than
			// passed over.
			if !named {
				t.Errorf("%s: refs.BacklinkCounts counts the %s backlinks %v, and the previous release's count statement over %s counts %v",
					stage, kind, count, previousCountedEdges, previous)
			}
		}
		counts[kind] = count
	}
	return counts
}

// requireTheCensusReportsEachDeletedRow fails unless the store census reports a difference at each
// row a build of the previous release deleted with no retraction: a block and a comment are each
// a live node no row projects, and a block reference is its block's other row, whose links no
// longer agree with the ones its node states.
func requireTheCensusReportsEachDeletedRow(t *testing.T, census *graphcensus.StoreReport, deleted []graphEdge) {
	t.Helper()
	var found []string
	for _, kind := range census.Kinds {
		for _, difference := range append(slices.Clone(kind.ReportedRows), kind.ReportedNodes...) {
			found = append(found, kind.Kind+": "+difference.At+": "+difference.Cause)
		}
	}
	t.Logf("the store census after the rollback reports %d differences:\n  %s", census.Differences(), strings.Join(found, "\n  "))
	for _, edge := range deleted {
		var at, cause string
		switch {
		case edge.kind == "part_of" && edge.fromKind == refs.BlockNodeKind:
			at, cause = refs.BlockNodeKind+": block "+edge.fromID, "a live node no row projects"
		case edge.fromKind == refs.BlockNodeKind:
			at, cause = "block_ref: block_ref "+edge.fromID+" ", "the row and its node disagree"
		default:
			at, cause = "comment: comment "+edge.fromID, "a live node no row projects"
		}
		if !slices.ContainsFunc(found, func(line string) bool {
			return strings.HasPrefix(line, at) && strings.Contains(line, cause)
		}) {
			t.Errorf("the store census reports no difference for the deleted row %s (want %q at %q)", edge, cause, at)
		}
	}
}

// requireTheAnnouncementListsTheArmsKinds seeds the announcement a build of the previous release
// makes, an insert naming only its commit, registers a process serving this build, and runs this
// build's announcer until it announces: the newest announcement then lists refs.TupleKinds, the
// kinds the store renders, and the earlier one lists none.
func requireTheAnnouncementListsTheArmsKinds(t *testing.T, database *store.Store) {
	t.Helper()
	const (
		previousBuild = "0000000000000000000000000000000000000001"
		thisBuild     = "0000000000000000000000000000000000000002"
	)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into server_build_announcements (commit) values ($1)`, previousBuild); err != nil {
		t.Fatalf("announce the previous release's build as it announces itself: %v", err)
	}
	registration, err := processes.Register(ctx, database.Pool, processes.Instance{
		Commit: thisBuild, SigningKeys: []string{"graph-edges-test-key"}, SchemaVersion: pmdoc.SchemaVersion(), SchemaCreatable: pmdoc.SchemaCreatable(),
	})
	if err != nil {
		t.Fatalf("register a process serving this build: %v", err)
	}
	defer func() { _ = registration.Deregister(context.Background()) }()
	running, stop := context.WithCancel(ctx)
	defer stop()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		startup.New(startup.Deps{Pool: database.Pool, Commit: thisBuild, TupleKinds: refs.TupleKinds}).Run(running)
	}()
	testwait.Until(t, "this build's announcement", func() (int, bool) {
		var announced int
		if err := database.Pool.QueryRow(ctx, `select count(*) from server_build_announcements where commit = $1`, thisBuild).Scan(&announced); err != nil {
			t.Fatalf("read the announcements: %v", err)
		}
		return announced, announced != 0
	})
	stop()
	testwait.Receive(t, "the announcer to return once its context ended", stopped)
	rows, err := database.Pool.Query(ctx, `select commit, tuple_kinds from server_build_announcements order by seq`)
	if err != nil {
		t.Fatalf("read the announcements: %v", err)
	}
	type announcement struct {
		commit string
		kinds  []string
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (announcement, error) {
		var a announcement
		err := row.Scan(&a.commit, &a.kinds)
		return a, err
	})
	if err != nil {
		t.Fatalf("scan the announcements: %v", err)
	}
	if len(read) != 2 || read[0].commit != previousBuild || read[1].commit != thisBuild {
		t.Fatalf("the announcements are %+v, want the previous release's build and then this one's", read)
	}
	if want := refs.TupleKinds(); !slices.Equal(read[1].kinds, want) {
		t.Errorf("the newest announcement lists the kinds %v, want %v, the list the store renders", read[1].kinds, want)
	}
	if read[0].kinds != nil {
		t.Errorf("the previous release's announcement lists the kinds %v, want none", read[0].kinds)
	}
	t.Logf("the newest announcement, of %s, lists %v; the previous release's, of %s, lists none", thisBuild, read[1].kinds, previousBuild)
}

// unwriteTheStoreOfADocument puts the rows of the document at refKey back in the shape the
// release before the node and tuple store left them in: its document_blocks and block_refs
// rows name no node, and the store holds neither the nodes of its blocks nor anything stated
// about them. That is what a database holds for a document the backfill has not reached, and
// what a pod of that release writes while a roll is half done. The view then answers those
// rows from the four old arms and every other row from the store, which is the reading this
// test takes first.
func unwriteTheStoreOfADocument(t *testing.T, database *store.Store, refKey string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the unwriting of %s: %v", refKey, err)
	}
	defer tx.Rollback(ctx)
	var rows, links int64
	for _, unwritten := range []struct {
		what, statement string
		touched         *int64
	}{
		{"document_blocks", `update document_blocks d set node_kind = null, node_address = null, parent_block_id = null
		 from artifacts a where a.id = d.artifact_id and a.ref_key = $1`, &rows},
		{"block_refs", `update block_refs r set node_kind = null, node_address = null
		 from artifacts a where a.id = r.artifact_id and a.ref_key = $1`, &links},
	} {
		tag, err := tx.Exec(ctx, unwritten.statement, refKey)
		if err != nil {
			t.Fatalf("take the node columns off the %s rows of %s: %v", unwritten.what, refKey, err)
		}
		*unwritten.touched = tag.RowsAffected()
	}
	for _, statement := range []string{
		`delete from graph_tuples where from_kind = $1 and starts_with(from_id, $2)`,
		`delete from graph_nodes where kind = $1 and starts_with(id, $2)`,
	} {
		if _, err := tx.Exec(ctx, statement, refs.BlockNodeKind, refKey+"#"); err != nil {
			t.Fatalf("take the store's rows of the blocks of %s away: %v", refKey, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the unwriting of %s: %v", refKey, err)
	}
	// The reading that follows holds the per-row rule only if this document really left rows
	// of both tables naming no node.
	if rows == 0 || links == 0 {
		t.Fatalf("unwriting %s left %d block rows and %d link rows naming no node, want some of each", refKey, rows, links)
	}
	t.Logf("%s holds %d block rows and %d link rows that name no node", refKey, rows, links)
}

// requireTheIndexStampedTheOtherDocuments reads, before the backfill, the rows of the two
// documents the fixture leaves as the block index wrote them, target.md and plan.md: each holds
// block rows, plan.md holds link rows too, and every one of them carries the node the index
// stamped. The store is held to answering exactly the rows that carry their node, so a fixture
// whose rows carried none would hold it to answering nothing and pass.
func requireTheIndexStampedTheOtherDocuments(t *testing.T, database *store.Store) {
	t.Helper()
	for _, held := range []struct{ table, refKey string }{
		{"document_blocks", "CORE-1/target"},
		{"document_blocks", "CORE-1/plan"},
		{"block_refs", "CORE-1/plan"},
	} {
		var rows, stamped int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*), count(*) filter (where r.node_kind is not null and r.node_address is not null)
			from `+held.table+` r join artifacts a on a.id = r.artifact_id
			where a.ref_key = $1
		`, held.refKey).Scan(&rows, &stamped); err != nil {
			t.Fatalf("read the %s rows of %s: %v", held.table, held.refKey, err)
		}
		if rows == 0 || stamped != rows {
			t.Errorf("before the backfill %s holds %d %s row(s), %d of them naming the node the block index stamped, want some and every one",
				held.refKey, rows, held.table, stamped)
			continue
		}
		t.Logf("before the backfill %s holds %d %s row(s), each naming its node", held.refKey, rows, held.table)
	}
}

// writeAsThePreviousRelease writes a comment and a block reference as a pod of the release before
// this one writes them, naming no node and stating no tuple, and answers their edges: a comment
// the plan owns, and a mention of CORE-2 out of the target's r1, whose own row carries its node.
func writeAsThePreviousRelease(t *testing.T, database *store.Store, fixture graphEdgeFixture) []graphEdge {
	t.Helper()
	ctx := context.Background()
	comment := scanGraphEdgeFixture(t, database, "the previous release's comment", `
		insert into comments (artifact_id, author, body)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'written by the previous release')
		returning id::text
	`, fixture.plan)
	if _, err := database.Pool.Exec(ctx, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		values ($1::uuid, 'r1', 'CORE-1/target#r1', 'issue', 'CORE-2', 'mentions', 2)
	`, fixture.target); err != nil {
		t.Fatalf("write the previous release's block reference: %v", err)
	}
	return []graphEdge{
		{"comment", comment, "owned_by", "artifact", "CORE-1/plan"},
		{refs.BlockNodeKind, "CORE-1/target#r1", "mentions", "issue", "CORE-2"},
	}
}

// rollBackAsThePreviousRelease does what a build of the release before this one does after a
// rollback, which retracts nothing in the store: it deletes a stamped block row (the target's
// paragraph, which holds no link), a stamped block reference (the mention of CORE-2 from t1's
// paragraph, beside that paragraph's mention of the target, so the block keeps a row the census
// reads its links against, and beside the plan's other mentions of CORE-2, so the document's own
// mention stays held by a block) and a stamped comment (the one anchored on the plan), and
// deletes a second stamped block row (the plan's outer) and block reference (the mention out of
// the inner block's paragraph) and writes each again naming no node, dated by that write. It
// answers the edges of the deleted rows and of the rewritten ones.
func rollBackAsThePreviousRelease(t *testing.T, database *store.Store, fixture graphEdgeFixture) (deleted, rewritten []graphEdge) {
	t.Helper()
	ctx := context.Background()
	var paragraphs []string
	rows, err := database.Pool.Query(ctx, `
		delete from document_blocks d using artifacts a
		where a.id = d.artifact_id and a.ref_key = 'CORE-1/target' and d.type = 'paragraph'
		  and d.parent_block_id is null and d.node_kind is not null
		returning d.node_id
	`)
	if err == nil {
		paragraphs, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil || len(paragraphs) != 1 {
		t.Fatalf("delete the target's paragraph: deleted %v, %v; want its one stamped row", paragraphs, err)
	}
	cites, inner := paragraphOf(t, database, "t1"), paragraphOf(t, database, "inner")
	if tag, err := database.Pool.Exec(ctx, `
		delete from block_refs where from_node = $1 and kind = 'mentions' and to_kind = 'issue' and to_id = 'CORE-2'
		  and node_kind is not null
	`, cites); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("delete the mention of CORE-2 out of t1's paragraph: %d rows, %v", tag.RowsAffected(), err)
	}
	if tag, err := database.Pool.Exec(ctx, `delete from comments where id = $1::uuid and node_kind is not null`, fixture.anchored); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("delete the anchored comment: %d rows, %v", tag.RowsAffected(), err)
	}
	rewriteAsThePreviousRelease(t, database, "the plan's outer block", "document_blocks", `node_id = $1`, "CORE-1/plan#outer")
	rewriteAsThePreviousRelease(t, database, "the mention out of the inner block's paragraph", "block_refs",
		`from_node = $1 and kind = 'mentions' and to_kind = 'issue' and to_id = 'CORE-2'`, inner)
	deleted = []graphEdge{
		{refs.BlockNodeKind, paragraphs[0], "part_of", "artifact", "CORE-1/target"},
		{refs.BlockNodeKind, cites, "mentions", "issue", "CORE-2"},
		{"comment", fixture.anchored, "anchored_to", "artifact", "CORE-1/plan"},
	}
	rewritten = []graphEdge{
		{refs.BlockNodeKind, "CORE-1/plan#outer", "part_of", "artifact", "CORE-1/plan"},
		{refs.BlockNodeKind, inner, "mentions", "issue", "CORE-2"},
	}
	return deleted, rewritten
}

// paragraphOf is the node address of the paragraph the plan's block parent holds, which is the
// block that holds the links written in that block's text.
func paragraphOf(t *testing.T, database *store.Store, parent string) string {
	t.Helper()
	return scanGraphEdgeFixture(t, database, "the paragraph of the plan's "+parent, `
		select d.node_id from document_blocks d join artifacts a on a.id = d.artifact_id
		where a.ref_key = 'CORE-1/plan' and d.parent_block_id = $1 and d.type = 'paragraph'
	`, parent)
}

// rewriteAsThePreviousRelease deletes the one stamped row of table that key names, with args
// bound, and writes it again as a build of the previous release writes such a row: the same row,
// naming no node, with no parent where the table has one, and dated by the write that inserted it.
func rewriteAsThePreviousRelease(t *testing.T, database *store.Store, what, table, key string, args ...any) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the rewrite of %s: %v", what, err)
	}
	defer tx.Rollback(ctx)
	unset := "node_kind = null, node_address = null, created_at = clock_timestamp()"
	if table == "document_blocks" {
		unset += ", parent_block_id = null"
	}
	for _, statement := range []struct {
		sql   string
		bound bool
	}{
		{`create temp table rewritten on commit drop as select * from ` + table + ` where ` + key + ` and node_kind is not null`, true},
		{`delete from ` + table + ` where ` + key, true},
		{`update rewritten set ` + unset, false},
		{`insert into ` + table + ` select * from rewritten`, false},
	} {
		var bound []any
		if statement.bound {
			bound = args
		}
		tag, err := tx.Exec(ctx, statement.sql, bound...)
		if err != nil {
			t.Fatalf("rewrite %s: %s: %v", what, statement.sql, err)
		}
		if !strings.HasPrefix(statement.sql, "create") && tag.RowsAffected() != 1 {
			t.Fatalf("rewrite %s: %s touched %d rows, want the one", what, statement.sql, tag.RowsAffected())
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the rewrite of %s: %v", what, err)
	}
}

// The documents the fixture writes. target.md holds the two requirements a plan_task's serves
// may point at, and the check a risk's prevented_by points at (writeTheStoreClass), since the
// store's type rule lets prevented_by point at a check block alone; its second version retypes
// one of the requirements to a callout, which the attribute does not allow, so the link stored
// at it is listed by no arm. plan.md holds a pointer at each, the
// first holding a paragraph that mentions both CORE-2 and the target, a mention of CORE-2 from a
// block inside another block, a block a later version drops and a later one brings back, and a
// block a later version drops for good.
// legacy.md is the document whose rows are put back in the shape the release before this one
// left them in: it holds a nested block and a mention, so each of the two block arms has a row of
// its own to answer while the rows of the other two documents are answered by the store.
const (
	graphEdgeTarget = ":::requirement{#r1}\nThe view answers one row per edge.\n:::\n\n" +
		":::requirement{#r2}\nA requirement a later version retypes.\n:::\n\n" +
		"A paragraph of the target.\n\n" +
		":::check{#c1}\nThe view answers the risk's check.\n:::\n"

	graphEdgeRetyped = ":::requirement{#r1}\nThe view answers one row per edge.\n:::\n\n" +
		":::callout{#r2 kind=\"note\" title=\"\"}\nA requirement a later version retypes.\n:::\n\n" +
		"A paragraph of the target.\n\n" +
		":::check{#c1}\nThe view answers the risk's check.\n:::\n"

	graphEdgePlanPointers = ":::plan_task{#t1 serves=\"dispatch://CORE-1/artifact/target#b-r1\"}\n" +
		"Serve the requirement, after dispatch://CORE-2 and dispatch://CORE-1/artifact/target.\n:::\n\n" +
		":::plan_task{#t2 serves=\"dispatch://CORE-1/artifact/target#b-r2\"}\nServe the one that is retyped.\n:::\n\n" +
		"::::callout{#outer kind=\"note\" title=\"\"}\nOuter.\n\n" +
		":::callout{#inner kind=\"note\" title=\"\"}\nInner, after dispatch://CORE-2.\n:::\n\n::::\n"

	graphEdgePlanWhole = graphEdgePlanPointers + "\n" +
		":::callout{#revive kind=\"note\" title=\"\"}\nA block a version drops and another brings back, citing dispatch://CORE-2.\n:::\n\n" +
		":::callout{#dropped kind=\"note\" title=\"\"}\nA block a version drops for good, citing dispatch://CORE-2.\n:::\n"

	graphEdgePlanRestored = graphEdgePlanPointers + "\n" +
		":::callout{#revive kind=\"note\" title=\"\"}\nA block a version drops and another brings back, citing dispatch://CORE-2.\n:::\n"

	graphEdgeLegacy = "::::callout{#held kind=\"note\" title=\"\"}\nA block that holds another.\n\n" +
		":::callout{#inside kind=\"note\" title=\"\"}\nInside, after dispatch://CORE-2.\n:::\n\n::::\n"
)

// graphEdgeLegacyRefKey is the ref_key of legacy.md, the document unwriteTheStoreOfADocument is
// run over: `createOwedDocument` hangs every document of this fixture on CORE-1 under its slug.
const graphEdgeLegacyRefKey = "CORE-1/legacy"

// graphEdgeFixture is what seedGraphEdgeFixture wrote that the rollback names: the ids of the
// target and the plan, and of the comment anchored on the plan; and the rows of the store's class
// `store` it stated, which every reading holds the view to (readGraphEdges).
type graphEdgeFixture struct {
	target, plan, anchored string
	stored                 []graphEdgeRow
}

// seedGraphEdgeFixture writes what the four moved arms carry, through the paths that write it in
// a deployment: three documents indexed by the block-index tick, one of them at three versions
// so that a block is dropped and brought back and so that a version's edges carry the
// source_seq of the event that recorded it, and three comments written as a build before the
// store existed wrote them, which the backfill states. The third document, legacy.md, is the
// one the caller unwrites the store of. Beside them it states the store's own relations, which
// no arm but the tuple arm answers (writeTheStoreClass).
func seedGraphEdgeFixture(t *testing.T, database *store.Store, service *Service) graphEdgeFixture {
	t.Helper()
	ctx := context.Background()
	// The target is indexed before the document that points at it: a write states a pointer
	// only at a block the store holds and only at a type the attribute allows, which is why the
	// link at a type it does not allow is made by retyping the target below.
	target := createOwedDocument(t, database, service, "CORE-1", "", "target", graphEdgeTarget, "")
	settle(t, database, target)
	if ticks := drainBlockIndex(t, service, "the target document"); ticks == 0 {
		t.Fatal("the fixture indexed no document")
	}
	plan := createOwedDocument(t, database, service, "CORE-1", "", "plan", graphEdgePlanWhole, "")
	settle(t, database, plan)
	if ticks := drainBlockIndex(t, service, "the document that points at it"); ticks == 0 {
		t.Fatal("the fixture indexed no document holding a pointer")
	}

	legacy := createOwedDocument(t, database, service, "CORE-1", "", "legacy", graphEdgeLegacy, "")
	settle(t, database, legacy)
	if ticks := drainBlockIndex(t, service, "the document the store is unwritten of"); ticks == 0 {
		t.Fatal("the fixture indexed no document to unwrite the store of")
	}

	// The retype, which no pass over plan.md follows: its stored link at r2 stands and is
	// listed by neither arm while r2 is a callout.
	writeVersionAsAnOlderBuild(t, database, service, target, "target.md", graphEdgeRetyped)
	if ticks := drainBlockIndex(t, service, "the version that retypes r2"); ticks == 0 {
		t.Fatal("the version that retypes r2 was not indexed")
	}

	// Version 2 of plan.md drops two blocks: the mentions they held are retracted with their
	// rows, and their nodes are stated gone while their in_document tuples stand, which the
	// tuple arm's join and its gone test each keep out. Version 3 brings one of them back under
	// its own id.
	writeVersionAsAnOlderBuild(t, database, service, plan, "plan.md", graphEdgePlanPointers)
	if ticks := drainBlockIndex(t, service, "the version that drops two blocks"); ticks == 0 {
		t.Fatal("the version that drops two blocks was not indexed")
	}
	writeVersionAsAnOlderBuild(t, database, service, plan, "plan.md", graphEdgePlanRestored)
	if ticks := drainBlockIndex(t, service, "the version that brings one back"); ticks == 0 {
		t.Fatal("the version that brings one back was not indexed")
	}

	// The block version 2 dropped and version 3 brought back is one node, stated gone and then
	// live again, and its row, written again by version 3, names that node.
	requireTheRestoredBlockIsLive(t, database, "CORE-1/plan", "revive")

	var gone, live int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) filter (where state = 'gone'), count(*) filter (where state = 'live')
		from graph_nodes where kind = $1
	`, refs.BlockNodeKind).Scan(&gone, &live); err != nil {
		t.Fatalf("count the block nodes: %v", err)
	}
	if gone == 0 || live == 0 {
		t.Fatalf("the fixture left %d gone and %d live block nodes; it must hold both", gone, live)
	}
	var pointers int
	if err := database.Pool.QueryRow(ctx,
		`select count(*) from block_refs where to_types is not null`).Scan(&pointers); err != nil {
		t.Fatalf("count the pointers: %v", err)
	}
	if pointers != 2 {
		t.Fatalf("the fixture stored %d pointers with targets; want the two plan_task serves rows", pointers)
	}

	// The comments of a build before the store existed: one anchored on a document, one owned
	// by one, and a reply, whose own arms this change leaves alone.
	owner := scanGraphEdgeFixture(t, database, "the owned comment", `
		insert into comments (artifact_id, author, body)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'owned by the plan')
		returning id::text
	`, plan)
	anchored := scanGraphEdgeFixture(t, database, "the anchored comment", `
		insert into comments (issue_key, author, body, anchor)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'anchored on the plan', jsonb_build_object('artifact_id', $1::text))
		returning id::text
	`, plan)
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (artifact_id, author, body, reply_to)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'a reply', $2::uuid)
	`, plan, owner); err != nil {
		t.Fatalf("write the reply: %v", err)
	}
	stored := writeTheStoreClass(t, database)
	return graphEdgeFixture{target: target, plan: plan, anchored: anchored, stored: stored}
}

// graphEdgeStoredAt is when the fixture states the store's own relations: one instant, at the
// microsecond Postgres keeps, so each row the view answers of them is the row stated here.
var graphEdgeStoredAt = time.Date(2026, time.November, 16, 9, 0, 0, 0, time.UTC)

// graphEdgeConstrained is the block the fixture holds to a constraint: the target's first
// requirement, which every version of the target holds and the rollback leaves alone. A risk's
// check points at graphEdgeChecked, the target's check, which every version holds as well.
const (
	graphEdgeConstrained = "CORE-1/target#r1"
	graphEdgeChecked     = "CORE-1/target#c1"
)

// writeTheStoreClass states, through the store's own writer, one tuple of each kind the view's
// tuple arm answers as its class `store` (migration 20261126050002) and a part_of out of a lens:
// a lens placed under CORE-1, of the kind pre-mortem, triggered by a second lens, which is placed
// under CORE-1 before it, since a lens is triggered only by a lens invoked before it (graphstore's
// pointerRules), written by alice and changed by a run; a risk that a check block covers; and the
// target's r1, held to a constraint. Their writers are api's (writeReasoningNodes,
// recordGoingRequest), which this package cannot import, so the nodes are written here through
// graphstore.Write, each project-visible and live, in CORE: the view reads no visibility, so the
// run, which its own writer reserves for its author, answers the same here.
// It answers the rows the view is to answer of the class: those, each dated by its tuple and
// carrying no source_seq, and beside them the lens catalogue's seeded sources (seededStoreClass).
func writeTheStoreClass(t *testing.T, database *store.Store) []graphEdgeRow {
	t.Helper()
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	const (
		lens       = "5a1e0000-0000-4000-8000-000000000001"
		trigger    = "5a1e0000-0000-4000-8000-000000000002"
		risk       = "5a1e0000-0000-4000-8000-000000000003"
		constraint = "5a1e0000-0000-4000-8000-000000000004"
		run        = "5a1e0000-0000-4000-8000-000000000005"
	)
	var nodes []graphstore.Node
	for _, node := range [][2]string{
		{graphstore.KindLens, lens}, {graphstore.KindLens, trigger}, {graphstore.KindRisk, risk},
		{graphstore.KindConstraint, constraint}, {graphstore.KindInteraction, run},
	} {
		nodes = append(nodes, graphstore.Node{
			Kind: node[0], ID: node[1], Supertag: node[0],
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: "CORE",
			MadeAt: graphEdgeStoredAt, MadeBy: alice, SourceEvent: graphstore.NoEvent,
		})
	}
	authorKind, author, named := graphstore.AuthorOf(alice)
	if !named {
		t.Fatalf("alice names no author node: %#v", alice)
	}
	edges := []graphEdge{
		{graphstore.KindLens, trigger, graphstore.TuplePartOf, "issue", "CORE-1"},
		{graphstore.KindLens, lens, graphstore.TuplePartOf, "issue", "CORE-1"},
		{graphstore.KindLens, lens, graphstore.TupleAuthoredBy, authorKind, author},
		{graphstore.KindLens, lens, graphstore.TupleHasKind, graphstore.KindLensKind, "pre-mortem"},
		{graphstore.KindLens, lens, graphstore.TupleTriggeredBy, graphstore.KindLens, trigger},
		{graphstore.KindLens, lens, graphstore.TupleChangedByRun, graphstore.KindInteraction, run},
		{refs.BlockNodeKind, graphEdgeConstrained, graphstore.TupleConstrainedBy, graphstore.KindConstraint, constraint},
		{graphstore.KindRisk, risk, graphstore.TuplePreventedBy, refs.BlockNodeKind, graphEdgeChecked},
	}
	tuples := make([]graphstore.Tuple, 0, len(edges))
	rows := make([]graphEdgeRow, 0, len(edges))
	for _, edge := range edges {
		tuples = append(tuples, graphstore.Tuple{
			FromKind: edge.fromKind, FromID: edge.fromID, Kind: edge.kind, ToKind: edge.toKind, ToID: edge.toID,
			At: graphEdgeStoredAt, Who: alice, SourceEvent: graphstore.NoEvent, Asserted: true,
		})
		rows = append(rows, graphEdgeRow{
			fromKind: edge.fromKind, fromID: edge.fromID, kind: edge.kind, toKind: edge.toKind, toID: edge.toID,
			createdAt: graphEdgeStoredAt,
		})
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the store's own relations: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		t.Fatalf("write the store's own relations: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the store's own relations: %v", err)
	}
	for _, row := range rows {
		if !storeClass(row) {
			t.Fatalf("the fixture states %s as of the class store, which the view's rule does not read it as", row)
		}
	}
	return append(rows, seededStoreClass(t, database)...)
}

// seededStoreClass is the rows of the class `store` every migrated store holds before any write:
// the one constrained_by tuple from each kind of the lens catalogue to its source (migrations
// 20261123174710 and 20261123174720), read from the store as the seed wrote them, so a kind the
// seed adds or drops moves every expectation built on them with it.
func seededStoreClass(t *testing.T, database *store.Store) []graphEdgeRow {
	t.Helper()
	seeded, err := database.Pool.Query(context.Background(), `
		select from_id, to_id, at from graph_tuples
		where from_kind = $1 and kind = $2 and to_kind = $3 and asserted
		order by from_id`, graphstore.KindLensKind, graphstore.TupleConstrainedBy, graphstore.KindConstraint)
	if err != nil {
		t.Fatalf("read the lens catalogue's seeded sources: %v", err)
	}
	defer seeded.Close()
	var rows []graphEdgeRow
	for seeded.Next() {
		row := graphEdgeRow{fromKind: graphstore.KindLensKind, kind: graphstore.TupleConstrainedBy, toKind: graphstore.KindConstraint}
		if err := seeded.Scan(&row.fromID, &row.toID, &row.createdAt); err != nil {
			t.Fatalf("read a seeded source of the lens catalogue: %v", err)
		}
		rows = append(rows, row)
	}
	if err := seeded.Err(); err != nil {
		t.Fatalf("read the lens catalogue's seeded sources: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("the migrated store holds no constrained_by tuple of the lens catalogue, which its migrations seed")
	}
	return rows
}

// writeVersionAsAnOlderBuild replaces the document's live text with markdown and writes the
// version a build without the block index wrote: the version row, the artifact.version event
// that recorded it, whose seq it takes off the issue's own counter as events.Append does
// (documentEvent), and the settlement cleared. The trigger of migration 0122 leaves the document
// owed a block index, and the tick indexes it, which is the one path in this package that states a
// version's blocks and links in the store.
func writeVersionAsAnOlderBuild(t *testing.T, database *store.Store, service *Service, artifactID, name, markdown string) {
	t.Helper()
	ctx := context.Background()
	browserReplaceText(t, service, artifactID, markdown, model.Actor{Kind: "user", ID: "alice"})
	waitForLandedAppends(t, service, artifactID)
	live, _, err := service.TextWithBlocks(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the live text of %s: %v", artifactID, err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the version: %v", err)
	}
	defer tx.Rollback(ctx)
	var number int
	if err := tx.QueryRow(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select $1, max(number) + 1, $2, '[{"kind":"user","id":"alice"}]' from artifact_versions where artifact_id = $1
		returning number
	`, artifactID, live).Scan(&number); err != nil {
		t.Fatalf("write the version of %s: %v", artifactID, err)
	}
	appendDocumentEvent(t, ctx, tx, "artifact.version", versionEventPayload(t, artifactID, name, number))
	if _, err := tx.Exec(ctx, `delete from doc_settlements_pending where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("settle %s: %v", artifactID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the version of %s: %v", artifactID, err)
	}
}

func scanGraphEdgeFixture(t *testing.T, database *store.Store, what, statement string, args ...any) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), statement, args...).Scan(&id); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return id
}

// The three old arms over an ask's relations answer each row once, from the side the row itself
// decides: the asks arms of anchored_to and owned_by and the ask_followers arm of followed_by
// answer only the rows whose node_kind is null, and the store answers those relations from an
// ask's node only while the asks row, or the ask_followers row of that ask and that session,
// carries the node.
//
// It is TestGraphEdgesLosesEveryArmOverAMovedKind's reading over the asks and their followers:
// every reading reads the whole view, the view of the release before the store (the same
// previousGraphEdges) over the same rows, and the whole view with the store's tuples taken away,
// and holds the whole view to the previous one row for row, each row of the seven moved kinds to
// exactly one side, decided by its own projection row, the rows of the class `store` to the lens
// catalogue's seeded sources, which are the only ones this fixture holds (seededStoreClass), and
// refs.BacklinkCounts, for every node kind, to what the previous release's count statement
// answers over the same rows (requireBacklinkCountsAsThePreviousRelease).
//
// The readings, in order. Before the backfill, three asks and two followers written as a build
// before this release wrote them, naming no node, come from the three old arms, each of which
// answers rows of its own, while an ask block this release's writer opens (createAskBlock), whose
// row and whose author's follower row it marks, comes from the store alone. After the backfill
// (`backfill-graph-store`) every row is marked: the three old arms answer nothing, the store
// answers every row, and the whole view is what it was before it. An ask and a follower then
// written as the previous release writes them, naming no node, come from their old arms alone.
// Then the rollback, as a build of the previous release does it, retracting nothing in the store:
// a marked follower row and a marked ask (with its follower row) deleted are answered from neither
// side, and a marked follower row deleted and written again naming no node answers once, from the
// old arm.
//
// Each case fails when its arm's marker test is taken out of the view: an old arm without its
// `node_kind is null` answers a marked row beside the store, and a store without its join to asks
// or ask_followers answers a deleted row.
func TestTheAsksArmsAnswerEachRowOnce(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()

	moved := slices.Concat(documentMovedKinds, askMovedKinds)
	firstAsked := len(documentMovedKinds)
	createPreviousGraphEdges(t, database)

	fixture := seedAskArmsFixture(t, database, service)
	stored := seededStoreClass(t, database)
	before := readGraphEdges(t, database, "before the backfill", moved, stored)
	projectedCounts := before.counts
	for index, kind := range askMovedKinds {
		t.Logf("the old arms answer %d %s rows before the backfill", len(before.old[firstAsked+index]), kind)
		if len(before.old[firstAsked+index]) == 0 {
			t.Errorf("the old arms answer no %s row before the backfill, so finding none after it would prove nothing", kind)
		}
	}
	for _, edge := range fixture.made {
		if view, old, fromStore := before.answering(edge); view != 1 || fromStore != 1 || slices.ContainsFunc(old, func(n int) bool { return n != 0 }) {
			t.Errorf("before the backfill the view answers %s, which this release's writer marked, %d times (the old arms %v, the store %d); want once, from the store",
				edge, view, old, fromStore)
		}
	}

	report, err := graphcensus.Backfill(ctx, database, io.Discard)
	if err != nil {
		t.Fatalf("backfill the store: %v", err)
	}
	stated := map[string]graphcensus.KindBackfill{}
	for _, kind := range report.Kinds {
		stated[kind.Kind] = kind
		if !kind.Complete {
			t.Fatalf("the backfill left %s with rows that name no node: %#v", kind.Kind, kind)
		}
	}
	if stated["asks"].Rows != 3 || stated["ask_followers"].Rows != 2 {
		t.Fatalf("the backfill marked %d asks and %d followers, want the 3 and the 2 written before this release", stated["asks"].Rows, stated["ask_followers"].Rows)
	}
	after := readGraphEdges(t, database, "after the backfill", moved, stored)
	for index, kind := range askMovedKinds {
		if rows := after.old[firstAsked+index]; len(rows) != 0 {
			t.Errorf("the old arms answer %d %s rows once every row of their table names its node, want none: the store answers them now",
				len(rows), kind)
		}
	}
	requireSameEdges(t, "the backfill", "the view answers it before the backfill", before.view, "the view answers it after the backfill", after.view)
	// Each reading held its counts to the previous release's count over the rows that release
	// reads, and those rows are the same on both sides of the backfill, so the counts after it are
	// the counts before it. A count map that holds nothing compares equal to another that holds
	// nothing, so the kinds the three arms point at must each be counted at all.
	for _, kind := range []string{"artifact", graphstore.KindSession} {
		if len(projectedCounts[kind]) == 0 {
			t.Errorf("the %s backlink counts before the backfill are empty, so their comparison proves nothing", kind)
		}
	}
	rendered := map[string]int{}
	for _, row := range after.fromStore {
		if row.fromKind == graphstore.KindAsk {
			rendered[row.kind]++
		}
	}
	for _, kind := range []string{graphstore.TupleAnchoredTo, graphstore.TupleOwnedBy, graphstore.TupleFollowedBy} {
		if rendered[kind] == 0 {
			t.Errorf("after the backfill the store renders no ask %s: %v", kind, rendered)
		}
	}
	t.Logf("after the backfill the store renders the asks' %v", rendered)

	// Pods of the previous release write beside this one, during a roll or after a rollback.
	written := writeAsksAsThePreviousRelease(t, database, fixture)
	beside := readGraphEdges(t, database, "beside rows the previous release wrote", moved, stored)
	for _, edge := range written {
		requireAnsweredOnceByItsOldArm(t, "a row the previous release wrote", beside, moved, edge)
	}

	deleted, rewritten := rollBackAsksAsThePreviousRelease(t, database, fixture)
	rolledBack := readGraphEdges(t, database, "after the rollback", moved, stored)
	for _, edge := range deleted {
		if view, old, fromStore := rolledBack.answering(edge); view != 0 || fromStore != 0 || slices.ContainsFunc(old, func(n int) bool { return n != 0 }) {
			t.Errorf("after the rollback the view answers the deleted row %s %d times (the old arms %v, the store %d), want neither: a build of the previous release deleted it",
				edge, view, old, fromStore)
		}
	}
	for _, edge := range rewritten {
		requireAnsweredOnceByItsOldArm(t, "a row the previous release deleted and wrote again", rolledBack, moved, edge)
	}
}

// askArmsFixture is what seedAskArmsFixture wrote that the later steps name: the issue's document
// and the project's, the three asks written as a build before this release wrote them (one
// anchored on the document, one owned by the project's document, one whose block the document
// holds), the ask block this release's writer opened, and that ask's edges, which its writer
// marked.
type askArmsFixture struct {
	document, runbook               string
	anchored, owned, block, created string
	made                            []graphEdge
}

// askArmsSession and createdAskSession are the sessions that follow the fixture's asks: the one
// the rows written before this release name, and the author of the ask block this release opens.
const (
	askArmsSession    = "session-legacy"
	createdAskSession = "session-made"
)

// seedAskArmsFixture writes the asks the three arms carry: a document of CORE-1 and a document of
// project CORE, three asks and two followers as a build before this release wrote them - rows that
// name no node, of asks the store holds no node of - and an ask block this release's writer opens
// on the document (createAskBlock), whose author is a session that follows it, caused as the
// settlement that opens it causes it.
func seedAskArmsFixture(t *testing.T, database *store.Store, service *Service) askArmsFixture {
	t.Helper()
	ctx := context.Background()
	var fixture askArmsFixture
	fixture.document = createOwedDocument(t, database, service, "CORE-1", "", "choices", "Choices.\n", "")
	settle(t, database, fixture.document)
	fixture.runbook = scanGraphEdgeFixture(t, database, "the project's document", `
		insert into artifacts (project_key, slug, name, kind, is_primary, created_by)
		values ('CORE', 'runbook', 'runbook.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`)
	fixture.anchored = scanGraphEdgeFixture(t, database, "the anchored ask", `
		insert into asks (issue_key, author, question, anchor)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Anchored on the document?', jsonb_build_object('artifact_id', $1::text))
		returning id::text
	`, fixture.document)
	fixture.owned = scanGraphEdgeFixture(t, database, "the owned ask", `
		insert into asks (artifact_id, author, question)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'Owned by the runbook?')
		returning id::text
	`, fixture.runbook)
	fixture.block = scanGraphEdgeFixture(t, database, "the block ask", `
		insert into asks (issue_key, author, question, block_id, block_artifact_id)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Held by the document?', 'legacy-block', $1::uuid)
		returning id::text
	`, fixture.document)
	for _, ask := range []string{fixture.anchored, fixture.owned} {
		if _, err := database.Pool.Exec(ctx, `insert into ask_followers (ask_id, session_id) values ($1::uuid, $2)`, ask, askArmsSession); err != nil {
			t.Fatalf("follow ask %s as the release before follows it: %v", ask, err)
		}
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the ask block's write: %v", err)
	}
	defer tx.Rollback(ctx)
	issue := "CORE-1"
	ask, opened, err := createAskBlock(ctx, tx, fixture.document, artifactOwner{IssueKey: &issue, Project: "CORE", Slug: "choices"},
		askBlock{id: "made", question: "Opened by this release?", options: []model.AskOption{}, urgency: "med"},
		model.Actor{Kind: "session", ID: createdAskSession})
	if err != nil {
		t.Fatalf("open the ask block: %v", err)
	}
	if err := graphstore.Caused(ctx, tx, *opened.node, graphstore.NoEvent); err != nil {
		t.Fatalf("cause the ask block's node: %v", err)
	}
	if err := graphstore.Caused(ctx, tx, *opened.followed, graphstore.NoEvent); err != nil {
		t.Fatalf("cause the ask block's follow: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the ask block: %v", err)
	}
	fixture.created = ask.ID
	documentKey := scanGraphEdgeFixture(t, database, "the document's address", `select ref_key from artifacts where id = $1::uuid`, fixture.document)
	fixture.made = []graphEdge{
		{graphstore.KindAsk, ask.ID, graphstore.TupleAnchoredTo, graphstore.KindArtifact, documentKey},
		{graphstore.KindAsk, ask.ID, graphstore.TupleFollowedBy, graphstore.KindSession, createdAskSession},
	}
	return fixture
}

// writeAsksAsThePreviousRelease writes an ask owned by the project's document and its follower as
// a pod of the release before this one writes them - naming no node, with no node of the ask -
// and answers their edges.
func writeAsksAsThePreviousRelease(t *testing.T, database *store.Store, fixture askArmsFixture) []graphEdge {
	t.Helper()
	later := scanGraphEdgeFixture(t, database, "the previous release's ask", `
		insert into asks (artifact_id, author, question)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'Written by the previous release?')
		returning id::text
	`, fixture.runbook)
	if _, err := database.Pool.Exec(context.Background(), `insert into ask_followers (ask_id, session_id) values ($1::uuid, $2)`, later, askArmsSession); err != nil {
		t.Fatalf("follow the previous release's ask: %v", err)
	}
	return []graphEdge{
		{graphstore.KindAsk, later, graphstore.TupleOwnedBy, graphstore.KindArtifact, "CORE/runbook"},
		{graphstore.KindAsk, later, graphstore.TupleFollowedBy, graphstore.KindSession, askArmsSession},
	}
}

// rollBackAsksAsThePreviousRelease does what a build of the release before this one does after a
// rollback, which retracts nothing in the store: it deletes the anchored ask's marked follower row
// and the marked ask the project's document owns, whose follower row goes with it, and deletes the
// follower row of the ask block this release opened and writes it again naming no node, dated by
// that write. It answers the edges of the deleted rows and of the rewritten one.
func rollBackAsksAsThePreviousRelease(t *testing.T, database *store.Store, fixture askArmsFixture) (deleted, rewritten []graphEdge) {
	t.Helper()
	ctx := context.Background()
	if tag, err := database.Pool.Exec(ctx, `delete from ask_followers where ask_id = $1::uuid and session_id = $2 and node_kind is not null`,
		fixture.anchored, askArmsSession); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("delete the anchored ask's follower: %d rows, %v", tag.RowsAffected(), err)
	}
	if tag, err := database.Pool.Exec(ctx, `delete from asks where id = $1::uuid and node_kind is not null`, fixture.owned); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("delete the owned ask: %d rows, %v", tag.RowsAffected(), err)
	}
	if tag, err := database.Pool.Exec(ctx, `delete from ask_followers where ask_id = $1::uuid and session_id = $2 and node_kind is not null`,
		fixture.created, createdAskSession); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("delete the ask block's follower as the previous release deletes it: %d rows, %v", tag.RowsAffected(), err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into ask_followers (ask_id, session_id, since) values ($1::uuid, $2, clock_timestamp())`,
		fixture.created, createdAskSession); err != nil {
		t.Fatalf("write the ask block's follower again as the previous release writes it: %v", err)
	}
	deleted = []graphEdge{
		{graphstore.KindAsk, fixture.anchored, graphstore.TupleFollowedBy, graphstore.KindSession, askArmsSession},
		{graphstore.KindAsk, fixture.owned, graphstore.TupleOwnedBy, graphstore.KindArtifact, "CORE/runbook"},
		{graphstore.KindAsk, fixture.owned, graphstore.TupleFollowedBy, graphstore.KindSession, askArmsSession},
	}
	rewritten = []graphEdge{
		{graphstore.KindAsk, fixture.created, graphstore.TupleFollowedBy, graphstore.KindSession, createdAskSession},
	}
	return deleted, rewritten
}

// requireTheRestoredBlockIsLive fails unless the block blockID of the document refKey, which a
// version dropped and a later one brought back, is live now with gone before it in its state's
// history, and unless its document_blocks row names that node.
func requireTheRestoredBlockIsLive(t *testing.T, database *store.Store, refKey, blockID string) {
	t.Helper()
	ctx := context.Background()
	address := refKey + "#" + blockID
	node, held, err := graphstore.ReadNode(ctx, database.Pool, refs.BlockNodeKind, address)
	if err != nil || !held {
		t.Fatalf("read the node of the restored block %s: held %t, %v", address, held, err)
	}
	if node.State != graphstore.StateLive {
		t.Errorf("the restored block %s is %s, want %s", address, node.State, graphstore.StateLive)
	}
	history, err := graphstore.History(ctx, database.Pool, refs.BlockNodeKind, address, graphstore.AttributeState)
	if err != nil {
		t.Fatalf("read the state history of %s: %v", address, err)
	}
	states := make([]string, 0, len(history))
	for _, stated := range history {
		states = append(states, stated.ToID)
	}
	gone := slices.Index(states, graphstore.StateGone)
	if gone < 0 || states[len(states)-1] != graphstore.StateLive {
		t.Errorf("the restored block %s states %v, want gone once a version dropped it and live last, once one brought it back",
			address, states)
	}
	var nodeKind, nodeAddress *string
	if err := database.Pool.QueryRow(ctx, `
		select d.node_kind, d.node_address from document_blocks d join artifacts a on a.id = d.artifact_id
		where a.ref_key = $1 and d.block_id = $2
	`, refKey, blockID).Scan(&nodeKind, &nodeAddress); err != nil {
		t.Fatalf("read the row of the restored block %s: %v", address, err)
	}
	if nodeKind == nil || nodeAddress == nil || *nodeKind != refs.BlockNodeKind || *nodeAddress != address {
		t.Errorf("the row of the restored block %s names node %s/%s, want %s/%s", address,
			deref(nodeKind), deref(nodeAddress), refs.BlockNodeKind, address)
	}
	t.Logf("the restored block %s is %s, its state history %v, and its row names it", address, node.State, states)
}

// deref is the text a nullable column holds, or null where it holds none.
func deref(text *string) string {
	if text == nil {
		return "null"
	}
	return *text
}
