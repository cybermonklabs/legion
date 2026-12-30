package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	useWriteRefused  = "write refused"
	useCommitRefused = "commit refused"
	useRowHeld       = "row held"
)

func holdSessionUse(t *testing.T, database *store.Store, session string) (release func()) {
	t.Helper()
	hold, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the row of %s: %v", session, err)
	}
	release = sync.OnceFunc(func() { _ = hold.Rollback(context.Background()) })
	testcleanup.Add(t, release)
	if _, err := store.RecordSessionUse(t.Context(), hold, store.SessionUse{Session: session}); err != nil {
		t.Fatalf("hold the first use of %s: %v", session, err)
	}
	return release
}

func breakSessionUse(t *testing.T, database *store.Store, fault, session string) (mend func()) {
	t.Helper()
	switch fault {
	case useWriteRefused:
		seedExec(t, database, "refuse each write of a session's use", `alter table agent_sessions add constraint test_use_refused check (false) not valid`)
		return sync.OnceFunc(func() {
			seedExec(t, database, "take the writes of a session's use again", `alter table agent_sessions drop constraint test_use_refused`)
		})
	case useCommitRefused:
		seedExec(t, database, "refuse each commit of a session's use", `
			create function test_use_commit_refused() returns trigger language plpgsql as $$
			begin raise exception 'the commit of a session''s use is refused'; end $$;
			create constraint trigger test_use_commit_refused after insert or update on agent_sessions
				deferrable initially deferred for each row execute function test_use_commit_refused();
		`)
		return sync.OnceFunc(func() {
			seedExec(t, database, "take the commits of a session's use again", `drop function test_use_commit_refused() cascade`)
		})
	case useRowHeld:
		return holdSessionUse(t, database, session)
	}
	t.Fatalf("unknown fault %q", fault)
	return nil
}

