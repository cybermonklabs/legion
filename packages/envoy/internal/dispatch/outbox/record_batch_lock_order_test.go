package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestRecordBatchTakesAPrefixOfTheStoreLockOrder is the outbox half of the check
// c-lock-order: recordBatch is a store write path that takes fewer steps than the store's lock
// order lists, a subset of the steps, in the order. The order's invariants are the ones written on
// api/inbox_read.go's markInboxReadThreads: the owner row first, a node's row before the projection
// row naming it, the event before the tuples it causes, and several node rows in ascending
// (kind, id). A writer may skip a step it does not take, and keeps the order of those it does. The
// record runs on a pooled connection with no transaction of its own, so it takes no owner row,
// the order's first step, which makes what it takes no prefix of the order; and it writes no
// projection row and appends no event, so it takes no project row either. What it takes is the
// node rows and then the tuple append, and it passes. graphstore's
// TestEveryStoreWriteTakesOneLockOrder cannot run this path, since outbox imports graphstore.
//
// The run drives one batch through the publisher's own scan: a message routed to a role whose
// holder the claim store names, so the record writes the role's node and its page's and appends
// the role's claims (deliveredGraph). Before the scan it holds, each in a transaction of its own:
// the issue's row and its project's row `for update`, which conflicts with every lock any writer
// takes on them; the page's node and the role's node, each written by the store's own writer and
// not committed, which is what the record's node upsert waits for; and the held_by tuple the
// record appends, written under the same event and not committed, which is what its repeat key
// waits for. Then it lets go of each hold the record queues behind, one at a time, and reads the
// order the record queued in. It has to be the page, the role and then the tuple: the page sorts
// below the role while deliveredGraph lists the role first, so input order and ascending order
// disagree, and the tuple append comes after the node rows. The record runs as one statement, so
// the order of its steps is the order Postgres runs the arms graphstore.WriteArms splices in.
// The owner and the project are never among them: they are still held when the scan returns with
// the batch recorded, so the record took no owner row and still passed.
func TestRecordBatchTakesAPrefixOfTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	const (
		key  = "T-1"
		role = "lock-order-role"
		// The session the claim store names is the one recordingPublisher takes a role
		// forward to, so the forward is acknowledged and the event is published.
		holder = roleHolder
	)
	database := storetest.Open(t)
	ctx := context.Background()
	broker := events.NewBroker()
	route := "role:" + role
	seedIssue(t, database, key, &route)
	claim := liveClaim(holder)
	deps := Deps{Store: database, Publisher: &recordingPublisher{}, Broker: broker,
		RoleClaims: claim, Sessions: claim}
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "0f9c2d2b-6a16-4b2f-9b2a-7c5a1a6d4f20", IssueKey: new(key), Body: "for the role"},
	})
	outbox := holding(t, deps)

	at := fixtureTime
	page := graphstore.PageNode(graphstore.RolePageID(role), graphWriter, at, event.ID)
	roleNode := graphstore.RoleNode(role, graphWriter, at, event.ID)
	if page.Kind >= roleNode.Kind {
		t.Fatalf("the page node %s/%s does not sort below the role node %s/%s; the test needs the batch's input order and ascending order to disagree",
			page.Kind, page.ID, roleNode.Kind, roleNode.ID)
	}
	heldBy := graphstore.Tuple{
		FromKind: graphstore.KindRole, FromID: role, Kind: graphstore.TupleHeldBy,
		ToKind: graphstore.KindSession, ToID: holder,
		At: at, Who: graphWriter, SourceEvent: event.ID, Asserted: true,
	}

	owner := beginRecordHold(t, ctx, database, "the issue's and its project's rows")
	for _, statement := range []string{
		`select 1 from issues where key = $1 for update`,
		`select 1 from projects where key = (select project_key from issues where key = $1) for update`,
	} {
		if _, err := owner.tx.Exec(ctx, statement, key); err != nil {
			t.Fatalf("hold the owner rows of %s: %v", key, err)
		}
	}
	lower := beginRecordHold(t, ctx, database, "the page's node row")
	if err := graphstore.Write(ctx, lower.tx, []graphstore.Node{page}, nil); err != nil {
		t.Fatalf("write the page's node in a transaction left open: %v", err)
	}
	upper := beginRecordHold(t, ctx, database, "the role's node row")
	if err := graphstore.Write(ctx, upper.tx, []graphstore.Node{roleNode}, nil); err != nil {
		t.Fatalf("write the role's node in a transaction left open: %v", err)
	}
	tuple := beginRecordHold(t, ctx, database, "the held_by tuple")
	if err := graphstore.Write(ctx, tuple.tx, nil, []graphstore.Tuple{heldBy}); err != nil {
		t.Fatalf("append the held_by tuple in a transaction left open: %v", err)
	}

	scanned := make(chan scanEnd, 1)
	go func() { scanned <- outbox.scan(ctx, unfenced{}) }()
	queued, end := followTheRecord(t, ctx, database, []*recordHold{owner, lower, upper, tuple}, scanned)
	names := make([]string, len(queued))
	for index, hold := range queued {
		names[index] = hold.name
	}
	t.Logf("the record queued behind, in order: %v", names)

	if slices.Contains(queued, owner) {
		t.Errorf("the record queued behind %s (in order: %v): recordBatch takes no owner row and no project row, since it runs on a pooled connection with no transaction of its own and appends no event, so the steps it takes are a subset of the order's with the owner row left out",
			owner.name, names)
	}
	pageAt, roleAt, tupleAt := slices.Index(queued, lower), slices.Index(queued, upper), slices.Index(queued, tuple)
	if pageAt < 0 || roleAt < 0 || pageAt > roleAt {
		t.Errorf("the record queued behind %v, want %s before %s: a write over several nodes takes their rows in ascending (kind, id), whatever order its caller lists them in",
			names, lower.name, upper.name)
	}
	if tupleAt < 0 {
		t.Errorf("the record queued behind %v and never behind %s: the tuple append is a step the record takes", names, tuple.name)
	} else if tupleAt < pageAt || tupleAt < roleAt {
		t.Errorf("the record queued behind %v, want %s after both node rows: the tuple append comes after the node rows in the store's lock order, and a record that appends first holds a tuple's repeat key while it waits for a node another writer holds",
			names, tuple.name)
	}
	if end.failed || end.fenced || end.natsLost {
		t.Fatalf("the scan ended %+v, want the batch recorded", end)
	}
	var published bool
	if err := database.Pool.QueryRow(ctx,
		`select published_at is not null from events where id = $1`, event.ID).Scan(&published); err != nil {
		t.Fatalf("read event %d: %v", event.ID, err)
	}
	if !published {
		t.Fatalf("event %d is not published after the scan, so the record the test followed is not one that committed", event.ID)
	}
	requireTuple(t, database, graphstore.KindRole, role, graphstore.TupleHeldBy, graphstore.KindSession, holder, true)
	// The owner hold is let go only here, after the batch committed: the record took a subset of
	// the order's steps, in the order, with no owner row among them, and passed.
	t.Logf("the batch was recorded while %s were still held: recordBatch took %q, a subset of the store's lock order with no owner row, in the order", owner.name, names)
	owner.release()
	storetest.RequireNoMarkedCause(t, database, "recordBatch")
}

