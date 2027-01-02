//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestANamedTokenGivesItsSessionItsProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	testserver.SeedSessionProjects(t, rig.Database, apitest.BrokerTestProject, "SOLO")
	caller := testserver.NewBrokerCaller(t)

	rig.Broker.Says("named-token", apitest.LiveNamedToken(caller.Jkt))
	testserver.PresentWhoami(t, rig, caller, "named-token")
	testserver.WantSessionUse(t, rig.Database, apitest.BrokerTestSession, apitest.BrokerTestProject, "broker", apitest.BrokerTestPerson, apitest.BrokerTestProject)

	worker := apitest.LiveJobNamedToken(caller.Jkt)
	worker.Session = "ses_worker"
	rig.Broker.Says("worker-token", worker)
	testserver.PresentWhoami(t, rig, caller, "worker-token")
	testserver.WantSessionUse(t, rig.Database, "ses_worker", apitest.BrokerTestProject, "broker", "", apitest.BrokerTestProject)

	full := apitest.PersonScopedTokenAnswer(caller.Jkt)
	full.Session, full.Projects = "ses_full_member", []string{"SOLO"}
	rig.Broker.Says("full-members-token", full)
	testserver.PresentWhoami(t, rig, caller, "full-members-token")
	testserver.WantSessionUse(t, rig.Database, "ses_full_member", "", "", apitest.BrokerTestPerson, "SOLO")

	early := apitest.LiveNamedToken(caller.Jkt)
	early.Session, early.Projects = "ses_early", []string{"LATE"}
	rig.Broker.Says("early-token", early)
	testserver.PresentWhoami(t, rig, caller, "early-token")
	testserver.WantSessionUse(t, rig.Database, "ses_early", "", "", apitest.BrokerTestPerson, "LATE")
	testserver.SeedSessionProjects(t, rig.Database, "LATE")
	testserver.PresentWhoami(t, rig, caller, "early-token")
	testserver.WantSessionUse(t, rig.Database, "ses_early", "LATE", "broker", apitest.BrokerTestPerson, "LATE")

	withoutList := func(session, after, want string) {
		t.Helper()
		var used string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select used_without_list_by::text from agent_sessions where id = $1`, session).Scan(&used); err != nil || used != want {
			t.Errorf("after %s the session %s was used without a list by %s (%v), want %s", after, session, used, err, want)
		}
	}
	for _, token := range []struct {
		name             string
		projects, issued []string
		without          string
	}{
		{"a token that lost one of its two projects", []string{"SOLO"}, []string{apitest.BrokerTestProject, "SOLO"}, "{}"},
		{"a token that lost its last project", []string{}, []string{"SOLO"}, "{}"},
		{"a token that never listed a project", []string{}, nil, "{" + apitest.BrokerTestPerson + "}"},
	} {
		answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
		answer.Session, answer.Projects, answer.IssuedProjects = "ses_loses", token.projects, token.issued
		rig.Broker.Says(token.name, answer)
		testserver.PresentWhoami(t, rig, caller, token.name)
		testserver.WantSessionUse(t, rig.Database, "ses_loses", "", "", apitest.BrokerTestPerson, apitest.BrokerTestProject, "SOLO")
		withoutList("ses_loses", token.name, token.without)
	}
	if err := core.ServerRecordNamedSessionForTest(rig.Served.Server, t.Context(), model.Actor{
		Owner: new(apitest.BrokerTestPerson), Credential: &model.Credential{LostProjects: []string{"SOLO"}},
	}, "ses_named"); err != nil {
		t.Fatal(err)
	}
	withoutList("ses_named", "a credential that lost its last project named it", "{}")
}

func TestAMessageKeepsNoProjectWhenItsSessionGetsOneLater(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	apitest.SeedExec(t, rig.Database, "the start of the messages' key fill", `insert into key_fills (table_name, started_at) values ('messages', now())
		on conflict (table_name) do update set started_at = excluded.started_at`)
	caller := testserver.NewBrokerCaller(t)
	early := apitest.LiveNamedToken(caller.Jkt)
	early.Session, early.Projects = "ses_placed_later", []string{"LATE"}
	rig.Broker.Says("early-token", early)
	write := func(body string) {
		t.Helper()
		apitest.SeedExec(t, rig.Database, "the message "+body, `insert into messages (author, body, target)
			values (jsonb_build_object('kind', 'session', 'id', $1::text), $2, 'session:ses_asked')`, early.Session, body)
	}
	want := func(body, project string) {
		t.Helper()
		var stored, owner *string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select project_key, owner from messages where body = $1`, body).Scan(&stored, &owner); err != nil {
			t.Fatalf("read the message %q: %v", body, err)
		}
		if core.Deref(stored) != project || project == "" && owner == nil {
			t.Errorf("the message %q has the project %q and the owner %q, want the project %q and an owner where it has none", body, core.Deref(stored), core.Deref(owner), project)
		}
	}

	testserver.PresentWhoami(t, rig, caller, "early-token")
	testserver.WantSessionUse(t, rig.Database, early.Session, "", "", apitest.BrokerTestPerson, "LATE")
	write("before")
	want("before", "")

	testserver.SeedSessionProjects(t, rig.Database, "LATE")
	testserver.PresentWhoami(t, rig, caller, "early-token")
	testserver.WantSessionUse(t, rig.Database, early.Session, "LATE", "broker", apitest.BrokerTestPerson, "LATE")
	write("after")
	want("before", "")
	want("after", "LATE")
}

func TestASessionKeepsItsFirstProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	testserver.SeedSessionProjects(t, rig.Database, apitest.BrokerTestProject, "OTHER")
	caller := testserver.NewBrokerCaller(t)

	rig.Broker.Says("first-token", apitest.LiveNamedToken(caller.Jkt))
	testserver.PresentWhoami(t, rig, caller, "first-token")
	moved := apitest.LiveNamedToken(caller.Jkt)
	moved.Projects = []string{"OTHER"}
	rig.Broker.Says("second-token", moved)
	testserver.PresentWhoami(t, rig, caller, "second-token")
	testserver.WantSessionUse(t, rig.Database, apitest.BrokerTestSession, apitest.BrokerTestProject, "broker", apitest.BrokerTestPerson, apitest.BrokerTestProject, "OTHER")
}

func TestALimitedMembersSingleProjectTokenGivesItsSessionItsProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	testserver.SeedSessionProjects(t, rig.Database, apitest.BrokerTestProject, "SOLO")
	for email, kind := range map[string]string{"carol": "restricted", "dave": "full", "erin": "full"} {
		apitest.SeedExec(t, rig.Database, "member "+email, `insert into people (email, member_kind) values ($1, $2) on conflict (email) do update set member_kind = excluded.member_kind`, email, kind)
	}
	issue := testserver.CreateProjectIssue(t, rig.Handler, apitest.BrokerTestProject, "An issue that sessions comment on", "")
	token := func(login string) string {
		apitest.SeedExec(t, rig.Database, login+"'s project access", `insert into project_access (project_key, principal_kind, principal, added_by)
			values ($1, 'person', $2, '{"kind":"user","id":"alice"}') on conflict do nothing`, apitest.BrokerTestProject, login)
		minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
			"name": "agent", "projects": []string{apitest.BrokerTestProject},
		}, login)
		if minted.Code != http.StatusCreated {
			t.Fatalf("mint %s's token: %d %s", login, minted.Code, minted.Body.String())
		}
		return apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	}
	carol, dave, erin := token("carol"), token("dave"), token("erin")
	answers := func(status int, session, token string) {
		t.Helper()
		response := apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "A note.", "actor": model.Actor{Kind: "session", ID: session}}, token)
		if response.Code != status {
			t.Fatalf("comment as %s: status=%d body=%s, want %d", session, response.Code, response.Body.String(), status)
		}
	}
	comment := func(session, token string) {
		t.Helper()
		answers(http.StatusCreated, session, token)
	}
	refused := func(session, token string) {
		t.Helper()
		answers(http.StatusForbidden, session, token)
	}

	comment("ses_of_carol", carol)
	testserver.WantSessionUse(t, rig.Database, "ses_of_carol", apitest.BrokerTestProject, "personal", "carol", apitest.BrokerTestProject)
	comment("ses_of_carol", carol)
	testserver.WantSessionUse(t, rig.Database, "ses_of_carol", apitest.BrokerTestProject, "personal", "carol", apitest.BrokerTestProject)
	refused("ses_of_carol", dave)
	testserver.WantSessionUse(t, rig.Database, "ses_of_carol", apitest.BrokerTestProject, "personal", "carol", apitest.BrokerTestProject)

	comment("ses_of_dave", dave)
	testserver.WantSessionUse(t, rig.Database, "ses_of_dave", "", "", "dave", apitest.BrokerTestProject)
	refused("ses_of_dave", carol)
	testserver.WantSessionUse(t, rig.Database, "ses_of_dave", "", "", "dave", apitest.BrokerTestProject)
	comment("ses_of_two", dave)
	comment("ses_of_two", erin)
	testserver.WantSessionUse(t, rig.Database, "ses_of_two", "", "", "", apitest.BrokerTestProject)

	caller := testserver.NewBrokerCaller(t)
	limited := apitest.PersonScopedTokenAnswer(caller.Jkt)
	limited.Person, limited.Session, limited.Projects = "carol", "ses_broker_of_carol", []string{"SOLO"}
	rig.Broker.Says("carols-broker-token", limited)
	testserver.PresentWhoami(t, rig, caller, "carols-broker-token")
	testserver.WantSessionUse(t, rig.Database, "ses_broker_of_carol", "SOLO", "broker", "carol", "SOLO")

	comment("ses_of_dave_before_limit", dave)
	testserver.WantSessionUse(t, rig.Database, "ses_of_dave_before_limit", "", "", "dave", apitest.BrokerTestProject)
	full := apitest.PersonScopedTokenAnswer(caller.Jkt)
	full.Person, full.Session, full.Projects = "dave", "ses_broker_of_dave", []string{"SOLO"}
	rig.Broker.Says("daves-broker-token", full)
	testserver.PresentWhoami(t, rig, caller, "daves-broker-token")
	testserver.WantSessionUse(t, rig.Database, "ses_broker_of_dave", "", "", "dave", "SOLO")

	apitest.SeedExec(t, rig.Database, "make dave a limited member", `update people set member_kind = 'restricted' where email = 'dave'`)
	testserver.PresentWhoami(t, rig, caller, "daves-broker-token")
	testserver.WantSessionUse(t, rig.Database, "ses_broker_of_dave", "SOLO", "broker", "dave", "SOLO")
	comment("ses_of_dave_before_limit", dave)
	testserver.WantSessionUse(t, rig.Database, "ses_of_dave_before_limit", apitest.BrokerTestProject, "personal", "dave", apitest.BrokerTestProject)
	refused("ses_of_two", dave)
	testserver.WantSessionUse(t, rig.Database, "ses_of_two", "", "", "", apitest.BrokerTestProject)
}

