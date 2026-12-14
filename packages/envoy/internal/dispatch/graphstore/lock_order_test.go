package graphstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// deadlockDetected is the SQLSTATE Postgres answers the transaction it killed to break a lock
// cycle. Nothing this store does may ever produce one.
const deadlockDetected = "40P01"

// racingRounds is how many times requireNoDeadlockBetweenOppositeOrders races two writes over one
// pair, and lockOrderIssue and lockOrderProj are the issue and the project every write of this
// test belongs to.
const (
	racingRounds   = 25
	lockOrderIssue = "GRAPH-1"
	lockOrderProj  = "GRAPH"
)

// The statements the writer under test runs that this package does not own. Each is the exact
// clause the real writer takes, so a failure names the step by the statement that takes it.
const (
	// ownerStatement is the owner row every writer takes first: `for no key update` on the issue
	// the write belongs to, the clause api/owner.go adds as ownerRowLock and docs/service.go's
	// lockArtifactOwner takes on an issue-owned document.
	ownerStatement = `select closed_at is null from issues where key = $1 for no key update`
	// projectionStatement writes the projection row that names the node, the write the node's
	// own row has to come before: comments.node_kind and node_address are the foreign key
	// migration 20261109022248 added.
	projectionStatement = `update comments set node_kind = $2, node_address = $3 where id = $1::uuid`
)

// The three nodes this test writes. nodeLower and nodeUpper are a pair of one kind a write takes
// together, named so that (kind, id) orders them the way their names read; nodeProjected is the
// one a comments row points at, and its kind sorts above a block's, so nodeLower and it are a
// pair of two projected kinds in that same order.
var (
	nodeLower     = lockOrderNode("block", "GRAPH/plan#a")
	nodeUpper     = lockOrderNode("block", "GRAPH/plan#b")
	nodeProjected = lockOrderNode("comment", "GRAPH-1/c1")
)

// nodePair is two nodes one write is given together; lower is the one ascending (kind, id)
// takes first.
type nodePair struct {
	name         string
	lower, upper Node
}

// nodePairs are the pairs the node order is raced and held over: two blocks, which their ids
// alone order, and a block and a comment, two projected kinds (document_blocks and comments
// project them), which their kinds order before any id is read. A writer that ordered its nodes
// by id alone, or by kind in the wrong direction, would pass the first pair and fail the second.
var nodePairs = []nodePair{
	{name: "two blocks", lower: nodeLower, upper: nodeUpper},
	{name: "a block and a comment", lower: nodeLower, upper: nodeProjected},
}

// TestEveryStoreWriteTakesOneLockOrder holds the node and tuple store's writers to the five
// invariants written on api/inbox_read.go's markInboxReadThreads, which is where this
// repository's lock order lives. It proves them against a real Postgres: that two writes handed
// the same nodes in opposite orders both commit, over two nodes of one kind and over two
// projected kinds, that a write waits at each step of the order and not at a later one, that the
// projections' foreign key orders nothing, and that the order is written down where every other
// writer reads it, the revision fence's step among it.
func TestEveryStoreWriteTakesOneLockOrder(t *testing.T) {
	ctx := context.Background()
	requireTheWrittenLockOrder(t)
	fixture := newLockOrderFixture(t, storetest.Open(t))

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
	t.Run("the append hold detects a tuple written before its node", func(t *testing.T) {
		requireAnEarlyTupleAppendIsDetected(t, ctx, fixture)
	})
	t.Run("the foreign key check takes no row lock", func(t *testing.T) {
		requireTheForeignKeyTakesNoRowLock(t, ctx, fixture)
	})
	t.Run("two writes of one node for one run name it once, ordered by its row", func(t *testing.T) {
		requireOneChangedByRunBehindTheNodeRow(t, ctx, fixture)
	})
	storetest.RequireNoMarkedCause(t, fixture.database, "every write the lock order test committed")
}