func TestRecordBatchConsumesTheOrderedEventPrelockBeforeUpdating(t *testing.T) {
	t.Parallel()
	for _, writing := range []bool{true, false} {
		t.Run(fmt.Sprintf("writing=%t", writing), func(t *testing.T) {
			ctx := testwait.Context(t)
			var database *store.Store
			if writing {
				database = storetest.Open(t)
			} else {
				database = storetest.OpenCopiesOff(t)
			}
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", nil)
			var ids []int64
			for range 3 {
				event := appendEvent(t, database, broker, model.Event{
					IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
					Payload: model.Message{IssueKey: new("T-1"), Body: "record lock order"},
				})
				ids = append(ids, event.ID)
			}
			outbox := holding(t, Deps{Store: database, Publisher: &recordingPublisher{}})
			if _, err := database.Pool.Exec(ctx, `
				create function record_event_barrier() returns trigger language plpgsql as $$
				begin
					perform pg_advisory_xact_lock(7591091, new.id::integer);
					perform pg_advisory_xact_lock(7591091, 0);
					return new;
				end $$;
				create trigger record_event_barrier before update of published_destinations on events
				for each row execute function record_event_barrier()
			`); err != nil {
				t.Fatal(err)
			}
			barrier := beginRecordHold(t, ctx, database, "the first event update")
			defer barrier.release()
			if _, err := barrier.tx.Exec(ctx, `select pg_advisory_xact_lock(7591091, 0)`); err != nil {
				t.Fatal(err)
			}
			requireLock := func(id int64, blocked bool) {
				t.Helper()
				probe := beginRecordHold(t, ctx, database, fmt.Sprintf("probe event %d", id))
				_, err := probe.tx.Exec(ctx, `select from events where id = $1 for no key update nowait`, id)
				probe.release()
				var refused *pgconn.PgError
				if err != nil && (!errors.As(err, &refused) || refused.Code != "55P03") {
					t.Fatal(err)
				}
				if got := err != nil; got != blocked {
					t.Fatalf("event %d locked=%t, want %t", id, got, blocked)
				}
			}
			var lower *recordHold
			if writing {
				lower = beginRecordHold(t, ctx, database, "the lowest event key")
				defer lower.release()
				if _, err := lower.tx.Exec(ctx, `select from events where id = $1 for no key update`, ids[0]); err != nil {
					t.Fatal(err)
				}
			}
			backend := backendMatching("as o(id, state, attempts, delay, until, failure, owed_known, owed_seq)")
			deps := outbox.deps
			deps.Store = tracedStore(t, database, backendPIDTrace{backend})
			finished := make(chan error, 1)
			go func() {
				held, err := recordBatch(ctx, deps, []outcome{
					{id: ids[1], state: published},
					{id: ids[0], state: published},
				}, outbox.instance, graphWrite{})
				if err == nil && !held {
					err = fmt.Errorf("the record lost its publisher hold")
				}
				finished <- err
			}()
			waitBehind := func(hold *recordHold) {
				t.Helper()
				testwait.Until(t, hold.name, func() (string, bool) {
					select {
					case err := <-finished:
						t.Fatalf("record returned before waiting behind %s: %v", hold.name, err)
					default:
					}
					pid := backend.pid.Load()
					if pid == 0 {
						return "record has not started", false
					}
					queued, err := storetest.QueuedBehind(ctx, hold.tx, pid)
					if err != nil {
						t.Fatal(err)
					}
					return fmt.Sprintf("record backend %d queued=%t", pid, queued), queued
				})
			}
			if lower != nil {
				waitBehind(lower)
				requireLock(ids[1], false)
				lower.release()
			}
			waitBehind(barrier)
			var updating int64
			if err := database.Pool.QueryRow(ctx, `
				select objid::bigint from pg_locks
				where pid = $1 and locktype = 'advisory' and classid = 7591091 and objid <> 0 and granted
			`, backend.pid.Load()).Scan(&updating); err != nil {
				t.Fatal(err)
			}
			for _, id := range ids {
				requireLock(id, id == updating || (writing && id != ids[2]))
			}
			if !writing {
				var gateLocks int
				if err := database.Pool.QueryRow(ctx, `
					select count(*) from pg_locks
					where pid = $1 and locktype = 'advisory' and classid = $2
				`, backend.pid.Load(), store.RuleProjectGateNamespace).Scan(&gateLocks); err != nil {
					t.Fatal(err)
				}
				if gateLocks != 0 {
					t.Fatalf("writing is off, but the record took %d copy-gate locks", gateLocks)
				}
			}
			barrier.release()
			if err := testwait.Receive(t, "the record to commit", finished); err != nil {
				t.Fatal(err)
			}
			for index, id := range ids {
				if got := publishedAt(t, database, id) != nil; got != (index < 2) {
					t.Fatalf("event %d published=%t, want %t", id, got, index < 2)
				}
			}
		})
	}
}

