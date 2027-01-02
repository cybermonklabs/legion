package outbox

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRecordBatchTakesAPrefixOfTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	const (
		key    = "T-1"
		role   = "lock-order-role"
		named  = "a-lock-order-role"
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
		Payload: model.MessageEventPayload{Message: model.Message{ID: "0f9c2d2b-6a16-4b2f-9b2a-7c5a1a6d4f20", IssueKey: new(key), Body: "for the role"}},
	})
	target := "role:" + named
	appendEvent(t, database, broker, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{
			ID: "0f9c2d2b-6a16-4b2f-9b2a-7c5a1a6d4f21", IssueKey: new(key), Body: "for the other role alone", Target: &target,
		}},
	})
	outbox := holding(t, deps)

	at := fixtureTime
	heldBy := graphstore.Tuple{
		FromKind: graphstore.KindRole, FromID: role, Kind: graphstore.LinkHeldBy,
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
	lower := beginRecordHold(t, ctx, database, "the node row of the role that only an event names")
	if err := graphstore.Write(ctx, lower.tx, []graphstore.Node{graphstore.RoleNode(named, graphWriter, at, event.ID)}, nil); err != nil {
		t.Fatalf("write the named role's node in a transaction left open: %v", err)
	}
	upper := beginRecordHold(t, ctx, database, "the node row of the role that the batch routes to")
	if err := graphstore.Write(ctx, upper.tx, []graphstore.Node{graphstore.RoleNode(role, graphWriter, at, event.ID)}, nil); err != nil {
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
	namedAt, roleAt, tupleAt := slices.Index(queued, lower), slices.Index(queued, upper), slices.Index(queued, tuple)
	if namedAt < 0 || roleAt < 0 || namedAt > roleAt {
		t.Errorf("the record queued behind %v, want %s before %s: a write over several nodes takes their rows in ascending (kind, id), whatever order its caller lists them in",
			names, lower.name, upper.name)
	}
	if tupleAt < 0 {
		t.Errorf("the record queued behind %v and never behind %s: the tuple append is a step the record takes", names, tuple.name)
	} else if tupleAt < namedAt || tupleAt < roleAt {
		t.Errorf("the record queued behind %v, want %s after both node rows: the tuple append comes after the node rows in the store's lock order, and a record that appends first holds a tuple's repeat key while it waits for a node another writer holds",
			names, tuple.name)
	}
	if end.failed || end.fenced || end.natsLost {
		t.Fatalf("the scan ended %+v, want the batch recorded", end)
	}
	var published bool
	if err := database.Pool.QueryRow(ctx,
		`select published_at is not null from event_delivery where id = $1`, event.ID).Scan(&published); err != nil {
		t.Fatalf("read event %d: %v", event.ID, err)
	}
	if !published {
		t.Fatalf("event %d is not published after the scan, so the record the test followed is not one that committed", event.ID)
	}
	requireTuple(t, database, graphstore.KindRole, role, graphstore.TupleHeldBy, graphstore.KindSession, holder, true)
	t.Logf("the batch was recorded while %s were still held: recordBatch took %q, a subset of the store's lock order with no owner row, in the order", owner.name, names)
	owner.release()
	storetest.RequireNoMarkedCause(t, database, "recordBatch")
}

type recordHold struct {
	name     string
	tx       pgx.Tx
	released bool
}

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

const recordStatement = "%with event_record_hold as (%"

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