func TestSessionTransportUseFailureKeepsKnownPublicBehavior(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	rig := newBrokerTokenRigOn(t, testServerOptions{clock: clocktest.New(time.Now()), logger: logger})
	seedSessionProjects(t, rig.database, brokerTestProject)
	issue := createProjectIssue(t, rig.handler, brokerTestProject, "An issue that sessions write on", "")
	caller := newBrokerCaller(t)
	agent := mintPersonalToken(t, rig.handler, "alice", "agent", nil).Token
	person := mintPersonalToken(t, rig.handler, "alice", "person", []string{model.ScopePerson}).Token
	seedExec(t, rig.database, "hold both tokens to one project", `update agent_tokens set projects = array[$1::text] where owner = 'alice'`, brokerTestProject)

	proving := func(t *testing.T, method, path, session string, body any) *http.Request {
		t.Helper()
		answer := liveNamedToken(caller.jkt)
		answer.Session = session
		rig.broker.Says("token-of-"+session, answer)
		return caller.presenting(t, method, path, "token-of-"+session, body)
	}
	comments, state := "/api/v1/issues/"+issue+"/comments", "/api/v1/me/issues/"+issue+"/state"
	named := func(session string) model.Actor { return model.Actor{Kind: "session", ID: session} }
	const (
		countTies     = `select count(*) from session_owners where session_id = $1 and login = 'alice'`
		countComments = `select count(*) from comments where author ->> 'kind' = 'session' and author ->> 'id' = $1`
		countPins     = `select count(*) from user_issue_state where login = 'alice' and pinned and $1::text <> ''`
	)

	sequence := 0
	for _, operation := range []struct {
		name          string
		request       func(t *testing.T, session string) *http.Request
		want          int
		wrote         string
		proven, posts bool
	}{
		{name: "broker proof", want: http.StatusOK, wrote: countTies, proven: true, request: func(t *testing.T, session string) *http.Request {
			return proving(t, http.MethodGet, "/api/v1/whoami", session, nil)
		}},
		{name: "broker writer", want: http.StatusCreated, wrote: countComments, proven: true, posts: true, request: func(t *testing.T, session string) *http.Request {
			return proving(t, http.MethodPost, comments, session, map[string]any{"body": "A note."})
		}},
		{name: "body writer", want: http.StatusCreated, wrote: countComments, posts: true, request: func(t *testing.T, session string) *http.Request {
			return brokerRequest(t, http.MethodPost, comments, map[string]any{"body": "A note.", "actor": named(session)}, "Bearer "+agent, "")
		}},
		{name: "query writer", want: http.StatusOK, wrote: countPins, request: func(t *testing.T, session string) *http.Request {
			return brokerRequest(t, http.MethodPut, state+"?session="+session, map[string]any{"pinned": true}, "Bearer "+person, "")
		}},
		{name: "person-scope body writer", want: http.StatusOK, wrote: countPins, request: func(t *testing.T, session string) *http.Request {
			return brokerRequest(t, http.MethodPut, state, map[string]any{"pinned": true, "actor": named(session)}, "Bearer "+person, "")
		}},
	} {
		for _, fault := range []string{useWriteRefused, useCommitRefused, useRowHeld} {
			t.Run(operation.name+"/"+fault, func(t *testing.T) {
				sequence++
				session, control := fmt.Sprintf("ses_unrecorded_%d", sequence), fmt.Sprintf("ses_recorded_%d", sequence)
				unpin := func() {
					seedExec(t, rig.database, "unpin the issue", `update user_issue_state set pinned = false where login = 'alice'`)
				}
				unpin()
				recorded := rig.serve(operation.request(t, control))
				if wrote := countRows(t, rig.database, operation.wrote, control); recorded.Code != operation.want || wrote != 1 {
					t.Fatalf("with its use recorded the request answered %d %s and left %d of its own rows, want %d and 1", recorded.Code, recorded.Body.String(), wrote, operation.want)
				}
				unpin()
				mend := breakSessionUse(t, rig.database, fault, session)
				defer mend()

				var response *httptest.ResponseRecorder
				request := operation.request(t, session)
				testwait.Returns(t, "the request to answer while its use cannot be recorded", func() { response = rig.serve(request) })
				if response.Code != recorded.Code {
					t.Fatalf("with its use unrecorded the request answered %d %s, want the %d of a recorded one", response.Code, response.Body.String(), recorded.Code)
				}
				if got, want := withoutGenerated(response.Body.String(), session), withoutGenerated(recorded.Body.String(), control); got != want {
					t.Errorf("with its use unrecorded the request answered %s, want the answer of a recorded one, %s", got, want)
				}
				wantWrote, wantTies := int64(1), int64(1)
				if fault == useRowHeld {
					wantTies = 0
					if operation.wrote == countTies {
						wantWrote = 0
					}
				}
				if wrote := countRows(t, rig.database, operation.wrote, session); wrote != wantWrote {
					t.Errorf("with its use unrecorded the request left %d of its own rows, want %d", wrote, wantWrote)
				}
				if ties := countRows(t, rig.database, countTies, session); operation.proven && ties != wantTies {
					t.Errorf("the proven session has %d ties to its person, want %d", ties, wantTies)
				}
				if rows := countRows(t, rig.database, `select count(*) from agent_sessions where id = $1`, session); rows != 0 {
					t.Fatalf("the session has %d rows, so its use did not fail", rows)
				}
				if !slices.ContainsFunc(strings.Split(logged.String(), "\n"), func(line string) bool {
					return strings.Contains(line, "level=WARN") && strings.Contains(line, session)
				}) {
					t.Errorf("no warning names the session %s, whose use is unrecorded", session)
				}

				mend()
				if again := rig.serve(operation.request(t, session)); again.Code != operation.want {
					t.Fatalf("the next request answered %d %s, want %d", again.Code, again.Body.String(), operation.want)
				}
				row := readSessionUse(t, rig.database, session)
				if !slices.Equal(row.projects, []string{brokerTestProject}) {
					t.Errorf("the next request recorded the projects %v, want %s", row.projects, brokerTestProject)
				}
				if (operation.proven && fault != useRowHeld || operation.posts) && row.person != nil {
					t.Errorf("a session whose first use went unrecorded names %s as its only user, want nobody", *row.person)
				}
				if ties := countRows(t, rig.database, countTies, session); operation.proven && ties != 1 {
					t.Errorf("after the next request the proven session has %d ties to its person, want 1", ties)
				}
			})
		}
	}

	t.Run("a failed tie still refuses", func(t *testing.T) {
		const session = "ses_untied"
		seedExec(t, rig.database, "refuse each tie of a session", `alter table session_owners add constraint test_tie_refused check (false) not valid`)
		defer seedExec(t, rig.database, "take the ties of a session again", `alter table session_owners drop constraint test_tie_refused`)
		response := rig.serve(proving(t, http.MethodPost, comments, session, map[string]any{"body": "A note."}))
		if response.Code != http.StatusInternalServerError {
			t.Errorf("a request whose tie fails answered %d %s, want 500", response.Code, response.Body.String())
		}
		if wrote := countRows(t, rig.database, countComments, session); wrote != 0 {
			t.Errorf("a request whose tie failed wrote %d comments, want none", wrote)
		}
		wantSessionUse(t, rig.database, session, brokerTestProject, "broker", "alice", brokerTestProject)
	})
}

