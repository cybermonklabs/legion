//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type messageDeleteDeadlocks struct{ seen atomic.Bool }

func (*messageDeleteDeadlocks) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (d *messageDeleteDeadlocks) record(err error) {
	if store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		d.seen.Store(true)
	}
}

func (d *messageDeleteDeadlocks) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	d.record(data.Err)
}

func (*messageDeleteDeadlocks) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (d *messageDeleteDeadlocks) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	d.record(data.Err)
}

func (d *messageDeleteDeadlocks) TraceBatchEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	d.record(data.Err)
}

func messageDeleteDeadlockHandler(t *testing.T, deps core.Deps) (http.Handler, storetest.CurrentPID, *messageDeleteDeadlocks) {
	t.Helper()
	observed := &messageDeleteDeadlocks{}
	config := deps.Store.Pool.Config()
	config.ConnConfig.Tracer = observed
	if config.ConnConfig.RuntimeParams == nil {
		config.ConnConfig.RuntimeParams = map[string]string{}
	}
	config.ConnConfig.RuntimeParams["deadlock_timeout"] = "100ms"
	_, handler, pid := testserver.OneConnectionServerOn(t, deps, config)
	return handler, pid, observed
}

func storedMessage(t *testing.T, database *store.Store, issue, body string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into messages (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', $2) returning id::text
	`, issue, body).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func messageDeleteDuringFill(t *testing.T, handler http.Handler, database *store.Store) (string, string) {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Delete during the messages fill", "before")
	parent := storedMessage(t, database, issue.Key, "An old question.")
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		columns := store.RowSecurityClasses.KeyColumns("messages")
		_, err := tx.Exec(t.Context(), `update messages set `+strings.Join(columns, " = null, ")+` = null where id = $1`, parent)
		return err
	}); err != nil {
		t.Fatalf("store the parent as a message from before the keys: %v", err)
	}
	var reply string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into messages (issue_key, author, body, target, in_reply_to, replies_to_quote)
		values ($1, '{"kind":"user","id":"alice"}', 'The reply to withdraw.', 'session:reader', $2, 'old question')
		returning id::text
	`, issue.Key, parent).Scan(&reply); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		return storetest.IndexBaseMessage(t.Context(), tx, reply, time.Now(), apitest.TestOrigins)
	}); err != nil {
		t.Fatalf("index the reply before the fill begins: %v", err)
	}
	apitest.SeedExec(t, database, "the reply's pending send", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1, 1, 'steer', 'reader', 'pending')`, reply)
	apitest.SeedExec(t, database, "the parent's first keys before messages begins", `
		update messages set body = 'An old question, edited.', edited_at = now() where id = $1`, parent)
	apitest.SeedExec(t, database, "the begun messages fill", `
		insert into key_fills (table_name, started_at) values ('messages', now())
		on conflict (table_name) do update set started_at = excluded.started_at, done_at = null`)
	var project string
	var unfinished bool
	if err := database.Pool.QueryRow(t.Context(), `
		select project_key, target_project_keys is null from messages where id = $1
	`, reply).Scan(&project, &unfinished); err != nil || project != "TEST" || !unfinished {
		t.Fatalf("reply before deletion: project=%q unfinished=%t err=%v, want TEST and unfinished second projects", project, unfinished, err)
	}
	return issue.Key, reply
}

// The message is one that the build before release 1 stored: its delete goes from the comment to the message, then to the
// attempt that a delivery through the older build holds. PostgreSQL checks each lock wait for a deadlock once. The
// block-row gate lets the delivery wait first, so the delete closes and detects the cycle after the gate opens.
func TestAMessageDeleteRunsAgainAfterLosingADeadlockDuringTheMessagesFill(t *testing.T) {
	t.Parallel()
	for version, posts := range map[string]string{"v1": "/api/v1/messages/", "v2": "/api/v2/comments/"} {
		for _, keyed := range []bool{false, true} {
			name := version + map[bool]string{false: "/unkeyed", true: "/keyed"}[keyed]
			if version == "v1" && keyed {
				name = version + "/with-key-header"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
				issue, messageID := messageDeleteDuringFill(t, handler, database)
				call, pid, observed := messageDeleteDeadlockHandler(t, deps)
				holder, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer holder.Rollback(context.Background())
				if _, err := holder.Exec(ctx, `set local deadlock_timeout = '1h'`); err != nil {
					t.Fatal(err)
				}
				if _, err := holder.Exec(ctx, `select 1 from message_deliveries where message_id = $1 and attempt = 1 for update`, messageID); err != nil {
					t.Fatal(err)
				}
				var holderPID uint32
				if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
					t.Fatal(err)
				}
				gate, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer gate.Rollback(context.Background())
				var block int
				if err := gate.QueryRow(ctx, `select 1 from message_blocks where message_id = $1 and position is not null for update`, messageID).Scan(&block); err != nil {
					t.Fatal(err)
				}
				key := ""
				if keyed {
					key = "delete-during-fill"
				}
				send := func() *httptest.ResponseRecorder {
					request := apitest.NewDispatchRequest(t, http.MethodDelete, posts+messageID, nil, "alice").WithContext(ctx)
					if key != "" {
						request.Header.Set(contracts.IdempotencyKeyHeader, key)
					}
					answer := httptest.NewRecorder()
					call.ServeHTTP(answer, request)
					return answer
				}
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() { answered <- send() }()
				if early, done := storetest.WaitForQueuedBehind(t, gate, pid, answered); done {
					t.Fatalf("delete answered before waiting for its block write: %d %s", early.Code, early.Body.String())
				}
				claimed := make(chan error, 1)
				go func() {
					_, err := holder.Exec(ctx, `update message_deliveries set claimed_at = now() where message_id = $1 and attempt = 1`, messageID)
					claimed <- err
				}()
				if early, done := storetest.WaitForQueuedBehindBackend(t, database, pid, holderPID, claimed); done {
					t.Fatalf("the delivery did not wait for the delete's message row: %v", early)
				}
				fence, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer fence.Rollback(context.Background())
				if _, err := fence.Exec(ctx, `set local deadlock_timeout = '1h'`); err != nil {
					t.Fatal(err)
				}
				var fencePID uint32
				if err := fence.QueryRow(ctx, `select pg_backend_pid()`).Scan(&fencePID); err != nil {
					t.Fatal(err)
				}
				fenced := make(chan error, 1)
				go func() { fenced <- store.LockOwner(ctx, fence, store.IssueOwner(issue)) }()
				if early, done := storetest.WaitForQueuedBehindBackend(t, database, pid, fencePID, fenced); done {
					t.Fatalf("the retry fence did not wait for the delete's owner lock: %v", early)
				}
				if err := gate.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the delivery claim after the delete loses the deadlock", claimed); err != nil {
					t.Fatalf("the delivery holder lost instead of the HTTP delete: %v", err)
				}
				if err := holder.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the retry fence after the first delete attempt ends", fenced); err != nil {
					t.Fatal(err)
				}
				if err := fence.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				answer := testwait.Receive(t, "the delete after its deadlock", answered)
				if answer.Code != http.StatusOK {
					t.Fatalf("delete after its deadlock: %d %s, want 200", answer.Code, answer.Body.String())
				}
				if !observed.seen.Load() {
					t.Fatal("the HTTP delete's connection saw no PostgreSQL 40P01, so no retry was exercised")
				}
				deleted := apitest.DecodeBody[model.Message](t, answer)
				if deleted.ID != messageID || deleted.Body != "" || deleted.DeletedAt == nil || deleted.DeletedBy == nil || deleted.DeletedBy.ID != "alice" {
					t.Fatalf("delete answered %+v, want the withdrawn message and its author's mark", deleted)
				}
				if keyed {
					repeated := send()
					if version == "v1" {
						for _, response := range []*httptest.ResponseRecorder{answer, repeated} {
							if response.Header().Get(contracts.IdempotencyKeyHeader) != "" || response.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
								t.Fatalf("v1 DELETE must ignore the key header: status=%d headers=%v", response.Code, response.Header())
							}
						}
						if code, _ := testserver.RefusalOf(t, repeated); repeated.Code != http.StatusConflict || code != "POST_DELETED" {
							t.Fatalf("v1 DELETE repeated with the same key header: %d %s, want 409 POST_DELETED", repeated.Code, repeated.Body.String())
						}
						if got := apitest.CountRows(t, database, `select count(*) from request_keys where login = 'alice' and idempotency_key = $1`, key); got != 0 {
							t.Fatalf("v1 DELETE left %d request keys, want none", got)
						}
					} else {
						if answer.Header().Get(contracts.IdempotencyKeyHeader) != key || apitest.Replayed(answer) {
							t.Fatalf("first keyed delete headers: %v", answer.Header())
						}
						if repeated.Code != http.StatusOK || !apitest.Replayed(repeated) || repeated.Header().Get(contracts.IdempotencyKeyHeader) != key {
							t.Fatalf("keyed delete replay: %d %s, headers=%v", repeated.Code, repeated.Body.String(), repeated.Header())
						}
						replayedMessage := apitest.DecodeBody[model.Message](t, repeated)
						if replayedMessage.ID != messageID || replayedMessage.Body != "" || replayedMessage.DeletedAt == nil || !replayedMessage.DeletedAt.Equal(*deleted.DeletedAt) {
							t.Fatalf("keyed replay answered %+v, want the same deletion as %+v", replayedMessage, deleted)
						}
					}
				}
				var body, state, failure string
				var marked bool
				if err := database.Pool.QueryRow(ctx, `select body, deleted_at is not null from messages where id = $1`, messageID).Scan(&body, &marked); err != nil || body != "" || !marked {
					t.Fatalf("stored deletion: body=%q marked=%t err=%v", body, marked, err)
				}
				if err := database.Pool.QueryRow(ctx, `select state, coalesce(error, '') from message_deliveries where message_id = $1 and attempt = 1`, messageID).Scan(&state, &failure); err != nil || state != "failed" || failure != conversations.DeletedPostDeliveryErrorForTest {
					t.Fatalf("stored delivery: state=%q failure=%q err=%v", state, failure, err)
				}
				if got := apitest.CountRows(t, database, `select count(*) from post_body_history where message_id = $1`, messageID); got != 1 {
					t.Fatalf("the delete kept %d old bodies, want one", got)
				}
				if got := len(apitest.IssueEventsOfType(t, handler, issue, "comment.deleted")); got != 1 {
					t.Fatalf("the delete appended %d comment.deleted events, want one", got)
				}
				if got := len(apitest.IssueEventsOfType(t, handler, issue, "comment.delivery")); got != 1 {
					t.Fatalf("the delete appended %d delivery receipts, want one", got)
				}
			})
		}
	}
}

func TestAMessageDeleteStopsAfterFiveDeadlocks(t *testing.T) {
	t.Parallel()
	for version, posts := range map[string]string{"v1": "/api/v1/messages/", "v2": "/api/v2/comments/"} {
		for _, fault := range []struct {
			state string
			tries int64
		}{{pgerrcode.DeadlockDetected, 5}, {pgerrcode.SerializationFailure, 1}} {
			t.Run(version+"/"+fault.state, func(t *testing.T) {
				t.Parallel()
				handler, database := testserver.NewTestHandlerWithStore(t)
				issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Bound message deletion retries", "before")
				message := storedMessage(t, database, issue.Key, "Keep this message.")
				apitest.SeedExec(t, database, "a nontransactional attempt counter", `create sequence message_delete_attempts maxvalue 6`)
				apitest.SeedExec(t, database, "a refused message update", `
					create function message_delete_fault() returns trigger language plpgsql as $$
					begin
						perform nextval('message_delete_attempts');
						raise exception using errcode = '`+fault.state+`', message = 'message delete test fault';
					end;
					$$`)
				apitest.SeedExec(t, database, "the message update fault trigger", `
					create trigger message_delete_fault before update of body on messages
					for each row execute function message_delete_fault()`)
				answer := apitest.DispatchRequest(t, handler, http.MethodDelete, posts+message, nil, "alice")
				if answer.Code != http.StatusInternalServerError {
					t.Fatalf("delete refused with %s: %d %s, want 500", fault.state, answer.Code, answer.Body.String())
				}
				if code, _ := testserver.RefusalOf(t, answer); code != "INTERNAL" {
					t.Fatalf("delete refused with %s: code=%q, want INTERNAL", fault.state, code)
				}
				var attempts int64
				var called bool
				if err := database.Pool.QueryRow(t.Context(), `select last_value, is_called from message_delete_attempts`).Scan(&attempts, &called); err != nil || !called || attempts != fault.tries {
					t.Fatalf("delete refused with %s made %d attempts (called=%t err=%v), want %d", fault.state, attempts, called, err, fault.tries)
				}
				if got := apitest.CountRows(t, database, `select count(*) from messages where id = $1 and body = 'Keep this message.' and deleted_at is null`, message); got != 1 {
					t.Fatal("the refused delete changed the message")
				}
				if got := apitest.CountRows(t, database, `select count(*) from post_body_history where message_id = $1`, message); got != 0 {
					t.Fatalf("the refused delete kept %d bodies, want none", got)
				}
				if got := len(apitest.IssueEventsOfType(t, handler, issue.Key, "comment.deleted")); got != 0 {
					t.Fatalf("the refused delete appended %d deletion events, want none", got)
				}
			})
		}
	}
}