// recordHold is one transaction the lock-order test holds rows in, named as a failure names it.
type recordHold struct {
	name     string
	tx       pgx.Tx
	released bool
}

// beginRecordHold opens a transaction to hold rows in. Its release is registered as a cleanup
// too, so a failed assertion never leaves the scan queued on a lock nothing will drop.
func beginRecordHold(t *testing.T, ctx context.Context, database *store.Store, name string) *recordHold {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction holding %s: %v", name, err)
	}
	hold := &recordHold{name: name, tx: tx}
	t.Cleanup(hold.release)
	return hold
}

func (h *recordHold) release() {
	if h.released {
		return
	}
	h.released = true
	_ = h.tx.Rollback(context.Background())
}

// pg_stat_activity can truncate the statement before its UPDATE; the outcome's columns
// distinguish this record from the fallback record while still fitting in that prefix.
const recordStatement = "%with hold as%as o(id, state, attempts, delay, until, failure, owed_known, owed_seq)%"

// followTheRecord lets go of each hold the record's backend queues behind, one at a time, until
// the scan returns, and answers the holds in the order the record queued behind them and how the
// scan ended. A statement waits on one lock at a time, so a record queued behind two holds at
// once is a failure of the test's own reading, and a record that queues behind none and does not
// return is waiting on something the test does not hold.
func followTheRecord(t *testing.T, ctx context.Context, database *store.Store, holds []*recordHold, scanned <-chan scanEnd) ([]*recordHold, scanEnd) {
	t.Helper()
	var queued []*recordHold
	var end scanEnd
	testwait.Until(t, "the scan to return as the record queues behind each hold in turn", func() (string, bool) {
		select {
		case end = <-scanned:
			return "", true
		default:
		}
		behind := holdsTheRecordWaitsOn(t, ctx, database, holds)
		switch len(behind) {
		case 0:
		case 1:
			queued = append(queued, behind[0])
			behind[0].release()
		default:
			t.Fatalf("the record queued behind %d holds at once, which one statement cannot do", len(behind))
		}
		return fmt.Sprintf("the record queued behind %d of %d holds; %d at the last read", len(queued), len(holds), len(behind)), false
	})
	return queued, end
}

// holdsTheRecordWaitsOn is every hold still held that the record's backend is queued behind. It
// reads pg_stat_activity through the pool, a fresh view on each read.
func holdsTheRecordWaitsOn(t *testing.T, ctx context.Context, database *store.Store, holds []*recordHold) []*recordHold {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select pid from pg_stat_activity
		where datname = current_database() and pid <> pg_backend_pid() and query like $1
	`, recordStatement)
	if err != nil {
		t.Fatalf("find the record's backend: %v", err)
	}
	pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		t.Fatalf("find the record's backend: %v", err)
	}
	var behind []*recordHold
	for _, pid := range pids {
		for _, hold := range holds {
			if hold.released {
				continue
			}
			queued, err := storetest.QueuedBehind(ctx, hold.tx, pid)
			if err != nil {
				t.Fatalf("read what the record waits on: %v", err)
			}
			if queued {
				behind = append(behind, hold)
			}
		}
	}
	return behind
}
