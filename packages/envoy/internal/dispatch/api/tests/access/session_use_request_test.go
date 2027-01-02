//go:build testhooks

package access_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	if _, err := hold.Exec(t.Context(), `set local transaction_timeout = 0`); err != nil {
		t.Fatalf("let the hold of %s last until its release: %v", session, err)
	}
	return release
}

func serveOnceTheUseGivesUp(t *testing.T, logged *apitest.LogBuffer, session string, release func(), serve func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- serve() }()
	testwait.UntilBeforeAnswer(t, "the use of "+session+" to end at its lock bound", "the request", answered, func() (string, bool) {
		lines := logged.Lines(session)
		return lines, strings.Contains(lines, pgerrcode.LockNotAvailable)
	})
	release()
	return testwait.Receive(t, "the request once the first use that it waits for has ended", answered)
}

func breakSessionUse(t *testing.T, database *store.Store, fault, session string) (mend func()) {
	t.Helper()
	switch fault {
	case useWriteRefused:
		apitest.SeedExec(t, database, "refuse each write of a session's use", `alter table agent_sessions add constraint test_use_refused check (false) not valid`)
		return sync.OnceFunc(func() {
			apitest.SeedExec(t, database, "take the writes of a session's use again", `alter table agent_sessions drop constraint test_use_refused`)
		})
	case useCommitRefused:
		apitest.SeedExec(t, database, "refuse each commit of a session's use", `
			create function test_use_commit_refused() returns trigger language plpgsql as $$
			begin raise exception 'the commit of a session''s use is refused'; end $$;
			create constraint trigger test_use_commit_refused after insert or update on agent_sessions
				deferrable initially deferred for each row execute function test_use_commit_refused();
		`)
		return sync.OnceFunc(func() {
			apitest.SeedExec(t, database, "take the commits of a session's use again", `drop function test_use_commit_refused() cascade`)
		})
	case useRowHeld:
		return holdSessionUse(t, database, session)
	}
	t.Fatalf("unknown fault %q", fault)
	return nil
}