func TestACredentialThatOnlyNamesASessionCountsAsAUser(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	testserver.SeedSessionProjects(t, rig.Database, apitest.BrokerTestProject)
	issue := testserver.CreateProjectIssue(t, rig.Handler, apitest.BrokerTestProject, "An issue that a person pins", "")
	person := apitest.MintPersonalToken(t, rig.Handler, "alice", "person", []string{model.ScopePerson}).Token
	pin := func(session string, input map[string]any, target string) {
		t.Helper()
		input["pinned"] = true
		response := apitest.AgentRequest(t, rig.Handler, http.MethodPut, target, input, person)
		if response.Code != http.StatusOK {
			t.Fatalf("pin the issue through %s: status=%d body=%s", session, response.Code, response.Body.String())
		}
	}
	state := "/api/v1/me/issues/" + issue + "/state"
	pin("ses_in_query", map[string]any{}, state+"?session=ses_in_query")
	testserver.WantSessionUse(t, rig.Database, "ses_in_query", "", "", "alice")
	pin("ses_in_body", map[string]any{"actor": model.Actor{Kind: "session", ID: "ses_in_body"}}, state)
	testserver.WantSessionUse(t, rig.Database, "ses_in_body", "", "", "alice")

	comment := apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "A note.", "actor": model.Actor{Kind: "session", ID: "ses_in_body"}, "mentions": []map[string]string{{"target": "session:ses_addressed"}},
	}, person)
	if comment.Code != http.StatusCreated {
		t.Fatalf("mention a session: status=%d body=%s", comment.Code, comment.Body.String())
	}
	var used bool
	if err := rig.Database.Pool.QueryRow(context.Background(), `select exists (select from agent_sessions where id = 'ses_addressed')`).Scan(&used); err != nil || used {
		t.Errorf("a mention of a session made its row (%t, %v), want none: to address a session is not to use it", used, err)
	}
}

