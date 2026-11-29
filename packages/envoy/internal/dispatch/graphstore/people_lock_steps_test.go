package graphstore

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// peopleLockAt is the time every write of the people lock steps test is made at.
var peopleLockAt = time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)

// TestAuthoredAndReachedTakeTheStoreLockOrder holds the two writers of the people and agents
// Dispatch records, QueueAuthored and QueueReached, to their steps of the lock order written on
// api/inbox_read.go's markInboxReadThreads, against a real Postgres. Each queues one statement of
// WriteArms, run here as a batch of its own (store.RunWrite) inside its caller's transaction, and
// its steps are the ones that statement takes: the author's or the session's node row, then the
// tuples. The owner row and the event come before either in the caller's transaction, and are
// proven where the caller is.
//
// One statement takes a lock on every table it writes when it starts, so where it is stopped is
// read from which holder it queues behind rather than from the tables it has locked. A new
// author's node and the tuple QueueAuthored appends about them are each held as a row another
// transaction inserted and has not committed, and QueueAuthored's statement must queue behind the
// node first and only then behind the tuple: once for its relation arm (authored_by) and once for
// its value arm (recorded_as), since each arm is ordered after the node arm on its own. An author
// the store already holds has no node row QueueAuthored locks, since the node arm upserts `do
// nothing`.
//
// QueueReached writes the session's node alone, with the settle's receipt as its cause in hand,
// and states that node's two base attributes under the receipt in the same statement, after the
// node (WriteArms). Its node is held the same way and the settle must queue behind it, and only
// then behind a held copy of one of those attributes under the same receipt, which the value
// repeat key covers. A session the store already holds has no row QueueReached locks and no
// attribute the settle restates.
func TestAuthoredAndReachedTakeTheStoreLockOrder(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)

	for index, arm := range []struct {
		name  string
		actor model.Actor
		// held is the tuple of this arm that QueueAuthored appends, given the author's login and
		// the thing's id.
		held func(login, thing string, actor model.Actor, event int64) Tuple
	}{
		{
			name:  "its authored_by tuple",
			actor: model.Actor{Kind: "user", ID: "authored-relation"},
			held: func(login, thing string, actor model.Actor, event int64) Tuple {
				return Tuple{
					FromKind: "comment", FromID: thing, Kind: TupleAuthoredBy, ToKind: KindPerson, ToID: login,
					At: peopleLockAt, Who: actor, SourceEvent: event, Asserted: true,
				}
			},
		},
		{
			// A login stored in a spelling that is not its canonical one is recorded as that
			// spelling, a value, so this author's write takes the value arm too.
			name:  "its recorded_as value",
			actor: model.Actor{Kind: "user", ID: "Authored-Value"},
			held: func(login, _ string, actor model.Actor, event int64) Tuple {
				return Tuple{
					FromKind: KindPerson, FromID: login, Kind: TupleRecordedAs, ToKind: KindValue, ToID: actor.ID,
					At: peopleLockAt, Who: actor, SourceEvent: event, Asserted: true,
				}
			},
		},
	} {
		t.Run("QueueAuthored writes a new author's node before "+arm.name, func(t *testing.T) {
			event := int64(9400001 + index)
			thing := "GRAPH-1/authored-" + arm.actor.ID
			login := model.CanonicalLogin(arm.actor.ID)
			node := PersonNode(login, arm.actor, peopleLockAt, event)
			tuple := arm.held(login, thing, arm.actor, event)

			nodeHolder, releaseNode := beginHolder(t, ctx, database)
			insertNodeRow(t, ctx, nodeHolder, node)
			tupleHolder, releaseTuple := beginHolder(t, ctx, database)
			insertTupleRow(t, ctx, tupleHolder, tuple)

			conn, _, done := startPeopleWrite(t, ctx, database, func(ctx context.Context, tx pgx.Tx) error {
				return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
					return QueueAuthored(b, "comment", thing, arm.actor, peopleLockAt, event)
				})
			})
			behindNode, behindTuple := waitForTheHolderItWaitsOn(t, ctx, nodeHolder, tupleHolder, conn, done, "QueueAuthored")
			if behindTuple || !behindNode {
				t.Errorf("QueueAuthored waits on the transaction holding %s (%v) rather than on the one holding its author's node %s/%s (%v): it appended a tuple before it wrote the node the tuple is about",
					arm.name, behindTuple, node.Kind, node.ID, behindNode)
			}
			releaseNode()
			requireQueued(t, tupleHolder, conn, done, "QueueAuthored past its author's node")
			releaseTuple()
			requireCommitted(t, done, "QueueAuthored")

			requirePeopleRows(t, database, node, 1, tuple, 1)
		})
	}

	t.Run("QueueAuthored takes no row of an author the store already holds", func(t *testing.T) {
		actor := model.Actor{Kind: "user", ID: "authored-again"}
		login := model.CanonicalLogin(actor.ID)
		first, second := int64(9400011), int64(9400012)
		runPeopleWrite(t, ctx, database, "the author's first write", func(ctx context.Context, tx pgx.Tx) error {
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				return QueueAuthored(b, "comment", "GRAPH-1/authored-first", actor, peopleLockAt, first)
			})
		})
		node := PersonNode(login, actor, peopleLockAt, second)
		tuple := Tuple{
			FromKind: "comment", FromID: "GRAPH-1/authored-second", Kind: TupleAuthoredBy, ToKind: KindPerson, ToID: login,
			At: peopleLockAt, Who: actor, SourceEvent: second, Asserted: true,
		}

		nodeHolder, releaseNode := beginHolder(t, ctx, database)
		lockNodeRow(t, ctx, nodeHolder, node)
		tupleHolder, releaseTuple := beginHolder(t, ctx, database)
		insertTupleRow(t, ctx, tupleHolder, tuple)

		conn, _, done := startPeopleWrite(t, ctx, database, func(ctx context.Context, tx pgx.Tx) error {
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				return QueueAuthored(b, "comment", "GRAPH-1/authored-second", actor, peopleLockAt, second)
			})
		})
		behindNode, behindTuple := waitForTheHolderItWaitsOn(t, ctx, nodeHolder, tupleHolder, conn, done, "QueueAuthored of a known author")
		if behindNode || !behindTuple {
			t.Errorf("QueueAuthored of an author the store holds waits on the transaction holding the author's row %s/%s (%v) rather than on the one holding its tuple (%v): the node arm upserts `do nothing`, which locks no row that is already there",
				node.Kind, node.ID, behindNode, behindTuple)
		}
		// The node's holder keeps its row until QueueAuthored's write has committed: a write that
		// locked that row would still be waiting for it.
		releaseTuple()
		requireCommitted(t, done, "QueueAuthored of a known author while another transaction holds the author's row")
		releaseNode()

		requirePeopleRows(t, database, node, 1, tuple, 1)
	})

	t.Run("the settle waits at a new session's node", func(t *testing.T) {
		who := model.Actor{Kind: "user", ID: "alice"}
		const receipt = int64(9400101)
		node := SessionNode("reached-new", who, peopleLockAt, receipt)
		holder, release := beginHolder(t, ctx, database)
		insertNodeRow(t, ctx, holder, node)

		conn, pid, done := startPeopleWrite(t, ctx, database, settleWrite(node.ID, who, receipt))
		requireQueued(t, holder, conn, done, "the settle of a new session")
		t.Logf("held at the session's node, the settle waits on: %s", runningStatement(t, ctx, database, pid))
		release()
		requireCommitted(t, done, "the settle of a new session")

		requirePeopleRows(t, database, node, 1, Tuple{
			FromKind: node.Kind, FromID: node.ID, Kind: AttributeVisibility, ToKind: KindValue, ToID: VisibilityProject,
			SourceEvent: receipt, Asserted: true,
		}, 1)
	})

	t.Run("the settle appends its base attributes after the session's node", func(t *testing.T) {
		who := model.Actor{Kind: "user", ID: "alice"}
		const receipt = int64(9400102)
		node := SessionNode("reached-attributes", who, peopleLockAt, receipt)
		visibility := Tuple{
			FromKind: node.Kind, FromID: node.ID, Kind: AttributeVisibility, ToKind: KindValue, ToID: node.Visibility,
			At: peopleLockAt, Who: who, SourceEvent: receipt, Asserted: true,
		}
		nodeHolder, releaseNode := beginHolder(t, ctx, database)
		insertNodeRow(t, ctx, nodeHolder, node)
		tupleHolder, releaseTuple := beginHolder(t, ctx, database)
		insertTupleRow(t, ctx, tupleHolder, visibility)

		conn, _, done := startPeopleWrite(t, ctx, database, settleWrite(node.ID, who, receipt))
		behindNode, behindTuple := waitForTheHolderItWaitsOn(t, ctx, nodeHolder, tupleHolder, conn, done, "the settle")
		if behindTuple || !behindNode {
			t.Errorf("the settle waits on the transaction holding its session's visibility (%v) rather than on the one holding its node %s/%s (%v): it appended a base attribute before it wrote the node the attribute is about",
				behindTuple, node.Kind, node.ID, behindNode)
		}
		releaseNode()
		requireQueued(t, tupleHolder, conn, done, "the settle past its session's node")
		releaseTuple()
		requireCommitted(t, done, "the settle")

		requirePeopleRows(t, database, node, 1, visibility, 1)
	})

	t.Run("the settle takes no row of a session the store already holds", func(t *testing.T) {
		who := model.Actor{Kind: "user", ID: "alice"}
		const first, second = int64(9400103), int64(9400104)
		node := SessionNode("reached-again", who, peopleLockAt, first)
		runPeopleWrite(t, ctx, database, "the session's first settle", settleWrite(node.ID, who, first))
		holder, release := beginHolder(t, ctx, database)
		lockNodeRow(t, ctx, holder, node)

		_, pid, done := startPeopleWrite(t, ctx, database, settleWrite(node.ID, who, second))
		requireUnblockedBy(t, ctx, database, holder, pid, done, "the settle of a known session while another transaction holds its row",
			"the node arm upserts `do nothing`, which locks no row that is already there, and a settle that made no node states no base attribute")
		release()

		// The second attempt reaching the session appends nothing: the node was already there,
		// and its base attributes are the first settle's to state.
		requirePeopleRows(t, database, node, 1, Tuple{
			FromKind: node.Kind, FromID: node.ID, Kind: AttributeVisibility, ToKind: KindValue, ToID: VisibilityProject,
			SourceEvent: first, Asserted: true,
		}, 1)
		requirePeopleRows(t, database, node, 1, Tuple{
			FromKind: node.Kind, FromID: node.ID, Kind: AttributeVisibility, ToKind: KindValue, ToID: VisibilityProject,
			SourceEvent: second, Asserted: true,
		}, 0)
	})
	storetest.RequireNoMarkedCause(t, database, "QueueAuthored, QueueReached and the settles that caused them")
}

