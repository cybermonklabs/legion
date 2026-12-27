package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type sessionUseRow struct {
	project, placedBy, person *string
	projects                  []string
}

func readSessionUse(t *testing.T, database *store.Store, session string) sessionUseRow {
	t.Helper()
	var row sessionUseRow
	if err := database.Pool.QueryRow(context.Background(), `select project_key, case when placed_by_broker then 'broker' when not placed_by_broker then 'personal' end, person, target_project_keys from agent_sessions where id = $1`, session).
		Scan(&row.project, &row.placedBy, &row.person, &row.projects); err != nil {
		t.Fatalf("read the row of the session %s: %v", session, err)
	}
	return row
}

func wantSessionUse(t *testing.T, database *store.Store, session, project, placedBy, person string, projects ...string) {
	t.Helper()
	row := readSessionUse(t, database, session)
	if deref(row.project) != project || deref(row.placedBy) != placedBy || deref(row.person) != person || !slices.Equal(row.projects, projects) {
		t.Errorf("the session %s has the project %q, placed by %q, the only user %q and the projects %v; want %q, %q, %q and %v",
			session, deref(row.project), deref(row.placedBy), deref(row.person), row.projects, project, placedBy, person, projects)
	}
}

func seedSessionProjects(t *testing.T, database *store.Store, keys ...string) {
	t.Helper()
	for _, key := range keys {
		seedExec(t, database, "project "+key, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice') on conflict (key) do nothing`, key)
	}
}

func presentWhoami(t *testing.T, rig *brokerTokenRig, caller *brokerCaller, token string) {
	t.Helper()
	if response := rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)); response.Code != http.StatusOK {
		t.Fatalf("whoami under %s: status=%d body=%s", token, response.Code, response.Body.String())
	}
}

func TestANamedTokenGivesItsSessionItsProject(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	seedSessionProjects(t, rig.database, brokerTestProject, "SOLO")
	caller := newBrokerCaller(t)

	rig.broker.Says("named-token", liveNamedToken(caller.jkt))
	presentWhoami(t, rig, caller, "named-token")
	wantSessionUse(t, rig.database, brokerTestSession, brokerTestProject, "broker", brokerTestPerson, brokerTestProject)

	worker := liveJobNamedToken(caller.jkt)
	worker.Session = "ses_worker"
	rig.broker.Says("worker-token", worker)
	presentWhoami(t, rig, caller, "worker-token")
	wantSessionUse(t, rig.database, "ses_worker", brokerTestProject, "broker", "", brokerTestProject)

	full := personScopedTokenAnswer(caller.jkt)
	full.Session, full.Projects = "ses_full_member", []string{"SOLO"}
	rig.broker.Says("full-members-token", full)
	presentWhoami(t, rig, caller, "full-members-token")
	wantSessionUse(t, rig.database, "ses_full_member", "", "", brokerTestPerson, "SOLO")

	early := liveNamedToken(caller.jkt)
	early.Session, early.Projects = "ses_early", []string{"LATE"}
	rig.broker.Says("early-token", early)
	presentWhoami(t, rig, caller, "early-token")
	wantSessionUse(t, rig.database, "ses_early", "", "", brokerTestPerson, "LATE")
	seedSessionProjects(t, rig.database, "LATE")
	presentWhoami(t, rig, caller, "early-token")
	wantSessionUse(t, rig.database, "ses_early", "LATE", "broker", brokerTestPerson, "LATE")
}

func TestASessionKeepsItsFirstProject(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	seedSessionProjects(t, rig.database, brokerTestProject, "OTHER")
	caller := newBrokerCaller(t)

	rig.broker.Says("first-token", liveNamedToken(caller.jkt))
	presentWhoami(t, rig, caller, "first-token")
	moved := liveNamedToken(caller.jkt)
	moved.Projects = []string{"OTHER"}
	rig.broker.Says("second-token", moved)
	presentWhoami(t, rig, caller, "second-token")
	wantSessionUse(t, rig.database, brokerTestSession, brokerTestProject, "broker", brokerTestPerson, brokerTestProject, "OTHER")
}