func TestAPersonlessCredentialPermanentlyEndsASessionsSolePerson(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	testserver.SeedSessionProjects(t, rig.Database, apitest.BrokerTestProject)
	caller := testserver.NewBrokerCaller(t)
	first := apitest.LiveNamedToken(caller.Jkt)
	rig.Broker.Says("person-first", first)
	testserver.PresentWhoami(t, rig, caller, "person-first")
	testserver.WantSessionUse(t, rig.Database, apitest.BrokerTestSession, apitest.BrokerTestProject, "broker", apitest.BrokerTestPerson, apitest.BrokerTestProject)
	worker := apitest.LiveJobNamedToken(caller.Jkt)
	worker.Session = apitest.BrokerTestSession
	rig.Broker.Says("personless-next", worker)
	testserver.PresentWhoami(t, rig, caller, "personless-next")
	testserver.WantSessionUse(t, rig.Database, apitest.BrokerTestSession, apitest.BrokerTestProject, "broker", "", apitest.BrokerTestProject)
	testserver.PresentWhoami(t, rig, caller, "person-first")
	testserver.WantSessionUse(t, rig.Database, apitest.BrokerTestSession, apitest.BrokerTestProject, "broker", "", apitest.BrokerTestProject)
}

func TestSessionUseBookkeepingDoesNotCommitAKeyedContentWrite(t *testing.T) {
	t.Parallel()
	var rig *testserver.KeyedRig
	rig = testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		actor, _, err := rig.Server.OptionalActor(r)
		if err != nil {
			t.Error(err)
			return
		}
		ctx := core.RequestWithViewer(r, actor).Context()
		if err := core.ServerRecordNamedSessionForTest(rig.Server.Server, ctx, model.Actor{
			Owner: new("alice"), Credential: &model.Credential{TokenID: "personal-session-writer"},
		}, "metadata-before-content"); err != nil {
			t.Error(err)
			return
		}
		if run == 1 {
			core.WriteJSON(w, http.StatusInternalServerError, core.ErrorBody{Code: "BEFORE_CONTENT", Error: "the content write did not run"})
			return
		}
		testserver.AnswerRun(run, w, r)
	})
	if first := rig.Send(t, "session", nil, "alice", "session-use-only"); first.Code != http.StatusInternalServerError {
		t.Fatalf("first request: %d %s", first.Code, first.Body.String())
	}
	testserver.WantSessionUse(t, rig.Database, "metadata-before-content", "", "", "alice")
	if again := rig.Send(t, "session", nil, "alice", "session-use-only"); again.Code != http.StatusCreated || apitest.Replayed(again) || rig.Runs.Load() != 2 {
		t.Fatalf("retry after metadata alone: %d %s, runs=%d; want the content request to run", again.Code, again.Body.String(), rig.Runs.Load())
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
	case strings.Contains(data.SQL, "insert into public.agent_sessions") && len(data.Args) > 0 && data.Args[0] == apitest.BrokerTestSession:
		event = "record"
	case strings.Contains(data.SQL, "insert into user_issue_state"):
		event = "state"
	case strings.Contains(data.SQL, "insert into comments"):
		event = "comment"
	case strings.Contains(strings.Join(strings.Fields(data.SQL), " "), apitest.SettledRowStatement):
		event = "answer"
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
	for _, mode := range []string{"body writer", "query writer", "person-scope body writer", "person-scope answer"} {
		t.Run(mode, func(t *testing.T) {
			trace := &namedSessionOrderTrace{}
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Tracer: trace})
			testserver.SeedSessionProjects(t, rig.Database, apitest.BrokerTestProject)
			issue := testserver.CreateProjectIssue(t, rig.Handler, apitest.BrokerTestProject, "A named writer's transaction order", "")
			scopes := []string{}
			if mode != "body writer" {
				scopes = []string{model.ScopePerson}
			}
			token := apitest.MintPersonalToken(t, rig.Handler, "alice", mode, scopes).Token
			method, target := http.MethodPost, "/api/v1/issues/"+issue+"/comments"
			input := map[string]any{"body": "A note.", "actor": model.Actor{Kind: "session", ID: apitest.BrokerTestSession}}
			want, content := http.StatusCreated, "comment"
			if mode != "body writer" {
				method, target, want, content = http.MethodPut, "/api/v1/me/issues/"+issue+"/state", http.StatusOK, "state"
				input = map[string]any{"pinned": true}
				if mode == "query writer" {
					target += "?session=" + apitest.BrokerTestSession
				} else {
					input["actor"] = model.Actor{Kind: "session", ID: apitest.BrokerTestSession}
				}
			}
			if mode == "person-scope answer" {
				ask := testserver.OpenAskAs(t, rig.Handler, issue, "the-asking-session", "Shall we?")
				method, target, want, content = http.MethodPost, "/api/v1/asks/"+ask+"/answer", http.StatusOK, "answer"
				input = map[string]any{"text": "Yes.", "expected_edited_at": nil, "actor": model.Actor{Kind: "session", ID: apitest.BrokerTestSession}}
			}
			ctx := context.WithValue(t.Context(), namedSessionOrderKey{}, true)
			response := httptest.NewRecorder()
			rig.Handler.ServeHTTP(response, apitest.BrokerRequest(t, method, target, input, "Bearer "+token, "").WithContext(ctx))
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
	trace := &apitest.ListReadStatements{}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Tracer: trace})
	testserver.SeedSessionProjects(t, rig.Database, apitest.BrokerTestProject)
	issue := testserver.CreateProjectIssue(t, rig.Handler, apitest.BrokerTestProject, "A cached named session use", "")
	token := apitest.MintPersonalToken(t, rig.Handler, "alice", "cached named session", nil).Token
	send := func() []apitest.ListReadStatement {
		t.Helper()
		request := apitest.BrokerRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "A note.", "actor": model.Actor{Kind: "session", ID: apitest.BrokerTestSession}}, "Bearer "+token, "")
		request = request.WithContext(context.WithValue(t.Context(), apitest.CountedRead{}, true))
		if response := rig.Serve(request); response.Code != http.StatusCreated {
			t.Fatalf("the named public use answered %d %s, want 201", response.Code, response.Body.String())
		}
		return trace.Take()
	}
	records := func(statements []apitest.ListReadStatement) int {
		return len(slices.DeleteFunc(statements, func(statement apitest.ListReadStatement) bool {
			return !strings.Contains(statement.Sql, "insert into public.agent_sessions")
		}))
	}
	if first := records(send()); first != 1 {
		t.Fatalf("the first named use sent %d records, want 1", first)
	}
	if later := records(send()); later != 0 {
		t.Fatalf("the remembered named use sent %d records, want none", later)
	}
}

