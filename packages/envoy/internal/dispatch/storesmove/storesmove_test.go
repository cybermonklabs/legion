package storesmove

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/storesmove/storesmovetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// urlOf is the connection string of database, which the move opens a connection of its own to.
func urlOf(database *store.Store) string { return database.Pool.Config().ConnString() }

// rowsByNode is a store's rows by the node each is of ("<kind>/<id>"), each node's in the order
// of its seq, each row as the text of the columns the census compares.
type rowsByNode map[string][]string

// readRows reads query, which selects a node's address and a row's text, into rowsByNode.
func readRows(t *testing.T, pool *store.Pool, what, query string, args ...any) rowsByNode {
	t.Helper()
	rows, err := pool.Query(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	defer rows.Close()
	read := rowsByNode{}
	for rows.Next() {
		var node, row string
		if err := rows.Scan(&node, &row); err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		read[node] = append(read[node], row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return read
}

// oldTuples reads the four tables' tuples and oldNodes their node rows, before the move.
func oldTuples(t *testing.T, pool *store.Pool) rowsByNode {
	return readRows(t, pool, "the old tuples", `
		select from_kind || '/' || from_id, row(kind, to_kind, to_id, at, who, source_event, asserted)::text
		from (select * from priority_tuples union all select * from workflow_tuples) old
		order by from_kind, from_id, seq`)
}

func oldNodes(t *testing.T, pool *store.Pool) rowsByNode {
	return readRows(t, pool, "the old node rows", `
		select kind || '/' || id, row(supertag, visibility, state, attributes, made_at, made_by, source_event)::text
		from (select * from priority_nodes union all select * from workflow_nodes) old
		order by kind, id`)
}

// movedTuples reads the store's tuples of the three kinds, and the advances tuples, less the
// values the move states of each run and plan: its visibility, its state, and the project of each
// of noProject, whose old row held none. movedNodes reads the store's node rows of the three
// kinds.
func movedTuples(t *testing.T, pool *store.Pool, noProject []string) rowsByNode {
	return readRows(t, pool, "the moved tuples", `
		select from_kind || '/' || from_id, row(kind, to_kind, to_id, at, who, source_event, asserted)::text
		from graph_tuples
		where (from_kind in ('priority', 'step', 'plan') or to_kind = 'priority' and kind = 'advances')
		  and not (from_kind in ('step', 'plan') and to_kind = 'value' and kind in ('visibility', 'state'))
		  and not (to_kind = 'value' and kind = 'project' and from_id = any($1))
		order by from_kind, from_id, seq`, noProject)
}

func movedNodes(t *testing.T, pool *store.Pool) rowsByNode {
	return readRows(t, pool, "the moved node rows", `
		select kind || '/' || id, row(supertag, visibility, state, attributes, made_at, made_by, source_event)::text
		from graph_nodes where kind in ('priority', 'step', 'plan')
		order by kind, id`)
}

// requireSameRows fails naming each node whose rows differ between before and after.
func requireSameRows(t *testing.T, what string, before, after rowsByNode) {
	t.Helper()
	for node, rows := range before {
		if !slices.Equal(rows, after[node]) {
			t.Errorf("%s of %s: before the move %q, after it %q", what, node, rows, after[node])
		}
	}
	for node, rows := range after {
		if _, ok := before[node]; !ok {
			t.Errorf("%s of %s: none before the move, %q after it", what, node, rows)
		}
	}
}

// count is the integer query answers.
func count(t *testing.T, pool *store.Pool, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", strings.TrimSpace(query), err)
	}
	return n
}

// requireMovedShape fails unless the four names are views, the record is gone and the two
// triggers stand on graph_nodes; requireOldShape unless the four are tables and the record stands.
func requireMovedShape(t *testing.T, pool *store.Pool) {
	t.Helper()
	if n := count(t, pool, `select count(*) from pg_class where oid in (to_regclass('priority_nodes'), to_regclass('priority_tuples'), to_regclass('workflow_nodes'), to_regclass('workflow_tuples')) and relkind = 'v'`); n != 4 {
		t.Errorf("%d of the four names are views after the move, want 4", n)
	}
	if n := count(t, pool, `select count(*) from pg_class where oid = to_regclass('stores_moved_seqs')`); n != 0 {
		t.Errorf("stores_moved_seqs stands after the move, want it dropped")
	}
	if n := count(t, pool, `select count(*) from pg_trigger where tgrelid = 'graph_nodes'::regclass and tgname in ('graph_nodes_workflow_state', 'graph_nodes_workflow_project')`); n != 2 {
		t.Errorf("%d of the two triggers stand on graph_nodes after the move, want 2", n)
	}
	if n := count(t, pool, `select count(*) from pg_trigger where tgrelid = 'graph_tuples'::regclass and tgname in ('graph_tuples_priority_members', 'graph_tuples_priority_members_exclusive')`); n != 2 {
		t.Errorf("%d of the two priority_members triggers stand on graph_tuples after the move, want 2", n)
	}
	if n := count(t, pool, `select count(*) from pg_proc where pronamespace = current_schema()::regnamespace and proname = 'priority_tuples_priority_members_recompute'`); n != 0 {
		t.Errorf("priority_tuples_priority_members_recompute stands after the move, want it dropped")
	}
}

func requireOldShape(t *testing.T, pool *store.Pool) {
	t.Helper()
	if n := count(t, pool, `select count(*) from pg_class where oid in (to_regclass('priority_nodes'), to_regclass('priority_tuples'), to_regclass('workflow_nodes'), to_regclass('workflow_tuples')) and relkind = 'r'`); n != 4 {
		t.Errorf("%d of the four names are tables, want 4: the move dropped what it must keep", n)
	}
	if n := count(t, pool, `select count(*) from pg_class where oid = to_regclass('stores_moved_seqs')`); n != 1 {
		t.Errorf("stores_moved_seqs is gone, want it standing")
	}
}

// requireCensusOf fails unless the census reads no difference and counts what the old tables
// held: priority and workflow tuples and node rows.
func requireCensusOf(t *testing.T, census *Census, priorityTuples, priorityNodes, workflowTuples, workflowNodes int64) {
	t.Helper()
	if census == nil {
		t.Fatal("the move took no census before the drop")
	}
	for _, line := range census.Lines() {
		t.Logf("census before the drop: %s", line)
	}
	if census.Differs() {
		t.Fatalf("the census before the drop read a difference: %s", census.First())
	}
	want := map[string][2]int64{"priority": {priorityTuples, priorityNodes}, "workflow": {workflowTuples, workflowNodes}}
	for _, taken := range census.Stores {
		if got := [2]int64{taken.Tuples.Old.Rows, taken.Nodes.Old.Rows}; got != want[taken.Store] {
			t.Errorf("the census counts %d tuples and %d node rows of the %s store, want %d and %d",
				got[0], got[1], taken.Store, want[taken.Store][0], want[taken.Store][1])
		}
		if taken.Tuples.Old != taken.Tuples.Moved || taken.Nodes.Old != taken.Nodes.Moved {
			t.Errorf("the census of the %s store reads the two sides with other counts or digests: %+v", taken.Store, taken)
		}
	}
}

// TestTheMoveCarriesEveryRowOfTheOldTablesIntoTheStore moves a database whose four tables hold
// rows the release before wrote, in its shapes (storesmovetest.Write), in batches of 3. After it,
// the census before the drop read no difference and counted every old row, each old tuple is a
// tuple of the store, among its node's in the order of its old seq, each old node row a node row
// with the same columns, each run and plan holds its visibility and state as one value tuple each,
// dated at its made_at, and its project_key, every tuple the move appended stands above the
// greatest old seq of priority_tuples, the four names are views, the record is gone, the two
// triggers stand, and graph_tuples_kinds holds (issue, advances, priority) in pg_stats_ext's
// most_common_vals from the move's analyze.
func TestTheMoveCarriesEveryRowOfTheOldTablesIntoTheStore(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	fixtures := storesmovetest.Write(t, pool)
	tuplesBefore, nodesBefore := oldTuples(t, pool), oldNodes(t, pool)
	priorityTuples := count(t, pool, `select count(*) from priority_tuples`)
	workflowTuples := count(t, pool, `select count(*) from workflow_tuples`)
	greatest := count(t, pool, `select max(seq) from priority_tuples`)
	graphBefore := count(t, pool, `select coalesce(max(seq), 0) from graph_tuples`)

	result, err := Move(ctx, urlOf(database), Options{Batch: 3})
	if err != nil {
		t.Fatalf("move: %v", err)
	}
	if !result.Moved || result.Copied != int(priorityTuples+workflowTuples) || result.SwapCopied != 0 {
		t.Errorf("the move answered %+v, want it to have moved the %d old tuples in its copy and none in its swap", *result, priorityTuples+workflowTuples)
	}
	requireCensusOf(t, result.Census, priorityTuples, int64(len(fixtures.Priorities)), workflowTuples, int64(len(fixtures.Runs)+len(fixtures.Plans)))
	requireSameRows(t, "the tuples", tuplesBefore, movedTuples(t, pool, []string{fixtures.RunWithNoProject, fixtures.PlanWithNoProject}))
	requireSameRows(t, "the node rows", nodesBefore, movedNodes(t, pool))
	requireMovedShape(t, pool)

	for _, id := range append(slices.Clone(fixtures.Runs), fixtures.Plans...) {
		for _, attribute := range []string{"visibility", "state"} {
			if n := count(t, pool, `
				select count(*) from graph_tuples t join graph_nodes n on n.kind = t.from_kind and n.id = t.from_id
				where t.from_id = $1 and t.kind = $2 and t.to_kind = 'value' and t.at = n.made_at and t.who = n.made_by
				  and t.to_id = case when $2 = 'visibility' then n.visibility else n.state end
			`, id, attribute); n != 1 {
				t.Errorf("%s holds %d %s tuples equal to its row's and dated at its made_at, want 1", id, n, attribute)
			}
		}
		if n := count(t, pool, `select count(*) from graph_nodes where id = $1 and project_key = $2`, id, fixtures.Project); n != 1 {
			t.Errorf("%s holds no project_key %s", id, fixtures.Project)
		}
	}
	if n := count(t, pool, `select count(*) from graph_tuples where seq > $1 and seq <= $2`, graphBefore, greatest); n != 0 {
		t.Errorf("%d tuples the move appended took a seq at or below %d, the greatest seq of priority_tuples", n, greatest)
	}
	var state string
	if err := pool.QueryRow(ctx, `select state from graph_nodes where kind = 'priority' and id = $1`, fixtures.Deleted).Scan(&state); err != nil || state != "gone" {
		t.Errorf("the deleted priority %s reads state %q (%v), want gone", fixtures.Deleted, state, err)
	}
	stats := storesmovetest.ReadKindsStatistics(t, pool)
	t.Logf("after the move: %s", stats)
	if !stats.Analyzed || !stats.HasAdvances || stats.AdvancesFreq <= 0 {
		t.Errorf("after the move: %s; want non-null most_common_vals holding (issue, advances, priority)", stats)
	}
}

// TestAStoppedMoveResumesFromItsRecordAndCopiesNoTupleTwice stops a move after its third batch of
// two (DISPATCH_TEST_STORES_MOVE_BATCH, DISPATCH_TEST_STORES_MOVE_STOP_AFTER): the four tables
// stand, the record holds the six tuples the three batches moved, and the store holds those six.
// A second move then resumes from the record, and every old tuple is one tuple of the store, none
// twice.
func TestAStoppedMoveResumesFromItsRecordAndCopiesNoTupleTwice(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	fixtures := storesmovetest.Write(t, pool)
	tuplesBefore, nodesBefore := oldTuples(t, pool), oldNodes(t, pool)

	result, err := Move(ctx, urlOf(database), Options{Batch: 2, StopAfter: 3})
	if !errors.Is(err, ErrStopped) {
		t.Fatalf("a move stopped after three batches answered %v (%+v), want ErrStopped", err, result)
	}
	requireOldShape(t, pool)
	if n := count(t, pool, `select count(*) from stores_moved_seqs`); n != 6 {
		t.Errorf("the record holds %d tuples after three batches of two, want 6", n)
	}
	if n := count(t, pool, `
		select count(*) from graph_tuples
		where from_kind in ('priority', 'step', 'plan') and not (from_kind in ('step', 'plan') and to_kind = 'value' and kind in ('visibility', 'state'))
	`); n != 6 {
		t.Errorf("the store holds %d moved tuples after three batches of two, want 6", n)
	}

	result, err = Move(ctx, urlOf(database), Options{Batch: 2})
	if err != nil {
		t.Fatalf("resume the move: %v", err)
	}
	if want := sumRows(tuplesBefore, "priority/", "issue/", "step/", "plan/") - 6; result.Copied != want {
		t.Errorf("the resumed move copied %d tuples, want the %d the record did not hold", result.Copied, want)
	}
	requireCensusOf(t, result.Census, int64(sumRows(tuplesBefore, "priority/", "issue/")), int64(len(fixtures.Priorities)),
		int64(sumRows(tuplesBefore, "step/", "plan/")), int64(len(fixtures.Runs)+len(fixtures.Plans)))
	requireSameRows(t, "the tuples", tuplesBefore, movedTuples(t, pool, []string{fixtures.RunWithNoProject, fixtures.PlanWithNoProject}))
	requireSameRows(t, "the node rows", nodesBefore, movedNodes(t, pool))
	requireMovedShape(t, pool)
}

// sumRows is how many rows rows holds of the nodes whose address starts with one of prefixes.
func sumRows(rows rowsByNode, prefixes ...string) int {
	n := 0
	for node, held := range rows {
		if slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(node, prefix) }) {
			n += len(held)
		}
	}
	return n
}