func TestALimitedMembersSingleProjectTokenGivesItsSessionItsProject(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	seedSessionProjects(t, rig.database, brokerTestProject, "SOLO")
	for email, kind := range map[string]string{"carol": "restricted", "dave": "full"} {
		seedExec(t, rig.database, "member "+email, `insert into people (email, member_kind) values ($1, $2) on conflict (email) do update set member_kind = excluded.member_kind`, email, kind)
	}
	issue := createProjectIssue(t, rig.handler, brokerTestProject, "An issue that sessions comment on", "")
	token := func(login string) string {
		seedExec(t, rig.database, login+"'s project access", `insert into project_access (project_key, principal_kind, principal, added_by)
			values ($1, 'person', $2, '{"kind":"user","id":"alice"}') on conflict do nothing`, brokerTestProject, login)
		minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
			"name": "agent", "projects": []string{brokerTestProject},
		}, login)
		if minted.Code != http.StatusCreated {
			t.Fatalf("mint %s's token: %d %s", login, minted.Code, minted.Body.String())
		}
		return decodeBody[agentTokenResponse](t, minted).Token
	}
	carol, dave := token("carol"), token("dave")
	comment := func(session, token string) {
		t.Helper()
		response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "A note.", "actor": model.Actor{Kind: "session", ID: session}}, token)
		if response.Code != http.StatusCreated {
			t.Fatalf("comment as %s: status=%d body=%s", session, response.Code, response.Body.String())
		}
	}

	comment("ses_of_carol", carol)
	wantSessionUse(t, rig.database, "ses_of_carol", brokerTestProject, "personal", "carol", brokerTestProject)
	comment("ses_of_carol", carol)
	wantSessionUse(t, rig.database, "ses_of_carol", brokerTestProject, "personal", "carol", brokerTestProject)
	comment("ses_of_carol", dave)
	wantSessionUse(t, rig.database, "ses_of_carol", brokerTestProject, "personal", "", brokerTestProject)

	comment("ses_of_dave", dave)
	wantSessionUse(t, rig.database, "ses_of_dave", "", "", "dave", brokerTestProject)
	comment("ses_of_dave", carol)
	wantSessionUse(t, rig.database, "ses_of_dave", "", "", "", brokerTestProject)

	caller := newBrokerCaller(t)
	limited := personScopedTokenAnswer(caller.jkt)
	limited.Person, limited.Session, limited.Projects = "carol", "ses_broker_of_carol", []string{"SOLO"}
	rig.broker.Says("carols-broker-token", limited)
	presentWhoami(t, rig, caller, "carols-broker-token")
	wantSessionUse(t, rig.database, "ses_broker_of_carol", "SOLO", "broker", "carol", "SOLO")

	comment("ses_of_dave_before_limit", dave)
	wantSessionUse(t, rig.database, "ses_of_dave_before_limit", "", "", "dave", brokerTestProject)
	full := personScopedTokenAnswer(caller.jkt)
	full.Person, full.Session, full.Projects = "dave", "ses_broker_of_dave", []string{"SOLO"}
	rig.broker.Says("daves-broker-token", full)
	presentWhoami(t, rig, caller, "daves-broker-token")
	wantSessionUse(t, rig.database, "ses_broker_of_dave", "", "", "dave", "SOLO")

	seedExec(t, rig.database, "make dave a limited member", `update people set member_kind = 'restricted' where email = 'dave'`)
	comment("ses_of_dave_before_limit", dave)
	wantSessionUse(t, rig.database, "ses_of_dave_before_limit", "", "", "dave", brokerTestProject)
	presentWhoami(t, rig, caller, "daves-broker-token")
	wantSessionUse(t, rig.database, "ses_broker_of_dave", "SOLO", "broker", "dave", "SOLO")

	// The token places a session that was used before only where its complete history names dave alone.
	storetest.CompleteSessionHistory(t, rig.database)
	comment("ses_of_dave_before_limit", dave)
	wantSessionUse(t, rig.database, "ses_of_dave_before_limit", brokerTestProject, "personal", "dave", brokerTestProject)
	comment("ses_of_dave", dave)
	wantSessionUse(t, rig.database, "ses_of_dave", "", "", "", brokerTestProject)
}

