//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const titleOfIssue = "select title from issues where key = $1"

func TestAWriteGoesOnOnceTheIdleHolderOfItsLockIsEnded(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "IDLE", "An issue whose lock an idle session holds")
	hold := lockstep.HoldOwner(t, apitest.WithShortIdleBound(t, database, nil), &lockstep.Hold{Name: issue + "'s owner lock"}, store.IssueOwner(issue))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Goes on."}, "alice")
	}()
	answer := testwait.Receive(t, "the comment to be stored once the session that holds its issue's lock was ended", answered)
	if answer.Code != http.StatusCreated {
		t.Fatalf("the comment behind an idle holder: status=%d body=%s, want 201", answer.Code, answer.Body.String())
	}
	if _, err := hold.Tx.Exec(context.Background(), `select 1`); !store.ReadSQLState(err).Is(pgerrcode.IdleInTransactionSessionTimeout) {
		t.Fatalf("the idle holder's next statement = %v, want its session ended with %s", err, pgerrcode.IdleInTransactionSessionTimeout)
	}
}

func TestAWriteWhoseIdleSessionWasEndedAnswersAsALostConnection(t *testing.T) {
	t.Parallel()
	for _, atCommit := range []bool{false, true} {
		name := "before its last statement"
		if atCommit {
			name = "before its commit"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answers := make(map[string]string)
			for _, end := range []string{"idle", "terminated"} {
				answers[end] = answerOfAnEndedSession(t, end == "terminated", atCommit)
			}
			if answers["idle"] != answers["terminated"] {
				t.Errorf("a write whose session was ended for being idle answered %s, want the answer of a lost connection, %s", answers["idle"], answers["terminated"])
			}
		})
	}
}

func answerOfAnEndedSession(t *testing.T, terminate, atCommit bool) string {
	t.Helper()
	const key = "ended-session"
	plain := storetest.Open(t)
	gate := storetest.NewStatementGate()
	database := apitest.WithShortIdleBound(t, plain, gate)
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database})
	issue := testserver.CreateTestIssue(t, handler, "IDLE", "An issue whose writer stalls")
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Stored once."}, "alice", key)
	}
	reached := false
	stall := func(_ context.Context, conn *pgx.Conn) {
		reached = true
		pid := conn.PgConn().PID()
		if opened := storetest.ReadBackend(plain, pid); !opened.IdleInTransaction() {
			t.Errorf("the write stalls with its backend %+v, want it idle in its transaction", opened)
		}
		if terminate {
			if _, err := plain.Pool.Exec(context.Background(), `select pg_terminate_backend($1)`, int64(pid)); err != nil {
				t.Errorf("terminate the write's session: %v", err)
			}
		}
		testwait.Until(t, "the stalled write's session to be ended", func() (storetest.Backend, bool) {
			backend := storetest.ReadBackend(plain, pid)
			return backend, backend.Err == nil && !backend.There
		})
	}
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "update request_keys set committed_at")
	}, func(ctx context.Context, conn *pgx.Conn) {
		if !atCommit {
			stall(ctx, conn)
			return
		}
		isCommit := func(data pgx.TraceQueryStartData) bool { return data.SQL == "commit" }
		var ofTheWrite func(context.Context, *pgx.Conn)
		ofTheWrite = func(ctx context.Context, committing *pgx.Conn) {
			if committing == conn {
				stall(ctx, conn)
				return
			}
			gate.Arm(isCommit, ofTheWrite)
		}
		gate.Arm(isCommit, ofTheWrite)
	})
	stalled := send()
	if !reached {
		t.Fatalf("the write answered %d %s without reaching the stall", stalled.Code, stalled.Body.String())
	}
	if stalled.Code < 500 || apitest.Replayed(stalled) {
		t.Fatalf("the write whose session was ended: status=%d body=%s, want a 5xx", stalled.Code, stalled.Body.String())
	}
	var comments int
	if err := plain.Pool.QueryRow(context.Background(), `select count(*) from comments where issue_key = $1`, issue).Scan(&comments); err != nil {
		t.Fatal(err)
	}
	if keys := apitest.CountRequestKeys(t, plain); comments != 0 || keys != 0 {
		t.Fatalf("the write whose session was ended left %d comments and %d request keys, want none of either", comments, keys)
	}
	if again := send(); again.Code != http.StatusCreated || apitest.Replayed(again) {
		t.Fatalf("the same request again: status=%d body=%s replayed=%t, want it stored as a first one", again.Code, again.Body.String(), apitest.Replayed(again))
	}
	return stalled.Result().Status + " " + stalled.Body.String()
}