func TestAnUnrecordedSessionUseIsRefusedUnlessTheDeploymentIsKnownPublic(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	seedSessionProjects(t, rig.database, brokerTestProject, "OTHER")
	issue := createProjectIssue(t, rig.handler, brokerTestProject, "An issue that a session writes on", "")
	caller := newBrokerCaller(t)
	request := func(t *testing.T, session string) *http.Request {
		t.Helper()
		answer := liveNamedToken(caller.jkt)
		answer.Session = session
		rig.broker.Says("token-of-"+session, answer)
		return caller.presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", "token-of-"+session, map[string]any{"body": "A note."})
	}
	const written = `select (select count(*) from comments where author ->> 'id' = $1) + (select count(*) from session_owners where session_id = $1)`
	for index, mode := range []struct{ name, begin, end string }{
		{"a private project", `update projects set visibility = 'private', owner = 'alice' where key = 'OTHER'`, `update projects set visibility = 'public' where key = 'OTHER'`},
		{"a limited member", `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`, `update people set member_kind = 'full' where email = 'limited@example.com'`},
		{
			"a closing project",
			`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('OTHER', 1, 'preparing', 'alice', now())`,
			`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('OTHER', 2, 'cancelled', 'alice', now())`,
		},
		{"an unread status", `alter table project_privacy_preparations rename to test_unread_preparations`, `alter table test_unread_preparations rename to project_privacy_preparations`},
	} {
		t.Run(mode.name, func(t *testing.T) {
			mend := breakSessionUse(t, rig.database, useWriteRefused, "")
			defer mend()
			seedExec(t, rig.database, "begin "+mode.name, mode.begin)
			refused := fmt.Sprintf("ses_refused_%d", index)
			response := rig.serve(request(t, refused))
			if response.Code != http.StatusServiceUnavailable {
				t.Errorf("with %s an unrecorded use answered %d %s, want retryable 503", mode.name, response.Code, response.Body.String())
			}
			if rows := countRows(t, rig.database, written, refused); rows != 0 {
				t.Errorf("with %s a refused use left %d rows, want none", mode.name, rows)
			}
			seedExec(t, rig.database, "end "+mode.name, mode.end)
			if public := rig.serve(request(t, fmt.Sprintf("ses_public_%d", index))); public.Code != http.StatusCreated {
				t.Errorf("after %s ended the same fault answered %d %s, want 201", mode.name, public.Code, public.Body.String())
			}
		})
	}
	t.Run("a held row is waited for", func(t *testing.T) {
		const session = "ses_waits"
		seedExec(t, rig.database, "make another project private", `update projects set visibility = 'private', owner = 'alice' where key = 'OTHER'`)
		release := holdSessionUse(t, rig.database, session)
		waiting := request(t, session)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- rig.serve(waiting) }()
		testwait.Quiet(t, "the answer of a request whose session row is held", answered, time.Second,
			"a wait that ends at the public bound leaves no lock or statement that tells it from this one")
		release()
		if response := testwait.Receive(t, "the request once the row is free", answered); response.Code != http.StatusCreated {
			t.Fatalf("the request answered %d %s once the row was free, want 201", response.Code, response.Body.String())
		}
		wantSessionUse(t, rig.database, session, brokerTestProject, "broker", "alice", brokerTestProject)
	})
	source := createProjectIssue(t, rig.handler, brokerTestProject, "An issue whose suggestion names a session", "")
	for _, wait := range []struct {
		name       string
		hold       func(ctx context.Context, tx pgx.Tx, session string) error
		publicRows int64
		publicUser string
	}{
		{"a named session", func(ctx context.Context, tx pgx.Tx, session string) error {
			_, err := tx.Exec(ctx, `
				insert into write_suggestions (source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id)
				values ('issue', $1, 'user', 'alice', 'related', 1, 'session', $2)`, source, session)
			return err
		}, 2, ""},
		{"a tie", func(ctx context.Context, tx pgx.Tx, session string) error {
			token := liveNamedToken(caller.jkt)
			token.Session = session
			proven := canonicalUseAnswer(token).SessionUse
			if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
				return store.AsOwner(ctx, tx, store.OwnerRecordsSessionUse, func(tx pgx.Tx) error {
					_, _, err := store.RecordProvenSessionUse(ctx, tx, store.SessionUse{
						Session: session, Person: "alice", Project: brokerTestProject, Projects: []string{brokerTestProject}, Broker: true,
					}, *proven, false)
					return err
				})
			}); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `lock table session_owners in share mode`)
			return err
		}, 1, "alice"},
	} {
		t.Run(wait.name+" cannot outlive the transaction bound", func(t *testing.T) {
			for _, restricted := range []bool{false, true} {
				t.Run(fmt.Sprintf("restricted=%t", restricted), func(t *testing.T) {
					visibility, rows, user := "public", wait.publicRows, wait.publicUser
					if restricted {
						visibility, rows, user = "private", 0, "alice"
					}
					seedExec(t, rig.database, "set whether the deployment is restricted",
						`update projects set visibility = $1, owner = 'alice' where key = 'OTHER'`, visibility)
					session := fmt.Sprintf("ses_%s_waits_%t", strings.ReplaceAll(wait.name, " ", "_"), restricted)
					hold, err := rig.database.Pool.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					release := sync.OnceFunc(func() { _ = hold.Rollback(context.Background()) })
					defer release()
					if err := wait.hold(t.Context(), hold, session); err != nil {
						t.Fatal(err)
					}
					waiting := request(t, session)
					answered := make(chan *httptest.ResponseRecorder, 1)
					go func() { answered <- rig.serve(waiting) }()
					limit := time.NewTimer(sessionUseTimeout + serverTransactionBound + time.Second)
					defer limit.Stop()
					select {
					case response := <-answered:
						if restricted {
							if refusal := decodeBody[refusedWrite](t, response); response.Code != http.StatusServiceUnavailable || refusal.Code != "TRANSACTION_TIMEOUT" {
								t.Fatalf("the restricted request answered %d %s, want retryable 503 TRANSACTION_TIMEOUT", response.Code, response.Body.String())
							}
						} else if response.Code != http.StatusCreated {
							t.Fatalf("the public request answered %d %s, want 201", response.Code, response.Body.String())
						}
					case <-limit.C:
						t.Fatal("the request still waits after its bounded transaction should have ended")
					}
					if left := countRows(t, rig.database, written, session); left != rows {
						t.Fatalf("the request left %d comments and ties, want %d", left, rows)
					}
					release()
					if response := rig.serve(request(t, session)); response.Code != http.StatusCreated {
						t.Fatalf("the retry once the lock was free answered %d %s, want 201", response.Code, response.Body.String())
					}
					comments := countRows(t, rig.database, `select count(*) from comments where author ->> 'id' = $1`, session)
					if ties := countRows(t, rig.database, written, session) - comments; ties != 1 {
						t.Errorf("after the retry the session has %d ties to its person, want 1", ties)
					}
					wantSessionUse(t, rig.database, session, brokerTestProject, "broker", user, brokerTestProject)
				})
			}
		})
	}
}

