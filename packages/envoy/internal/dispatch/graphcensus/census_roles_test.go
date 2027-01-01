package graphcensus

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
)

// censusRoleHolder is the session that holds every role the tests' outbox resolves.
const censusRoleHolder = "ses_census_role_holder"

// censusRoles is the role claim store and the session reader of the tests' outbox, standing in
// for Envoy's role and session buckets, which this package has none of: every role is claimed by
// censusRoleHolder, a live session that subscribed itself, so a role route is forwarded to it. It
// judges that session on the windows roles.Buckets judges one on (roles.Windows), at one moment of
// its own, which the windows' Now answers: the holder's record is stamped at that moment too, so
// the liveness the outbox reads and the stamp it judges stand on one clock, the stand-in's. Its
// users take that moment once from the wall clock as they build it (newCensusRoles), and no
// verdict compares it with another clock.
type censusRoles struct{ roleresolution.Windows }

// newCensusRoles is a censusRoles at the moment at: its windows judge its holder's record at that
// moment, and the record is stamped at it.
func newCensusRoles(at time.Time) censusRoles {
	return censusRoles{roleresolution.Windows{Now: func() time.Time { return at }}}
}

func (censusRoles) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	return roleresolution.RoleClaim{HolderSessionID: censusRoleHolder}, nil
}

func (holders censusRoles) Holder(context.Context, string) (roleresolution.SessionEntry, error) {
	return roleresolution.SessionEntry{SelfSubscribed: true, UpdatedAt: holders.Now().UnixMilli()}, nil
}

func (censusRoles) LastSeen(string) int64 { return 0 }

// censusStream is the outbox's NATS client as a stream that acknowledges every send at once, and
// the window of each batch is that same stream: what the tests read is what the outbox records
// once its sends are answered, not the sends.
type censusStream struct{ envoybustest.NoBatches }

func (censusStream) WindowUntil(func() time.Time) envoybustest.Sender { return censusStream{} }

func (censusStream) Connected() bool { return true }

func (censusStream) ConnectionChanged() <-chan struct{} { return nil }

func (censusStream) PublishAsync(contracts.Envelope) <-chan error { return acknowledged() }

func (censusStream) PublishStoredAsync(string, contracts.Envelope, string, *envoybustest.KeptCopyIdentity) <-chan error {
	return acknowledged()
}

func (censusStream) Request(string, contracts.Envelope, envoybustest.RequestOptions) <-chan error {
	return acknowledged()
}

func (censusStream) Probe(time.Duration) error { return nil }

func acknowledged() <-chan error {
	answer := make(chan error, 1)
	answer <- nil
	return answer
}

// addressingWrites writes the rows and events that name people and agents, each as the API's handler
// for it writes them, on a migrated database and this process's event broker. This package cannot run
// the API, so each write names the handler whose rows and event it writes.
type addressingWrites struct {
	database *store.Store
	broker   *events.Broker
}

func newAddressingWrites(t *testing.T) addressingWrites {
	t.Helper()
	writes := addressingWrites{database: storetest.Open(t), broker: events.NewBroker()}
	if _, err := writes.database.Pool.Exec(context.Background(),
		`insert into projects (key, name, default_assignee) values ('CENS', 'Census', 'alice')`); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	return writes
}

// write commits one write as the API's handler for it commits it: the rows rows writes and the
// event it answers, appended under the event's owner lock in the same transaction, and then the
// event handed to this process's broker, as the handler does after its commit (the server's
// publish), which wakes an outbox running on it.
func (w addressingWrites) write(t *testing.T, rows func(ctx context.Context, tx pgx.Tx) (model.Event, error)) model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer tx.Rollback(ctx)
	event, err := rows(ctx, tx)
	if err != nil {
		t.Fatalf("write the rows of a %s: %v", event.Type, err)
	}
	appended, err := w.broker.Append(ctx, tx, event)
	if err != nil {
		t.Fatalf("append the %s event: %v", event.Type, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the %s: %v", event.Type, err)
	}
	w.broker.Publish(appended)
	return appended
}

// createIssue writes an issue as the API's createIssue does: the row, and the issue.created event
// whose payload is the issue it made, routed to no one.
func (w addressingWrites) createIssue(t *testing.T, key string, number int, rank string, by model.Actor) model.Event {
	t.Helper()
	return w.write(t, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		creator, err := json.Marshal(by)
		if err != nil {
			return model.Event{}, err
		}
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'CENS', $2, 'Routed and re-routed', $3, $4)
		`, key, number, creator, rank); err != nil {
			return model.Event{}, err
		}
		return model.Event{
			IssueKey: new(key), Type: "issue.created", Actor: by,
			Payload: model.IssueEventPayload{
				Issue:   model.Issue{Key: key, Title: "Routed and re-routed", Status: "todo"},
				Changed: []string{"title", "status"},
			},
		}, nil
	})
}

// PostgreSQL sends these notifications at commit. They wake the test to read
// the actual outbox result; an acknowledgement from censusStream is too early.
func watchOutboxCommits(t *testing.T, database *store.Store) *pgx.Conn {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `
		create or replace function census_outbox_commit() returns trigger language plpgsql as $$
		begin
			perform pg_notify('census_outbox_commit', '');
			return null;
		end;
		$$;
		create or replace trigger census_outbox_commit after update of published_at on events
			for each statement execute function census_outbox_commit();
	`); err != nil {
		t.Fatalf("watch the outbox's database writes: %v", err)
	}
	conn, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open the outbox commit listener: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	if _, err := conn.Exec(ctx, `listen census_outbox_commit`); err != nil {
		t.Fatalf("listen for outbox commits: %v", err)
	}
	return conn
}