func TestAnUnrecordedSessionUseChangesNoAnswerBesideAPrivateProject(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Clock: clocktest.New(time.Now()), Logger: logger})
	testserver.SeedSessionProjects(t, rig.Database, apitest.BrokerTestProject, "OTHER")
	issue := testserver.CreateProjectIssue(t, rig.Handler, apitest.BrokerTestProject, "An issue that sessions write on", "")
	apitest.SeedExec(t, rig.Database, "make another project private", `update projects set visibility = 'private', owner = 'carol' where key = 'OTHER'`)
	caller := testserver.NewBrokerCaller(t)
	agent := apitest.MintPersonalToken(t, rig.Handler, "alice", "agent", nil).Token
	person := apitest.MintPersonalToken(t, rig.Handler, "alice", "person", []string{model.ScopePerson}).Token
	apitest.SeedExec(t, rig.Database, "hold both tokens to one project", `update agent_tokens set projects = array[$1::text] where owner = 'alice'`, apitest.BrokerTestProject)

	proving := func(t *testing.T, method, path, session string, body any) *http.Request {
		t.Helper()
		answer := apitest.LiveNamedToken(caller.Jkt)
		answer.Session = session
		rig.Broker.Says("token-of-"+session, answer)
		return caller.Presenting(t, method, path, "token-of-"+session, body)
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
			return proving(t, http.MethodGet, "/api/v2/me", session, nil)
		}},
		{name: "broker writer", want: http.StatusCreated, wrote: countComments, proven: true, posts: true, request: func(t *testing.T, session string) *http.Request {
			return proving(t, http.MethodPost, comments, session, map[string]any{"body": "A note."})
		}},
		{name: "body writer", want: http.StatusCreated, wrote: countComments, posts: true, request: func(t *testing.T, session string) *http.Request {
			return apitest.BrokerRequest(t, http.MethodPost, comments, map[string]any{"body": "A note.", "actor": named(session)}, "Bearer "+agent, "")
		}},
		{name: "query writer", want: http.StatusOK, wrote: countPins, request: func(t *testing.T, session string) *http.Request {
			return apitest.BrokerRequest(t, http.MethodPut, state+"?session="+session, map[string]any{"pinned": true}, "Bearer "+person, "")
		}},
		{name: "person-scope body writer", want: http.StatusOK, wrote: countPins, request: func(t *testing.T, session string) *http.Request {
			return apitest.BrokerRequest(t, http.MethodPut, state, map[string]any{"pinned": true, "actor": named(session)}, "Bearer "+person, "")
		}},
	} {
		for _, fault := range []string{useWriteRefused, useCommitRefused, useRowHeld} {
			t.Run(operation.name+"/"+fault, func(t *testing.T) {
				sequence++
				session, control := fmt.Sprintf("ses_unrecorded_%d", sequence), fmt.Sprintf("ses_recorded_%d", sequence)
				unpin := func() {
					apitest.SeedExec(t, rig.Database, "unpin the issue", `update user_issue_state set pinned = false where login = 'alice'`)
				}
				unpin()
				recorded := rig.Serve(operation.request(t, control))
				if wrote := apitest.CountRows(t, rig.Database, operation.wrote, control); recorded.Code != operation.want || wrote != 1 {
					t.Fatalf("with its use recorded the request answered %d %s and left %d of its own rows, want %d and 1", recorded.Code, recorded.Body.String(), wrote, operation.want)
				}
				unpin()
				mend := breakSessionUse(t, rig.Database, fault, session)
				defer mend()

				var response *httptest.ResponseRecorder
				request := operation.request(t, session)
				if fault == useRowHeld && operation.posts && !operation.proven {
					response = serveOnceTheUseGivesUp(t, logged, session, mend, func() *httptest.ResponseRecorder { return rig.Serve(request) })
				} else {
					testwait.Returns(t, "the request to answer while its use cannot be recorded", func() { response = rig.Serve(request) })
				}
				tieHeld := operation.proven && fault == useRowHeld
				wantWrote, wantTies := int64(1), int64(1)
				if tieHeld {
					if refusal := apitest.DecodeBody[apitest.RefusedWrite](t, response); response.Code != http.StatusServiceUnavailable || refusal.Code != "TRANSACTION_TIMEOUT" {
						t.Errorf("the request whose tie is held answered %d %s, want retryable 503 TRANSACTION_TIMEOUT", response.Code, response.Body.String())
					}
					wantWrote, wantTies = 0, 0
				} else {
					if response.Code != recorded.Code {
						t.Fatalf("with its use unrecorded the request answered %d %s, want the %d of a recorded one", response.Code, response.Body.String(), recorded.Code)
					}
					if got, want := withoutGenerated(response.Body.String(), session), withoutGenerated(recorded.Body.String(), control); got != want {
						t.Errorf("with its use unrecorded the request answered %s, want the answer of a recorded one, %s", got, want)
					}
				}
				if wrote := apitest.CountRows(t, rig.Database, operation.wrote, session); wrote != wantWrote {
					t.Errorf("with its use unrecorded the request left %d of its own rows, want %d", wrote, wantWrote)
				}
				if ties := apitest.CountRows(t, rig.Database, countTies, session); operation.proven && ties != wantTies {
					t.Errorf("the proven session has %d ties to its person, want %d", ties, wantTies)
				}
				if rows := apitest.CountRows(t, rig.Database, `select count(*) from agent_sessions where id = $1`, session); rows != 0 {
					t.Fatalf("the session has %d rows, so its use did not fail", rows)
				}
				reason := "reason=error"
				if fault == useRowHeld {
					reason = "reason=lock"
				}
				if !slices.ContainsFunc(strings.Split(logged.String(), "\n"), func(line string) bool {
					return strings.Contains(line, "level=WARN") && strings.Contains(line, session) && strings.Contains(line, reason)
				}) {
					t.Errorf("no warning names the session %s, whose use is unrecorded, with %s", session, reason)
				}

				mend()
				if again := rig.Serve(operation.request(t, session)); again.Code != operation.want {
					t.Fatalf("the next request answered %d %s, want %d", again.Code, again.Body.String(), operation.want)
				}
				row := testserver.ReadSessionUse(t, rig.Database, session)
				if !slices.Equal(row.Projects, []string{apitest.BrokerTestProject}) {
					t.Errorf("the next request recorded the projects %v, want %s", row.Projects, apitest.BrokerTestProject)
				}
				if !tieHeld && (operation.proven || operation.posts) && row.Person != nil {
					t.Errorf("a session whose first use went unrecorded names %s as its only user, want nobody", *row.Person)
				}
				if ties := apitest.CountRows(t, rig.Database, countTies, session); operation.proven && ties != 1 {
					t.Errorf("after the next request the proven session has %d ties to its person, want 1", ties)
				}
			})
		}
	}

	t.Run("a failed tie still refuses", func(t *testing.T) {
		const session = "ses_untied"
		apitest.SeedExec(t, rig.Database, "refuse each tie of a session", `alter table session_owners add constraint test_tie_refused check (false) not valid`)
		defer apitest.SeedExec(t, rig.Database, "take the ties of a session again", `alter table session_owners drop constraint test_tie_refused`)
		response := rig.Serve(proving(t, http.MethodPost, comments, session, map[string]any{"body": "A note."}))
		if response.Code != http.StatusInternalServerError {
			t.Errorf("a request whose tie fails answered %d %s, want 500", response.Code, response.Body.String())
		}
		if wrote := apitest.CountRows(t, rig.Database, countComments, session); wrote != 0 {
			t.Errorf("a request whose tie failed wrote %d comments, want none", wrote)
		}
		testserver.WantSessionUse(t, rig.Database, session, apitest.BrokerTestProject, "broker", "alice", apitest.BrokerTestProject)
	})
}