func TestASessionUseThatGivesUpOnALockKeepsTheRequestsConnection(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	rig := newBrokerTokenRigOn(t, testServerOptions{clock: clocktest.New(time.Now()), logger: logger})
	seedSessionProjects(t, rig.database, brokerTestProject)
	issue := createProjectIssue(t, rig.handler, brokerTestProject, "An issue that a session writes on", "")
	const session = "ses_held"
	handler, pid := oneConnectionHandler(t, rig.deps)
	holdSessionUse(t, rig.database, session)
	request := brokerRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A note.", "actor": model.Actor{Kind: "session", ID: session}}, "Bearer agent-token", "")
	response := httptest.NewRecorder()
	testwait.Returns(t, "the request to answer while the row of its session stays held", func() { handler.ServeHTTP(response, request) })
	if response.Code != http.StatusCreated {
		t.Fatalf("the request answered %d %s, want 201", response.Code, response.Body.String())
	}
	if ended := logged.Lines(session); !strings.Contains(ended, pgerrcode.LockNotAvailable) {
		t.Errorf("the lines that name the session read %q, want its use ended by the lock bound (%s)", ended, pgerrcode.LockNotAvailable)
	}
	if comments := countRows(t, rig.database, `select count(*) from comments where author ->> 'id' = $1`, session); comments != 1 {
		t.Errorf("the request committed %d comments, want 1", comments)
	}
	if open := countRows(t, rig.database, `select count(*) from pg_stat_activity where datname = current_database() and pid = $1`, pid); open != 1 {
		t.Error("the use that gave up closed the connection that the request runs on")
	}
}