// settleWrite is the settle of a delivery attempt with its receipt appended before the session's
// node: the session the attempt reached recorded in the settling transaction under that receipt,
// its cause in hand (QueueReached), as the settle states it right after the receipt in one batch.
func settleWrite(session string, who model.Actor, receipt int64) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			return QueueReached(b, model.DeliveryStateSent, session, who, peopleLockAt, receipt)
		})
	}
}

// startPeopleWrite runs write in a transaction of its own on a connection of its own, so the test
// knows the backend it has to watch, and answers that connection, its backend and the channel the
// write's result arrives on. The backend is read before the write starts, because a write that
// does not wait hands its connection back to the pool before the test could read it there.
func startPeopleWrite(t *testing.T, ctx context.Context, database *store.Store, write func(context.Context, pgx.Tx) error) (*pgxpool.Conn, uint32, chan error) {
	t.Helper()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the write: %v", err)
	}
	pid := conn.Conn().PgConn().PID()
	done := make(chan error, 1)
	go func() {
		defer conn.Release()
		done <- func() error {
			tx, err := conn.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if err := write(ctx, tx); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}()
	}()
	return conn, pid, done
}

// runPeopleWrite runs write in a transaction of its own and commits it, with nothing holding any
// row it takes: the write a later step finds already there.
func runPeopleWrite(t *testing.T, ctx context.Context, database *store.Store, what string, write func(context.Context, pgx.Tx) error) {
	t.Helper()
	_, _, done := startPeopleWrite(t, ctx, database, write)
	requireCommitted(t, done, what)
}