func TestACredentialThatOnlyNamesASessionCountsAsAUser(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	seedSessionProjects(t, rig.database, brokerTestProject)
	issue := createProjectIssue(t, rig.handler, brokerTestProject, "An issue that a person pins", "")
	person := mintPersonalToken(t, rig.handler, "alice", "person", []string{model.ScopePerson}).Token
	pin := func(session string, input map[string]any, target string) {
		t.Helper()
		input["pinned"] = true
		response := agentRequest(t, rig.handler, http.MethodPut, target, input, person)
		if response.Code != http.StatusOK {
			t.Fatalf("pin the issue through %s: status=%d body=%s", session, response.Code, response.Body.String())
		}
	}
	state := "/api/v1/me/issues/" + issue + "/state"
	pin("ses_in_query", map[string]any{}, state+"?session=ses_in_query")
	wantSessionUse(t, rig.database, "ses_in_query", "", "", "alice")
	pin("ses_in_body", map[string]any{"actor": model.Actor{Kind: "session", ID: "ses_in_body"}}, state)
	wantSessionUse(t, rig.database, "ses_in_body", "", "", "alice")

	comment := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "A note.", "actor": model.Actor{Kind: "session", ID: "ses_in_body"}, "mentions": []map[string]string{{"target": "session:ses_addressed"}},
	}, person)
	if comment.Code != http.StatusCreated {
		t.Fatalf("mention a session: status=%d body=%s", comment.Code, comment.Body.String())
	}
	var used bool
	if err := rig.database.Pool.QueryRow(context.Background(), `select exists (select from agent_sessions where id = 'ses_addressed')`).Scan(&used); err != nil || used {
		t.Errorf("a mention of a session made its row (%t, %v), want none: to address a session is not to use it", used, err)
	}
}

func TestAPersonlessCredentialPermanentlyEndsASessionsSolePerson(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	seedSessionProjects(t, rig.database, brokerTestProject)
	caller := newBrokerCaller(t)
	first := liveNamedToken(caller.jkt)
	rig.broker.Says("person-first", first)
	presentWhoami(t, rig, caller, "person-first")
	wantSessionUse(t, rig.database, brokerTestSession, brokerTestProject, "broker", brokerTestPerson, brokerTestProject)
	worker := liveJobNamedToken(caller.jkt)
	worker.Session = brokerTestSession
	rig.broker.Says("personless-next", worker)
	presentWhoami(t, rig, caller, "personless-next")
	wantSessionUse(t, rig.database, brokerTestSession, brokerTestProject, "broker", "", brokerTestProject)
	presentWhoami(t, rig, caller, "person-first")
	wantSessionUse(t, rig.database, brokerTestSession, brokerTestProject, "broker", "", brokerTestProject)
}

func TestSessionUseBookkeepingDoesNotCommitAKeyedContentWrite(t *testing.T) {
	t.Parallel()
	var rig *keyedRig
	rig = newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		actor, _, err := rig.server.optionalActor(r)
		if err != nil {
			t.Error(err)
			return
		}
		ctx := rig.server.requestContext(requestWithViewer(r, actor).Context())
		if err := rig.server.recordNamedSession(ctx, model.Actor{
			Owner: new("alice"), Credential: &model.Credential{TokenID: "personal-session-writer"},
		}, "metadata-before-content"); err != nil {
			t.Error(err)
			return
		}
		if run == 1 {
			WriteJSON(w, http.StatusInternalServerError, errorBody{Code: "BEFORE_CONTENT", Error: "the content write did not run"})
			return
		}
		answerRun(run, w, r)
	})
	if first := rig.send(t, "session", nil, "alice", "session-use-only"); first.Code != http.StatusInternalServerError {
		t.Fatalf("first request: %d %s", first.Code, first.Body.String())
	}
	wantSessionUse(t, rig.database, "metadata-before-content", "", "", "alice")
	if again := rig.send(t, "session", nil, "alice", "session-use-only"); again.Code != http.StatusCreated || replayed(again) || rig.runs.Load() != 2 {
		t.Fatalf("retry after metadata alone: %d %s, runs=%d; want the content request to run", again.Code, again.Body.String(), rig.runs.Load())
	}
}