// TestTheCensusRefusesADifferenceAndDropsNothing plants three differences, each in a database of
// its own, and holds the move to refusing each with a *DifferenceError that names its store and
// the row by its address, with the four tables and the record standing: an old tuple the record
// holds that no batch moved, a tuple of the store out of a priority that no old tuple is, and a
// plan whose issue attribute names another issue than its part_of.
func TestTheCensusRefusesADifferenceAndDropsNothing(t *testing.T) {
	for _, planted := range []struct {
		name  string
		plant func(t *testing.T, pool *store.Pool, fixtures storesmovetest.Fixtures) (store, kind, id string, oldSeq int64)
	}{
		{"an old tuple recorded and never moved", func(t *testing.T, pool *store.Pool, fixtures storesmovetest.Fixtures) (string, string, string, int64) {
			seq := count(t, pool, `select min(seq) from priority_tuples where from_id = 'keep-it-up' and kind = 'rank'`)
			if _, err := pool.Exec(context.Background(), `insert into stores_moved_seqs (store, seq) values ('priority', $1)`, seq); err != nil {
				t.Fatalf("record a tuple as moved: %v", err)
			}
			return "priority", "priority", "keep-it-up", seq
		}},
		{"a tuple of the store no old tuple is", func(t *testing.T, pool *store.Pool, fixtures storesmovetest.Fixtures) (string, string, string, int64) {
			if _, err := pool.Exec(context.Background(), `
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				values ('priority', 'ship-the-thing', 'title', 'value', 'Planted', now(), '{"kind":"user","id":"mallory"}', 0, true)
			`); err != nil {
				t.Fatalf("plant a tuple: %v", err)
			}
			return "priority", "priority", "ship-the-thing", 0
		}},
		{"a plan whose issue attribute names another issue than its part_of", func(t *testing.T, pool *store.Pool, fixtures storesmovetest.Fixtures) (string, string, string, int64) {
			id := "0f1e2d3c-0000-4000-8000-0000000000d1"
			storesmovetest.PutNode(t, pool, "plan", id, "MOVE-1", []storesmovetest.Attribute{
				storesmovetest.Text("issue", "MOVE-2"), storesmovetest.Text("project", fixtures.Project), storesmovetest.Text("source", "default"),
			}, nil, fixtures.Who, fixtures.At)
			return "workflow", "plan", id, 0
		}},
	} {
		t.Run(planted.name, func(t *testing.T) {
			database := storetest.Open(t)
			pool := database.Pool
			fixtures := storesmovetest.Write(t, pool)
			wantStore, wantKind, wantID, wantSeq := planted.plant(t, pool, fixtures)
			_, err := Move(context.Background(), urlOf(database), Options{})
			var differs *DifferenceError
			if !errors.As(err, &differs) {
				t.Fatalf("the move over %s answered %v, want a *DifferenceError", planted.name, err)
			}
			t.Logf("the move refused: %v", err)
			first := differs.Census.First()
			if first.Store != wantStore || first.Kind != wantKind || first.ID != wantID {
				t.Errorf("the first difference is %s, want one of the %s store at %s/%s", first, wantStore, wantKind, wantID)
			}
			if wantSeq != 0 && (first.OldSeq == nil || *first.OldSeq != wantSeq) {
				t.Errorf("the first difference is %s, want it to name old seq %d", first, wantSeq)
			}
			requireOldShape(t, pool)
			if n := count(t, pool, `select count(*) from pg_trigger where tgname in ('graph_nodes_workflow_state', 'graph_nodes_workflow_project')`); n != 0 {
				t.Errorf("%d of the two triggers stand after a refused swap, want none", n)
			}
		})
	}
}

