//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func beginHolding(t *testing.T, database *store.Store, sql string, args ...any) pgx.Tx {
	t.Helper()
	holder, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the transaction that holds the lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if held, err := holder.Exec(context.Background(), sql, args...); err != nil || held.RowsAffected() != 1 {
		t.Fatalf("hold one row: %v, %v", held, err)
	}
	return holder
}

const holdAttemptSQL = `select 1 from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update`

func requireQueued(t *testing.T, holder pgx.Tx, what string, answered <-chan error) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, "the write to queue behind the held row", what, answered, func() (int, bool) {
		waiting, err := storetest.LockWaiters(context.Background(), holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 1
	})
}

func triedIntent(t *testing.T, database *store.Store, post string) model.DeliveryIntent {
	t.Helper()
	apitest.SeedExec(t, database, "a first try of the intent", `
		update delivery_intents set first_tried_at = now(), comment_relay_first_tried_at = now() where post_id = $1`, post)
	return testserver.IntentOfPost(t, database, post)
}

func intentAndAttempt(t *testing.T, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, intent model.DeliveryIntent) (rows string) {
	t.Helper()
	if err := q.QueryRow(context.Background(), `
		select to_jsonb(i) || jsonb_build_object('attempt_row', to_jsonb(d)) from delivery_intents i
		join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
		where i.id = $1`, intent.ID).Scan(&rows); err != nil {
		t.Fatalf("read the intent and its attempt: %v", err)
	}
	return rows
}

func TestEachWriteOfAnIntentWaitsForItsAttemptAndLeavesWhatItsHolderEnded(t *testing.T) {
	t.Parallel()
	listener := apitest.StoppedAndLive(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.Url, Clock: clocktest.Held(),
	})
	for index := range conversations.IntentWritesForTest(served.Server, model.DeliveryIntent{}) {
		for _, attempt := range []struct {
			name  string
			ended bool
		}{{name: "a pending attempt"}, {name: "an attempt that has ended", ended: true}} {
			intent := triedIntent(t, database, requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "s2", map[string]any{
				"body": "Can you pick up the deploy?", "delivery": "steer",
			}, "alice")).ID)
			if attempt.ended {
				apitest.SeedExec(t, database, "an earlier end of the attempt", `
					update comment_deliveries set state = 'failed', error = 'ended before', claimed_at = null where comment_id = $1`, intent.PostID)
			}
			write := conversations.IntentWritesForTest(served.Server, intent)[index]
			t.Run(write.Name+", of "+attempt.name, func(t *testing.T) {
				ctx := testwait.Context(t)
				holder := beginHolding(t, database, holdAttemptSQL, intent.PostID, intent.Target, intent.Attempt)
				answered := make(chan error, 1)
				go func() { answered <- write.Run(ctx) }()
				requireQueued(t, holder, write.Name, answered)
				if _, err := holder.Exec(ctx, `
					with ended as (
						update comment_deliveries set state = 'failed', error = 'ended by its holder', claimed_at = null
						where comment_id = $1 and target = $2 and attempt = $3
					)
					update delivery_intents set state = 'failed', last_error = 'ended by its holder', settled_at = now() where id = $4`,
					intent.PostID, intent.Target, intent.Attempt, intent.ID); err != nil {
					t.Fatalf("end the attempt and then its intent, whose row the waiting write must not hold: %v", err)
				}
				left := intentAndAttempt(t, holder, intent)
				if err := holder.Commit(ctx); err != nil {
					t.Fatalf("commit the end of the attempt: %v", err)
				}
				if err := testwait.Receive(t, write.Name, answered); err != nil {
					t.Fatalf("%s answered %v once the attempt was free", write.Name, err)
				}
				if got := intentAndAttempt(t, database.Pool, intent); got != left {
					t.Errorf("%s changed what the attempt's holder had ended:\nbefore %s\nafter  %s", write.Name, left, got)
				}
			})
		}
	}
}