// requireUnblockedBy holds the write on backend pid to committing while holder holds rows,
// without ever queueing behind it. It reads where the write's backend is until the write answers
// or queues behind the holder (testwait.Until): a write that queues fails at once, with the
// statement it waits at and why it may not, and a write that does neither fails at the shared
// wait's give-up, which names the locks its backend waited for at the last read.
func requireUnblockedBy(t *testing.T, ctx context.Context, database *store.Store, holder pgx.Tx, pid uint32, done chan error, what, why string) {
	t.Helper()
	var answer error
	queued := false
	testwait.Until(t, what+" to commit without queueing behind the holder", func() (string, bool) {
		select {
		case answer = <-done:
			return "answered", true
		default:
		}
		var err error
		if queued, err = storetest.QueuedBehind(ctx, holder, pid); err != nil {
			t.Fatalf("inspect the locks %s waits on: %v", what, err)
		}
		if queued {
			return "queued behind the holder", true
		}
		return fmt.Sprintf("not queued behind the holder and not answered; backend %d waits for: %s", pid, locksAwaited(t, ctx, holder, pid)), false
	})
	if queued {
		t.Fatalf("%s queued behind the holder, waiting on %q: %s", what, runningStatement(t, ctx, database, pid), why)
	}
	if answer != nil {
		t.Fatalf("%s: %v%s", what, answer, deadlockNote(answer))
	}
}

// requirePeopleRows holds a write to what it left: nodes rows of node's key, and tuples rows
// carrying tuple's from end, kind, far end and cause.
func requirePeopleRows(t *testing.T, database *store.Store, node Node, nodes int, tuple Tuple, tuples int) {
	t.Helper()
	var gotNodes, gotTuples int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from graph_nodes where kind = $1 and id = $2),
		       (select count(*) from graph_tuples
		        where from_kind = $3 and from_id = $4 and kind = $5 and to_kind = $6 and to_id = $7 and source_event = $8)`,
		node.Kind, node.ID, tuple.FromKind, tuple.FromID, tuple.Kind, tuple.ToKind, tuple.ToID, tuple.SourceEvent,
	).Scan(&gotNodes, &gotTuples); err != nil {
		t.Fatalf("read back what the write left: %v", err)
	}
	if gotNodes != nodes || gotTuples != tuples {
		t.Errorf("the write left %d rows of node %s/%s and %d of its %s tuple to %s/%s under event %d, want %d and %d",
			gotNodes, node.Kind, node.ID, gotTuples, tuple.Kind, tuple.ToKind, tuple.ToID, tuple.SourceEvent, nodes, tuples)
	}
}