func stalledStore(t *testing.T, plain *store.Store, sql string) (stalled *store.Store, reached func() bool) {
	t.Helper()
	gate := storetest.NewStatementGate()
	stalled = storetest.Reopened(t, plain, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = gate
		config.ConnConfig.RuntimeParams[apitest.IdleBoundSetting] = "2000"
	})
	var ended atomic.Bool
	holds := func(data pgx.TraceQueryStartData) bool { return strings.Contains(data.SQL, sql) }
	var stall func(context.Context, *pgx.Conn)
	stall = func(_ context.Context, conn *pgx.Conn) {
		if conn.PgConn().TxStatus() != 'T' {
			gate.Arm(holds, stall)
			return
		}
		pid := conn.PgConn().PID()
		testwait.Until(t, "the stalled request's session to be ended", func() (storetest.Backend, bool) {
			backend := storetest.ReadBackend(plain, pid)
			return backend, backend.Err == nil && !backend.There
		})
		ended.Store(true)
	}
	gate.Arm(holds, stall)
	return stalled, ended.Load
}

func TestAReplyWhoseIdleSessionWasEndedIsNoMissingDelivery(t *testing.T) {
	t.Parallel()
	const session = "ses_idle_reply"
	toMessage := func(rig *testserver.RoleRouteReplies) (path string, body map[string]any) {
		message := rig.Direct(t, session, "A message whose answer stalls")
		return "/api/v1/messages/" + message.ID + "/reply", map[string]any{}
	}
	toComment := func(rig *testserver.RoleRouteReplies) (path string, body map[string]any) {
		comment := rig.MentionOf(t, "session:"+session, session, "A mention whose answer stalls")
		return "/api/v1/comments/" + comment.ID + "/reply", map[string]any{"target": "session:" + session}
	}
	for _, row := range []struct {
		name, stallsAt string
		of             func(*testserver.RoleRouteReplies) (string, map[string]any)
	}{
		{"at the message", "from messages where id = $1", toMessage},
		{"at the message's attempt", "from message_deliveries where message_id = $1 and attempt = $2 for update", toMessage},
		{"at the comment's attempt", "from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update", toComment},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewRoleRouteReplies(t)
			path, body := row.of(rig)
			body["actor"], body["attempt"], body["body"] = map[string]any{"kind": "session", "id": session}, 1, "Stored once."
			database, reached := stalledStore(t, rig.Database, row.stallsAt)
			stalling, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, EnvoyURL: rig.Listener.Server.URL})
			if stalled := apitest.BearerRequest(t, stalling, http.MethodPost, path, body); !reached() || stalled.Code < 500 {
				t.Fatalf("the reply whose session was ended (%t): status=%d body=%s, want a 5xx", reached(), stalled.Code, stalled.Body.String())
			}
			if again := apitest.BearerRequest(t, rig.Handler, http.MethodPost, path, body); again.Code != http.StatusCreated {
				t.Fatalf("the same reply again: status=%d body=%s, want it stored", again.Code, again.Body.String())
			}
		})
	}
}

func TestAReplyToAnIDThatIsNoUUIDFindsNothing(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	for _, path := range []string{"/api/v1/messages/no-uuid/reply", "/api/v1/comments/no-uuid/reply"} {
		answer := apitest.BearerRequest(t, handler, http.MethodPost, path, map[string]any{
			"actor": map[string]any{"kind": "session", "id": "ses_idle_reply"}, "attempt": 1, "body": "To nobody.",
		})
		if answer.Code != http.StatusNotFound {
			t.Errorf("%s: status=%d body=%s, want 404", path, answer.Code, answer.Body.String())
		}
	}
}

func TestAKeyedDefineWhoseIdleSessionWasEndedRunsAgain(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, nil)
	askID := rig.Ask(apitest.RewriteQuestion + " The store holds it.")
	database, reached := stalledStore(t, rig.Database, "insert into definitions")
	deps := (*api.ServerDepsForTest(rig.Served))
	deps.Store, deps.Notices = database, nil
	stalling := http.NewServeMux()
	testserver.RegisterJoined(t, stalling, deps)
	send := func(handler http.Handler) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/definitions", map[string]any{"ask_id": askID, "words": []string{"store"}}, "alice", "define-idle")
	}
	if stalled := send(stalling); !reached() || stalled.Code < 500 || apitest.Replayed(stalled) {
		t.Fatalf("the Define whose session was ended (%t): status=%d body=%s, want a 5xx", reached(), stalled.Code, stalled.Body.String())
	}
	if again := send(rig.Handler); again.Code != http.StatusCreated || apitest.Replayed(again) {
		t.Fatalf("the same Define again: status=%d body=%s replayed=%t, want it run", again.Code, again.Body.String(), apitest.Replayed(again))
	}
}