func TestAUseWrittenAcrossAForgetIsNotRemembered(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	records := &rig.Served.SessionRecords
	const session = "ses_used_across_a_forget"
	remembered := func() bool {
		core.SessionRecordsMuForTest(records).Lock()
		defer core.SessionRecordsMuForTest(records).Unlock()
		_, held := core.SessionRecordsItemsForTest(records)[session]
		return held
	}
	use := func() error {
		return core.ServerRecordNamedSessionForTest(rig.Served.Server, context.WithoutCancel(t.Context()), model.Actor{
			Owner: new("alice"), Credential: &model.Credential{TokenID: "personal-session-writer"},
		}, session)
	}
	holder, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the other writer's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `insert into agent_sessions (id) values ($1)`, session); err != nil {
		t.Fatalf("write the session's row in the other transaction: %v", err)
	}
	used := make(chan error, 1)
	go func() { used <- use() }()
	testwait.Eventually(t, "the use waits on the other writer", func() bool {
		select {
		case err := <-used:
			t.Fatalf("the use answered %v before it waited on the other writer", err)
		default:
		}
		waiting, err := storetest.LockWaiters(t.Context(), holder)
		if err != nil {
			t.Fatalf("read whether the use waits: %v", err)
		}
		return waiting > 0
	})
	records.Forget()
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("end the other writer's transaction: %v", err)
	}
	if err := testwait.Receive(t, "the waiting use", used); err != nil {
		t.Fatalf("record the waiting use: %v", err)
	}
	if remembered() {
		t.Error("this process remembers a use that was written across a forget, want the next one recorded again")
	}
	if err := use(); err != nil {
		t.Fatalf("record the next use: %v", err)
	}
	if !remembered() {
		t.Error("this process does not remember a use that no forget crossed")
	}
}

