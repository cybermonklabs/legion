package graphstore

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	racingRounds   = 25
	lockOrderIssue = "GRAPH-1"
	lockOrderProj  = "GRAPH"
)

const (
	ownerStatement      = `select closed_at is null from issues where key = $1 for no key update`
	projectionStatement = `update comments set node_kind = $2, node_address = $3 where id = $1::uuid`
)

var (
	nodeLower     = lockOrderNode("block", "GRAPH/plan#a")
	nodeUpper     = lockOrderNode("block", "GRAPH/plan#b")
	nodeProjected = lockOrderNode("comment", "GRAPH-1/c1")
)

type nodePair struct {
	name         string
	lower, upper Node
}

var nodePairs = []nodePair{
	{name: "two blocks", lower: nodeLower, upper: nodeUpper},
	{name: "a block and a comment", lower: nodeLower, upper: nodeProjected},
}

func TestEveryStoreWriteTakesOneLockOrder(t *testing.T) {
	ctx := context.Background()
	fixture := newLockOrderFixture(t)

	for _, pair := range nodePairs {
		t.Run("two writes over "+pair.name+" in opposite orders both commit", func(t *testing.T) {
			requireNoDeadlockBetweenOppositeOrders(t, ctx, fixture, pair)
		})
		t.Run("a write over "+pair.name+" waits at the lowest kind and id it was given", func(t *testing.T) {
			requireTheLowestNodeIsTakenFirst(t, ctx, fixture, pair)
		})
	}
	t.Run("each step of the order is waited at", func(t *testing.T) {
		requireEachStepIsWaitedAt(t, ctx, fixture)
	})
	t.Run("each writer writes its nodes before it appends a tuple", func(t *testing.T) {
		requireTheNodesBeforeTheTuples(t, ctx, fixture)
	})
	t.Run("the foreign key check takes no row lock", func(t *testing.T) {
		requireTheForeignKeyTakesNoRowLock(t, ctx, fixture)
	})
	t.Run("two writes of one node for one run name it once, ordered by its row", func(t *testing.T) {
		requireOneChangedByRunBehindTheNodeRow(t, ctx, fixture)
	})
	storetest.RequireNoMarkedCause(t, fixture.database, "every write the lock order test committed")
}

type lockOrderFixture struct {
	database *store.Store
	broker   *events.Broker
	comment  string
}

func newLockOrderFixture(t *testing.T) *lockOrderFixture {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	fixture := &lockOrderFixture{database: database, broker: events.NewBroker()}
	actor := `{"kind":"user","id":"alice"}`
	if _, err := database.Pool.Exec(ctx,
		`insert into projects (key, name, default_assignee) values ($1, 'Graph store', 'alice')`, lockOrderProj); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, 1, 'The node and tuple store', $3::jsonb, 'n')
	`, lockOrderIssue, lockOrderProj, actor); err != nil {
		t.Fatalf("create the issue: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body)
		values ($1, $2::jsonb, 'The comment this store projects') returning id::text
	`, lockOrderIssue, actor).Scan(&fixture.comment); err != nil {
		t.Fatalf("create the comment: %v", err)
	}
	writeInOneTransaction(t, ctx, database.Pool,
		[]Node{nodeLower, nodeUpper, nodeProjected}, nil, "the nodes the lock order test writes")
	return fixture
}

func lockOrderNode(kind, id string) Node {
	return Node{
		Kind: kind, ID: id, Supertag: kind,
		Visibility: VisibilityProject, State: StateLive, Project: lockOrderProj,
		MadeAt: time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC),
		MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: NoEvent,
	}
}