func TestNodeUpsertsUseCOrderForNonBytewiseIDs(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	var icu bool
	if err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_collation where collprovider = 'i')`).Scan(&icu); err != nil {
		t.Fatal(err)
	}
	if !icu {
		t.Skip("this collation witness requires PostgreSQL built with ICU")
	}
	if _, err := database.Pool.Exec(ctx, `create collation node_order_icu (provider = icu, locale = 'en-US-u-ka-shifted')`); err != nil {
		t.Fatal(err)
	}
	fixture := newLockOrderFixture(t, database)
	// A default that weighs punctuation after letters reverses this pair. The node writers
	// must agree with the cross-role merge's C order, not inherit that default.
	var byteOrder, icuOrder bool
	if err := fixture.database.Pool.QueryRow(ctx, `
		select $1::text collate "C" < $2::text collate "C",
		       $1::text collate node_order_icu < $2::text collate node_order_icu`,
		"GRAPH/plan#ci-fixes", "GRAPH/plan#cicd").Scan(&byteOrder, &icuOrder); err != nil {
		t.Fatal(err)
	}
	if !byteOrder || icuOrder {
		t.Fatalf("the witness orders ci-fixes before cicd under C = %t and ICU = %t, want true and false", byteOrder, icuOrder)
	}
	for writerIndex, writer := range storeWriters {
		for _, reversed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/reversed_%t", writer.name, reversed), func(t *testing.T) {
				pair := nodePair{
					name:  "the C and ICU witness",
					lower: lockOrderNode("block", fmt.Sprintf("GRAPH/plan#ci-fixes-%d-%t", writerIndex, reversed)),
					upper: lockOrderNode("block", fmt.Sprintf("GRAPH/plan#cicd-%d-%t", writerIndex, reversed)),
				}
				lower, releaseLower := beginHolder(t, ctx, fixture.database)
				insertNodeRow(t, ctx, lower, pair.lower)
				upper, releaseUpper := beginHolder(t, ctx, fixture.database)
				insertNodeRow(t, ctx, upper, pair.upper)
				conn, err := fixture.database.Pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				nodes := []Node{pair.lower, pair.upper}
				if reversed {
					slices.Reverse(nodes)
				}
				done := make(chan error, 1)
				go func() {
					defer conn.Release()
					done <- writer.write(ctx, conn, nodes, nil)
				}()
				behindLower, behindUpper := waitForTheHolderItWaitsOn(t, ctx, lower, upper, conn, done, writer.name)
				if !behindLower || behindUpper {
					t.Errorf("%s first waits on ci-fixes = %t and cicd = %t, want the C order rather than the witnessed ICU order",
						writer.name, behindLower, behindUpper)
				}
				releaseLower()
				requireQueued(t, upper, conn, done, writer.name+" after the C-first node is released")
				releaseUpper()
				requireCommitted(t, done, writer.name+" over the C and ICU witness")
			})
		}
	}
}

// --- the fixture ------------------------------------------------------------------------

// lockOrderFixture is the project, issue, comment and nodes every part of this test writes
// against: one owner row, one event owner, one projection row and three nodes.
type lockOrderFixture struct {
	database *store.Store
	broker   *events.Broker
	comment  string
}

func newLockOrderFixture(t *testing.T, database *store.Store) *lockOrderFixture {
	t.Helper()
	ctx := context.Background()
	fixture := &lockOrderFixture{database: database, broker: events.NewBroker()}
	actor := `{"kind":"user","id":"alice"}`
	// Every project names a default assignee (migration 20261111210103). The column is a
	// lower-case login and no foreign key, so the issue's own author stands in for it.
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
	// Every node a holder below locks has to exist before it can be held, and the write under
	// test writes each of them again: a node's row is the projection of its tuples and Write
	// may write it more than once.
	writeInOneTransaction(t, ctx, database.Pool,
		[]Node{nodeLower, nodeUpper, nodeProjected}, nil, "the nodes the lock order test writes")
	return fixture
}

// lockOrderNode is one node as this test writes it: in the test's project, as every node of an
// object a project owns is, so the write under test binds and states the project too.
func lockOrderNode(kind, id string) Node {
	return Node{
		Kind: kind, ID: id, Supertag: kind,
		Visibility: VisibilityProject, State: StateLive, Project: lockOrderProj,
		MadeAt: time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC),
		MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: NoEvent,
	}
}

// storeWrite is the writer under test: one transaction that takes its owner row, appends the
// event, writes the nodes and the tuples that event caused, and writes the projection row that
// names one of them. It runs the four invariants a writer outside the revision fence holds in one
// order so that a holder of any one step's row can be shown to stop it at that step; the
// invariants themselves hold whatever order a writer reaches them in, which is why they are
// invariants and not a numbered sequence.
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

// --- two writes in opposite orders ---------------------------------------------------------

// requireNoDeadlockBetweenOppositeOrders runs two Write calls over the same two nodes, each
// given its nodes in the opposite order, and holds both to committing without a 40P01. The two
// race each other with nothing before them: a writer's owner row and its event already order
// two writers against each other, so a race over the nodes alone is what the node order itself
// has to survive. A writer that took its nodes in the order it was given would, on the
// interleaving where each has written its first row, hold one node and wait for the other while
// the other writer held that one and waited for the first - the cycle Postgres breaks with a
// 40P01, which neither writer here may ever read.
//
// Which interleaving a round lands on is the scheduler's business, so the pair is also held to
// the order directly, where nothing is left to chance (requireTheLowestNodeIsTakenFirst). Both
// writes are then run through the whole writer once more, with a third transaction holding the
// upper node until both have queued, so the pair is shown to commit after a real wait rather
// than only when the two miss each other.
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

// writeNodesInOneTransaction is one Write of nodes alone, in a transaction it begins on db (the
// pool, or a connection the caller holds) and commits (pgx.BeginFunc): the bare call the race
// above puts against itself, and each write requireOneChangedByRunBehindTheNodeRow makes for its
// run.
func writeNodesInOneTransaction(ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}, nodes []Node) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return Write(ctx, tx, nodes, nil) })
}

// requireTheLowestNodeIsTakenFirst holds a write over several nodes to taking them in ascending
// (kind, id): two transactions hold the two nodes, one each, and the write must queue behind the
// one holding the lower node whichever order it was given its nodes in. That is the invariant
// behind the pair above - with two writers taking the same nodes in one order there is no cycle
// to wait in - and it is read here directly rather than inferred from the absence of a deadlock.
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

// waitForTheHolderItWaitsOn waits for the write's own backend to queue behind one of two
// holders and answers which. Watching both rather than only the one the order names is what
// turns a write that takes the wrong row first into a failure that says so, instead of into a
// wait that runs out. A write that answers before it queues behind either fails at once: it never
// waited at the step under test. The wait ends on the queue or the answer (testwait.Until), so a
// write that does neither fails at the shared wait's give-up, which names the locks its backend
// waited for at the last read.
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

// --- each step of the order ------------------------------------------------------------

// requireEachStepIsWaitedAt holds a row the writer's next step takes, in another transaction,
// and reads the statement the writer's own backend is stopped on. A write stopped at step k has
// run every step before it and none after it, so the statement names where in the order the
// write is: holding the issue stops it at the owner, holding the project stops it at the event,
// holding the node's row stops it at the node, holding the next tuple sequence key stops it at the
// tuple append and so before the projection row, and holding the comment stops it at the
// projection row. Each step also names the statements of the steps after it, which the stopped
// backend may not be running, and the tables those steps write, which the stopped backend may
// not have touched yet: Postgres keeps every table lock a transaction takes until it ends, so a
// step the write has already run shows as a lock on its table, where the running statement
// alone only names the step the write is stopped at.
func requireEachStepIsWaitedAt(t *testing.T, ctx context.Context, f *lockOrderFixture) {
	t.Helper()
	const (
		ownerMarker = "from issues where key = $1"
		eventMarker = "from projects where key = $1"
		nodeMarker  = "insert into graph_nodes"
		// A write that wrote nodes appends its tuples in one statement with the base attributes
		// of the nodes it made or moved and their move onto the cause (queueAppend), whose
		// common table expressions come before its insert into graph_tuples. pg_stat_activity
		// keeps only the head of so long a statement, so the step is told by that head.
		tupleMarker      = "with written as ("
		projectionMarker = "update comments set node_kind"
	)
	for _, step := range []struct {
		name        string
		hold        func(t *testing.T, ctx context.Context, holder pgx.Tx)
		at          string
		notYet      []string
		laterTables []string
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
			at: eventMarker,
			// The event is appended before the tuples whose cause it is, so a write stopped at
			// the event has written no tuple: a tuple's source_event always names a row the log
			// already holds.
			notYet:      []string{nodeMarker, tupleMarker, projectionMarker},
			laterTables: []string{"graph_nodes", "graph_tuples", "comments"},
		},
		{
			name: "the node row",
			hold: func(t *testing.T, ctx context.Context, holder pgx.Tx) {
				lockNodeRow(t, ctx, holder, nodeProjected)
			},
			at: nodeMarker,
			// A node's row is written before the tuples stated about it and before any
			// projection row whose foreign key names it.
			notYet:      []string{tupleMarker, projectionMarker},
			laterTables: []string{"graph_tuples", "comments"},
		},
		{
			name: "the tuple append",
			hold: holdTheTupleAppend,
			at:   tupleMarker,
			// The tuples are appended before the projection row that names their node, which
			// is where storeWrite reaches them; the projection's foreign key reads the node's
			// row, not a tuple, so it is the order of this writer and not of the constraint.
			notYet:      []string{projectionMarker},
			laterTables: []string{"comments"},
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
		locked := tablesLocked(t, ctx, f.database, pid)
		t.Logf("held at %s, the write waits on: %s", step.name, running)
		t.Logf("held at %s, the write holds locks on: %v", step.name, locked)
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

// A repeat-key tuple naming the node would make its scope lookup lock that node before the
// writer reaches its append. An explicit next seq instead blocks only the real INSERT:
// copy-only repairs see no committed row at that key and do not advance the sequence.
func holdTheTupleAppend(t *testing.T, ctx context.Context, holder pgx.Tx) {
	t.Helper()
	var next int64
	if err := holder.QueryRow(ctx, `
		select coalesce(pg_sequence_last_value(pg_get_serial_sequence('graph_tuples', 'seq')::regclass), 0) + 1
	`).Scan(&next); err != nil {
		t.Fatalf("read the next seq of graph_tuples: %v", err)
	}
	if _, err := holder.Exec(ctx, `
		insert into graph_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ($1, 'held', 'held', 'held', 'held', 'held', $2, '{"kind":"user","id":"alice"}'::jsonb, 0, true)
	`, next, time.Now().UTC()); err != nil {
		t.Fatalf("hold the next seq %d of graph_tuples: %v", next, err)
	}
}

func requireAnEarlyTupleAppendIsDetected(t *testing.T, ctx context.Context, f *lockOrderFixture) {
	t.Helper()
	node := lockOrderNode("block", "GRAPH/plan#early-tuple-control")
	nodeHolder, releaseNode := beginHolder(t, ctx, f.database)
	insertNodeRow(t, ctx, nodeHolder, node)
	tupleHolder, releaseTuple := beginHolder(t, ctx, f.database)
	holdTheTupleAppend(t, ctx, tupleHolder)

	conn, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the early append: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		defer conn.Release()
		done <- pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if err := Write(ctx, tx, nil, []Tuple{{
				FromKind: node.Kind, FromID: node.ID, Kind: AttributeState, ToKind: KindValue, ToID: StateLive,
				At: node.MadeAt, Who: node.MadeBy, SourceEvent: NoEvent, Asserted: true,
			}}); err != nil {
				return err
			}
			return Write(ctx, tx, []Node{node}, nil)
		})
	}()
	behindNode, behindTuple := waitForTheHolderItWaitsOn(t, ctx, nodeHolder, tupleHolder, conn, done, "the early tuple append")
	if behindNode || !behindTuple {
		t.Fatalf("the early tuple append waits on its node holder (%t) rather than its append holder (%t)", behindNode, behindTuple)
	}
	running := strings.TrimSpace(runningStatement(t, ctx, f.database, conn.Conn().PgConn().PID()))
	if !strings.HasPrefix(running, "insert into graph_tuples (") {
		t.Errorf("the early tuple append waits on %q, want an insert into graph_tuples", running)
	}
	releaseTuple()
	requireQueued(t, nodeHolder, conn, done, "the early append followed by its node write")
	releaseNode()
	requireCommitted(t, done, "the early append control")
}

// --- the nodes before the tuples -----------------------------------------------------------

// storeWriters are the two ways a write reaches the store, each run on a connection of its own:
// Write inside a transaction, as the comment path, the block index and the backfill run it, and
// WriteArms spliced into one statement that is its own transaction, as outbox.recordBatch runs
// it and as QueueAuthored and QueueSessionRecorded queue it in statements of their own.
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

// requireTheNodesBeforeTheTuples holds both the node a write makes and the tuple it appends
// about that node, each as a row another transaction inserted and has not committed, and reads
// which of the two holders the write queues behind first. A write takes its node rows before it
// appends a tuple, so it queues behind the node's holder; once that one lets go it queues behind
// the tuple's, past its node step, and it commits once both have let go.
//
// WriteArms is one statement of data-modifying arms, and Postgres runs an arm the statement does
// not read after the statement's own query, the later arms of the with list first, so what
// orders its steps is which arm reads which, never the order they are written in. The node is a
// new one because the node arm upserts `do nothing`, which locks no row that is already there:
// the row a node step can wait on is the same key inserted by a transaction still open.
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

// insertNodeRow inserts node's row in holder and leaves it uncommitted: a write that makes the
// node then waits at its own insert of that key to learn whether the holder's row commits.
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

// insertTupleRow inserts tuple in holder and leaves it uncommitted: a write that appends the
// same repeat key then waits, since `on conflict do nothing` cannot tell whether the two
// conflict until the holder's transaction ends.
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

// --- the foreign key -----------------------------------------------------------------------

// requireTheForeignKeyTakesNoRowLock holds a graph_nodes row in another transaction and writes a
// projection row naming it. The foreign key reads the node under `for key share`, which conflicts
// with nothing the store takes, so the projection write is unblocked: the node's row and the
// projection row are ordered by the store's own invariant, not by the constraint. The projection
// write runs on a connection of its own, and the test reads where its backend is until it commits
// (requireUnblockedBy), so a write that queues behind the holder fails at once, naming the
// statement it waits at. The same holder is shown to block a writer that takes the node's row the
// way the store takes it, so the unblocked write is the foreign key not ordering rather than the
// holder not holding.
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

// --- a write made for a run ----------------------------------------------------------------

// requireOneChangedByRunBehindTheNodeRow holds the row of a node two writes made for one run both
// mark changed, so both queue at the node step. Once the holder lets go both commit, and the node
// holds one changed_by_run tuple to the run: the second reads, behind the first's hold on the row,
// the tuple the first committed, and appends none. A write that read what the node holds before
// it took the node's row would read nothing, as the first did, and append a second.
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

// --- the written order -------------------------------------------------------------------

// lockOrderComment is where this repository's lock order is written: the doc comment on
// markInboxReadThreads, which every other writer points at rather than saying it again.
const lockOrderComment = "../api/inbox_read.go"

// lockOrderFunction is the declaration the comment sits on.
const lockOrderFunction = "func (s *server) markInboxReadThreads("

// storeLockOrderClauses are this store's five invariants as that comment has to state them, plus
// the three things it has to say beside them. A phrase missing is the order being written in two
// places, or in none: a writer that reads the comment would not find this store's steps in it.
// The revision fence's step is two phrases, the step named and its two locks in their order,
// because the order of the two is the step: a pass that took the document_block_versions row
// before its owner would hold the fence while it waited for a writer that holds the owner and
// waits for the fence. A frame of a run of the command bar takes a node's own row first, in place
// of the owner row a run does not have. A write made for a run reads the changed_by_run its nodes
// hold only behind the rows that order it (requireOneChangedByRunBehindTheNodeRow).
var storeLockOrderClauses = []string{
	"the owner's lock comes first, through store.lockowner (store/ownerlock.go) or lockartifactowner (docs/service.go)",
	"a node's graph_nodes row is written before any projection row whose foreign key names it",
	"the event is appended before the tuples whose cause it is",
	"a graph_nodes write touching several nodes takes them in ascending (kind, id)",
	"a writer under the revision fence",
	"takes the document's owner lock, through lockartifactowner or events.lockownerrows, then the document's document_block_versions row `for no key update`",
	"appending a tuple locks no row of another table",
	"takes no owner lock at all",
	"a frame of a run takes the run's interaction graph_nodes row `for no key update` first",
	"two writes of one node for one run are ordered by what each holds before it reads",
}

// requireTheWrittenLockOrder reads the lock order off markInboxReadThreads' own doc comment and
// fails when this store's steps are not in it. The order lives in one place on purpose, and an
// invariant this test holds the code to but the comment does not state is an invariant the next
// writer breaks without reading anything that told it not to.
func requireTheWrittenLockOrder(t *testing.T) {
	t.Helper()
	source, err := os.ReadFile(lockOrderComment)
	if err != nil {
		t.Fatalf("read %s: %v", lockOrderComment, err)
	}
	comment := docCommentAbove(t, string(source), lockOrderFunction)
	for _, clause := range storeLockOrderClauses {
		if !strings.Contains(comment, clause) {
			t.Errorf("the lock order on %s does not say %q; this store's steps belong in the one place the order is written (%s)",
				lockOrderFunction, clause, lockOrderComment)
		}
	}
}

// docCommentAbove is the doc comment immediately above declaration in source, as one lower-case
// line: the comment wraps its sentences over many lines, so a clause is looked for in the text
// rather than in the lines it happens to be laid out over.
func docCommentAbove(t *testing.T, source, declaration string) string {
	t.Helper()
	at := strings.Index(source, declaration)
	if at < 0 {
		t.Fatalf("%s holds no %s", lockOrderComment, declaration)
	}
	lines := strings.Split(source[:at], "\n")
	first := len(lines) - 1
	for first > 0 && strings.HasPrefix(strings.TrimSpace(lines[first-1]), "//") {
		first--
	}
	comment := strings.Join(lines[first:len(lines)-1], " ")
	comment = strings.ReplaceAll(comment, "//", " ")
	return strings.ToLower(whitespaceRun.ReplaceAllString(comment, " "))
}

// --- the shared steps --------------------------------------------------------------------

// beginHolder opens a transaction that holds rows for the writer under test to queue behind, and
// the call that lets it go. The release is registered as a cleanup too, so a failed assertion
// never leaves a writer queued on a lock nothing will drop.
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

// lockNodeRow holds one graph_nodes row under the level the store's own writer takes it at.
func lockNodeRow(t *testing.T, ctx context.Context, holder pgx.Tx, node Node) {
	t.Helper()
	var id string
	if err := holder.QueryRow(ctx,
		`select id from graph_nodes where kind = $1 and id = $2 for no key update`, node.Kind, node.ID).Scan(&id); err != nil {
		t.Fatalf("hold the row of node %s/%s: %v", node.Kind, node.ID, err)
	}
}

// startStoreWrite runs one store write on a connection of its own, so the test knows the backend
// it has to watch, and answers that connection and the channel the write's result arrives on.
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

// requireQueued waits for the write's own backend to queue behind holder, and fails when the
// write answered first: such a write never waited at the step under test, so what the step
// claims about it was never put to the test.
func requireQueued(t *testing.T, holder pgx.Tx, conn *pgxpool.Conn, done chan error, what string) {
	t.Helper()
	answer, answered := storetest.WaitForQueuedBehind(t, holder, conn.Conn().PgConn().PID(), done)
	if answered {
		t.Fatalf("%s finished without waiting for the lock a holder has: %v%s", what, answer, deadlockNote(answer))
	}
}

// requireCommitted holds a write to finishing, and to finishing without a deadlock. It waits for
// the write's answer (testwait.Receive), so a write that never answers fails at the shared wait's
// give-up, which names the write.
func requireCommitted(t *testing.T, done chan error, what string) {
	t.Helper()
	if err := testwait.Receive(t, what+" to commit", done); err != nil {
		t.Fatalf("%s: %v%s", what, err, deadlockNote(err))
	}
}

// runningStatement is the statement one backend is running, which for a backend stopped on a
// lock is the statement that asked for it.
func runningStatement(t *testing.T, ctx context.Context, database *store.Store, pid uint32) string {
	t.Helper()
	var query string
	if err := database.Pool.QueryRow(ctx,
		`select query from pg_stat_activity where pid = $1`, pid).Scan(&query); err != nil {
		t.Fatalf("read the statement backend %d is running: %v", pid, err)
	}
	return strings.ToLower(whitespaceRun.ReplaceAllString(query, " "))
}

// tablesLocked names every table one backend holds or asks a lock on, in name order. Postgres
// keeps a statement's table locks until its transaction ends, so for a write stopped on a lock
// this is every table its transaction has read or written so far. It reads pg_locks through the
// pool, a fresh view on each read, and leaves indexes and sequences out: a step is named by the
// table it writes.
func tablesLocked(t *testing.T, ctx context.Context, database *store.Store, pid uint32) []string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select distinct c.relname::text from pg_locks l
		join pg_class c on c.oid = l.relation
		where l.pid = $1 and c.relkind in ('r', 'p')
		order by 1`, pid)
	if err != nil {
		t.Fatalf("read the tables backend %d has locked: %v", pid, err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the tables backend %d has locked: %v", pid, err)
	}
	return tables
}