// TestTheLaterOfTwoFirstUsesAtOneTimeIsRefused holds bob's request once Dispatch has read that nobody has the agent, lets the other
// person's request take it meanwhile, and lets bob's go on.
func TestTheLaterOfTwoFirstUsesAtOneTimeIsRefused(t *testing.T) {
	t.Parallel()
	const session, carol = "ses_of_two_at_once", "carol@example.com"
	for _, row := range []struct {
		name     string
		limited  bool
		status   int
		comments int64
	}{
		{"a full member signs the agent in", false, http.StatusOK, 0},
		{"a limited member's token names the agent", true, http.StatusCreated, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			asked := apitest.NewHeldStatement(t, "select "+access.SessionClosedToSQL("$1", "$2"))
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Tracer: asked})
			testserver.SeedSessionProjects(t, rig.Database, apitest.BrokerTestProject)
			issue := testserver.CreateProjectIssue(t, rig.Handler, apitest.BrokerTestProject, "An issue that two agents comment on", "")
			comment := func(token string) *http.Request {
				return apitest.BrokerRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
					map[string]any{"body": "A note.", "actor": apitest.NamedSession(session)}, "Bearer "+token, "")
			}
			bobs := comment(apitest.MintPersonalToken(t, rig.Handler, "bob", "bob's machine", []string{}).Token)
			var others *http.Request
			if row.limited {
				testserver.SeedMember(t, rig.Database, rig.Deps, carol, "restricted", apitest.BrokerTestProject)
				others = comment(apitest.MintListingToken(t, rig.Handler, carol, "carol's machine", []string{apitest.BrokerTestProject}))
			} else {
				caller := testserver.NewBrokerCaller(t)
				login := apitest.LiveNamedToken(caller.Jkt)
				login.Session = session
				rig.Broker.Says("alices-login", login)
				others = caller.Presenting(t, http.MethodGet, "/api/v2/me", "alices-login", nil)
			}

			asked.Armed.Store(true)
			answered := apitest.StartResultRequest(rig.Handler, bobs)
			testwait.Receive(t, "bob's request to read whose agent it names", asked.Reached)
			if first := rig.Serve(others); first.Code != row.status {
				t.Fatalf("the other person's request: %d %s, want %d", first.Code, first.Body, row.status)
			}
			asked.Let()
			apitest.RequireSessionOfAnotherPersonRefused(t, "bob's request", testwait.Receive(t, "the answer to bob's request", answered))
			if wrote := apitest.CountRows(t, rig.Database, `select count(*) from comments where author ->> 'id' = $1`, session); wrote != row.comments {
				t.Errorf("the agent wrote %d comments, want %d", wrote, row.comments)
			}
		})
	}
}

func TestASessionIDThatIsTooLongIsNotRemembered(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	records := &rig.Served.SessionRecords
	for _, session := range []struct {
		name string
		id   string
		held int
	}{{"the longest that is recorded", strings.Repeat("s", store.MaxSessionIDBytes), 1}, {"one byte more", strings.Repeat("t", store.MaxSessionIDBytes+1), 1}} {
		if err := core.ServerRecordNamedSessionForTest(rig.Served.Server, t.Context(), model.Actor{
			Owner: new("alice"), Credential: &model.Credential{TokenID: "personal-session-writer"},
		}, session.id); err != nil {
			t.Fatalf("%s: %v", session.name, err)
		}
		core.SessionRecordsMuForTest(records).Lock()
		held := len(core.SessionRecordsItemsForTest(records))
		core.SessionRecordsMuForTest(records).Unlock()
		if held != session.held {
			t.Errorf("after %s the server remembers %d sessions, want %d", session.name, held, session.held)
		}
	}
}
