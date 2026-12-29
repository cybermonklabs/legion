package outbox

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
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
	t.Logf("the batch was recorded while %s were still held: recordBatch took %q, a subset of the store's lock order with no owner row, in the order", owner.name, names)
	owner.release()
	storetest.RequireNoMarkedCause(t, database, "recordBatch")
}

func TestARecordAndAUseOfASessionItReachedBothEnd(t *testing.T) {
	t.Parallel()
	for _, known := range []bool{false, true} {
		t.Run(fmt.Sprintf("known=%t", known), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			fixture := newSessionRecord(t, ctx)
			hold, args := `select pg_advisory_xact_lock($1, hashtext($2))`, []any{store.SessionLockNamespace, reachedSession}
			if known {
				if _, err := store.RecordSessionUse(ctx, fixture.database.Pool, store.SessionUse{Session: reachedSession, Person: "alice"}); err != nil {
					t.Fatalf("record the session's first use: %v", err)
				}
				hold, args = `select 1 from agent_sessions where id = $1 for update`, args[1:]
			}
			use := beginRecordHold(t, ctx, fixture.database, "the use of the session")
			if _, err := use.tx.Exec(ctx, hold, args...); err != nil {
				t.Fatalf("hold the session: %v", err)
			}
			recorded := fixture.record(ctx)
			storetest.WaitForLockWaiters(t, use.tx, 1)

			_, err := store.RecordSessionUse(ctx, use.tx, store.SessionUse{
				Session: reachedSession, Person: "alice", Project: "TT", Projects: []string{"TT"}, Broker: true,
			})
			if err == nil {
				err = use.tx.Commit(ctx)
			}
			use.release()
			if err != nil {
				t.Errorf("the use that holds the session while the record waits for it: %v", err)
			}
			if err := testwait.Receive(t, "the record to end after the use", recorded); err != nil {
				t.Errorf("the record that waited for the use: %v", err)
			}
			fixture.requirePublished(t, ctx)
		})
	}
}

func TestARecordThatHoldsASessionLetsACommentByItThrough(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	fixture := newSessionRecord(t, ctx)
	event := beginRecordHold(t, ctx, fixture.database, "the comment's event")
	if _, err := event.tx.Exec(ctx, `select 1 from events where id = $1 for update`, fixture.outcomes[0].id); err != nil {
		t.Fatalf("hold the event: %v", err)
	}
	recorded := fixture.record(ctx)
	storetest.WaitForLockWaiters(t, event.tx, 1)
	var free bool
	if err := fixture.database.Pool.QueryRow(ctx, `select pg_try_advisory_xact_lock($1, hashtext($2))`,
		store.SessionLockNamespace, reachedSession).Scan(&free); err != nil {
		t.Fatalf("read whether the record holds the session: %v", err)
	}
	if free {
		t.Errorf("the record waits for the event and does not hold the session it reached: it takes an event before the session")
	}

	author := model.Actor{Kind: "session", ID: reachedSession}
	comment := beginRecordHold(t, ctx, fixture.database, "the comment by the session")
	if _, err := comment.tx.Exec(ctx, `set local lock_timeout = '10s'`); err != nil {
		t.Fatalf("limit the comment's wait: %v", err)
	}
	const id = "0f9c2d2b-6a16-4b2f-9b2a-7c5a1a6d4f21"
	if err := store.RunWrite(ctx, comment.tx, func(batch *store.WriteBatch) error {
		batch.Queue("insert the comment", `
			insert into comments (id, issue_key, author, body) values ($1, 'T-1', jsonb_build_object('kind', 'session', 'id', $2::text), 'an answer')
		`, id, reachedSession)
		if err := fixture.broker.QueueAppend(batch, model.Event{
			IssueKey: new("T-1"), Type: "comment.created", Actor: author,
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: id, IssueKey: new("T-1"), Body: "an answer"}},
		}, func(model.Event) {}); err != nil {
			return err
		}
		return graphstore.QueueAuthored(batch, graphstore.KindComment, id, author, fixtureTime, graphstore.NoEvent)
	}); err != nil {
		t.Fatalf("write a comment by the session on the issue whose event the record waits for: %v", err)
	}
	if err := comment.tx.Commit(ctx); err != nil {
		t.Fatalf("commit the comment: %v", err)
	}
	event.release()
	if err := testwait.Receive(t, "the record to end", recorded); err != nil {
		t.Fatalf("the record that held the session: %v", err)
	}
	fixture.requirePublished(t, ctx)
}

const reachedSession = "019a1c0a-8888-7000-8000-000000000001"

// sessionRecord is a batch of two published events: a comment that reached a session, and a person's mark on the agent of
// the same session.
type sessionRecord struct {
	database *store.Store
	broker   *events.Broker
	outbox   *Outbox
	deps     Deps
	outcomes []outcome
	reached  graphWrite
}

func newSessionRecord(t *testing.T, ctx context.Context) sessionRecord {
	t.Helper()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	deps := Deps{Store: database, Publisher: &recordingPublisher{}, Broker: broker, RoleClaims: unclaimedRoles, Sessions: unclaimedRoles}
	alice := model.Actor{Kind: "user", ID: "alice"}
	comment := seedComment(t, database, "T-1", alice, "for one session", nil)
	created := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: comment, IssueKey: new("T-1"), Body: "for one session"}},
	})
	created.Payload = map[string]any{"id": comment}
	mark := appendEvent(t, database, broker, model.Event{
		Type: "user_agent_state.updated", Actor: alice,
		Payload: model.UserAgentStateEventPayload{Login: "alice", SessionID: reachedSession},
	})
	delivered := outcome{id: created.ID, state: published, reached: []string{contracts.LegacyAgentSubject(reachedSession)}}
	return sessionRecord{
		database: database, broker: broker, outbox: holding(t, deps), deps: deps,
		outcomes: []outcome{delivered, {id: mark.ID, state: published}},
		reached:  deliveredGraph([]*batchEvent{{pendingEvent: pendingEvent{event: created}, outcome: delivered}}, nil, fixtureTime),
	}
}

func (r sessionRecord) record(ctx context.Context) <-chan error {
	recorded := make(chan error, 1)
	go func() {
		_, err := recordBatch(ctx, r.deps, r.outcomes, r.outbox.instance, r.reached)
		recorded <- err
	}()
	return recorded
}

func (r sessionRecord) requirePublished(t *testing.T, ctx context.Context) {
	t.Helper()
	var left int
	if err := r.database.Pool.QueryRow(ctx, `select count(*) from events where published_at is null and id = any($1::bigint[])`,
		[]int64{r.outcomes[0].id, r.outcomes[1].id}).Scan(&left); err != nil {
		t.Fatalf("read the batch's events: %v", err)
	}
	if left != 0 {
		t.Errorf("%d of the batch's 2 events are not published after the record", left)
	}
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