type canceledStatements struct{ atomic.Int64 }

func (*canceledStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (c *canceledStatements) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if store.ReadSQLState(data.Err).Is(pgerrcode.QueryCanceled) {
		c.Add(1)
	}
}

func TestASessionUseIsMissedAtATimeoutAndNotWhenItsClientLeft(t *testing.T) {
	t.Parallel()
	const session = "ses_canceled"
	for _, row := range []struct {
		name, write string
		left        bool
	}{
		{"a statement timeout", `raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled'`, false},
		{"a client that left", `perform pg_sleep(60)`, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logged, logger := apitest.ServerLog()
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Clock: clocktest.New(time.Now()), Logger: logger})
			testserver.SeedSessionProjects(t, rig.Database, apitest.BrokerTestProject)
			issue := testserver.CreateProjectIssue(t, rig.Handler, apitest.BrokerTestProject, "An issue that a session writes on", "")
			apitest.SeedExec(t, rig.Database, "stand in for the write of a session's use", `
				create function test_use_canceled() returns trigger language plpgsql as $$ begin `+row.write+`; return new; end $$;
				create trigger test_use_canceled before insert or update on agent_sessions for each row execute function test_use_canceled();
			`)
			canceled := &canceledStatements{}
			config := rig.Deps.Store.Pool.Config()
			config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, canceled)
			_, handler, _ := testserver.OneConnectionServerOn(t, rig.Deps, config)
			write := apitest.BrokerRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
				map[string]any{"body": "A note.", "actor": model.Actor{Kind: "session", ID: session}}, "Bearer agent-token", "")
			response := httptest.NewRecorder()
			request := aborttest.Serve(t, func(ctx context.Context) error {
				handler.ServeHTTP(response, write.WithContext(ctx))
				return nil
			})
			if row.left {
				testwait.Until(t, "the write of the session's use to run", func() (int64, bool) {
					if early, err := request.AnsweredEarly(); early {
						t.Fatalf("the request answered %d before its client left: %v", response.Code, err)
					}
					sleeping := apitest.CountRows(t, rig.Database, `select count(*) from pg_stat_activity where datname = current_database() and wait_event = 'PgSleep'`)
					return sleeping, sleeping == 1
				})
				request.End()
			}
			if err := request.Answer(t, "the request"); err != nil {
				t.Fatal(err)
			}
			if canceled.Load() == 0 {
				t.Fatal("no statement ended as canceled, so this shows nothing")
			}
			comments := apitest.CountRows(t, rig.Database, `select count(*) from comments where author ->> 'id' = $1`, session)
			lines := logged.Lines(session)
			if row.left {
				if comments != 0 || strings.Contains(lines, "was not recorded") {
					t.Errorf("a client that left wrote %d comments and logged %q, want no comment and no missed record", comments, lines)
				}
			} else if response.Code != http.StatusCreated || comments != 1 || !strings.Contains(lines, "reason=time") {
				t.Errorf("at a timeout the request answered %d, wrote %d comments and logged %q, want 201, 1 and a missed record with reason=time", response.Code, comments, lines)
			}
		})
	}
}