func TestAKeyedCommandWriteWhoseSignInCheckLostItsSessionRunsAgain(t *testing.T) {
	t.Parallel()
	const original, revised, key = "Original ferry timetable", "Approved ferry timetable", "lost-check"
	for _, row := range []struct {
		name, route string
		endsAt      []string
		left        string
	}{
		{"the review, at the run's sign-in", "plan-review", []string{"from going_run_grants"}, "waiting"},
		{"the review, at the run's sign-in after its writes", "plan-review",
			[]string{"update going_plans set state", "from going_run_grants"}, "waiting"},
		{"the review, at the reviewer's sign-in", "plan-review",
			[]string{"update going_plans set state", "from going_run_grants", "from people where email", "from user_sessions", "from user_sessions"}, "waiting"},
		{"the undo, at the person's sign-in", "reversal", []string{"update going_plan_landings set reversal", "from user_sessions"}, revised},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			plain := storetest.Open(t)
			database, endAt, ended := endingStore(t, plain)
			w := testserver.NewCookieCommandWitness(t, database, false)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, original)
			path, client := w.Propose(t, "Rename the ferry timetable", apitest.E4Rename(t, issue, revised))
			plan := w.ReadPlan(t, path)
			ticks := []apitest.CommandTick{{Row: 0, Tick: true}}
			send := func() *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, w.Alice, http.MethodPut, path+"/plan-review",
					map[string]any{"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": ticks}, "", key)
			}
			standing, done := func() string { return w.ReadPlan(t, path).State }, "approved"
			if row.route == "reversal" {
				apitest.RequireCommandStatus(t, "approve the rename", w.Review(t, path, plan, ticks...), http.StatusOK)
				apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
				send = func() *httptest.ResponseRecorder {
					request, answer := httptest.NewRequest(http.MethodPut, path+"/reversal", nil), httptest.NewRecorder()
					request.Header.Set(contracts.IdempotencyKeyHeader, key)
					w.Alice.ServeHTTP(answer, request)
					return answer
				}
				standing, done = func() string { return apitest.StoredText(t, plain, "the issue's title", titleOfIssue, issue) }, original
			}
			endAt(row.endsAt...)
			if lost := send(); !ended() || lost.Code < 500 || apitest.Replayed(lost) {
				t.Fatalf("the write whose session was ended (%t): status=%d body=%s, want a 5xx", ended(), lost.Code, lost.Body)
			}
			if got := standing(); got != row.left {
				t.Fatalf("the write whose session was ended left %q, want %q", got, row.left)
			}
			if again := send(); again.Code != http.StatusOK || apitest.Replayed(again) {
				t.Fatalf("the same write again: status=%d body=%s replayed=%t, want it run", again.Code, again.Body, apitest.Replayed(again))
			}
			if got := standing(); got != done {
				t.Fatalf("the same write again left %q, want %q", got, done)
			}
			if updates := apitest.IssueEventCount(t, plain, issue, "issue.updated"); row.route == "reversal" && updates != 2 {
				t.Fatalf("the undo and its repeat left %d changes of the issue, want the rename and one reversal", updates)
			}
		})
	}
}