// TestTheSwapMovesATupleWrittenAfterTheCopy runs the copy, then writes in the old tables what the
// release before writes before its locks give way to the swap's: a new priority and an advances
// relation on it, and run A of an issue, whose seqs lie below run B's, which committed before the
// copy, so the copy passed above them. The swap moves each, as it moves every old tuple the record
// lacks, not only those above the greatest seq it holds, and its census reads no difference.
func TestTheSwapMovesATupleWrittenAfterTheCopy(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	fixtures := storesmovetest.Write(t, pool)
	who, at := fixtures.Who, fixtures.At.Add(time.Hour)
	// Run A takes its seq before run B does, and commits after the copy.
	reserved := count(t, pool, `select nextval(pg_get_serial_sequence('workflow_tuples', 'seq'))`)
	runB := "0f1e2d3c-0000-4000-8000-0000000000e2"
	storesmovetest.PutNode(t, pool, "step", runB, "MOVE-2", []storesmovetest.Attribute{
		storesmovetest.Text("issue", "MOVE-2"), storesmovetest.Text("project", fixtures.Project), storesmovetest.Text("kind", "step"),
	}, nil, who, at)

	conn, err := store.Connect(ctx, urlOf(database), "stores-moved-test")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(context.Background())
	if err := takeLock(ctx, conn); err != nil {
		t.Fatal(err)
	}
	m := newMover(Options{})
	copied, _, _, err := m.copy(ctx, conn)
	if err != nil {
		t.Fatalf("copy: %v", err)
	}

	storesmovetest.CreatePriority(t, pool, "after-the-copy", map[string]string{"title": "After the copy", "rank": "b0"}, who, at)
	storesmovetest.Advance(t, pool, "MOVE-3", "after-the-copy", true, who, at)
	runA := "0f1e2d3c-0000-4000-8000-0000000000e1"
	if _, err := pool.Exec(ctx, `
		insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('step', $1, 'step', 'project', 'live', '{"issue":"MOVE-2","project":"MOVE","kind":"step"}', $2, $3::jsonb, 0)
	`, runA, at, `{"kind":"user","id":"alice@example.com","proven":true}`); err != nil {
		t.Fatalf("write run A: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into workflow_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ($1, 'step', $2, 'part_of', 'issue', 'MOVE-2', $3, $4::jsonb, 0, true)
	`, reserved, runA, at, `{"kind":"user","id":"alice@example.com","proven":true}`); err != nil {
		t.Fatalf("write run A's tuple at its seq: %v", err)
	}
	tuplesBefore := oldTuples(t, pool)

	result := &Result{}
	if err := m.swapWithRetries(ctx, conn, result); err != nil {
		t.Fatalf("swap: %v", err)
	}
	if result.SwapCopied != 6 {
		t.Errorf("the swap moved %d tuples after a copy of %d, want the 6 written after it: the priority's four, its advances and run A's part_of", result.SwapCopied, copied)
	}
	requireCensusOf(t, result.Census, int64(sumRows(tuplesBefore, "priority/", "issue/")), int64(len(fixtures.Priorities)+1),
		int64(sumRows(tuplesBefore, "step/", "plan/")), int64(len(fixtures.Runs)+len(fixtures.Plans)+2))
	if n := count(t, pool, `select count(*) from graph_tuples where from_kind = 'step' and from_id = $1 and kind = 'part_of'`, runA); n != 1 {
		t.Errorf("run A holds %d part_of tuples in the store, want 1", n)
	}
	requireMovedShape(t, pool)
}

// heldIssue is the issue whose head a holder holds in TestTheCopyAndTheSwapComposeWithAHeadHolder:
// its advances relation (storesmovetest.Write) is a from-end the copy's batch of the priority store
// declares, and a tuple out of it written after the copy is one the swap's catch-up declares.
const heldIssue = "MOVE-1"

// holderBound is the deadline of each run of the copy and of the swap beside a holder: far past
// what any case takes on a correct product (finishedWithin, SwapPause, swapLockTimeout), so it ends
// only a run whose bound of the product is gone, which then fails its case by name rather than
// holding the test binary until its own deadline.
const holderBound = 30 * time.Second

// finishedWithin is how long after its holder commits the copy must have finished: the pause a
// batch that gave up takes before it runs again, and a few seconds for the batch itself.
const finishedWithin = SwapPause + 3*time.Second

// heldHead is a transaction of another writer that holds the head of an issue in graph_node_heads.
type heldHead struct {
	tx  pgx.Tx
	pid uint32
}

// holderWho is the writer the holder's tuples carry.
var holderWho = model.Actor{Kind: "user", ID: "holder@example.com", Proven: true}

// mentionOutOf is a tuple out of issue that no census of the move compares: the census compares
// the tuples out of a priority, a run or a plan and the advances into a priority (census.go's
// tuplesCompared), so a holder that appends it leaves the census as the move leaves it. An advances
// tuple a holder appended to graph_tuples before the swap would be one no old tuple is, a
// difference of the census by design.
func mentionOutOf(issue, to string, at time.Time) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: graphstore.KindIssue, FromID: issue, Kind: "mentions", ToKind: graphstore.KindIssue, ToID: to,
		At: at, Who: holderWho, SourceEvent: graphstore.NoEvent, Asserted: true,
	}
}

// holdHead begins, on database's pool, a transaction that holds the head of issue and of each issue
// of also, and that t's end rolls back. It is written as B's writers write a graph transaction: it
// is enabled (store.EnableGraphTransaction, as api/issue_create.go enables its own), and its one
// write phase (store.RunWrite) appends a tuple out of issue through graphstore.QueueWrite, the
// write graphstore.Write sends for prioritystore.Advance, so graphstore registers issue as the
// tuple's from-end and the phase's first statement, graph_tx_open, takes its head; each of also is
// registered on the same phase (store.WriteBatch.RegisterGraphNode), as a writer whose later batch
// writes a node registers it on the batch that opens, so the open takes those heads too. Before
// it, another graph transaction appends a tuple out of issue and commits, so the head's row stands,
// as it does for every node a graph transaction wrote before, and the holder's open updates a row
// other sessions read, whose xmax names the holder.
func holdHead(t *testing.T, database *store.Store, issue string, also ...string) *heldHead {
	t.Helper()
	ctx := context.Background()
	writer := store.ServiceGraphWriter("head-holder-test")
	at := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	earlier, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write before the holder: %v", err)
	}
	defer func() { _ = earlier.Rollback(context.Background()) }()
	if err := store.EnableGraphTransaction(earlier, writer); err != nil {
		t.Fatalf("enable the write before the holder: %v", err)
	}
	if err := graphstore.Write(ctx, earlier, nil, []graphstore.Tuple{mentionOutOf(issue, "MOVE-2", at)}); err != nil {
		t.Fatalf("write a tuple out of issue/%s before the holder: %v", issue, err)
	}
	if err := earlier.Commit(ctx); err != nil {
		t.Fatalf("commit the write before the holder: %v", err)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := store.EnableGraphTransaction(tx, writer); err != nil {
		t.Fatalf("enable the holder: %v", err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for _, id := range also {
			b.RegisterGraphNode(graphstore.KindIssue, id)
		}
		graphstore.QueueWrite(b, nil, []graphstore.Tuple{mentionOutOf(issue, "MOVE-3", at.Add(time.Minute))})
		return nil
	}); err != nil {
		t.Fatalf("hold the head of issue/%s: %v", issue, err)
	}
	held := count(t, database.Pool, `select count(*) from graph_node_heads where kind = 'issue' and id = $1 and xmax <> '0'::xid`, issue)
	if held != 1 {
		t.Fatalf("issue/%s's head row reads no running holder (%d rows with an xmax), want the holder's", issue, held)
	}
	return &heldHead{tx: tx, pid: tx.Conn().PgConn().PID()}
}

// commit commits the holder, which ends its hold of every head it took.
func (h *heldHead) commit(t *testing.T) {
	t.Helper()
	if err := h.tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit the holder: %v", err)
	}
}

// movingConn is a connection of the move's own to database that holds stores-moved, as a runner of
// the move does, and that t's end closes.
func movingConn(t *testing.T, database *store.Store) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	conn, err := store.Connect(ctx, urlOf(database), "stores-moved-test")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if err := takeLock(ctx, conn); err != nil {
		t.Fatal(err)
	}
	return conn
}

// answerOf runs call on a goroutine of its own, under a context holderBound ends, and answers on
// the channel it returns. t's cleanups cancel that context and wait for call to return before
// they close the connection it runs on or end a holder it waits for.
func answerOf[T any](t *testing.T, call func(ctx context.Context) T) <-chan T {
	ctx, cancel := context.WithTimeout(context.Background(), holderBound)
	answered, returned := make(chan T, 1), make(chan struct{})
	go func() {
		defer close(returned)
		answered <- call(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-returned
	})
	return answered
}

// copyAnswer is what one run of the copy answered, and how long it took.
type copyAnswer struct {
	copied, batches, gaveUp int
	err                     error
	took                    time.Duration
}

// startCopy runs m's copy on conn on a goroutine of its own (answerOf).
func startCopy(t *testing.T, m mover, conn *pgx.Conn) <-chan copyAnswer {
	return answerOf(t, func(ctx context.Context) copyAnswer {
		started := time.Now()
		copied, batches, gaveUp, err := m.copy(ctx, conn)
		return copyAnswer{copied: copied, batches: batches, gaveUp: gaveUp, err: err, took: time.Since(started)}
	})
}

// queuedBehind waits until conn's backend queues behind a lock holder's transaction holds
// (storetest.WaitForQueuedBehind), and fails t where the call on answered answers first: that call
// never waited for the head the holder holds.
func queuedBehind[T any](t *testing.T, holder *heldHead, conn *pgx.Conn, answered <-chan T, what string) {
	t.Helper()
	if answer, early := storetest.WaitForQueuedBehind(t, holder.tx, conn.PgConn().PID(), answered); early {
		t.Fatalf("%s answered %+v before it queued behind the holder of issue/%s's head (backend %d)", what, answer, heldIssue, holder.pid)
	}
}

// copiedWithin waits finishedWithin for the copy to answer once its holder has committed, and
// fails t unless it answered with no error.
func copiedWithin(t *testing.T, answered <-chan copyAnswer) copyAnswer {
	t.Helper()
	answer, ok := testwait.Within(answered, finishedWithin)
	if !ok {
		t.Fatalf("the copy had not finished %s after the holder of issue/%s's head committed", finishedWithin, heldIssue)
	}
	if answer.err != nil {
		t.Fatalf("the copy answered %v after %s", answer.err, answer.took)
	}
	t.Logf("the copy moved %d tuples in %d batches in %s, %d attempts of a batch giving up", answer.copied, answer.batches, answer.took, answer.gaveUp)
	return answer
}

// heldIssueAdvances counts the advances tuples out of heldIssue that priority_tuples holds, read
// before the swap makes the name a view over the store.
func heldIssueAdvances(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	return count(t, pool, `select count(*) from priority_tuples where from_kind = 'issue' and from_id = $1`, heldIssue)
}

// requireHeldIssueTuples fails t unless graph_tuples holds both tuples out of heldIssue the holder
// and the write before it appended, and an advances tuple out of heldIssue for each of the old
// ones (heldIssueAdvances).
func requireHeldIssueTuples(t *testing.T, pool *store.Pool, old int64) {
	t.Helper()
	if n := count(t, pool, `select count(*) from graph_tuples where from_kind = 'issue' and from_id = $1 and kind = 'mentions'`, heldIssue); n != 2 {
		t.Errorf("issue/%s holds %d mentions tuples in graph_tuples, want the two the holder and the write before it appended", heldIssue, n)
	}
	if moved := count(t, pool, `select count(*) from graph_tuples where from_kind = 'issue' and from_id = $1 and kind = 'advances'`, heldIssue); moved != old || old == 0 {
		t.Errorf("issue/%s holds %d advances tuples in graph_tuples and %d in priority_tuples before the swap, want each old one moved", heldIssue, moved, old)
	}
}

// requireSwapped runs the swap on conn and fails t unless it swaps with a census before the drop
// that reads no difference and counts every row the four tables hold, and answers it.
func requireSwapped(t *testing.T, ctx context.Context, m mover, conn *pgx.Conn, pool *store.Pool) *Result {
	t.Helper()
	priorityTuples, priorityNodes := count(t, pool, `select count(*) from priority_tuples`), count(t, pool, `select count(*) from priority_nodes`)
	workflowTuples, workflowNodes := count(t, pool, `select count(*) from workflow_tuples`), count(t, pool, `select count(*) from workflow_nodes`)
	result := &Result{}
	if err := m.swapWithRetries(ctx, conn, result); err != nil {
		t.Fatalf("swap: %v", err)
	}
	requireCensusOf(t, result.Census, priorityTuples, priorityNodes, workflowTuples, workflowNodes)
	requireMovedShape(t, pool)
	return result
}

// TestTheCopyAndTheSwapComposeWithAHeadHolder holds the move beside a transaction of another
// writer that holds the head of a node the move declares, the composition INFRA-8072's write path
// map asks of the copy and the swap (G13, G14: a combined schedule with predecessor head holders
// must prove composition). The holder holds issue/MOVE-1's head (holdHead), a from-end the move
// declares for MOVE-1's advances relation:
//   - 1a: the holder ends once the copy's batch waits behind it: the batch waits for it and
//     commits. Whether one attempt gave up first depends on how soon after the batch queued the
//     holder's commit landed, which the scheduler decides, so the case logs that count and 1b
//     holds the give-up;
//   - 1b: the holder outlasts one bound and ends before the batch's attempts run out: an attempt
//     gives up, and the batch runs again and commits;
//   - 1c: the holder outlasts every attempt: the copy fails with a *HeadHeldError that names
//     issue/MOVE-1 and the holder's backend, and nothing of the batch commits;
//   - 2: the holder holds the head across one attempt of the swap, whose catch-up declares it: the
//     attempt gives up at about its half second, a *lockWait whose statement that waited is
//     graph_tx_open's, and the next, once the holder commits, swaps;
//   - 3: a holder of the heads of MOVE-1 and MOVE-3 writes MOVE-3's node while the swap waits for
//     MOVE-1's head behind it, so the holder waits for the swap's lock on graph_nodes: the swap gives
//     up at its lock_timeout, below deadlock_timeout, so neither answers 40P01 (a deadlock), the
//     holder's write lands, and the next attempt swaps.
//
// In each case but 1c, once the holder has committed, its tuples and MOVE-1's moved ones stand in
// graph_tuples, and the swap's census before the drop reads no difference. Each run of the copy and
// the swap takes a context holderBound ends, so a case whose product bound is gone fails by name.
//
// Not parallel: 1b, 2 and 3 hold a wait of about the half second swapLockTimeout bounds, which
// the load of tests beside it could make them miss.
func TestTheCopyAndTheSwapComposeWithAHeadHolder(t *testing.T) {
	t.Run("1a a holder that ends while the batch waits", func(t *testing.T) {
		database := storetest.Open(t)
		storesmovetest.Write(t, database.Pool)
		holder := holdHead(t, database, heldIssue)
		conn := movingConn(t, database)
		m := newMover(Options{})
		answered := startCopy(t, m, conn)
		queuedBehind(t, holder, conn, answered, "the copy")
		holder.commit(t)
		copiedWithin(t, answered)
		requireHeldIssueTuples(t, database.Pool, heldIssueAdvances(t, database.Pool))
		requireSwapped(t, context.Background(), m, conn, database.Pool)
	})
	t.Run("1b a holder that outlasts one bound", func(t *testing.T) {
		database := storetest.Open(t)
		storesmovetest.Write(t, database.Pool)
		holder := holdHead(t, database, heldIssue)
		conn := movingConn(t, database)
		m := newMover(Options{})
		m.batchAttempts = 4
		answered := startCopy(t, m, conn)
		queuedBehind(t, holder, conn, answered, "the copy")
		// The attempt gives up: its backend leaves the queue behind the holder, and pauses before
		// the batch runs again, while the copy has not answered.
		testwait.Until(t, "the copy's batch to give up its wait for issue/"+heldIssue+"'s head", func() (string, bool) {
			select {
			case answer := <-answered:
				t.Fatalf("the copy answered %+v while the holder held issue/%s's head, want its batch to give up and run again", answer, heldIssue)
			default:
			}
			queued, err := storetest.QueuedBehind(context.Background(), holder.tx, conn.PgConn().PID())
			if err != nil {
				t.Fatal(err)
			}
			return fmt.Sprintf("queued behind the holder: %t", queued), !queued
		})
		holder.commit(t)
		answer := copiedWithin(t, answered)
		if answer.gaveUp < 1 || answer.gaveUp >= m.batchAttempts {
			t.Errorf("%d attempts of a batch gave up beside a holder that outlasted one, want at least one and fewer than its %d", answer.gaveUp, m.batchAttempts)
		}
		requireHeldIssueTuples(t, database.Pool, heldIssueAdvances(t, database.Pool))
		requireSwapped(t, context.Background(), m, conn, database.Pool)
	})
	t.Run("1c a holder that outlasts every attempt", func(t *testing.T) {
		database := storetest.Open(t)
		pool := database.Pool
		storesmovetest.Write(t, pool)
		holder := holdHead(t, database, heldIssue)
		conn := movingConn(t, database)
		m := newMover(Options{})
		m.batchAttempts = 2
		answered := startCopy(t, m, conn)
		queuedBehind(t, holder, conn, answered, "the copy")
		answer := testwait.Receive(t, "the copy to fail beside the holder", answered)
		t.Logf("the copy answered after %s: %v", answer.took, answer.err)
		var held *HeadHeldError
		if !errors.As(answer.err, &held) {
			t.Fatalf("the copy answered %v after %s with the holder of issue/%s's head running, want a *HeadHeldError after its %d attempts",
				answer.err, answer.took, heldIssue, m.batchAttempts)
		}
		if !slices.ContainsFunc(held.Held, func(head HeldHead) bool {
			return head.Kind == graphstore.KindIssue && head.ID == heldIssue && head.PID == holder.pid
		}) {
			t.Errorf("the copy's error names the heads %+v, want issue/%s held by backend %d", held.Held, heldIssue, holder.pid)
		}
		if want := fmt.Sprintf("the head issue/%s is held by backend %d", heldIssue, holder.pid); !strings.Contains(answer.err.Error(), want) {
			t.Errorf("the copy's error reads %q, want it to say %q", answer.err, want)
		}
		if held.Attempts != m.batchAttempts || answer.gaveUp != m.batchAttempts {
			t.Errorf("the copy failed after %d attempts, %d of them giving up, want all %d", held.Attempts, answer.gaveUp, m.batchAttempts)
		}
		if n := count(t, pool, `select count(*) from stores_moved_seqs`); n != 0 {
			t.Errorf("the record holds %d tuples after the batch gave up on each attempt, want none", n)
		}
		if n := count(t, pool, `select count(*) from graph_tuples where kind = 'advances'`); n != 0 {
			t.Errorf("graph_tuples holds %d advances tuples after the batch gave up on each attempt, want none", n)
		}
		requireOldShape(t, pool)
	})
	t.Run("2 the swap beside a holder", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), holderBound)
		defer cancel()
		database := storetest.Open(t)
		pool := database.Pool
		fixtures := storesmovetest.Write(t, pool)
		conn := movingConn(t, database)
		m := newMover(Options{})
		if _, _, _, err := m.copy(ctx, conn); err != nil {
			t.Fatalf("copy: %v", err)
		}
		// A tuple out of the held issue that the copy did not move, left for the swap's catch-up.
		storesmovetest.Advance(t, pool, heldIssue, "keep-it-up", true, fixtures.Who, fixtures.At.Add(time.Hour))
		holder := holdHead(t, database, heldIssue)

		started := time.Now()
		err := m.swap(ctx, conn, &Result{})
		took := time.Since(started)
		t.Logf("the swap's attempt answered after %s with issue/%s's head held: %v", took, heldIssue, err)
		if took > 4*time.Second {
			t.Errorf("the attempt waited %s on issue/%s's head, want about the half second its lock_timeout bounds", took, heldIssue)
		}
		var gaveUp *lockWait
		if !errors.As(err, &gaveUp) {
			t.Fatalf("the swap's attempt answered %v beside the holder of issue/%s's head, want a *lockWait", err, heldIssue)
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || gaveUp.lock != "a lock its copy of what the record lacks met" || !strings.Contains(pgErr.Where, "graph_tx_open") {
			t.Errorf("the attempt gave up waiting for %q, its statement %+v; want its catch-up's open, graph_tx_open, to have waited for the head", gaveUp.lock, pgErr)
		}
		requireOldShape(t, pool)
		old := heldIssueAdvances(t, pool)

		holder.commit(t)
		if result := requireSwapped(t, ctx, m, conn, pool); result.SwapCopied != 1 {
			t.Errorf("the swap moved %d tuples after the holder committed, want the one written after the copy", result.SwapCopied)
		}
		requireHeldIssueTuples(t, pool, old)
	})
	t.Run("3 no cycle between a holder and the swap", func(t *testing.T) {
		database := storetest.Open(t)
		pool := database.Pool
		fixtures := storesmovetest.Write(t, pool)
		conn := movingConn(t, database)
		m := newMover(Options{})
		if _, _, _, err := m.copy(context.Background(), conn); err != nil {
			t.Fatalf("copy: %v", err)
		}
		// Two tuples left for the catch-up, out of the held issue and out of MOVE-3, so the swap's
		// plan holds both heads.
		second := "MOVE-3"
		storesmovetest.Advance(t, pool, heldIssue, "keep-it-up", true, fixtures.Who, fixtures.At.Add(time.Hour))
		storesmovetest.Advance(t, pool, second, "keep-it-up", true, fixtures.Who, fixtures.At.Add(time.Hour))
		holder := holdHead(t, database, heldIssue, second)

		attempted := answerOf(t, func(ctx context.Context) error { return m.swap(ctx, conn, &Result{}) })
		queuedBehind(t, holder, conn, attempted, "the swap's attempt")
		// The holder writes issue/MOVE-3's node, which waits for the swap's share row exclusive lock
		// on graph_nodes while the swap waits for issue/MOVE-1's head behind the holder.
		holderErr := graphstore.Write(context.Background(), holder.tx,
			[]graphstore.Node{graphstore.IssueNode(second, fixtures.Project, holderWho, fixtures.At.Add(2*time.Hour))}, nil)
		attemptErr := testwait.Receive(t, "the swap's attempt beside the holder to answer", attempted)
		t.Logf("the holder's write of issue/%s answered %v; the swap's attempt answered %v", second, holderErr, attemptErr)
		for what, err := range map[string]error{"the holder's write of issue/" + second: holderErr, "the swap's attempt": attemptErr} {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
				t.Errorf("%s answered a deadlock (SQLSTATE 40P01): %v", what, err)
			}
		}
		if holderErr != nil {
			t.Fatalf("the holder's write of issue/%s answered %v, want it to land once the swap's attempt gave up", second, holderErr)
		}
		var gaveUp *lockWait
		if !errors.As(attemptErr, &gaveUp) {
			t.Fatalf("the swap's attempt answered %v, want it to give up waiting (a *lockWait): it waits for a head the holder keeps until it commits", attemptErr)
		}
		holder.commit(t)
		if result := requireSwapped(t, context.Background(), m, conn, pool); result.SwapCopied != 2 {
			t.Errorf("the swap moved %d tuples after the holder committed, want the two written after the copy", result.SwapCopied)
		}
		if n := count(t, pool, `select count(*) from graph_nodes where kind = 'issue' and id = $1`, second); n != 1 {
			t.Errorf("issue/%s stands as %d node rows after the holder committed, want the holder's one", second, n)
		}
	})
}

// TestTheMoveStatesTheIssueProjectOfARunWithNone moves a run and a plan whose rows hold no
// project attribute, as a daemon that named none wrote them, and reads for each a project value
// tuple equal to its issue's project, dated at the node's made_at, and a project_key equal to it;
// a run whose row holds one holds its own project tuple alone.
func TestTheMoveStatesTheIssueProjectOfARunWithNone(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	fixtures := storesmovetest.Write(t, pool)
	if _, err := Move(ctx, urlOf(database), Options{}); err != nil {
		t.Fatalf("move: %v", err)
	}
	for _, id := range []string{fixtures.RunWithNoProject, fixtures.PlanWithNoProject} {
		var project, key string
		var at, madeAt time.Time
		if err := pool.QueryRow(ctx, `
			select t.to_id, t.at, n.made_at, coalesce(n.project_key, '')
			from graph_nodes n join graph_tuples t on t.from_kind = n.kind and t.from_id = n.id
			where n.id = $1 and t.kind = 'project' and t.to_kind = 'value'
		`, id).Scan(&project, &at, &madeAt, &key); err != nil {
			t.Fatalf("read the project %s holds: %v", id, err)
		}
		if project != fixtures.Project || !at.Equal(madeAt) || key != fixtures.Project {
			t.Errorf("%s holds project %q at %v, made at %v, with project_key %q; want its issue's project %s at its made_at, as its project_key too",
				id, project, at, madeAt, key, fixtures.Project)
		}
	}
	if n := count(t, pool, `select count(*) from graph_tuples where from_id = $1 and kind = 'project'`, fixtures.Runs[0]); n != 1 {
		t.Errorf("%s, whose row holds a project, holds %d project tuples, want its own one", fixtures.Runs[0], n)
	}
}

// TestTheTriggersCompleteAnUnmarkedWriteThroughTheViewsAndPassOverAMarkedOne writes, after the
// move, through the four views as the release before writes: on a connection without the writer
// mark (store.StoresMovedWriterSetting), a run written twice, at its start and its end, takes one
// visibility and one state tuple, dated at its made_at, and the project_key its project attribute
// names; a priority and its advances reach the store, each tuple taking a seq of the graph's own.
// The same run written on a connection with the mark takes neither tuple and no project_key.
func TestTheTriggersCompleteAnUnmarkedWriteThroughTheViewsAndPassOverAMarkedOne(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	fixtures := storesmovetest.Write(t, pool)
	if _, err := Move(ctx, urlOf(database), Options{}); err != nil {
		t.Fatalf("move: %v", err)
	}
	unmarked, err := pgx.Connect(ctx, urlOf(database))
	if err != nil {
		t.Fatalf("connect with no mark: %v", err)
	}
	defer unmarked.Close(context.Background())
	marked, err := store.Connect(ctx, urlOf(database), "stores-moved-test")
	if err != nil {
		t.Fatalf("connect with the mark: %v", err)
	}
	defer marked.Close(context.Background())

	daemon := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	at := fixtures.At.Add(2 * time.Hour)
	write := func(db storesmovetest.Execer, id string) {
		storesmovetest.PutNode(t, db, "step", id, "MOVE-2", []storesmovetest.Attribute{
			storesmovetest.Text("issue", "MOVE-2"), storesmovetest.Text("project", fixtures.Project),
			storesmovetest.Text("kind", "step"), storesmovetest.Text("role", "planner"),
		}, nil, daemon, at)
		storesmovetest.PutNode(t, db, "step", id, "MOVE-2", []storesmovetest.Attribute{
			storesmovetest.Text("issue", "MOVE-2"), storesmovetest.Text("project", fixtures.Project),
			storesmovetest.Text("kind", "step"), storesmovetest.Text("role", "planner"), storesmovetest.Text("result", "passed"),
		}, nil, daemon, at.Add(time.Minute))
	}
	stated := func(id string) (visibility, state int64, project string) {
		visibility = count(t, pool, `select count(*) from graph_tuples t join graph_nodes n on n.kind = t.from_kind and n.id = t.from_id where t.from_id = $1 and t.kind = 'visibility' and t.at = n.made_at`, id)
		state = count(t, pool, `select count(*) from graph_tuples t join graph_nodes n on n.kind = t.from_kind and n.id = t.from_id where t.from_id = $1 and t.kind = 'state' and t.at = n.made_at`, id)
		if err := pool.QueryRow(ctx, `select coalesce(project_key, '') from graph_nodes where kind = 'step' and id = $1`, id).Scan(&project); err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		return visibility, state, project
	}

	unmarkedRun := "0f1e2d3c-0000-4000-8000-0000000000f1"
	write(unmarked, unmarkedRun)
	if visibility, state, project := stated(unmarkedRun); visibility != 1 || state != 1 || project != fixtures.Project {
		t.Errorf("a run the release before writes twice through the views holds %d visibility and %d state tuples at its made_at and project_key %q, want 1, 1 and %s",
			visibility, state, project, fixtures.Project)
	}
	markedRun := "0f1e2d3c-0000-4000-8000-0000000000f2"
	write(marked, markedRun)
	if visibility, state, project := stated(markedRun); visibility != 0 || state != 0 || project != "" {
		t.Errorf("a run a marked connection writes through the views holds %d visibility and %d state tuples and project_key %q, want none of them: the triggers act on unmarked writes alone",
			visibility, state, project)
	}

	graphBefore := count(t, pool, `select max(seq) from graph_tuples`)
	storesmovetest.CreatePriority(t, unmarked, "through-the-view", map[string]string{"title": "Through the view", "rank": "c0"}, fixtures.Who, at)
	storesmovetest.Advance(t, unmarked, "MOVE-1", "through-the-view", true, fixtures.Who, at)
	if n := count(t, pool, `select count(*) from graph_nodes where kind = 'priority' and id = 'through-the-view'`); n != 1 {
		t.Errorf("a priority written through priority_nodes stands as %d node rows, want 1", n)
	}
	if n := count(t, pool, `select count(*) from graph_tuples where seq > $1 and (from_id = 'through-the-view' or to_id = 'through-the-view')`, graphBefore); n != 5 {
		t.Errorf("a priority written through priority_tuples and its advances hold %d tuples above the graph's seq %d, want 5", n, graphBefore)
	}
	if n := count(t, pool, `select count(*) from priority_members where priority_id = 'through-the-view' and issue_key = 'MOVE-1' and own`); n != 1 {
		t.Errorf("priority_members holds %d rows for MOVE-1 advancing through-the-view through the view, want 1", n)
	}
}

// TestABootOverMovedStoresMovesNothing moves a database, then boots the move again: it finds the
// four names views and changes no row of graph_nodes or graph_tuples.
func TestABootOverMovedStoresMovesNothing(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	storesmovetest.Write(t, pool)
	if _, err := Move(ctx, urlOf(database), Options{}); err != nil {
		t.Fatalf("move: %v", err)
	}
	digest := func() string {
		var nodes, tuples string
		if err := pool.QueryRow(ctx, `
			select (select md5(string_agg(row(g.*)::text, E'\n' order by kind, id)) from graph_nodes g),
			       (select md5(string_agg(row(g.*)::text, E'\n' order by seq)) from graph_tuples g)
		`).Scan(&nodes, &tuples); err != nil {
			t.Fatalf("digest the store: %v", err)
		}
		return nodes + " " + tuples
	}
	before := digest()
	result, err := Move(ctx, urlOf(database), Options{})
	if err != nil {
		t.Fatalf("move again: %v", err)
	}
	if result.Moved || result.Copied != 0 {
		t.Errorf("a boot over moved stores answered %+v, want it to move nothing", *result)
	}
	if after := digest(); after != before {
		t.Errorf("a boot over moved stores changed the store: digests %s before, %s after", before, after)
	}
	requireMovedShape(t, pool)
}

// TestABootOverAnEmptyDatabaseSwaps moves a database the migrations built and nothing wrote: the
// four tables hold no row, the census counts none, and the swap still replaces them with the views
// and the triggers.
func TestABootOverAnEmptyDatabaseSwaps(t *testing.T) {
	database := storetest.Open(t)
	result, err := Move(context.Background(), urlOf(database), Options{})
	if err != nil {
		t.Fatalf("move: %v", err)
	}
	if !result.Moved || result.Copied != 0 || result.SwapCopied != 0 {
		t.Errorf("the move over an empty database answered %+v, want a swap that moved no tuple", *result)
	}
	requireCensusOf(t, result.Census, 0, 0, 0, 0)
	requireMovedShape(t, database.Pool)
}
