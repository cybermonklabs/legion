package docs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

const rollSession = "ses_rolled_conversation"

func TestARowThePreviousReleaseWritesDuringARollGetsItsNodeFromTheTick(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	appendIssueEvent(t, database)
	if joined := awaitedBlockIndexTick(t, service); joined.AnotherBuild || joined.PassComments != 0 {
		t.Fatalf("the process's first tick wrote %d comment node(s) and found another build %t, want neither", joined.PassComments, joined.AnotherBuild)
	}

	message := sendAsThePreviousRelease(t, database)
	if alone := awaitedBlockIndexTick(t, service); alone.AnotherBuild || alone.PassComments != 0 {
		t.Fatalf("a tick with this build serving alone wrote %d comment node(s) and found another build %t, want neither: the pass runs on a roll's tick",
			alone.PassComments, alone.AnotherBuild)
	}
	requireMovedComments(t, database, []string{message}, "after a tick with this build serving alone")

	registerProcess(t, database, "")
	registerProcess(t, database, previousReleaseCommit)
	if roll := awaitedBlockIndexTick(t, service); !roll.AnotherBuild || roll.PassComments != 1 {
		t.Errorf("the tick with the release before serving wrote %d comment node(s) and found another build %t, want the one it left and another build",
			roll.PassComments, roll.AnotherBuild)
	}
	requireMovedComments(t, database, nil, "after the tick with the release before serving")
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](context.Background(), database.Pool, graphstore.KindComment, message)
	if want := []string{"person:alice", "session:" + rollSession}; err != nil || !held || node.State != graphstore.StateLive || node.Project != "" ||
		!slices.Equal(slices.Sorted(slices.Values(node.Parties)), want) {
		t.Errorf("the node of comment %s is %+v (held %t, %v), want it live between %v", message, node, held, err, want)
	}
}

func TestARowThePreviousReleaseWritesAsItLeavesGetsItsNodeFromTheNextTick(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	appendIssueEvent(t, database)
	registerProcess(t, database, "")
	previousLeaves := registerProcess(t, database, previousReleaseCommit)
	if roll := awaitedBlockIndexTick(t, service); !roll.AnotherBuild || roll.PassComments != 0 {
		t.Fatalf("the tick with the release before serving wrote %d comment node(s) and found another build %t, want none and another build",
			roll.PassComments, roll.AnotherBuild)
	}
	sendAsThePreviousRelease(t, database)
	previousLeaves()
	if tick := awaitedBlockIndexTick(t, service); tick.AnotherBuild || tick.PassComments != 1 {
		t.Errorf("the first tick after the release before left wrote %d comment node(s) and found another build %t, want the one it left and no other build",
			tick.PassComments, tick.AnotherBuild)
	}
	requireMovedComments(t, database, nil, "after the first tick once the release before left")
}

func TestARowNoEventNamesGetsItsNodeOnceTheObjectPassIntervalPasses(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	fake := clocktest.New(time.Now())
	service.now = fake.Now
	appendIssueEvent(t, database)
	awaitedBlockIndexTick(t, service)
	message := sendAsThePreviousRelease(t, database)
	if alone := awaitedBlockIndexTick(t, service); alone.PassComments != 0 {
		t.Fatalf("a tick within the interval wrote %d comment node(s), want none", alone.PassComments)
	}
	requireMovedComments(t, database, []string{message}, "within the interval of the process's last pass")

	fake.Advance(objectPassInterval)
	if due := awaitedBlockIndexTick(t, service); due.AnotherBuild || due.PassComments != 1 {
		t.Errorf("the tick once the interval passed wrote %d comment node(s) and found another build %t, want the one node and no other build",
			due.PassComments, due.AnotherBuild)
	}
	requireMovedComments(t, database, nil, "once the interval passed")
	later := sendAsThePreviousRelease(t, database)
	if next := awaitedBlockIndexTick(t, service); next.PassComments != 0 {
		t.Errorf("the tick after the interval's pass wrote %d comment node(s), want none: the next pass is an interval away", next.PassComments)
	}
	requireMovedComments(t, database, []string{later}, "within the interval of the pass that wrote the first")
}