func (f *lockOrderFixture) storeWrite(ctx context.Context, conn *pgxpool.Conn, nodes []Node) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var open bool
	if err := tx.QueryRow(ctx, ownerStatement, lockOrderIssue).Scan(&open); err != nil {
		return err
	}
	project := lockOrderProj
	event, err := f.broker.Append(ctx, tx, model.Event{
		ProjectKey: &project,
		Type:       "graph.written",
		Actor:      model.Actor{Kind: "user", ID: "alice"},
		Payload:    map[string]any{},
	})
	if err != nil {
		return err
	}
	tuples := make([]Tuple, 0, len(nodes))
	for _, node := range nodes {
		tuples = append(tuples, Tuple{
			FromKind: node.Kind, FromID: node.ID, Kind: "part_of", ToKind: "issue", ToID: lockOrderIssue,
			At: event.CreatedAt, Who: model.Actor{Kind: "user", ID: "alice"},
			SourceEvent: event.ID, Asserted: true,
		})
	}
	written := make([]Node, len(nodes))
	for index, node := range nodes {
		node.SourceEvent = event.ID
		written[index] = node
	}
	if err := Write(ctx, tx, written, tuples); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, projectionStatement, f.comment, nodeProjected.Kind, nodeProjected.ID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func requireNoDeadlockBetweenOppositeOrders(t *testing.T, ctx context.Context, f *lockOrderFixture, pair nodePair) {
	t.Helper()
	for round := range racingRounds {
		start := make(chan struct{})
		answers := make(chan error, 2)
		for _, order := range [][]Node{{pair.lower, pair.upper}, {pair.upper, pair.lower}} {
			go func(nodes []Node) {
				<-start
				answers <- writeNodesInOneTransaction(ctx, f.database.Pool, nodes)
			}(order)
		}
		close(start)
		for range 2 {
			if err := testwait.Receive(t, fmt.Sprintf("round %d of the race over %s to commit", round+1, pair.name), answers); err != nil {
				t.Fatalf("round %d of the race over %s: %v%s", round+1, pair.name, err, deadlockNote(err))
			}
		}
	}

	holder, release := beginHolder(t, ctx, f.database)
	lockNodeRow(t, ctx, holder, pair.upper)
	first, firstDone := startStoreWrite(t, ctx, f, []Node{pair.lower, pair.upper})
	requireQueued(t, holder, first, firstDone, "the write given the lower of "+pair.name+" first")
	second, secondDone := startStoreWrite(t, ctx, f, []Node{pair.upper, pair.lower})
	requireQueued(t, holder, second, secondDone, "the write given the upper of "+pair.name+" first")
	release()
	requireCommitted(t, firstDone, "the write given the lower of "+pair.name+" first")
	requireCommitted(t, secondDone, "the write given the upper of "+pair.name+" first")
}

func writeNodesInOneTransaction(ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}, nodes []Node) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return Write(ctx, tx, nodes, nil) })
}

func requireTheLowestNodeIsTakenFirst(t *testing.T, ctx context.Context, f *lockOrderFixture, pair nodePair) {
	t.Helper()
	for _, given := range []struct {
		name  string
		nodes []Node
	}{
		{"the lower of " + pair.name + " first", []Node{pair.lower, pair.upper}},
		{"the upper of " + pair.name + " first", []Node{pair.upper, pair.lower}},
	} {
		lower, releaseLower := beginHolder(t, ctx, f.database)
		lockNodeRow(t, ctx, lower, pair.lower)
		upper, releaseUpper := beginHolder(t, ctx, f.database)
		lockNodeRow(t, ctx, upper, pair.upper)

		conn, done := startStoreWrite(t, ctx, f, given.nodes)
		behindLower, behindUpper := waitForTheHolderItWaitsOn(t, ctx, lower, upper, conn, done, "the write given "+given.name)
		if behindUpper || !behindLower {
			t.Errorf("the write given %s waits on the upper node %s/%s (%v) rather than on the lower one %s/%s (%v): a write over several nodes takes them in ascending (kind, id)",
				given.name, pair.upper.Kind, pair.upper.ID, behindUpper, pair.lower.Kind, pair.lower.ID, behindLower)
		}
		releaseLower()
		releaseUpper()
		requireCommitted(t, done, "the write given "+given.name)
	}
}