func TestAnUnrecordedSessionUseIsRefusedOnlyWhereItsRecordHidesTheAgent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	testserver.SeedSessionProjects(t, rig.Database, apitest.BrokerTestProject, "OTHER")
	issue := testserver.CreateProjectIssue(t, rig.Handler, apitest.BrokerTestProject, "An issue that a session writes on", "")
	caller := testserver.NewBrokerCaller(t)
	request := func(t *testing.T, session string, listed ...string) *http.Request {
		t.Helper()
		answer := apitest.LiveNamedToken(caller.Jkt)
		if len(listed) != 0 {
			answer = apitest.PersonScopedTokenAnswer(caller.Jkt)
			answer.Projects = listed
		}
		answer.Session = session
		rig.Broker.Says("token-of-"+session, answer)
		return caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", "token-of-"+session, map[string]any{"body": "A note."})
	}
	const written = `select (select count(*) from comments where author ->> 'id' = $1) + (select count(*) from session_owners where session_id = $1)`
	limit := func(t *testing.T, kind model.MemberKind) {
		t.Helper()
		apitest.SeedExec(t, rig.Database, "make a person a "+string(kind)+" member", `insert into people (email, member_kind) values ('limited@example.com', $1)
			on conflict (email) do update set member_kind = excluded.member_kind`, string(kind))
	}
	visible := func(project, visibility string) string {
		return `update projects set owner = 'alice', visibility = '` + visibility + `' where key = '` + project + `'`
	}
	for index, mode := range []struct {
		name, begin, end string
		listed           []string
		record           *store.SessionUse
		refused          bool
	}{
		{name: "a limited member", refused: true, begin: `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`,
			end: `update people set member_kind = 'full' where email = 'limited@example.com'`},
		{name: "row security on", refused: true, begin: `update row_security_switch set turned_on_at = now()`, end: `update row_security_switch set turned_on_at = null`},
		{name: "another project private", begin: visible("OTHER", "private"), end: visible("OTHER", "public")},
		{name: "its own project private", refused: true,
			begin: visible(apitest.BrokerTestProject, "private"), end: visible(apitest.BrokerTestProject, "public")},
		{name: "its own project private and the session placed in it",
			record: &store.SessionUse{Project: apitest.BrokerTestProject, Projects: []string{apitest.BrokerTestProject}, Broker: true},
			begin:  visible(apitest.BrokerTestProject, "private"), end: visible(apitest.BrokerTestProject, "public")},
		{name: "its own project private and in the list of a session placed in none", refused: true,
			record: &store.SessionUse{Projects: []string{apitest.BrokerTestProject}},
			begin:  visible(apitest.BrokerTestProject, "private"), end: visible(apitest.BrokerTestProject, "public")},
		{name: "a private project beside a public one in its list", refused: true, listed: []string{apitest.BrokerTestProject, "OTHER"},
			begin: visible("OTHER", "private"), end: visible("OTHER", "public")},
		{name: "a closing project",
			begin: `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('OTHER', 1, 'preparing', 'alice', now())`,
			end:   `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('OTHER', 2, 'cancelled', 'alice', now())`},
	} {
		t.Run(mode.name, func(t *testing.T) {
			session, code, rows, records := fmt.Sprintf("ses_unrecorded_%d", index), http.StatusCreated, int64(2), int64(0)
			if mode.refused {
				code, rows = http.StatusInternalServerError, 0
			}
			if mode.record != nil {
				records = 1
				use := *mode.record
				use.Session, use.Person = session, "carol"
				if _, err := store.RecordSessionUse(t.Context(), rig.Database.Pool, use); err != nil {
					t.Fatal(err)
				}
			}
			mend := breakSessionUse(t, rig.Database, useWriteRefused, "")
			defer mend()
			apitest.SeedExec(t, rig.Database, "begin "+mode.name, mode.begin)
			response := rig.Serve(request(t, session, mode.listed...))
			if response.Code != code {
				t.Errorf("with %s an unrecorded use answered %d %s, want %d", mode.name, response.Code, response.Body.String(), code)
			}
			if left := apitest.CountRows(t, rig.Database, written, session); left != rows {
				t.Errorf("with %s an unrecorded use left %d comments and ties, want %d", mode.name, left, rows)
			}
			if stored := apitest.CountRows(t, rig.Database, `select count(*) from agent_sessions where id = $1 and coalesce(person, 'carol') = 'carol'`, session); stored != records {
				t.Errorf("with %s the session has %d records, want %d and none by alice: its use was to fail", mode.name, stored, records)
			}
			apitest.SeedExec(t, rig.Database, "end "+mode.name, mode.end)
			if public := rig.Serve(request(t, fmt.Sprintf("ses_public_%d", index))); public.Code != http.StatusCreated {
				t.Errorf("after %s ended the same fault answered %d %s, want 201", mode.name, public.Code, public.Body.String())
			}
		})
	}
	t.Run("an agent's words in another person's item", func(t *testing.T) {
		const words = "Words of the agent"
		mend := breakSessionUse(t, rig.Database, useWriteRefused, "")
		defer mend()
		for _, text := range []struct {
			name, sent, attempt, field, stored string
		}{
			{"the error of a delivery", `
				with post as (
					insert into comments (issue_key, author, body)
					values ($1, '{"kind":"user","id":"alice"}', 'Can this ship?') returning id
				)
				insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
				select id, 'session:' || $2::text, 'steer', $2 from post returning comment_id::text`,
				`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, queues_unknown_session)
				values ($1, 'session:' || $2::text, 1, 'steer', $2, 'sent', true)`,
				"error", `select count(*) from comment_deliveries where comment_id = $1 and error = $2`},
			{"the answer to a definition", `
				with ask as (
					insert into asks (issue_key, author, question) values ($1, '{"kind":"user","id":"alice"}', 'Which store?') returning id
				)
				insert into definitions (id, person, ask_id, words, writer, agent_question)
				select gen_random_uuid(), 'alice', id, '{store}', $2, 'What is the store?' from ask returning id::text`, "",
				"body", `select count(*) from definitions where id = $1 and agent_answer = $2`},
		} {
			for _, restricted := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, restricted=%t", text.name, restricted), func(t *testing.T) {
					kind, wantStored := model.MemberFull, int64(1)
					if restricted {
						kind, wantStored = model.MemberRestricted, 0
					}
					limit(t, kind)
					session := fmt.Sprintf("ses_%s_%t", text.field, restricted)
					var id string
					if err := rig.Database.Pool.QueryRow(t.Context(), text.sent, issue, session).Scan(&id); err != nil {
						t.Fatalf("store the item: %v", err)
					}
					if text.attempt != "" {
						apitest.SeedExec(t, rig.Database, "store its attempt", text.attempt, id, session)
					}
					answer := apitest.LiveNamedToken(caller.Jkt)
					answer.Session = session
					rig.Broker.Says("token-of-"+session, answer)
					response := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/messages/"+id+"/reply", "token-of-"+session,
						map[string]any{"attempt": 1, text.field: words}))
					if refused := response.Code == http.StatusInternalServerError; refused != restricted || !refused && response.Code >= 300 {
						t.Errorf("an unrecorded use answered %d %s, want it refused: %t", response.Code, response.Body.String(), restricted)
					}
					if stored := apitest.CountRows(t, rig.Database, text.stored, id, words); stored != wantStored {
						t.Errorf("%d rows hold the agent's words, want %d", stored, wantStored)
					}
				})
			}
		}
	})
	t.Run("a held row is waited for", func(t *testing.T) {
		const session = "ses_waits"
		limit(t, model.MemberRestricted)
		release := holdSessionUse(t, rig.Database, session)
		waiting := request(t, session)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- rig.Serve(waiting) }()
		testwait.Quiet(t, "the answer of a request whose session row is held", answered, time.Second,
			"a wait that ends at the public bound leaves no lock or statement that tells it from this one")
		release()
		if response := testwait.Receive(t, "the request once the row is free", answered); response.Code != http.StatusCreated {
			t.Fatalf("the request answered %d %s once the row was free, want 201", response.Code, response.Body.String())
		}
		testserver.WantSessionUse(t, rig.Database, session, apitest.BrokerTestProject, "broker", "alice", apitest.BrokerTestProject)
	})
	source := testserver.CreateProjectIssue(t, rig.Handler, apitest.BrokerTestProject, "An issue whose suggestion names a session", "")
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
			if _, err := store.RecordSessionUse(ctx, rig.Database.Pool, store.SessionUse{
				Session: session, Person: "alice", Project: apitest.BrokerTestProject, Projects: []string{apitest.BrokerTestProject}, Broker: true,
			}); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `lock table public.session_owners in share mode`)
			return err
		}, 0, "alice"},
	} {
		t.Run(wait.name+" cannot outlive the transaction bound", func(t *testing.T) {
			for _, restricted := range []bool{false, true} {
				t.Run(fmt.Sprintf("restricted=%t", restricted), func(t *testing.T) {
					kind, rows, user := model.MemberFull, wait.publicRows, wait.publicUser
					if restricted {
						kind, rows, user = model.MemberRestricted, 0, "alice"
					}
					limit(t, kind)
					session := fmt.Sprintf("ses_%s_waits_%t", strings.ReplaceAll(wait.name, " ", "_"), restricted)
					hold, err := rig.Database.Pool.Begin(t.Context())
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
					go func() { answered <- rig.Serve(waiting) }()
					limit := time.NewTimer(core.SessionUseTimeoutForTest + core.ServerTransactionBound + time.Second)
					defer limit.Stop()
					select {
					case response := <-answered:
						if rows == 0 {
							if refusal := apitest.DecodeBody[apitest.RefusedWrite](t, response); response.Code != http.StatusServiceUnavailable || refusal.Code != "TRANSACTION_TIMEOUT" {
								t.Fatalf("the request answered %d %s, want retryable 503 TRANSACTION_TIMEOUT", response.Code, response.Body.String())
							}
						} else if response.Code != http.StatusCreated {
							t.Fatalf("the public request answered %d %s, want 201", response.Code, response.Body.String())
						}
					case <-limit.C:
						t.Fatal("the request still waits after its bounded transaction should have ended")
					}
					if left := apitest.CountRows(t, rig.Database, written, session); left != rows {
						t.Fatalf("the request left %d comments and ties, want %d", left, rows)
					}
					release()
					if response := rig.Serve(request(t, session)); response.Code != http.StatusCreated {
						t.Fatalf("the retry once the lock was free answered %d %s, want 201", response.Code, response.Body.String())
					}
					comments := apitest.CountRows(t, rig.Database, `select count(*) from comments where author ->> 'id' = $1`, session)
					if ties := apitest.CountRows(t, rig.Database, written, session) - comments; ties != 1 {
						t.Errorf("after the retry the session has %d ties to its person, want 1", ties)
					}
					testserver.WantSessionUse(t, rig.Database, session, apitest.BrokerTestProject, "broker", user, apitest.BrokerTestProject)
				})
			}
		})
	}
}