func TestAnApprovedRowWhoseSignInCheckLostItsSessionStaysApproved(t *testing.T) {
	t.Parallel()
	const original, revised = "Original ferry timetable", "Approved ferry timetable"
	const approval = "select p.approver_kind"
	for name, endsAt := range map[string][]string{
		"at the run's sign-in":      {approval, approval, "from going_run_grants"},
		"at the reviewer's sign-in": {approval, approval, approval, "from user_sessions"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plain := storetest.Open(t)
			database, endAt, ended := endingStore(t, plain)
			w := testserver.NewCookieCommandWitness(t, database, false)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, original)
			path, client := w.Propose(t, "Rename the ferry timetable", apitest.E4Rename(t, issue, revised))
			plan := w.ReadPlan(t, path)
			apitest.RequireCommandStatus(t, "approve the rename", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
			row := run.Rows[0]
			call := func() (agentwire.CallAnswer, error) {
				return client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
					Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
			}
			endAt(endsAt...)
			answer, err := call()
			if !ended() {
				t.Fatalf("the call answered %d %s, %v without reaching the check", answer.Status, answer.Body, err)
			}
			apitest.RequireAgentCode(t, err, apicode.AgentCallFailed.FrameName())
			if state, title := w.ReadPlan(t, path).Rows[0].State, apitest.StoredText(t, plain, "the issue's title", titleOfIssue, issue); state != "approved" || title != original {
				t.Fatalf("the call whose session was ended left the row %s and the title %q, want it approved and %q", state, title, original)
			}
			if answer, err := call(); err != nil || answer.Status != http.StatusOK {
				t.Fatalf("the same call again = %d %s, %v; want the row's 200", answer.Status, answer.Body, err)
			}
			if title := apitest.StoredText(t, plain, "the issue's title", titleOfIssue, issue); title != revised {
				t.Fatalf("the same call again left the title %q, want %q", title, revised)
			}
		})
	}
}

func TestAKeyedResendWhoseReadLostItsSessionRunsAgain(t *testing.T) {
	t.Parallel()
	const session = "ses_lost_resend"
	rig := testserver.NewRoleRouteReplies(t)
	message := rig.Direct(t, session, "A message to send again")
	database, endAt, ended := endingStore(t, rig.Database)
	losing, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, EnvoyURL: rig.Listener.Server.URL})
	send := func(handler http.Handler) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries", map[string]any{"delivery": "steer"}, "alice", "lost-resend")
	}
	endAt("from messages where id = $1")
	if lost := send(losing); !ended() || lost.Code < 500 || apitest.Replayed(lost) {
		t.Fatalf("the resend whose read lost its session (%t): status=%d body=%s, want a 5xx", ended(), lost.Code, lost.Body)
	}
	if again := send(rig.Handler); again.Code != http.StatusCreated || apitest.Replayed(again) {
		t.Fatalf("the same resend again: status=%d body=%s replayed=%t, want it sent", again.Code, again.Body, apitest.Replayed(again))
	}
	unknown := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/no-uuid/deliveries", map[string]any{"delivery": "steer"}, "alice")
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("a resend of an id that is no UUID: status=%d body=%s, want 404", unknown.Code, unknown.Body)
	}
}

func endingStore(t *testing.T, plain *store.Store) (database *store.Store, endAt func(statements ...string), ended func() bool) {
	t.Helper()
	gate := storetest.NewStatementGate()
	database = storetest.Reopened(t, plain, func(config *pgxpool.Config) { config.ConnConfig.Tracer = gate })
	var gone atomic.Bool
	endAt = func(statements ...string) {
		gate.Arm(func(data pgx.TraceQueryStartData) bool { return strings.Contains(data.SQL, statements[0]) }, func(_ context.Context, conn *pgx.Conn) {
			if len(statements) > 1 {
				endAt(statements[1:]...)
				return
			}
			pid := conn.PgConn().PID()
			if _, err := plain.Pool.Exec(context.Background(), `select pg_terminate_backend($1)`, int64(pid)); err != nil {
				t.Errorf("terminate the request's session: %v", err)
			}
			testwait.Until(t, "the request's session to end", func() (storetest.Backend, bool) {
				backend := storetest.ReadBackend(plain, pid)
				return backend, backend.Err == nil && !backend.There
			})
			gone.Store(true)
		})
	}
	return database, endAt, gone.Load
}

func requireUsualIdleBound(t *testing.T, database *store.Store) {
	t.Helper()
	conns := testwait.Until(t, "a connection of the store's pool to be idle", func() ([]*pgxpool.Conn, bool) {
		idle := database.Pool.AcquireAllIdle(context.Background())
		return idle, len(idle) > 0
	})
	for _, conn := range conns {
		var bound string
		err := conn.QueryRow(context.Background(), `select current_setting('`+apitest.IdleBoundSetting+`')`).Scan(&bound)
		conn.Release()
		if err != nil || bound != "500ms" {
			t.Errorf("a pooled connection's idle bound after the write = %q (%v), want the 500ms it began with", bound, err)
		}
	}
}