func waitForTheHolderItWaitsOn(
	t *testing.T, ctx context.Context, first, second pgx.Tx, conn *pgxpool.Conn, done chan error, what string,
) (behindFirst, behindSecond bool) {
	t.Helper()
	pid := conn.Conn().PgConn().PID()
	var answer error
	answered := false
	testwait.Until(t, what+" to queue behind either holder, or to answer", func() (string, bool) {
		select {
		case answer = <-done:
			answered = true
			return "answered", true
		default:
		}
		var err error
		if behindFirst, err = storetest.QueuedBehind(ctx, first, pid); err != nil {
			t.Fatalf("inspect the locks %s waits on: %v", what, err)
		}
		if behindSecond, err = storetest.QueuedBehind(ctx, second, pid); err != nil {
			t.Fatalf("inspect the locks %s waits on: %v", what, err)
		}
		if behindFirst || behindSecond {
			return fmt.Sprintf("behind the first holder %t, behind the second %t", behindFirst, behindSecond), true
		}
		waits, err := storetest.LockWaitsOf(ctx, first, pid)
		if err != nil {
			t.Fatalf("read the locks %s waits on: %v", what, err)
		}
		return fmt.Sprintf("behind neither holder; backend %d waits for: %s", pid, waits), false
	})
	if answered {
		t.Fatalf("%s finished without waiting for either holder: %v%s", what, answer, deadlockNote(answer))
	}
	return behindFirst, behindSecond
}

func requireEachStepIsWaitedAt(t *testing.T, ctx context.Context, f *lockOrderFixture) {
	t.Helper()
	const (
		ownerMarker      = "from issues where key = $1"
		eventMarker      = "from projects where key = $1"
		nodeMarker       = "insert into graph_nodes"
		tupleMarker      = "with written as ("
		projectionMarker = "update comments set node_kind"
	)
	for _, step := range []struct {
		name        string
		hold        func(t *testing.T, ctx context.Context, holder pgx.Tx)
		at          string
		notYet      []string
		laterTables []string
		// laterWrites are the tables of a later step that a stamp reads by now, so only a write of one is that step.
		laterWrites []string
	}{
		{
			name: "the owner row",
			hold: func(t *testing.T, ctx context.Context, holder pgx.Tx) {
				var open bool
				if err := holder.QueryRow(ctx, ownerStatement, lockOrderIssue).Scan(&open); err != nil {
					t.Fatalf("hold the issue row: %v", err)
				}
			},
			at:          ownerMarker,
			notYet:      []string{eventMarker, nodeMarker, tupleMarker, projectionMarker},
			laterTables: []string{"projects", "events", "graph_nodes", "graph_tuples", "comments"},
		},
		{
			name: "the event's owner row",
			hold: func(t *testing.T, ctx context.Context, holder pgx.Tx) {
				var seq int
				if err := holder.QueryRow(ctx,
					`select last_seq from projects where key = $1 for no key update`, lockOrderProj).Scan(&seq); err != nil {
					t.Fatalf("hold the project row: %v", err)
				}
			},
			at:          eventMarker,
			notYet:      []string{nodeMarker, tupleMarker, projectionMarker},
			laterTables: []string{"graph_nodes", "graph_tuples", "comments"},
		},
		{
			name: "the node row",
			hold: func(t *testing.T, ctx context.Context, holder pgx.Tx) {
				lockNodeRow(t, ctx, holder, nodeProjected)
			},
			at:          nodeMarker,
			notYet:      []string{tupleMarker, projectionMarker},
			laterTables: []string{"graph_tuples"},
			laterWrites: []string{"comments"},
		},
		{
			name:        "the tuple append",
			hold:        holdTheTupleAppend,
			at:          tupleMarker,
			notYet:      []string{projectionMarker},
			laterWrites: []string{"comments"},
		},
		{
			name: "the projection row",
			hold: func(t *testing.T, ctx context.Context, holder pgx.Tx) {
				var id string
				if err := holder.QueryRow(ctx,
					`select id::text from comments where id = $1::uuid for no key update`, f.comment).Scan(&id); err != nil {
					t.Fatalf("hold the comment row: %v", err)
				}
			},
			at: projectionMarker,
		},
	} {
		holder, release := beginHolder(t, ctx, f.database)
		step.hold(t, ctx, holder)
		conn, done := startStoreWrite(t, ctx, f, []Node{nodeProjected})
		requireQueued(t, holder, conn, done, "the write stopped at "+step.name)
		pid := conn.Conn().PgConn().PID()
		running := runningStatement(t, ctx, f.database, pid)
		locked, written := tablesLocked(t, ctx, f.database, pid), tablesWritten(t, ctx, f.database, pid)
		t.Logf("held at %s, the write waits on: %s", step.name, running)
		t.Logf("held at %s, the write holds locks on: %v, those of a write on: %v", step.name, locked, written)
		if !strings.Contains(running, step.at) {
			t.Errorf("the write held at %s waits on %q, which is not the statement that takes that step (%q)",
				step.name, running, step.at)
		}
		for _, later := range step.notYet {
			if strings.Contains(running, later) {
				t.Errorf("the write held at %s waits on %q, a statement of a later step: it reached %s before taking %s",
					step.name, running, later, step.name)
			}
		}
		for _, later := range step.laterTables {
			if slices.Contains(locked, later) {
				t.Errorf("the write held at %s already holds a lock on %s, a table of a later step (it holds %v): it ran that step before taking %s",
					step.name, later, locked, step.name)
			}
		}
		for _, later := range step.laterWrites {
			if slices.Contains(written, later) {
				t.Errorf("the write held at %s has already written %s, a table of a later step (it holds the locks of a write on %v): it ran that step before taking %s",
					step.name, later, written, step.name)
			}
		}
		release()
		requireCommitted(t, done, "the write stopped at "+step.name)
	}
	var kind, address string
	if err := f.database.Pool.QueryRow(ctx,
		`select node_kind, node_address from comments where id = $1::uuid`, f.comment).Scan(&kind, &address); err != nil {
		t.Fatalf("read the projection row back: %v", err)
	}
	if kind != nodeProjected.Kind || address != nodeProjected.ID {
		t.Errorf("the comment projects %s/%s, want %s/%s", kind, address, nodeProjected.Kind, nodeProjected.ID)
	}
}