// deadlockNote names a deadlock in a failure, since that is the one failure this whole test is
// about and its SQLSTATE says nothing to a reader on its own.
func deadlockNote(err error) string {
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) && pgError.Code == deadlockDetected {
		return " (SQLSTATE " + deadlockDetected + ": Postgres broke a lock cycle, which is the lock order being wrong)"
	}
	return ""
}

func TestScopedNodeInsertsWaitForAnAbsentLowerKeyBeforeLockingHigherRows(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{"queueNodes", "WriteArms"} {
		t.Run(writer, func(t *testing.T) {
			ctx := context.Background()
			database := newIntervalLockDatabase(t)
			lower := lockOrderNode("comment", "interval-absent")
			upper := lockOrderNode("issue", "interval-existing")
			child := intervalBlockNode("message_block", lower, "higher")
			writeInOneTransaction(t, ctx, database.Pool, []Node{upper, child}, nil, "the higher incoming and dependent nodes")
			request := storetest.Request(t, database)
			viewed := intervalLockViewer(ctx)
			requireIntervalNodesHidden(t, viewed, request, []Node{child})

			holder, release := beginHolder(t, ctx, database)
			insertNodeRow(t, ctx, holder, lower)
			pid, done := startIntervalNodeWrite(t, viewed, request, writer, []Node{upper, lower}, "")
			requireIntervalQueued(t, holder, pid, done, writer+" at the absent lower incoming node")
			query := runningStatement(t, ctx, database, pid)
			prefix := "insert into graph_nodes ("
			if writer == "WriteArms" {
				prefix = "with graph_nodes_written as ( insert into graph_nodes ("
			}
			if !strings.HasPrefix(strings.TrimSpace(query), prefix) {
				t.Errorf("waiting statement = %q, want prefix %q", query, prefix)
			}
			probe, releaseProbe := beginHolder(t, ctx, database)
			requireIntervalNodeLock(t, ctx, probe, upper, "update", false)
			requireIntervalNodeLock(t, ctx, probe, child, "update", false)
			releaseProbe()
			release()
			requireCommitted(t, done, writer)
		})
	}
}