func TestAPublicRecordedSessionAddsNoStatementWithoutATupleMark(t *testing.T) {
	t.Parallel()
	trace := &listReadStatements{}
	rig := newBusySessionRig(t, busySessionFilled(t), testServerOptions{tracer: trace})
	if response := rig.send(rig.whoami(t, "placed"), goOnStepping); response.Code != http.StatusOK {
		t.Fatalf("record the busy session: %d %s", response.Code, response.Body.String())
	}
	read := func() []listReadStatement {
		t.Helper()
		request := rig.whoami(t, "placed")
		request = request.WithContext(context.WithValue(request.Context(), countedRead{}, true))
		if response := rig.send(request, goOnStepping); response.Code != http.StatusOK {
			t.Fatalf("read the recorded session: %d %s", response.Code, response.Body.String())
		}
		return slices.DeleteFunc(trace.take(), func(statement listReadStatement) bool {
			return statement.sql == storetest.PoolPing || statement.sql == store.RecordDefaultStatementTimeoutQuery
		})
	}
	open := read()
	drainBusySession(t, rig.database, goOnStepping)
	closed := read()
	viewers, additional := 0, 0
	for _, statement := range closed {
		if statement.sql == access.VisibleProjectsSQL {
			viewers++
		}
		if strings.Contains(statement.sql, "session_tuple_marks") && statement.sql != access.VisibleProjectsSQL ||
			strings.Contains(statement.sql, "project_privacy_preparations") {
			additional++
		}
	}
	if viewers != 1 || additional != 0 {
		t.Fatalf("the closed-mark public request made %d viewer reads and %d additional mark/privacy statements, want one and zero: %+v", viewers, additional, closed)
	}
	if len(open) != len(closed)+1 {
		t.Fatalf("the open-mark public request sent %d statements and the closed-mark request %d, want exactly one extra", len(open), len(closed))
	}
}