func holdTheTupleAppend(t *testing.T, ctx context.Context, holder pgx.Tx) {
	t.Helper()
	var drawn int64
	if err := holder.QueryRow(ctx, `select nextval(pg_get_serial_sequence('events', 'id'))`).Scan(&drawn); err != nil {
		t.Fatalf("fix the id of the write's event: %v", err)
	}
	insertTupleRow(t, ctx, holder, Tuple{
		FromKind: nodeProjected.Kind, FromID: nodeProjected.ID, Kind: "part_of", ToKind: "issue", ToID: lockOrderIssue,
		At: time.Now(), Who: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: drawn + 1, Asserted: true,
	})
}

var storeWriters = []struct {
	name  string
	write func(ctx context.Context, conn *pgxpool.Conn, nodes []Node, tuples []Tuple) error
}{
	{name: "Write", write: func(ctx context.Context, conn *pgxpool.Conn, nodes []Node, tuples []Tuple) error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if err := Write(ctx, tx, nodes, tuples); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}},
	{name: "WriteArms", write: func(ctx context.Context, conn *pgxpool.Conn, nodes []Node, tuples []Tuple) error {
		arms, params, err := WriteArms(1, nodes, tuples, nil)
		if err != nil {
			return err
		}
		_, err = conn.Exec(ctx, "with "+arms+"\nselect 1", params...)
		return err
	}},
}