func TestScopedNodeInsertIntervalsLockHiddenBlocksAndUpgradeIncomingRowsInOrder(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{"queueNodes", "WriteArms"} {
		t.Run(writer, func(t *testing.T) {
			ctx := context.Background()
			database := newIntervalLockDatabase(t)
			lower := lockOrderNode("comment", "interval-a")
			owner := lockOrderNode("comment", "interval-b")
			upper := lockOrderNode("issue", "interval-z")
			prefix := intervalBlockNode("ask_block", owner, "prefix")
			middle := intervalBlockNode("comment_block", owner, "middle")
			tail := intervalBlockNode("message_block", owner, "tail")
			ordered := []Node{prefix, lower, middle, upper, tail}
			writeInOneTransaction(t, ctx, database.Pool, ordered, nil, "the interval boundaries and hidden dependent nodes")
			request := storetest.Request(t, database)
			viewed := intervalLockViewer(ctx)
			requireIntervalNodesHidden(t, viewed, request, []Node{prefix, middle, tail})
			holders := make([]pgx.Tx, len(ordered))
			releases := make([]func(), len(ordered))
			for index, node := range ordered {
				holders[index], releases[index] = beginHolder(t, ctx, database)
				var id string
				if err := holders[index].QueryRow(ctx,
					`select id from graph_nodes where kind = $1 and id = $2 for key share`, node.Kind, node.ID).Scan(&id); err != nil {
					t.Fatal(err)
				}
			}
			pid, done := startIntervalNodeWrite(t, viewed, request, writer, []Node{upper, owner, lower}, "")
			probe, releaseProbe := beginHolder(t, ctx, database)
			for index, node := range ordered {
				requireIntervalQueued(t, holders[index], pid, done, writer+" at "+node.Kind+"/"+node.ID)
				for before := range index {
					requireIntervalNodeLock(t, ctx, probe, ordered[before], "key share", true)
				}
				for after := index + 1; after < len(ordered); after++ {
					requireIntervalNodeLock(t, ctx, probe, ordered[after], "key share", false)
				}
				releases[index]()
			}
			releaseProbe()
			requireCommitted(t, done, writer)
		})
	}
}