func TestARestrictedSessionSnapshotRestartsAfterItsTuplesFollow(t *testing.T) {
	t.Parallel()
	trace := &listReadStatements{}
	rig := newBusySessionRig(t, busySessionFilled(t), testServerOptions{tracer: trace})
	if response := rig.send(rig.whoami(t, "placed"), goOnStepping); response.Code != http.StatusOK {
		t.Fatalf("record the busy session: %d %s", response.Code, response.Body.String())
	}
	rig.makePrivate(t, busySealedProject)
	caller := model.Actor{
		Kind: "session", ID: busySession, Owner: new(brokerTestPerson),
		Credential: &model.Credential{Session: busySession, Projects: []string{brokerTestProject}},
	}
	ctx := rig.served.requestContext(withRequestViewer(context.WithValue(t.Context(), countedRead{}, true), caller))
	steps := 0
	ctx = withBusySessionSteps(ctx, func(store.SessionTuplesState) error {
		steps++
		return nil
	})
	var tx pgx.Tx
	for {
		opened, err := rig.served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err == nil {
			tx = opened
			break
		}
		var refusal *apiError
		if !errors.As(err, &refusal) || refusal.code != apicode.TransactionTimeout {
			t.Fatal(err)
		}
	}
	defer tx.Rollback(context.Background())
	if steps == 0 {
		t.Fatal("the snapshot admitted a marked session without a committed step")
	}
	boundary := store.TransactionContext(tx)
	if boundary == nil || boundary.Err() != nil {
		t.Fatalf("the admitted snapshot's caller context ended with its gate: %v", boundary)
	}
	var old int
	if err := store.AsOwnerIn(ctx, tx, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select count(*) from graph_tuples
			where to_kind = 'session' and to_id = $1 and target_project_keys <> array[$2::text]`,
			busySession, brokerTestProject).Scan(&old)
	}); err != nil {
		t.Fatal(err)
	}
	if old != 0 {
		t.Fatalf("the admitted snapshot still reads %d tuples with old session keys, want none", old)
	}
	viewers, begins, rollbacks := 0, 0, 0
	for _, statement := range trace.take() {
		switch {
		case statement.sql == access.VisibleProjectsSQL:
			viewers++
		case strings.HasPrefix(statement.sql, "begin isolation level repeatable read"):
			begins++
		case statement.sql == "rollback":
			rollbacks++
		}
	}
	if viewers < 2 || begins != viewers || rollbacks == 0 {
		t.Fatalf("the gate made %d viewer reads, %d snapshot begins and %d rollbacks, want a resolve per snapshot and at least one restart", viewers, begins, rollbacks)
	}
	rig.wantMarked(t, busySession, false, "after the restarted snapshot")
}

func TestASessionTupleMarkDoesNotChangeSerializedViewerIdentity(t *testing.T) {
	t.Parallel()
	viewer := model.Viewer{Person: "alice", Session: busySession, Open: true, Sees: []string{"BRK"}}
	without, err := json.Marshal(viewer)
	if err != nil {
		t.Fatal(err)
	}
	viewer.SessionTuplesMarked = true
	with, err := json.Marshal(viewer)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(without, with) {
		t.Fatalf("the maintenance mark changed the reader's serialized identity: %s, want %s", with, without)
	}
}

type namedSessionOrderKey struct{}

type namedSessionOrderTrace struct {
	mu     sync.Mutex
	events []string
}

func (trace *namedSessionOrderTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(namedSessionOrderKey{}) == nil {
		return ctx
	}
	event := ""
	switch {
	case data.SQL == access.VisibleProjectsSQL:
		event = "viewer"
	case strings.Contains(data.SQL, "insert into public.agent_sessions") && len(data.Args) > 0 && data.Args[0] == busySession:
		event = "record"
		if lazy, ok := ctx.Value(requestViewerKey{}).(*lazyViewer); ok && lazy.read.Load() {
			event = "record after viewer"
		}
	case strings.Contains(data.SQL, "insert into user_issue_state"):
		event = "state"
	case strings.Contains(data.SQL, "insert into comments"):
		event = "comment"
	}
	if event != "" {
		trace.mu.Lock()
		trace.events = append(trace.events, event)
		trace.mu.Unlock()
	}
	return ctx
}

func (*namedSessionOrderTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (trace *namedSessionOrderTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	queries, _ := store.CallersStatements(data.Batch)
	for _, query := range queries {
		trace.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: query.SQL, Args: query.Arguments})
	}
	return ctx
}

func (*namedSessionOrderTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*namedSessionOrderTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func TestNamedSessionRecordingFollowsTheMountedViewerAndPrecedesContent(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"body writer", "query writer", "person-scope body writer"} {
		t.Run(mode, func(t *testing.T) {
			trace := &namedSessionOrderTrace{}
			rig := newBrokerTokenRigOn(t, testServerOptions{tracer: trace})
			seedSessionProjects(t, rig.database, brokerTestProject)
			issue := createProjectIssue(t, rig.handler, brokerTestProject, "A named writer's transaction order", "")
			scopes := []string{}
			if mode != "body writer" {
				scopes = []string{model.ScopePerson}
			}
			token := mintPersonalToken(t, rig.handler, "alice", mode, scopes).Token
			method, target := http.MethodPost, "/api/v1/issues/"+issue+"/comments"
			input := map[string]any{"body": busyNote, "actor": model.Actor{Kind: "session", ID: busySession}}
			want, content := http.StatusCreated, "comment"
			if mode != "body writer" {
				method, target, want, content = http.MethodPut, "/api/v1/me/issues/"+issue+"/state", http.StatusOK, "state"
				input = map[string]any{"pinned": true}
				if mode == "query writer" {
					target += "?session=" + busySession
				} else {
					input["actor"] = model.Actor{Kind: "session", ID: busySession}
				}
			}
			ctx := context.WithValue(t.Context(), namedSessionOrderKey{}, true)
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, brokerRequest(t, method, target, input, "Bearer "+token, "").WithContext(ctx))
			if response.Code != want {
				t.Fatalf("the mounted %s answered %d %s, want %d", mode, response.Code, response.Body.String(), want)
			}
			trace.mu.Lock()
			events := slices.Clone(trace.events)
			trace.mu.Unlock()
			viewer, record, written := slices.Index(events, "viewer"), slices.Index(events, "record after viewer"), slices.Index(events, content)
			if viewer < 0 || record <= viewer || written <= record {
				t.Fatalf("the mounted %s ran %v, want viewer, record after viewer, then %s", mode, events, content)
			}
		})
	}
}

func TestANamedBusySessionRetriesItsUnrememberedMarkBeforeContent(t *testing.T) {
	t.Parallel()
	rig := newBusySessionRig(t, busySessionFilled(t), testServerOptions{})
	token := mintPersonalToken(t, rig.handler, "alice", "named busy session", nil).Token
	if _, err := store.RecordSessionUse(t.Context(), storetest.SecondProcess(t, rig.database).Pool, store.SessionUse{
		Session: busySession, Person: "alice", Project: brokerTestProject, Projects: []string{brokerTestProject}, Broker: true,
	}); err != nil {
		t.Fatal(err)
	}
	rig.makePrivate(t, busySealedProject)
	request := func() *http.Request {
		return brokerRequest(t, http.MethodPost, "/api/v1/issues/"+busyPlacedNotes+"/comments",
			map[string]any{"body": busyNote, "actor": model.Actor{Kind: "session", ID: busySession}}, "Bearer "+token, "")
	}
	var stopped store.SessionTuplesState
	refused := rig.send(request(), func(state store.SessionTuplesState) error {
		stopped = state
		return errBusySessionStepStopped
	})
	if refused.Code != http.StatusServiceUnavailable || gateRefusalOf(refused).Code != "TRANSACTION_TIMEOUT" || stopped.Done <= 0 {
		t.Fatalf("the named session stopped at %+v with %d %s, want committed progress and 503 TRANSACTION_TIMEOUT", stopped, refused.Code, refused.Body.String())
	}
	if rig.served.sessionRecords.recorded(store.SessionUse{Session: busySession, Person: "alice"}) {
		t.Fatal("the refused named use was remembered while its mark remained")
	}
	if notes := rig.notesOn(t, busyPlacedNotes); notes != 0 {
		t.Fatalf("the refused named use wrote %d comments, want none", notes)
	}
	resumed := rig.sendUntilApplied(request, goOnStepping)
	if resumed.Code != http.StatusCreated {
		t.Fatalf("the resumed named use answered %d %s, want 201", resumed.Code, resumed.Body.String())
	}
	rig.wantMarked(t, busySession, false, "after the resumed named use")
	if !rig.served.sessionRecords.recorded(store.SessionUse{Session: busySession, Person: "alice"}) {
		t.Fatal("the completed named use was not remembered")
	}
}

func TestAPublicNamedSessionUseChecksItsMarkOnlyBeforeItIsRemembered(t *testing.T) {
	t.Parallel()
	trace := &listReadStatements{}
	rig := newBrokerTokenRigOn(t, testServerOptions{tracer: trace})
	seedSessionProjects(t, rig.database, brokerTestProject)
	issue := createProjectIssue(t, rig.handler, brokerTestProject, "A cached named session use", "")
	token := mintPersonalToken(t, rig.handler, "alice", "cached named session", nil).Token
	send := func() []listReadStatement {
		t.Helper()
		request := brokerRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": busyNote, "actor": model.Actor{Kind: "session", ID: busySession}}, "Bearer "+token, "")
		request = request.WithContext(context.WithValue(t.Context(), countedRead{}, true))
		if response := rig.serve(request); response.Code != http.StatusCreated {
			t.Fatalf("the named public use answered %d %s, want 201", response.Code, response.Body.String())
		}
		return trace.take()
	}
	first := send()
	marks := func(statements []listReadStatement) int {
		return len(slices.DeleteFunc(slices.Clone(statements), func(statement listReadStatement) bool {
			return statement.sql != sessionTuplesMarkedQuery
		}))
	}
	if marks(first) != 1 {
		t.Fatalf("the first named use sent %d mark questions, want one", marks(first))
	}
	later := send()
	for _, statement := range later {
		if statement.sql == sessionTuplesMarkedQuery ||
			strings.Contains(statement.sql, "insert into public.agent_sessions") ||
			strings.Contains(statement.sql, "project_privacy_preparations") {
			t.Fatalf("the remembered public named use repeated its record or mark/status work: %s", statement.sql)
		}
	}
}

type requestMarkWaitKey struct{}

type requestMarkWaitTrace struct {
	mu         sync.Mutex
	release    func() error
	yield      error
	releaseErr error
}

func (trace *requestMarkWaitTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if len(data.Args) == 1 && data.Args[0] == busySession &&
		strings.Contains(data.SQL, "from public.session_tuple_marks where session_id = $1 for update") {
		return context.WithValue(ctx, requestMarkWaitKey{}, true)
	}
	return ctx
}

func (trace *requestMarkWaitTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(requestMarkWaitKey{}) == nil ||
		!store.ReadSQLState(data.Err).Is(pgerrcode.LockNotAvailable, "25P04") {
		return
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if trace.release == nil {
		return
	}
	trace.yield, trace.releaseErr = data.Err, trace.release()
	trace.release = nil
}

func TestARestrictedRequestRetriesAfterItsSessionMarkLockGivesWay(t *testing.T) {
	t.Parallel()
	trace := &requestMarkWaitTrace{}
	rig := newBusySessionRig(t, busySessionFilled(t), testServerOptions{tracer: trace})
	if response := rig.send(rig.whoami(t, "placed"), goOnStepping); response.Code != http.StatusOK {
		t.Fatalf("the initial public request answered %d %s, want 200", response.Code, response.Body.String())
	}
	rig.wantMarked(t, busySession, true, "before the restricted walk")
	rig.makePrivate(t, busySealedProject)
	hold, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.Background())
	var held string
	if err := hold.QueryRow(t.Context(), `select session_id from public.session_tuple_marks where session_id = $1 for update`, busySession).Scan(&held); err != nil {
		t.Fatalf("hold the session's tuple mark: %v", err)
	}
	trace.mu.Lock()
	trace.release = func() error { return hold.Rollback(context.Background()) }
	trace.mu.Unlock()
	var stopped store.SessionTuplesState
	response := rig.send(rig.note(t, "placed", busyPlacedNotes), func(state store.SessionTuplesState) error {
		stopped = state
		return errBusySessionStepStopped
	})
	if response.Code != http.StatusServiceUnavailable || gateRefusalOf(response).Code != "TRANSACTION_TIMEOUT" {
		t.Fatalf("the request stopped after its committed step answered %d %s, want 503 TRANSACTION_TIMEOUT", response.Code, response.Body.String())
	}
	trace.mu.Lock()
	yield, releaseErr := trace.yield, trace.releaseErr
	trace.mu.Unlock()
	if !store.ReadSQLState(yield).Is(pgerrcode.LockNotAvailable, "25P04") || releaseErr != nil {
		t.Fatalf("the held mark yielded with %v and its release answered %v, want 55P03 or 25P04 and a successful release", yield, releaseErr)
	}
	done := int(stopped.Done)
	if !stopped.Marked || done <= 0 || done >= busySessionTuples || stopped.Updated != done {
		t.Fatalf("the same walk reached %+v after its transient lock failure, want exactly one committed partial step", stopped)
	}
	wantSessionUse(t, rig.database, busySession, brokerTestProject, "broker", brokerTestPerson, brokerTestProject)
	rig.wantMarked(t, busySession, true, "after the recovered walk stopped")
	rig.wantTupleKeys(t, "after the recovered walk stopped",
		map[string]int{busyPlacedKeys: done, busyOpenKeys: busySessionTuples - done})
	if notes := rig.notesOn(t, busyPlacedNotes); notes != 0 {
		t.Errorf("the stopped walk wrote %d notes, want none", notes)
	}
}

func TestARestrictedRequestRetriesDeadlockAndTransactionYieldsButStopsQueryCancellation(t *testing.T) {
	t.Parallel()
	rig := newBusySessionRig(t, busySessionFilled(t), testServerOptions{})
	if response := rig.send(rig.whoami(t, "placed"), goOnStepping); response.Code != http.StatusOK {
		t.Fatalf("the initial public request answered %d %s, want 200", response.Code, response.Body.String())
	}
	rig.makePrivate(t, busySealedProject)
	steps, updated := 0, 0
	var stopped store.SessionTuplesState
	response := rig.send(rig.note(t, "placed", busyPlacedNotes), func(state store.SessionTuplesState) error {
		steps++
		updated += state.Updated
		stopped = state
		code := pgerrcode.QueryCanceled
		if steps == 1 {
			code = pgerrcode.DeadlockDetected
		} else if steps == 2 {
			code = "25P04"
		}
		return fmt.Errorf("the canonical step gave way: %w", &pgconn.PgError{Severity: "ERROR", Code: code})
	})
	if response.Code != http.StatusServiceUnavailable || gateRefusalOf(response).Code != "TRANSACTION_TIMEOUT" ||
		steps != 3 || !stopped.Marked || stopped.Done != int64(updated) {
		t.Fatalf("the request answered %d %s after %d steps at %+v, want 503 TRANSACTION_TIMEOUT after three committed steps", response.Code, response.Body.String(), steps, stopped)
	}
	rig.wantMarked(t, busySession, true, "after the query-cancelled request")
	rig.wantTupleKeys(t, "after the query-cancelled request",
		map[string]int{busyPlacedKeys: updated, busyOpenKeys: busySessionTuples - updated})
	if notes := rig.notesOn(t, busyPlacedNotes); notes != 0 {
		t.Errorf("the query-cancelled request wrote %d notes, want none", notes)
	}
}