func TestNoProofIsAcceptedWhileAnotherPersonsOlderTieStands(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	testserver.SeedSessionProjects(t, rig.Database, apitest.BrokerTestProject)
	issue := testserver.CreateProjectIssue(t, rig.Handler, apitest.BrokerTestProject, "An issue that a handed-over session writes on", "")
	path := "/api/v1/issues/" + issue + "/comments"
	if _, err := access.TieSession(t.Context(), rig.Database.Pool, apitest.BrokerTestSession, apitest.SessionPersonOther, access.ProofHeld); err != nil {
		t.Fatalf("tie the session to its former person: %v", err)
	}
	former := apitest.MintPersonalToken(t, rig.Handler, apitest.SessionPersonOther, "the former person's token", nil).Token
	caller := testserver.NewBrokerCaller(t)
	rig.Broker.Says("the-new-persons-token", apitest.LiveNamedToken(caller.Jkt))
	prove := func() *http.Request {
		t.Helper()
		return caller.Presenting(t, http.MethodPost, path, "the-new-persons-token", map[string]any{"body": "A note."})
	}
	wantComments := func(when string, want int64) {
		t.Helper()
		if wrote := apitest.CountRows(t, rig.Database, `select count(*) from comments where author ->> 'id' = $1`, apitest.BrokerTestSession); wrote != want {
			t.Errorf("%s the session has %d comments, want %d", when, wrote, want)
		}
	}
	formerOwns := func() bool {
		t.Helper()
		another, err := access.SessionOfAnotherPerson(t.Context(), rig.Database.Pool, apitest.BrokerTestSession, apitest.BrokerTestPerson)
		if err != nil {
			t.Fatal(err)
		}
		return another
	}

	hold, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { _ = hold.Rollback(context.Background()) })
	defer release()
	if _, err := advisorystore.LockSessionOwners([]string{apitest.BrokerTestPerson}).Exec(t.Context(), hold); err != nil {
		t.Fatalf("hold the lock that the new person's tie takes first: %v", err)
	}
	var held *httptest.ResponseRecorder
	proof := prove()
	testwait.Returns(t, "the proof to answer while its tie is held", func() { held = rig.Serve(proof) })
	if !formerOwns() {
		t.Fatal("the session is the new person's while the lock is held, so the tie was not held")
	}
	if refusal := apitest.DecodeBody[apitest.RefusedWrite](t, held); held.Code != http.StatusServiceUnavailable || refusal.Code != "TRANSACTION_TIMEOUT" {
		t.Errorf("a proof answered %d %s while the session was still its former person's, want retryable 503 TRANSACTION_TIMEOUT", held.Code, held.Body.String())
	}
	wantComments("after the held proof", 0)

	release()
	apitest.WantStatus(t, "the retry once the lock is free", rig.Serve(prove()), http.StatusCreated)
	if formerOwns() {
		t.Error("the session is still its former person's after the retry")
	}
	apitest.RequireSessionOfAnotherPersonRefused(t, "the former person's token names the session", apitest.AgentRequest(t, rig.Handler, http.MethodPost, path,
		map[string]any{"body": "Written as the session.", "actor": apitest.NamedSession(apitest.BrokerTestSession)}, former))
	wantComments("after the retry and the former person's request", 1)
}