// Actor marks do not constrain scope. The serving producers supply unscoped person/session
// nodes; item-block addresses start ask/, comment/ or message/, so any dependent they can
// contribute sorts before every person/session role boundary. This schedule includes all three
// dependent kinds and an interleaved request person, rather than inferring expanded order from
// the supplied-key sort alone.
func TestScopedRoleRunsDrainDependentIntervalsBeforeActors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := newIntervalLockDatabase(t)
	ownerLogin := "ann-b"
	author := model.Actor{Kind: "session", ID: "interval-author", Owner: &ownerLogin,
		Act: &model.ActorAct{Session: "interval-author"}}
	owner, stated := CommentFacts(nil, "interval-mixed-owner", author, time.Now().UTC(), NoEvent, "", "", lockOrderProj, nil)
	authors, facts, named := AuthorFacts(owner.Kind, owner.ID, author, owner.MadeAt, NoEvent)
	if !named {
		t.Fatal("the recorded session produced no author facts")
	}
	storedPerson := PersonNode("anna", owner.MadeBy, owner.MadeAt, NoEvent)
	requestPerson := PersonNode("ann0", owner.MadeBy, owner.MadeAt, NoEvent)
	prefix := intervalBlockNode("ask_block", owner, "prefix")
	middle := intervalBlockNode("comment_block", owner, "middle")
	tail := intervalBlockNode("message_block", owner, "tail")
	ordered := []Node{prefix, owner, middle, tail, authors[1], requestPerson, storedPerson, authors[0]}
	seeded := slices.Clone(ordered)
	seeded[1].Project = ""
	writeInOneTransaction(t, ctx, database.Pool, seeded, nil, "the expanded role-run lock domain before its owner gains scope")
	write := PlanAuthored([]Node{storedPerson, authors[0], requestPerson, owner, authors[1]},
		append(stated, facts...), author)
	write.MarkActorNode(storedPerson.Kind, storedPerson.ID)
	request := storetest.Request(t, database)
	viewed := intervalLockViewer(ctx)
	requireIntervalNodesHidden(t, viewed, request, []Node{prefix, middle, tail})
	holders := make([]pgx.Tx, len(ordered))
	releases := make([]func(), len(ordered))
	for index, node := range ordered {
		holders[index], releases[index] = beginHolder(t, ctx, database)
		lockNodeRow(t, ctx, holders[index], node)
	}
	tx, err := request.Pool.Begin(viewed)
	if err != nil {
		t.Fatal(err)
	}
	pid := tx.Conn().PgConn().PID()
	done := make(chan error, 1)
	go func() {
		defer tx.Rollback(context.Background())
		err := store.RunWrite(viewed, tx, func(b *store.WriteBatch) error {
			QueueNodes(b, write)
			QueueCaused(b, write, NoEvent)
			return nil
		})
		if err == nil {
			err = tx.Commit(viewed)
		}
		done <- err
	}()
	probe, releaseProbe := beginHolder(t, ctx, database)
	for index, node := range ordered {
		requireIntervalQueued(t, holders[index], pid, done, "expanded role runs at "+node.Kind+"/"+node.ID)
		for before := range index {
			requireIntervalNodeLock(t, ctx, probe, ordered[before], "no key update", true)
		}
		for after := index + 1; after < len(ordered); after++ {
			// The independent holder, not the writer, owns these locks until released.
			releases[after]()
			requireIntervalNodeLock(t, ctx, probe, ordered[after], "no key update", false)
			holders[after], releases[after] = beginHolder(t, ctx, database)
			lockNodeRow(t, ctx, holders[after], ordered[after])
		}
		releases[index]()
	}
	releaseProbe()
	requireCommitted(t, done, "expanded request/actor role runs")
}