func requireTheNodesBeforeTheTuples(t *testing.T, ctx context.Context, f *lockOrderFixture) {
	t.Helper()
	for index, writer := range storeWriters {
		event := int64(9300001 + index)
		node := lockOrderNode("block", "GRAPH/plan#made-by-"+strings.ToLower(writer.name))
		node.SourceEvent = event
		tuple := Tuple{
			FromKind: node.Kind, FromID: node.ID, Kind: "part_of", ToKind: "issue", ToID: lockOrderIssue,
			At: node.MadeAt, Who: node.MadeBy, SourceEvent: event, Asserted: true,
		}
		nodeHolder, releaseNode := beginHolder(t, ctx, f.database)
		insertNodeRow(t, ctx, nodeHolder, node)
		tupleHolder, releaseTuple := beginHolder(t, ctx, f.database)
		insertTupleRow(t, ctx, tupleHolder, tuple)

		conn, err := f.database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire a connection for %s: %v", writer.name, err)
		}
		done := make(chan error, 1)
		go func() {
			defer conn.Release()
			done <- writer.write(ctx, conn, []Node{node}, []Tuple{tuple})
		}()
		behindNode, behindTuple := waitForTheHolderItWaitsOn(t, ctx, nodeHolder, tupleHolder, conn, done, writer.name)
		if behindTuple || !behindNode {
			t.Errorf("%s waits on the transaction holding its tuple's repeat key (%v) rather than on the one holding its node %s/%s (%v): it appended a tuple before it wrote the node the tuple is about",
				writer.name, behindTuple, node.Kind, node.ID, behindNode)
		}
		releaseNode()
		requireQueued(t, tupleHolder, conn, done, writer.name+" past its node row")
		releaseTuple()
		requireCommitted(t, done, writer.name)

		var nodes, tuples int
		if err := f.database.Pool.QueryRow(ctx, `
			select (select count(*) from graph_nodes where kind = $1 and id = $2),
			       (select count(*) from graph_tuples where from_kind = $1 and from_id = $2 and kind = 'part_of' and source_event = $3)`,
			node.Kind, node.ID, event).Scan(&nodes, &tuples); err != nil {
			t.Fatalf("read back what %s wrote: %v", writer.name, err)
		}
		if nodes != 1 || tuples != 1 {
			t.Errorf("%s wrote %d rows of node %s/%s and %d of its tuple, want one of each", writer.name, nodes, node.Kind, node.ID, tuples)
		}
	}
}

func insertNodeRow(t *testing.T, ctx context.Context, holder pgx.Tx, node Node) {
	t.Helper()
	madeBy, err := json.Marshal(node.MadeBy)
	if err != nil {
		t.Fatalf("encode the maker of node %s/%s: %v", node.Kind, node.ID, err)
	}
	if _, err := holder.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ($1, $2, $3, $4, $5, '{}'::jsonb, $6, $7::jsonb, $8)`,
		node.Kind, node.ID, node.Supertag, node.Visibility, node.State, node.MadeAt, string(madeBy), node.SourceEvent); err != nil {
		t.Fatalf("hold the row of node %s/%s: %v", node.Kind, node.ID, err)
	}
}

func insertTupleRow(t *testing.T, ctx context.Context, holder pgx.Tx, tuple Tuple) {
	t.Helper()
	who, err := json.Marshal(tuple.Who)
	if err != nil {
		t.Fatalf("encode the writer of the tuple under event %d: %v", tuple.SourceEvent, err)
	}
	if _, err := holder.Exec(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ($1, $2, $3, $4, $5, $6, $7::jsonb, $8, $9)`,
		tuple.FromKind, tuple.FromID, tuple.Kind, tuple.ToKind, tuple.ToID, tuple.At, string(who),
		tuple.SourceEvent, tuple.Asserted); err != nil {
		t.Fatalf("hold the tuple the write appends under event %d: %v", tuple.SourceEvent, err)
	}
}

func requireTheForeignKeyTakesNoRowLock(t *testing.T, ctx context.Context, f *lockOrderFixture) {
	t.Helper()
	holder, release := beginHolder(t, ctx, f.database)
	defer release()
	lockNodeRow(t, ctx, holder, nodeProjected)

	_, pid, wrote := startPeopleWrite(t, ctx, f.database, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, projectionStatement, f.comment, nodeProjected.Kind, nodeProjected.ID)
		return err
	})
	requireUnblockedBy(t, ctx, f.database, holder, pid, wrote, "the projection row's write while another transaction holds its node",
		"its foreign key reads the node under `for key share`, which conflicts with nothing the store takes, so the constraint orders nothing")

	conn, done := startStoreWrite(t, ctx, f, []Node{nodeProjected})
	requireQueued(t, holder, conn, done, "a write that takes the node's row as the store takes it")
	release()
	requireCommitted(t, done, "a write that takes the node's row as the store takes it")
}

