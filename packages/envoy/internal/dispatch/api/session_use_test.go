package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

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

func TestAMessageKeepsNoProjectWhenItsSessionGetsOneLater(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	seedExec(t, rig.database, "the start of the messages' key fill", `insert into key_fills (table_name, started_at) values ('messages', now())
		on conflict (table_name) do update set started_at = excluded.started_at`)
	caller := newBrokerCaller(t)
	early := liveNamedToken(caller.jkt)
	early.Session, early.Projects = "ses_placed_later", []string{"LATE"}
	rig.broker.Says("early-token", early)
	write := func(body string) {
		t.Helper()
		seedExec(t, rig.database, "the message "+body, `insert into messages (author, body, target)
			values (jsonb_build_object('kind', 'session', 'id', $1::text), $2, 'person:alice')`, early.Session, body)
	}
	want := func(body, project string) {
		t.Helper()
		var stored, owner *string
		if err := rig.database.Pool.QueryRow(t.Context(), `select project_key, owner from messages where body = $1`, body).Scan(&stored, &owner); err != nil {
			t.Fatalf("read the message %q: %v", body, err)
		}
		if deref(stored) != project || project == "" && owner == nil {
			t.Errorf("the message %q has the project %q and the owner %q, want the project %q and an owner where it has none", body, deref(stored), deref(owner), project)
		}
	}

	presentWhoami(t, rig, caller, "early-token")
	wantSessionUse(t, rig.database, early.Session, "", "", brokerTestPerson, "LATE")
	write("before")
	want("before", "")

	seedSessionProjects(t, rig.database, "LATE")
	presentWhoami(t, rig, caller, "early-token")
	wantSessionUse(t, rig.database, early.Session, "LATE", "broker", brokerTestPerson, "LATE")
	write("after")
	want("before", "")
	want("after", "LATE")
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
		ctx := requestWithViewer(r, actor).Context()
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
	case strings.Contains(data.SQL, "insert into public.agent_sessions") && len(data.Args) > 0 && data.Args[0] == brokerTestSession:
		event = "record"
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

func TestANamedSessionsUseIsRecordedBeforeItsContent(t *testing.T) {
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
			input := map[string]any{"body": "A note.", "actor": model.Actor{Kind: "session", ID: brokerTestSession}}
			want, content := http.StatusCreated, "comment"
			if mode != "body writer" {
				method, target, want, content = http.MethodPut, "/api/v1/me/issues/"+issue+"/state", http.StatusOK, "state"
				input = map[string]any{"pinned": true}
				if mode == "query writer" {
					target += "?session=" + brokerTestSession
				} else {
					input["actor"] = model.Actor{Kind: "session", ID: brokerTestSession}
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
			if record, written := slices.Index(events, "record"), slices.Index(events, content); record < 0 || written <= record {
				t.Fatalf("the mounted %s ran %v, want record, then %s", mode, events, content)
			}

		})
	}
}

func TestARememberedSessionUseIsNotRecordedAgain(t *testing.T) {
	t.Parallel()
	trace := &listReadStatements{}
	rig := newBrokerTokenRigOn(t, testServerOptions{tracer: trace})
	seedSessionProjects(t, rig.database, brokerTestProject)
	issue := createProjectIssue(t, rig.handler, brokerTestProject, "A cached named session use", "")
	token := mintPersonalToken(t, rig.handler, "alice", "cached named session", nil).Token
	send := func() []listReadStatement {
		t.Helper()
		request := brokerRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "A note.", "actor": model.Actor{Kind: "session", ID: brokerTestSession}}, "Bearer "+token, "")
		request = request.WithContext(context.WithValue(t.Context(), countedRead{}, true))
		if response := rig.serve(request); response.Code != http.StatusCreated {
			t.Fatalf("the named public use answered %d %s, want 201", response.Code, response.Body.String())
		}
		return trace.take()
	}
	records := func(statements []listReadStatement) int {
		return len(slices.DeleteFunc(statements, func(statement listReadStatement) bool {
			return !strings.Contains(statement.sql, "insert into public.agent_sessions")
		}))
	}
	if first := records(send()); first != 1 {
		t.Fatalf("the first named use sent %d records, want 1", first)
	}
	if later := records(send()); later != 0 {
		t.Fatalf("the remembered named use sent %d records, want none", later)
	}
}