func slowEventReads(t *testing.T, database *store.Store) (mend func()) {
	t.Helper()
	seedExec(t, database, "read the events slowly", `alter table events rename to test_events;
		create view events as select * from test_events where (select pg_sleep(60)) is not null;
		grant select on events to public`)
	return sync.OnceFunc(func() {
		seedExec(t, database, "read the events as before", `drop view events; alter table test_events rename to events`)
	})
}

// TestAFirstUseWhoseLookupOutlivesItsLimitIsNotRecorded: a first use looks for the session in the events, and PostgreSQL
// ends its transaction at the limit while the lookup still runs.
func TestAFirstUseWhoseLookupOutlivesItsLimitIsNotRecorded(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	seedSessionProjects(t, rig.database, brokerTestProject, "OTHER")
	caller := newBrokerCaller(t)
	stored := func(t *testing.T, when, session string, sessions, entered, own int64) {
		t.Helper()
		for query, want := range map[string]int64{
			`select count(*) from agent_sessions where id = $1`:                  sessions,
			`select count(*) from session_use_sessions where session_id = $1`:    entered,
			`select count(*) from session_use_own_records where session_id = $1`: own,
		} {
			if rows := countRows(t, rig.database, query, session); rows != want {
				t.Errorf("%s %q finds %d, want %d", when, query, rows, want)
			}
		}
	}
	for _, mode := range []struct {
		name, visibility, code string
		status                 int
	}{
		{"with another project private", "private", "TRANSACTION_TIMEOUT", http.StatusServiceUnavailable},
		{"with every project public", "public", "", http.StatusOK},
	} {
		t.Run("a request "+mode.name, func(t *testing.T) {
			seedExec(t, rig.database, "set whether the deployment is restricted", `update projects set visibility = $1, owner = 'alice' where key = 'OTHER'`, mode.visibility)
			session := "ses_looked_up_" + mode.visibility
			token := liveNamedToken(caller.jkt)
			token.Session = session
			rig.broker.Says("token-of-"+session, token)
			whoami := func() *httptest.ResponseRecorder {
				return rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/whoami", "token-of-"+session, nil))
			}
			mend := slowEventReads(t, rig.database)
			defer mend()
			if response := whoami(); response.Code != mode.status || gateRefusalOf(response).Code != mode.code {
				t.Errorf("while the lookup runs the request answered %d %s, want %d %s", response.Code, response.Body.String(), mode.status, mode.code)
			}
			stored(t, "after the limit", session, 0, 0, 0)
			mend()
			if response := whoami(); response.Code != http.StatusOK {
				t.Fatalf("the same request answered %d %s once the lookup was quick, want 200", response.Code, response.Body.String())
			}
			stored(t, "after the same request", session, 1, 1, 1)
		})
	}
	t.Run("a report of an edge listener", func(t *testing.T) {
		const session = "ses_looked_up_at_edge"
		report := func() (envoybus.SessionAccessAnswer, error) {
			return listenerSessionAccess(t.Context(), rig.database, nil, envoybus.SessionAccessRequest{Session: session, AtEdge: true, Credential: &envoybus.SessionCredential{
				Person: "alice", Projects: []string{brokerTestProject}, HeldTo: brokerTestProject, Broker: true,
			}}, nil)
		}
		mend := slowEventReads(t, rig.database)
		defer mend()
		if answer, err := report(); err == nil || answer.Allowed {
			t.Errorf("while the lookup runs the report is answered %+v, %v; want an error and no yes", answer, err)
		}
		stored(t, "after the limit", session, 0, 0, 0)
		mend()
		if answer, err := report(); err != nil || !answer.Allowed {
			t.Fatalf("the same report is answered %+v, %v once the lookup is quick; want a yes", answer, err)
		}
		stored(t, "after the same report", session, 1, 0, 0)
	})
}