func TestScopedNodeInsertBoundariesUseCOrder(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{"queueNodes", "WriteArms", "WriteArms ICU control"} {
		t.Run(writer, func(t *testing.T) {
			ctx := context.Background()
			database := newIntervalLockDatabase(t)
			var icu bool
			if err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_collation where collprovider = 'i')`).Scan(&icu); err != nil {
				t.Fatal(err)
			}
			if !icu {
				t.Skip("the interval-boundary collation witness requires PostgreSQL built with ICU")
			}
			if _, err := database.Pool.Exec(ctx, `create collation node_order_icu (provider = icu, locale = 'en-US-u-ka-shifted')`); err != nil {
				t.Fatal(err)
			}
			nodes := []Node{lockOrderNode("comment", "ci-fixes"), lockOrderNode("comment", "cicd")}
			var byteOrder, linguisticOrder bool
			if err := database.Pool.QueryRow(ctx, `
				select $1::text collate "C" < $2::text collate "C",
				       $2::text collate node_order_icu < $1::text collate node_order_icu`,
				nodes[0].ID, nodes[1].ID).Scan(&byteOrder, &linguisticOrder); err != nil {
				t.Fatal(err)
			}
			if !byteOrder || !linguisticOrder {
				t.Fatalf("interval witness C order = %t, reversed ICU order = %t, want both true", byteOrder, linguisticOrder)
			}
			request := storetest.Request(t, database)
			lower, releaseLower := beginHolder(t, ctx, database)
			insertNodeRow(t, ctx, lower, nodes[0])
			upper, releaseUpper := beginHolder(t, ctx, database)
			insertNodeRow(t, ctx, upper, nodes[1])
			pid, done := startIntervalNodeWrite(t, intervalLockViewer(ctx), request, writer, []Node{nodes[1], nodes[0]}, "")
			if writer == "WriteArms ICU control" {
				requireIntervalQueued(t, upper, pid, done, writer+" at the linguistically lower key")
				releaseUpper()
				requireIntervalQueued(t, lower, pid, done, writer+" at the linguistically upper key")
			} else {
				requireIntervalQueued(t, lower, pid, done, writer+" at the C-lower key")
				releaseLower()
				requireIntervalQueued(t, upper, pid, done, writer+" at the C-upper key")
			}
			releaseLower()
			releaseUpper()
			requireCommitted(t, done, writer)
		})
	}
}

func TestGraphNodeCopyCascadesUseCOrderInEveryBlockingMode(t *testing.T) {
	t.Parallel()
	for _, linguisticControl := range []bool{false, true} {
		t.Run(fmt.Sprintf("linguistic_control=%t", linguisticControl), func(t *testing.T) {
			ctx := testwait.Context(t)
			database := newIntervalLockDatabase(t)
			var icu bool
			if err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_collation where collprovider = 'i')`).Scan(&icu); err != nil {
				t.Fatal(err)
			}
			if !icu {
				t.Skip("the generated-cascade collation witness requires PostgreSQL built with ICU")
			}
			if _, err := database.Pool.Exec(ctx, `create collation node_order_icu (provider = icu, locale = 'en-US-u-ka-shifted')`); err != nil {
				t.Fatal(err)
			}
			const sourceID = "00112233-4455-6677-8899-aabbccddeeff"
			owner := lockOrderNode("message", sourceID)
			lower := intervalBlockNode("message_block", owner, "ci-fixes")
			upper := intervalBlockNode("message_block", owner, "cicd")
			var byteOrder, linguisticOrder bool
			if err := database.Pool.QueryRow(ctx, `
				select $1::text collate "C" < $2::text collate "C",
				       $2::text collate node_order_icu < $1::text collate node_order_icu`,
				lower.ID, upper.ID).Scan(&byteOrder, &linguisticOrder); err != nil {
				t.Fatal(err)
			}
			if !byteOrder || !linguisticOrder {
				t.Fatalf("cascade witness C order = %t, reversed ICU order = %t, want both true", byteOrder, linguisticOrder)
			}
			writeInOneTransaction(t, ctx, database.Pool, []Node{lower, upper}, nil, "the generated cascade's item blocks")
			if linguisticControl {
				var definition string
				if err := database.Pool.QueryRow(ctx, `select pg_get_functiondef(
					'public.dispatch_rule_project_repair(text,jsonb,text)'::regprocedure)`).Scan(&definition); err != nil {
					t.Fatal(err)
				}
				control := strings.Replace(definition, `format('l.%I collate "C"', k)`,
					`format('l.%I collate node_order_icu', k)`, 1)
				if control == definition {
					t.Fatal("the linguistic control did not change the generated graph-node comparator")
				}
				if _, err := database.Pool.Exec(ctx, control); err != nil {
					t.Fatal(err)
				}
			}
			for _, operation := range []string{"change", "delete", "truncate", "block_second"} {
				t.Run(operation, func(t *testing.T) {
					first, releaseFirst := beginHolder(t, ctx, database)
					second, releaseSecond := beginHolder(t, ctx, database)
					firstNode, secondNode := lower, upper
					if linguisticControl {
						firstNode, secondNode = upper, lower
					}
					lockNodeRow(t, ctx, first, firstNode)
					lockNodeRow(t, ctx, second, secondNode)
					tx, err := database.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					pid := tx.Conn().PgConn().PID()
					done := make(chan error, 1)
					go func() {
						defer tx.Rollback(context.Background())
						_, err := tx.Exec(ctx, `select public.dispatch_rule_project_repair(
							'messages', jsonb_build_object('id', $1::text), $2::text)`, sourceID, operation)
						if err == nil {
							err = tx.Commit(ctx)
						}
						done <- err
					}()
					requireIntervalQueued(t, first, pid, done, operation+" at its first generated key")
					releaseFirst()
					requireIntervalQueued(t, second, pid, done, operation+" at its second generated key")
					releaseSecond()
					requireCommitted(t, done, operation+" copy cascade")
				})
			}
		})
	}
}

