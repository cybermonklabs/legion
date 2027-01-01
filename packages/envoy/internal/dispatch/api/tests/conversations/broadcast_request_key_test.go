//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// TestTheRequestKeyOfABroadcastHoldsItsRecipientsProjects: a broadcast takes the projects of the sessions that it goes to,
// and its request key takes the broadcast's in the statement that names the broadcast, with every recipient stored. A key
// that was finished with fewer would never be read again. While a recipient's session is not stored, both keys wait for it.
func TestTheRequestKeyOfABroadcastHoldsItsRecipientsProjects(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		stored map[string]string
		want   []string
	}{
		{"every session is stored", map[string]string{"planner": "ALPHA", "tester": "BETA"}, []string{"ALPHA", "BETA"}},
		{"one session is not stored", map[string]string{"planner": "ALPHA"}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			listener, _ := apitest.NewBroadcastListener(t, apitest.BroadcastSessions)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Relay: true})
			for session, project := range test.stored {
				if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project); err != nil {
					t.Fatal(err)
				}
				if _, err := database.Pool.Exec(ctx, `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
					values ($1, $2, true, array[$2::text])`, session, project); err != nil {
					t.Fatal(err)
				}
			}
			var broadcast, key []string
			served.Hooks.BeforeDeliveryCommit = func(ctx context.Context, tx pgx.Tx, _ core.DeliveryWrite) error {
				return tx.QueryRow(ctx, `select b.target_project_keys, k.target_project_keys
					from request_keys k join broadcasts b on b.id::text = k.recovery ->> 'broadcast_id'
					where k.idempotency_key = 'projects'`).Scan(&broadcast, &key)
			}

			sent := apitest.PostBroadcastKeyed(t, handler, map[string]any{
				"body": "Status?", "delivery": "btw", "session_ids": []string{"planner", "tester"},
			}, "alice", "projects")
			if sent.Code != http.StatusCreated {
				t.Fatalf("send the broadcast: status=%d body=%s", sent.Code, sent.Body.String())
			}
			same := func(got []string) bool { return slices.Equal(got, test.want) && (got == nil) == (test.want == nil) }
			if !same(broadcast) || !same(key) {
				t.Errorf("before the commit the broadcast holds the projects %#v and its request key %#v, want %#v for both", broadcast, key, test.want)
			}
		})
	}
}

// TestARepeatPastTheLeaseWaitsForTheBroadcastItRepeats: the first send has stored a recipient's message when its lease has
// lapsed and a repeat asks to take its key over. The repeat waits with nothing stored and is answered with the first
// send's broadcast.
func TestARepeatPastTheLeaseWaitsForTheBroadcastItRepeats(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	reading := make(chan struct{})
	release, releaseRead := apitest.HeldUntilReleased(t)
	var reads atomic.Int32
	listener, sends := apitest.NewBroadcastListener(t, apitest.BroadcastSessions, func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/") && reads.Add(1) == 1 {
			close(reading)
			<-release
		}
		return false
	})
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
	send := func() (<-chan *httptest.ResponseRecorder, func()) {
		answers := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answers <- apitest.PostBroadcastKeyed(t, handler, map[string]any{
				"body": "Status?", "delivery": "btw", "session_ids": []string{"planner", "tester"},
			}, "alice", "lapsed")
		}()
		return answers, func() {
			select {
			case early := <-answers:
				t.Fatalf("a send was answered while it had to wait: status=%d body=%s", early.Code, early.Body.String())
			default:
			}
		}
	}

	first, firstWaits := send()
	testwait.Receive(t, "the first send's read of the registry", reading)
	if lapsed, err := database.Pool.Exec(ctx, `update request_keys set leased_at = now() - interval '2 minutes' where idempotency_key = 'lapsed'`); err != nil || lapsed.RowsAffected() != 1 {
		t.Fatalf("lapse the first send's lease: %d rows, %v", lapsed.RowsAffected(), err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `lock table message_deliveries in share row exclusive mode`); err != nil {
		t.Fatal(err)
	}
	releaseRead()
	apitest.AwaitWaitersBehind(t, holder, 1, "the first send to wait with a message stored", "the held deliveries", firstWaits)
	repeat, repeatWaits := send()
	apitest.AwaitWaitersBehind(t, holder, 2, "the repeat to wait too", "the held deliveries", func() { firstWaits(); repeatWaits() })
	var storing int
	if err := holder.QueryRow(ctx, `select count(distinct pid) from pg_locks
		where relation = 'messages'::regclass and mode = 'RowExclusiveLock' and granted
			and database = (select oid from pg_database where datname = current_database())`).Scan(&storing); err != nil {
		t.Fatal(err)
	}
	if storing != 1 {
		t.Errorf("%d sends under one key have written messages, want the first alone", storing)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	original, again := apitest.AwaitResponse(t, first), apitest.AwaitResponse(t, repeat)
	if original.Code != http.StatusCreated || apitest.Replayed(original) {
		t.Fatalf("the first send: status=%d body=%s", original.Code, original.Body.String())
	}
	id := apitest.DecodeBody[apitest.BroadcastResponse](t, original).ID
	if again.Code != http.StatusCreated || !apitest.Replayed(again) || apitest.DecodeBody[apitest.BroadcastResponse](t, again).ID != id {
		t.Fatalf("the repeat: status=%d body=%s, want broadcast %s replayed", again.Code, again.Body.String(), id)
	}
	if listed, messages := broadcastCount(t, handler), apitest.CountMessages(t, database); listed != 1 || messages != 2 {
		t.Fatalf("%d broadcasts and %d messages are stored, want one broadcast with a message for each recipient", listed, messages)
	}
	testserver.AwaitBroadcastDeliveries(t, handler, id)
	if got := sends.Targets(); !apitest.EqualStrings(got, []string{"planner", "tester"}) {
		t.Fatalf("listener sends = %v, want one for each recipient", got)
	}
}