// If this test fails because it is brittle, delete it.
func TestTheObjectPassDebtCrossesProcessesAndClearsOnceThePassFinishes(t *testing.T) {
	t.Parallel()
	database, first := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	const batch, over = 200, 5
	if _, err := database.Pool.Exec(context.Background(), `
		insert into comments (issue_key, author, body)
		select 'CORE-1', '{"kind":"user","id":"alice"}', 'Remark ' || n from generate_series(1, $1::int) n
	`, commentPassBatches*batch+over); err != nil {
		t.Fatalf("write more comments naming no node than one pass writes: %v", err)
	}
	settleEveryOtherDebtOfTheComments(t, database)
	appendIssueEvent(t, database)
	joined := awaitedBlockIndexTick(t, first)
	if joined.PassComments != commentPassBatches*batch || !joined.Full || objectNodesOwed(t, database) == nil {
		t.Fatalf("the first tick wrote %d comment node(s), full %t, owed %v; want the bound of %d, a full tick and the debt kept",
			joined.PassComments, joined.Full, objectNodesOwed(t, database), commentPassBatches*batch)
	}
	second := blockIndexProcess(t, database, "")
	second.objectPassFinished.Store(time.Now().UnixNano())
	if tick := awaitedBlockIndexTick(t, second); tick.PassComments != over || objectNodesOwed(t, database) != nil {
		t.Errorf("the other process's tick wrote %d comment node(s) and left the debt at %v, want the %d left and the debt cleared",
			tick.PassComments, objectNodesOwed(t, database), over)
	}
}

func TestTheFirstTickWithAProvenHorizonOwesTheObjectPassThoughATickBeforeAnyHorizonRanIt(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	stopped := time.Now()
	service.now = func() time.Time { return stopped }
	previousLeaves := registerProcess(t, database, previousReleaseCommit)
	sendAsThePreviousRelease(t, database)

	early := reconcileBlockIndex(t, service, "")
	if !early.AnotherBuild || early.PassComments != 1 {
		t.Fatalf("the tick before any horizon is proven wrote %d comment node(s) and found another build %t, want the message's and another build",
			early.PassComments, early.AnotherBuild)
	}
	var cursorRow bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from block_index_event_cursors where build_commit = '')
	`).Scan(&cursorRow); err != nil || cursorRow {
		t.Fatalf("after the tick before any horizon is proven this build holds a cursor row %t (%v), want none: the tick did not take the path before a horizon, and this test proves nothing",
			cursorRow, err)
	}

	sendAsThePreviousRelease(t, database)
	event := appendIssueEvent(t, database)
	previousLeaves()
	proven := awaitedBlockIndexTick(t, service)
	if cursor := blockIndexEventCursor(t, database, ""); cursor < event || proven.Events != 0 || proven.AnotherBuild {
		t.Fatalf("the first tick with a proven horizon started the cursor at %d, read %d event(s) and found another build %t; want the cursor at or past the event %d, no event read and no other build: something else owes the pass, and this test proves nothing",
			cursor, proven.Events, proven.AnotherBuild, event)
	}
	if proven.PassComments != 1 {
		t.Errorf("the first tick with a proven horizon wrote %d comment node(s), want the one the release before left", proven.PassComments)
	}
	requireMovedComments(t, database, nil, "after the first tick with a proven horizon")
}

func settleEveryOtherDebtOfTheComments(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_block_state set owed_at = null;
		delete from refs_grammar_owed;
		delete from block_grammar_owed
	`); err != nil {
		t.Fatalf("settle every other debt of the comments: %v", err)
	}
}

func sendAsThePreviousRelease(t *testing.T, database *store.Store) string {
	t.Helper()
	var message string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, target) values (null, '{"kind":"user","id":"alice"}', 'Directly.', 'session:' || $1)
		returning id::text
	`, rollSession).Scan(&message); err != nil {
		t.Fatalf("send the direct message as the release before: %v", err)
	}
	return message
}

func objectNodesOwed(t *testing.T, database *store.Store) *time.Time {
	t.Helper()
	var owed *time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select (select object_nodes_owed_at from block_index_event_cursors where build_commit = '')
	`).Scan(&owed); err != nil {
		t.Fatalf("read the build's debt of the comment pass: %v", err)
	}
	return owed
}