func TestUnconsumedConflictingNodeArmsDrainTheFinalInterval(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{"WriteArms", "WriteArmsUncaused"} {
		for _, query := range []string{"select 1", "select 1 limit 0", "select count(*) from graph_nodes_written"} {
			for _, existing := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/existing=%t", writer, query, existing), func(t *testing.T) {
					ctx := context.Background()
					database := newIntervalLockDatabase(t)
					owner := lockOrderNode("comment", "interval-conflict")
					tail := intervalBlockNode("message_block", owner, "tail")
					seeded := []Node{tail}
					if existing {
						seeded = append(seeded, owner)
					}
					writeInOneTransaction(t, ctx, database.Pool, seeded, nil, "the final dependent and optional conflicting node")
					request := storetest.Request(t, database)
					holder, release := beginHolder(t, ctx, database)
					lockNodeRow(t, ctx, holder, tail)
					pid, done := startIntervalNodeWrite(t, intervalLockViewer(ctx), request, writer, []Node{owner}, query)
					requireIntervalQueued(t, holder, pid, done, writer+" at its final tail")
					release()
					requireCommitted(t, done, writer)
					var source int64
					if err := database.Pool.QueryRow(ctx, `select source_event from graph_nodes where kind = $1 and id = $2`, owner.Kind, owner.ID).Scan(&source); err != nil {
						t.Fatal(err)
					}
					if source != NoEvent {
						t.Errorf("node's cause = %d, want %d", source, NoEvent)
					}
				})
			}
		}
	}
}