func awaitIdleWait(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Until(t, "a transaction to sit idle under a longer bound of its own", func() (int, bool) {
		var idle int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity
			where datname = current_database() and state = 'idle in transaction' and query like '%set_config(''`+apitest.IdleBoundSetting+`''%'`).Scan(&idle); err != nil {
			t.Fatalf("read which transactions sit idle: %v", err)
		}
		return idle, idle == 1
	})
}

func storedAfterNextEdit(t *testing.T, handler http.Handler, documents *docs.Service, artifactID string, edit func(added string) *httptest.ResponseRecorder) string {
	t.Helper()
	if next := edit("Delta paragraph."); next.Code != http.StatusOK {
		t.Fatalf("the next edit, which stands behind any late write of the first: status=%d body=%s", next.Code, next.Body.String())
	}
	if err := documents.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("close the document's room, so that the next read is of the stored document: %v", err)
	}
	text := testserver.DocumentMarkdown(t, handler, artifactID)
	if !strings.Contains(text, "Delta paragraph.") {
		t.Errorf("the next edit is not stored: %q", text)
	}
	return text
}

func TestACommentOutwaitsItsDocument(t *testing.T) {
	t.Parallel()
	const text = "Alpha paragraph.\n\nBravo paragraph.\n"
	for _, wait := range []struct {
		name     string
		edits    bool
		want     int
		inMemory int
		hold     func(t *testing.T, documents *docs.Service, versioned *docs.PgVersioned, artifactID string, outsideTurn, comment func() error) (release func())
	}{
		{"load", false, http.StatusCreated, 0, func(t *testing.T, documents *docs.Service, versioned *docs.PgVersioned, artifactID string, _, _ func() error) func() {
			if err := documents.Evict(context.Background(), artifactID); err != nil {
				t.Fatalf("close the document's room: %v", err)
			}
			return versioned.HoldFoldsForTest()
		}},
		{"previous writer", true, http.StatusOK, 0, func(t *testing.T, documents *docs.Service, _ *docs.PgVersioned, artifactID string, outsideTurn, _ func() error) func() {
			documents.SetWriterWaitForTest(time.Minute, apitest.ShortIdleBound/3)
			return holdPreviousWriter(t, documents, artifactID, outsideTurn)
		}},
		{"previous writer past the wait's limit", true, http.StatusServiceUnavailable, 0, func(t *testing.T, documents *docs.Service, _ *docs.PgVersioned, artifactID string, outsideTurn, _ func() error) func() {
			documents.SetWriterWaitForTest(4*apitest.ShortIdleBound, apitest.ShortIdleBound/3)
			return holdPreviousWriter(t, documents, artifactID, outsideTurn)
		}},
		{"previous comment past that limit", false, http.StatusCreated, 1, func(t *testing.T, documents *docs.Service, _ *docs.PgVersioned, artifactID string, _, comment func() error) func() {
			documents.SetWriterWaitForTest(apitest.ShortIdleBound, apitest.ShortIdleBound/3)
			return holdPreviousWriter(t, documents, artifactID, comment)
		}},
	} {
		t.Run(wait.name, func(t *testing.T) {
			t.Parallel()
			database := apitest.WithShortIdleBound(t, storetest.Open(t), nil)
			versioned := docs.NewPgVersioned(database)
			handler, _, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Settle: apitest.PastTheRun, DocsTestOptions: apitest.DocsTestOptions{DocumentTestHooks: true,
				Persistence: func(*store.Store) docs.VersionedStore { return versioned }}})
			issue := apitest.CreateInteractionIssue(t, handler, "IDLE", "An issue whose document is slow", text)
			comment := func(quote string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
					"body": "On " + quote, "anchor": map[string]string{"artifact": "spec", "quote": quote},
				}, "alice")
			}
			release := wait.hold(t, deps.Docs.(*docs.Service), versioned, issue.PrimaryArtifactID, func() error {
				return apitest.InsertLiveBlocks(database, deps.Docs, issue.PrimaryArtifactID, "Written outside the turn.", model.Actor{Kind: "user", ID: "alice"})
			}, func() error {
				if answer := comment("Alpha paragraph"); answer.Code != http.StatusCreated {
					return fmt.Errorf("status=%d body=%s, want 201", answer.Code, answer.Body.String())
				}
				return nil
			})
			edit := func(added string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
					"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": added}},
				}, "alice")
			}
			send := func() *httptest.ResponseRecorder { return comment("Bravo paragraph") }
			if wait.edits {
				send = func() *httptest.ResponseRecorder { return edit("Charlie paragraph.") }
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- send() }()
			if wait.edits {
				awaitIdleWait(t, database)
			}
			testwait.Quiet(t, "the write's answer", answered, 2*apitest.ShortIdleBound, "the wait is what the write's transaction sits idle for")
			if inMemory := database.Pool.WritersInMemoryForTest(); inMemory != wait.inMemory {
				t.Errorf("%d writes wait without a connection, want %d", inMemory, wait.inMemory)
			}
			if wait.want != http.StatusServiceUnavailable {
				release()
			}
			answer := testwait.Receive(t, "the write that waited for its document to be answered", answered)
			release()
			if answer.Code != wait.want {
				t.Fatalf("the write that waited for its document's %s: status=%d body=%s, want %d", wait.name, answer.Code, answer.Body.String(), wait.want)
			}
			want := 1
			if wait.want == http.StatusServiceUnavailable {
				want = 0
			}
			stored := apitest.CommentsNamed(t, database, issue.Key, "On Bravo paragraph")
			if wait.edits {
				stored = strings.Count(testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID), "Charlie paragraph.")
			}
			if stored != want {
				t.Errorf("the write is stored %d times, want %d", stored, want)
			}
			if wait.edits {
				text := storedAfterNextEdit(t, handler, deps.Docs.(*docs.Service), issue.PrimaryArtifactID, edit)
				if stored, want := strings.Contains(text, "Charlie paragraph."), wait.want == http.StatusOK; stored != want {
					t.Errorf("the edit was answered %d, and it is stored: %t, want %t", answer.Code, stored, want)
				}
			}
			requireUsualIdleBound(t, database)
		})
	}
}

func holdPreviousWriter(t *testing.T, documents *docs.Service, artifactID string, write func() error) (release func()) {
	t.Helper()
	if err := documents.ArmLiveWritePause(artifactID, docs.PauseAfterCommit); err != nil {
		t.Fatalf("arm the pause after the previous write's commit: %v", err)
	}
	wrote := make(chan error, 1)
	go func() { wrote <- write() }()
	if err := documents.AwaitLiveWriteParked(testwait.Context(t), artifactID, docs.PauseAfterCommit); err != nil {
		t.Fatalf("the previous write never parked between its commit and its publish: %v", err)
	}
	release = sync.OnceFunc(func() {
		if _, err := documents.ReleaseLiveWritePause(artifactID, docs.PauseAfterCommit); err != nil {
			t.Errorf("release the previous write: %v", err)
		}
		if err := testwait.Receive(t, "the previous write to finish", wrote); err != nil {
			t.Errorf("the previous write: %v", err)
		}
	})
	testcleanup.Add(t, release)
	return release
}

func TestAnApprovedRowOutwaitsItsWrite(t *testing.T) {
	t.Parallel()
	plain := storetest.Open(t)
	database := apitest.WithShortIdleBound(t, plain, nil)
	w := testserver.NewCookieCommandWitness(t, database, false)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry timetable")
	const revised = "Approved ferry timetable"
	path, client := w.Propose(t, "Rename the ferry timetable", apitest.E4Rename(t, issue, revised))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the rename", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	type outcome struct {
		answer agentwire.CallAnswer
		err    error
	}
	hold := lockstep.HoldOwner(t, plain, &lockstep.Hold{Name: issue + "'s owner lock"}, store.IssueOwner(issue))
	called := make(chan outcome, 1)
	go func() {
		answer, err := client.Call(context.Background(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
			Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		called <- outcome{answer, err}
	}()
	testwait.Quiet(t, "the call's answer", called, 3*apitest.ShortIdleBound, "the wait is the row's write that the run's guard sits idle for")
	hold.Release()
	got := testwait.Receive(t, "the call to answer once its write commits", called)
	if got.err != nil || got.answer.Status != http.StatusOK || got.answer.Cut {
		t.Fatalf("the call whose write took %s = %d %s, %v; want the row's stored 200", 3*apitest.ShortIdleBound, got.answer.Status, got.answer.Body, got.err)
	}
	apitest.E4IssueTitle(t, w.Alice, issue, "", revised)
	requireUsualIdleBound(t, database)
}

type slowPreviews struct {
	docs.API
	wait func()
}

func (s slowPreviews) PreviewSuggestion(ctx context.Context, artifactID, quote, replacement string, occurrence *int) (before, after, token string, err error) {
	s.wait()
	return s.API.PreviewSuggestion(ctx, artifactID, quote, replacement, occurrence)
}

func TestAPlanAndItsReviewOutwaitTheDocumentTheyPreview(t *testing.T) {
	t.Parallel()
	database := apitest.WithShortIdleBound(t, storetest.Open(t), nil)
	w := testserver.NewCookieCommandWitness(t, database, false)
	api.ServerDepsForTest(w.Server).Docs = slowPreviews{api.ServerDepsForTest(w.Server).Docs, func() {
		testwait.Span(t, 3*apitest.ShortIdleBound, "the plan's transaction sits idle while its document is read")
	}}
	document := testserver.SeedCommandDocument(t, w)
	path, _ := w.Propose(t, "Suggest the new opening time", document.SuggestChange(t))
	apitest.RequireCommandStatus(t, "approve the suggestion", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	requireUsualIdleBound(t, database)
}

func TestAPlanReviewPastItsLimitIsServiceUnavailable(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry timetable")
	path, _ := w.Propose(t, "Rename the ferry timetable", apitest.E4Rename(t, issue, "Approved ferry timetable"))
	plan := w.ReadPlan(t, path)
	hold := lockstep.HoldRow(t, w.Db, &lockstep.Hold{Name: "the run's row"}, `select 1 from going_runs where id = $1::uuid for update`, plan.Run)
	const limit = 300 * time.Millisecond
	err := api.ServerWithinReviewLimitForTest(w.Server, context.Background(), limit, func(ctx context.Context) error {
		_, err := api.ServerKeepGoingReviewForTest(w.Server, ctx, limit, plan.Run, model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice, Credential: core.PersonCredentialForTest}, *core.NewGoingGrantForTest(core.GoingGrantFieldsForTest{Kind: core.GoingGrantSignInForTest}),
			going.GoingReviewInputForTest{Decision: "approve", Plan: plan.Number, Version: plan.Version, Rows: nil})
		return err
	})
	hold.Release()
	answer := httptest.NewRecorder()
	api.ServerWriteHandlerErrorForTest(w.Server, answer, httptest.NewRequest(http.MethodPut, path+"/plan-review", nil), err)
	if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusServiceUnavailable || code != apicode.TransactionTimeout.Name() {
		t.Fatalf("a review that ran past its limit: status=%d body=%s, want 503 %s", answer.Code, answer.Body.String(), apicode.TransactionTimeout.Name())
	}
	if again := w.ReadPlan(t, path); again.State != "waiting" || again.Version != plan.Version {
		t.Fatalf("the review that ran past its limit left the plan %s at %s, want it waiting at %s", again.State, again.Version, plan.Version)
	}
}

// A review whose COMMIT is still running at its limit answers that its outcome is unknown: past the
// limit it reads no answer of PostgreSQL's. A deferred trigger keeps the COMMIT waiting until the
// review's cancel has ended it, so nothing is stored, and the review sent again succeeds.
//
// Control: withinReviewLimit without its case of a commit marked unknown answers
// TRANSACTION_TIMEOUT, which says that nothing was written.
func TestAPlanReviewWhoseCommitOutlastsItsLimitIsUnknown(t *testing.T) {
	t.Parallel()
	w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry timetable")
	path, _ := w.Propose(t, "Rename the ferry timetable", apitest.E4Rename(t, issue, "Approved ferry timetable"))
	plan := w.ReadPlan(t, path)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPut, path+"/plan-review", nil)
	request.AddCookie(w.AliceCookie)
	person := model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice, Credential: core.PersonCredentialForTest}
	signIn, ok := api.ServerGoingGrantOfForTest(w.Server, request, person, true)
	if !ok {
		t.Fatal("the reviewer's cookie gives no sign-in")
	}
	if _, err := w.Db.Pool.Exec(t.Context(), `
		create function public.wait_in_review_commit() returns trigger language plpgsql as $$
		begin
			perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('review-commit-gate'));
			return null;
		end $$;
		create constraint trigger wait_in_review_commit after update on public.going_plans
			deferrable initially deferred for each row execute function public.wait_in_review_commit()`); err != nil {
		t.Fatalf("make the COMMIT of a review wait: %v", err)
	}
	gate := lockstep.HoldRow(t, w.Db, &lockstep.Hold{Name: "the gate in a review's COMMIT"}, `select pg_advisory_xact_lock(hashtext('review-commit-gate'))`)
	const limit = 3 * time.Second
	err := api.ServerWithinReviewLimitForTest(w.Server, context.Background(), limit, func(ctx context.Context) error {
		_, err := api.ServerKeepGoingReviewForTest(w.Server, ctx, limit, plan.Run, person, signIn,
			going.GoingReviewInputForTest{Decision: "reject", Plan: plan.Number, Version: plan.Version})
		return err
	})
	answer := httptest.NewRecorder()
	api.ServerWriteHandlerErrorForTest(w.Server, answer, request, err)
	if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusServiceUnavailable || code != apicode.TransactionOutcomeUnknown.Name() {
		t.Fatalf("a review whose COMMIT ran past the limit: status=%d body=%s, want 503 %s", answer.Code, answer.Body.String(), apicode.TransactionOutcomeUnknown.Name())
	}
	testwait.Until(t, "the review's COMMIT to end", func() (string, bool) {
		waiting, err := storetest.LockWaiters(t.Context(), gate.Tx)
		if err != nil {
			t.Fatal(err)
		}
		return strconv.Itoa(waiting) + " backends wait at the gate", waiting == 0
	})
	gate.Release()
	if again := w.ReadPlan(t, path); again.State != "waiting" || again.Version != plan.Version {
		t.Fatalf("the review whose COMMIT was ended left the plan %s at %s, want it waiting at %s", again.State, again.Version, plan.Version)
	}
	apitest.RequireCommandStatus(t, "review the plan again", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
}

func TestAPlanReviewWhoseCommitLostItsConnectionIsUnknownOnlyPastItsLimit(t *testing.T) {
	t.Parallel()
	plain := storetest.Open(t)
	gate := storetest.NewStatementGate()
	w := testserver.NewCookieCommandWitness(t, storetest.Reopened(t, plain, func(config *pgxpool.Config) { config.ConnConfig.Tracer = gate }), false)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry timetable")
	path, _ := w.Propose(t, "Rename the ferry timetable", apitest.E4Rename(t, issue, "Approved ferry timetable"))
	plan := w.ReadPlan(t, path)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPut, path+"/plan-review", nil)
	request.AddCookie(w.AliceCookie)
	person := model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice, Credential: core.PersonCredentialForTest}
	signIn, ok := api.ServerGoingGrantOfForTest(w.Server, request, person, true)
	if !ok {
		t.Fatal("the reviewer's cookie gives no sign-in")
	}
	reached := false
	isCommit := func(data pgx.TraceQueryStartData) bool { return data.SQL == "commit" }
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "update going_plans set state")
	}, func(_ context.Context, review *pgx.Conn) {
		var atItsCommit func(context.Context, *pgx.Conn)
		atItsCommit = func(_ context.Context, conn *pgx.Conn) {
			if conn != review {
				gate.Arm(isCommit, atItsCommit)
				return
			}
			reached = true
			pid := conn.PgConn().PID()
			if _, err := plain.Pool.Exec(context.Background(), `select pg_terminate_backend($1)`, int64(pid)); err != nil {
				t.Errorf("terminate the review's session: %v", err)
			}
			testwait.Until(t, "the review's session to end", func() (storetest.Backend, bool) {
				backend := storetest.ReadBackend(plain, pid)
				return backend, backend.Err == nil && !backend.There
			})
		}
		gate.Arm(isCommit, atItsCommit)
	})
	_, lost := api.ServerKeepGoingReviewForTest(w.Server, context.Background(), time.Minute, plan.Run, person, signIn,
		going.GoingReviewInputForTest{Decision: "reject", Plan: plan.Number, Version: plan.Version})
	var unknown *documentkit.CommitUnknownErrorForTest
	if !reached || !errors.As(lost, &unknown) {
		t.Fatalf("the review whose commit lost its connection = %v (reached its commit: %t), want its result marked unknown", lost, reached)
	}
	if err := api.ServerWithinReviewLimitForTest(w.Server, context.Background(), time.Minute, func(context.Context) error { return lost }); err != documentkit.CommitUnknownErrorErrForTest(unknown) {
		t.Errorf("within its limit the review answered %v, want the commit's own error %v", err, documentkit.CommitUnknownErrorErrForTest(unknown))
	}
	past := api.ServerWithinReviewLimitForTest(w.Server, context.Background(), time.Millisecond, func(ctx context.Context) error {
		<-ctx.Done()
		return lost
	})
	answer := httptest.NewRecorder()
	api.ServerWriteHandlerErrorForTest(w.Server, answer, request, past)
	if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusServiceUnavailable || code != apicode.TransactionOutcomeUnknown.Name() {
		t.Fatalf("a commit that failed before the limit, in a review that returned after it: status=%d body=%s, want 503 %s", answer.Code, answer.Body.String(), apicode.TransactionOutcomeUnknown.Name())
	}
}