func requireOneChangedByRunBehindTheNodeRow(t *testing.T, ctx context.Context, f *lockOrderFixture) {
	t.Helper()
	const run = "44444444-4444-4444-8444-444444444444"
	marked := nodeUpper
	marked.Changed = true
	holder, release := beginHolder(t, ctx, f.database)
	lockNodeRow(t, ctx, holder, marked)
	var writes []chan error
	for _, name := range []string{"the first write for the run", "the second write for the run"} {
		conn, err := f.database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire a connection for %s: %v", name, err)
		}
		done := make(chan error, 1)
		go func() {
			defer conn.Release()
			done <- writeNodesInOneTransaction(store.WithRun(ctx, run), conn, []Node{marked})
		}()
		requireQueued(t, holder, conn, done, name)
		writes = append(writes, done)
	}
	release()
	requireCommitted(t, writes[0], "the first write for the run")
	requireCommitted(t, writes[1], "the second write for the run")
	var named int
	if err := f.database.Pool.QueryRow(ctx, `
		select count(*) from graph_tuples
		where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and to_id = $5 and asserted
	`, marked.Kind, marked.ID, TupleChangedByRun, KindInteraction, run).Scan(&named); err != nil {
		t.Fatalf("count the node's changed_by_run tuples: %v", err)
	}
	if named != 1 {
		t.Fatalf("two writes of %s/%s for run %s appended %d changed_by_run tuples, want 1: the second reads what the node holds once it holds the node's row",
			marked.Kind, marked.ID, run, named)
	}
}

func beginHolder(t *testing.T, ctx context.Context, database *store.Store) (pgx.Tx, func()) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a holder: %v", err)
	}
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		_ = tx.Rollback(context.Background())
	}
	t.Cleanup(release)
	return tx, release
}

func lockNodeRow(t *testing.T, ctx context.Context, holder pgx.Tx, node Node) {
	t.Helper()
	var id string
	if err := holder.QueryRow(ctx,
		`select id from graph_nodes where kind = $1 and id = $2 for no key update`, node.Kind, node.ID).Scan(&id); err != nil {
		t.Fatalf("hold the row of node %s/%s: %v", node.Kind, node.ID, err)
	}
}

func startStoreWrite(t *testing.T, ctx context.Context, f *lockOrderFixture, nodes []Node) (*pgxpool.Conn, chan error) {
	t.Helper()
	conn, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the write: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		defer conn.Release()
		done <- f.storeWrite(ctx, conn, nodes)
	}()
	return conn, done
}

func requireQueued(t *testing.T, holder pgx.Tx, conn *pgxpool.Conn, done chan error, what string) {
	t.Helper()
	answer, answered := storetest.WaitForQueuedBehind(t, holder, conn.Conn().PgConn().PID(), done)
	if answered {
		t.Fatalf("%s finished without waiting for the lock a holder has: %v%s", what, answer, deadlockNote(answer))
	}
}

func requireCommitted(t *testing.T, done chan error, what string) {
	t.Helper()
	if err := testwait.Receive(t, what+" to commit", done); err != nil {
		t.Fatalf("%s: %v%s", what, err, deadlockNote(err))
	}
}

func runningStatement(t *testing.T, ctx context.Context, database *store.Store, pid uint32) string {
	t.Helper()
	var query string
	if err := database.Pool.QueryRow(ctx,
		`select query from pg_stat_activity where pid = $1`, pid).Scan(&query); err != nil {
		t.Fatalf("read the statement backend %d is running: %v", pid, err)
	}
	return strings.ToLower(whitespaceRun.ReplaceAllString(query, " "))
}

func tablesLocked(t *testing.T, ctx context.Context, database *store.Store, pid uint32) []string {
	t.Helper()
	return tablesHeld(t, ctx, database, pid, []string{})
}

func tablesWritten(t *testing.T, ctx context.Context, database *store.Store, pid uint32) []string {
	t.Helper()
	return tablesHeld(t, ctx, database, pid, []string{"AccessShareLock", "RowShareLock"})
}

func tablesHeld(t *testing.T, ctx context.Context, database *store.Store, pid uint32, besides []string) []string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select distinct c.relname::text from pg_locks l
		join pg_class c on c.oid = l.relation
		where l.pid = $1 and c.relkind in ('r', 'p') and l.mode <> all($2::text[])
		order by 1`, pid, besides)
	if err != nil {
		t.Fatalf("read the tables backend %d has locked: %v", pid, err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the tables backend %d has locked: %v", pid, err)
	}
	return tables
}

func deadlockNote(err error) string {
	if store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		return " (SQLSTATE " + pgerrcode.DeadlockDetected + ": Postgres broke a lock cycle, which is the lock order being wrong)"
	}
	return ""
}