func requireMovedComments(t *testing.T, database *store.Store, want []string, when string) {
	t.Helper()
	ctx := context.Background()
	census, err := graphcensus.ProjectCensus(ctx, database.Pool)
	if err != nil {
		t.Fatalf("take the project census %s: %v", when, err)
	}
	for _, kind := range census {
		if kind.Kind == graphstore.KindComment && kind.Moved != int64(len(want)) {
			t.Fatalf("the project census counts %d moved comment(s) naming no node %s, want %d", kind.Moved, when, len(want))
		}
	}
	rows, err := database.Pool.Query(ctx, `select id::text from comments where moved and node_kind is null order by id`)
	if err != nil {
		t.Fatalf("read the moved comments naming no node %s: %v", when, err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the moved comments naming no node %s: %v", when, err)
	}
	expected := slices.Clone(want)
	slices.Sort(expected)
	if !slices.Equal(got, expected) {
		t.Fatalf("moved comments naming no node %s are %q, want %q", when, got, expected)
	}
}

func requireTheRollTicksCommentPassLockOrder(t *testing.T) {
	database, _ := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	now := time.Now()
	comment, created := commentAsThePreviousRelease(t, database, alice, "", "A remark the previous release wrote.")
	settleEveryOtherDebtOfTheComments(t, database)
	registerProcess(t, database, previousReleaseCommit)

	ticker := storetest.SingleConnection(t, database)
	service := blockIndexProcess(t, ticker, "")
	var pid uint32
	if err := ticker.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the tick's backend: %v", err)
	}
	awaited, cancelAwait := context.WithTimeout(ctx, time.Minute)
	defer cancelAwait()
	if _, err := service.blockIndexHorizon().Await(awaited); err != nil {
		t.Fatalf("await the event log's safe horizon: %v", err)
	}

	owner := lockstep.HoldOwner(t, database, &lockstep.Hold{
		Name: "issue CORE-1's owner lock", Step: lockstep.StepOwner, Taken: true,
		Statement: lockstep.OwnerLockStatement,
		Unlocked:  []string{"graph_nodes", "graph_tuples", "block_index_event_cursors", "document_block_versions"},
	}, store.IssueOwner("CORE-1"))
	node := lockstep.Hold{
		Name: "the comment's node row", Step: lockstep.StepNode, Taken: true,
		Kind: graphstore.KindComment, ID: comment, Statement: "insert into graph_nodes (",
	}
	lockstep.Begin(t, database, &node)
	if err := graphstore.Write(ctx, node.Tx, []graphstore.Node{{
		Kind: graphstore.KindComment, ID: comment, Supertag: graphstore.KindComment,
		Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: "CORE",
		MadeAt: now, MadeBy: alice, SourceEvent: graphstore.NoEvent,
	}}, nil); err != nil {
		t.Fatalf("hold %s: %v", node.Name, err)
	}
	state := lockstep.Hold{Name: "the comment's state tuple", Step: lockstep.StepTuple, Taken: true, Statement: "with written as ("}
	lockstep.Begin(t, database, &state)
	if err := graphstore.Write(ctx, state.Tx, nil, []graphstore.Tuple{{
		FromKind: graphstore.KindComment, FromID: comment, Kind: graphstore.AttributeState,
		ToKind: graphstore.KindValue, ToID: graphstore.StateLive,
		At: now, Who: alice, SourceEvent: created, Asserted: true,
	}}); err != nil {
		t.Fatalf("hold %s: %v", state.Name, err)
	}
	project := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "project CORE's row", Step: lockstep.StepEvent},
		`select 1 from projects where key = $1 for update`, "CORE")

	running, stop := context.WithTimeout(ctx, 2*lockstep.Wait)
	defer stop()
	done := make(chan error, 1)
	var tick BlockIndexTick
	go func() {
		var err error
		tick, err = service.ReconcileBlockIndex(running, BlockIndexCursors{}, liveAheadDocuments{})
		done <- err
	}()
	lockstep.Follow(t, database, "the roll tick's comment pass", pid, done, []*lockstep.Hold{owner, &node, &state, project})

	if !tick.AnotherBuild || tick.Comments != 0 || tick.PassComments != 1 {
		t.Errorf("the roll tick's event read wrote %d comment node(s), its pass %d, and it found another build %t, want the comment's node from the pass and another build",
			tick.Comments, tick.PassComments, tick.AnotherBuild)
	}
	if cursor := blockIndexEventCursor(t, database, ""); cursor == 0 {
		t.Errorf("the tick's event read left no cursor: the pass was not followed after the event read's transaction")
	}
	held, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindComment, comment)
	if err != nil || !found || held.State != graphstore.StateLive || held.Project != "CORE" || held.SourceEvent != created {
		t.Errorf("the node of comment %s is %+v (held %t, %v), want it live in CORE under event %d: the run the test followed is not one that committed",
			comment, held, found, err, created)
	}
}