func newIntervalLockDatabase(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into people (email, member_kind) values ('alice', 'full');
		insert into projects (key, name, default_assignee) values ('GRAPH', 'Interval locks', 'alice')
	`); err != nil {
		t.Fatal(err)
	}
	return database
}

func intervalLockViewer(ctx context.Context) context.Context {
	return store.WithViewer(ctx, model.Viewer{
		Person: "alice", Open: true, AnyPrivate: true, Sees: []string{lockOrderProj},
		Credential: model.CallerCredentialOf(model.BrowserActor("alice")),
	})
}

func intervalBlockNode(kind string, owner Node, suffix string) Node {
	node := lockOrderNode(kind, owner.Kind+"/"+owner.ID+"#"+suffix)
	node.Supertag, node.Project = "block", ""
	return node
}

func requireIntervalNodesHidden(t *testing.T, ctx context.Context, request *store.Store, nodes []Node) {
	t.Helper()
	for _, node := range nodes {
		var count int
		if err := request.Pool.QueryRow(ctx, `select count(*) from graph_nodes where kind = $1 and id = $2`, node.Kind, node.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("dependent %s/%s has %d visible rows before its owner is inserted, want zero", node.Kind, node.ID, count)
		}
	}
}

func startIntervalNodeWrite(t *testing.T, ctx context.Context, database *store.Store, writer string, nodes []Node, final string) (uint32, chan error) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pid := tx.Conn().PgConn().PID()
	done := make(chan error, 1)
	go func() {
		defer tx.Rollback(context.Background())
		var err error
		switch writer {
		case "queueNodes":
			err = Write(ctx, tx, nodes, nil)
		case "WriteArms", "WriteArmsUncaused", "WriteArms ICU control":
			var arms string
			var args []any
			var held Uncaused
			if writer != "WriteArmsUncaused" {
				arms, args, err = WriteArms(1, nodes, nil, nil)
			} else {
				arms, args, held, err = WriteArmsUncaused(1, nodes, nil, nil)
			}
			if writer == "WriteArms ICU control" {
				arms = strings.ReplaceAll(arms, `window ordered as (order by kind collate "C", id collate "C")`,
					`window ordered as (order by kind collate node_order_icu, id collate node_order_icu)`)
			}
			if final == "" {
				final = "select 1"
			}
			if err == nil {
				_, err = tx.Exec(ctx, "with "+arms+"\n"+final, args...)
			}
			if err == nil && writer == "WriteArmsUncaused" {
				err = Caused(ctx, tx, held, NoEvent)
			}
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
		done <- err
	}()
	return pid, done
}

func requireIntervalQueued(t *testing.T, holder pgx.Tx, pid uint32, done chan error, what string) {
	t.Helper()
	if answer, answered := storetest.WaitForQueuedBehind(t, holder, pid, done); answered {
		t.Fatalf("%s finished without waiting: %v%s", what, answer, deadlockNote(answer))
	}
}

func requireIntervalNodeLock(t *testing.T, ctx context.Context, probe pgx.Tx, node Node, mode string, locked bool) {
	t.Helper()
	if _, err := probe.Exec(ctx, `savepoint interval_probe`); err != nil {
		t.Fatal(err)
	}
	var id string
	err := probe.QueryRow(ctx, `select id from graph_nodes where kind = $1 and id = $2 for `+mode+` nowait`, node.Kind, node.ID).Scan(&id)
	var refusal *pgconn.PgError
	blocked := errors.As(err, &refusal) && refusal.Code == "55P03"
	if _, rollbackErr := probe.Exec(ctx, `rollback to savepoint interval_probe; release savepoint interval_probe`); rollbackErr != nil {
		t.Fatal(rollbackErr)
	}
	if err != nil && !blocked {
		t.Fatalf("probe %s/%s FOR %s: %v", node.Kind, node.ID, mode, err)
	}
	if blocked != locked {
		t.Errorf("%s/%s blocks FOR %s = %t, want %t", node.Kind, node.ID, mode, blocked, locked)
	}
}