func TestASessionUseThatGivesUpOnALockKeepsTheRequestsConnection(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Clock: clocktest.New(time.Now()), Logger: logger})
	testserver.SeedSessionProjects(t, rig.Database, apitest.BrokerTestProject)
	issue := testserver.CreateProjectIssue(t, rig.Handler, apitest.BrokerTestProject, "An issue that a session writes on", "")
	const session = "ses_held"
	handler, pid := testserver.OneConnectionHandler(t, rig.Deps)
	before := pid()
	release := holdSessionUse(t, rig.Database, session)
	request := apitest.BrokerRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A note.", "actor": model.Actor{Kind: "session", ID: session}}, "Bearer agent-token", "")
	response := serveOnceTheUseGivesUp(t, logged, session, release, func() *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("the request answered %d %s, want 201", response.Code, response.Body.String())
	}
	if comments := apitest.CountRows(t, rig.Database, `select count(*) from comments where author ->> 'id' = $1`, session); comments != 1 {
		t.Errorf("the request committed %d comments, want 1", comments)
	}
	if open := apitest.CountRows(t, rig.Database, `select count(*) from pg_stat_activity where datname = current_database() and pid = $1`, before); open != 1 {
		t.Error("the use that gave up closed the connection that the request runs on")
	}
}

func TestAMissedSessionRecordIsCountedByItsReason(t *testing.T) {
	t.Parallel()
	var records core.SessionRecordsForTest
	for _, missed := range []struct {
		what   string
		err    error
		reason string
		count  int
	}{
		{"use", &pgconn.PgError{Code: pgerrcode.LockNotAvailable}, "lock", 1},
		{"use", fmt.Errorf("record: %w", &pgconn.PgError{Code: pgerrcode.DeadlockDetected}), "lock", 2},
		{"tie", &pgconn.PgError{Code: pgerrcode.LockNotAvailable}, "lock", 1},
		{"use", fmt.Errorf("record: %w", context.DeadlineExceeded), "time", 1},
		{"use", &pgconn.PgError{Code: pgerrcode.QueryCanceled}, "time", 2},
		{"use", &pgconn.PgError{Code: store.TransactionTimeout}, "time", 3},
		{"use", &pgconn.PgError{Code: pgerrcode.CheckViolation}, "error", 1},
		{"use", io.ErrUnexpectedEOF, "error", 2},
	} {
		reason := core.MissedRecordReasonForTest(missed.err)
		if count := core.SessionRecordsMissForTest(&records, missed.what, reason); reason != missed.reason || count != missed.count {
			t.Errorf("a %s missed by %v has the reason %s and the count %d, want %s and %d", missed.what, missed.err, reason, count, missed.reason, missed.count)
		}
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestASessionsUseRecordedInsideAWriteLeavesTheWriteItsRepeat(t *testing.T) {
	const session = "ses_recorded_in_a_write"
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.SeedExec(t, database, "limit a person", `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`)
	apitest.SeedExec(t, database, "refuse a use that is not recorded under the transaction bound", `
		create function test_brief_use_refused() returns trigger language plpgsql as $$
		begin
			if current_setting('lock_timeout') = '200ms' then raise exception 'the brief record is refused'; end if;
			return new;
		end $$;
		create trigger test_brief_use_refused before insert on agent_sessions
			for each row execute function test_brief_use_refused();
	`)
	attempts := 0
	_, err := docs.UnderTransactionSchema(t.Context(), func(ctx context.Context) (struct{}, error) {
		attempts++
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/comments", nil)
		if _, err := served.BearerSessionActor(request, model.Actor{Kind: "service", ID: "shared-agent"}, &model.Actor{Kind: "session", ID: session}); err != nil {
			return struct{}{}, fmt.Errorf("name the session: %w", err)
		}
		if rows := apitest.CountRows(t, database, `select count(*) from agent_sessions where id = $1`, session); rows != 1 {
			t.Errorf("attempt %d holds %d records of the session, want one", attempts, rows)
		}
		tx, err := served.Begin(ctx)
		if err != nil {
			return struct{}{}, err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if attempts == 1 {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
		}
		return struct{}{}, tx.Commit(ctx)
	})
	if err != nil || attempts != 2 {
		t.Fatalf("a write whose session was recorded inside it ran %d times and answered %v, want two runs and no error", attempts, err)
	}
}