func TestAStopRunsBesideEachWriteOfAnIntentWithNoDeadlock(t *testing.T) {
	t.Parallel()
	listener := apitest.StoppedAndLive(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.Url, Clock: clocktest.Held(),
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A Stop beside the relay", "Spec")
	for index := range conversations.IntentWritesForTest(served.Server, model.DeliveryIntent{}) {
		intent := triedIntent(t, database, requireCreatedMessage(t, apitest.DispatchRequest(t, handler, http.MethodPost,
			"/api/v1/issues/"+issue.Key+"/messages", map[string]any{
				"body": "Can you pick up the deploy?", "delivery": "steer", "target": "session:s2",
			}, "alice")).ID)
		apitest.SeedExec(t, database, "the session of the attempt", `
			update comment_deliveries set session_id = 's2' where comment_id = $1`, intent.PostID)
		write := conversations.IntentWritesForTest(served.Server, intent)[index]
		t.Run(write.Name, func(t *testing.T) {
			ctx := testwait.Context(t)
			gate := beginHolding(t, database, `select 1 from delivery_intents where id = $1 for update`, intent.ID)
			written, stopped := make(chan error, 1), make(chan error, 1)
			go func() { written <- write.Run(ctx) }()
			requireQueued(t, gate, write.Name, written)
			go func() { stopped <- stopSession(ctx, served, "s2", intent.PostID) }()
			testwait.UntilBeforeAnswer(t, "the Stop to queue behind the write, at a row or for the issue's turn", "the Stop", stopped, func() (string, bool) {
				atRows, err := storetest.LockWaiters(ctx, gate)
				if err != nil {
					t.Fatal(err)
				}
				inMemory := database.Pool.WritersInMemoryForTest()
				return fmt.Sprintf("%d wait at rows and %d in memory", atRows, inMemory), atRows == 2 || inMemory == 1
			})
			if err := gate.Commit(ctx); err != nil {
				t.Fatalf("free the intent: %v", err)
			}
			if err := testwait.Receive(t, write.Name, written); err != nil {
				t.Errorf("%s beside a Stop: %v", write.Name, err)
			}
			if err := testwait.Receive(t, "the Stop", stopped); err != nil {
				t.Errorf("a Stop beside %s: %v", write.Name, err)
			}
			if withdrawn := readWithdrawnMessage(t, handler, intent.PostID).Deliveries[0].WithdrawnAt; withdrawn == nil {
				t.Errorf("a Stop beside %s left no withdrawal", write.Name)
			}
		})
	}
}

func stopSession(ctx context.Context, served *api.ServerForTest, session string, posts ...string) error {
	_, _, err := conversations.WriteWithdrawalsForTest(&conversations.Server{Server: served.Server}, ctx,
		core.InterruptRecovery{
			Actor: model.Actor{Kind: "user", ID: "alice"}, SessionID: session, TurnID: "turn", Withdrawn: posts, PressedAt: time.Now(),
		}, false, nil)
	return err
}

func TestAStopLocksItsAttemptsInTheOrderOfTheirPosts(t *testing.T) {
	t.Parallel()
	listener := apitest.StoppedAndLive(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.Url, Clock: clocktest.Held(),
	})
	posts := make([]string, 3)
	for index := range posts {
		posts[index] = requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "s2", map[string]any{
			"body": "Can you pick up the deploy?", "delivery": "steer",
		}, "alice")).ID
	}
	apitest.SeedExec(t, database, "the session of each attempt", `
		update comment_deliveries set session_id = 's2' where comment_id = any($1::uuid[])`, posts)
	slices.Sort(posts)
	ctx := testwait.Context(t)
	holder := beginHolding(t, database, holdAttemptSQL, posts[0], "session:s2", 1)
	stopped := make(chan error, 1)
	go func() { stopped <- stopSession(ctx, served, "s2", posts[2], posts[1], posts[0]) }()
	requireQueued(t, holder, "the Stop", stopped)
	for _, post := range posts[1:] {
		if _, err := holder.Exec(ctx, holdAttemptSQL+` nowait`, post, "session:s2", 1); err != nil {
			t.Fatalf("the Stop waits for the first attempt and holds a later one: %v", err)
		}
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the Stop", stopped); err != nil {
		t.Fatalf("the Stop: %v", err)
	}
}
