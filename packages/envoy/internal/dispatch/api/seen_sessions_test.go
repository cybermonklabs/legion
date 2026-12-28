package api

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	seenPlaced     = "seen-session-of-the-shown-project"
	seenUnplaced   = "seen-session-of-no-project"
	seenLiveOnly   = "seen-session-that-only-the-listener-lists"
	seenHidden     = "seen-session-of-the-hidden-project"
	seenHiddenLive = "seen-live-session-of-the-hidden-project"
	seenNever      = "seen-session-that-nobody-knows"
)

var everySeenSession = []string{seenPlaced, seenUnplaced, seenLiveOnly, seenHidden, seenHiddenLive, seenNever}

func seedStoredSessions(t *testing.T, database *store.Store, sessions ...string) {
	t.Helper()
	seedExec(t, database, "the stored sessions "+strings.Join(sessions, ", "),
		`insert into agent_sessions (id) select unnest($1::text[]) on conflict (id) do nothing`, sessions)
}

func endSessionFill(t *testing.T, database *store.Store) {
	t.Helper()
	seedExec(t, database, "the end of the fill of the stored sessions", `insert into key_fills (table_name, done_at) values ('agent_sessions', now())
		on conflict (table_name) do update set done_at = excluded.done_at`)
}

func reopenSessionFill(t *testing.T, database *store.Store) {
	t.Helper()
	seedExec(t, database, "a fill of the stored sessions that has not ended", `delete from key_fills where table_name = 'agent_sessions'`)
}

func seedEndedSession(t *testing.T, database *store.Store, session string) {
	t.Helper()
	seedExec(t, database, "an event of the ended session "+session, `insert into events (seq, type, actor, payload, notify, created_at)
		values (0, 'user_state.updated', jsonb_build_object('kind', 'session', 'id', $1::text), '{}', false, '2020-01-01')`, session)
}

func newSeenSessionsRig(t *testing.T, tracer pgx.QueryTracer, intercepts ...func(http.ResponseWriter, *http.Request) bool) *privateProjectRig {
	t.Helper()
	listener, _ := newBroadcastListener(t, `[{"session_id":"`+seenLiveOnly+`"},{"session_id":"`+seenHiddenLive+`"}]`, intercepts...)
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context(), envoyURL: listener.URL, tracer: tracer})
	for _, reader := range followerReaders {
		rig.seedReader(t, reader)
	}
	seedExec(t, rig.database, "the sessions of both projects", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, $5), ($3, $4, true, $5), ($6, $4, true, $5)`,
		seenPlaced, brokerTestProject, seenHidden, privateTestProject, brokerTestPerson, seenHiddenLive)
	seedStoredSessions(t, rig.database, seenUnplaced)
	endSessionFill(t, rig.database)
	return rig
}

func (rig *privateProjectRig) asCaller(t *testing.T, caller model.Actor) context.Context {
	t.Helper()
	return rig.served.requestContext(withRequestViewer(t.Context(), caller))
}

// TestSeenSessionsAreTheOnesThatEachCallerMayName holds seenSessions to its three sources: a stored
// session that the caller sees, one that GET /api/v1/agents lists for the caller, and the caller's own.
func TestSeenSessionsAreTheOnesThatEachCallerMayName(t *testing.T) {
	t.Parallel()
	rig := newSeenSessionsRig(t, nil)
	full, limited := followerReaders[0].login, followerReaders[1].login
	hiddenItself := model.Actor{Kind: "session", ID: seenHidden, Owner: &full,
		Credential: &model.Credential{Session: seenHidden, Projects: []string{brokerTestProject}}}
	type row struct {
		name   string
		caller model.Actor
		want   []string
	}
	require := func(when string, rows []row) {
		t.Helper()
		for _, row := range rows {
			seen, err := rig.served.seenSessions(rig.asCaller(t, row.caller), everySeenSession)
			if err != nil {
				t.Fatalf("%s, %s: %v", when, row.name, err)
			}
			slices.Sort(row.want)
			if got := slices.Sorted(maps.Keys(seen)); !slices.Equal(got, row.want) {
				t.Errorf("%s, %s may name %q, want %q", when, row.name, got, row.want)
			}
		}
	}
	require("while nothing is private", []row{
		{"a full member", model.BrowserActor(full), []string{seenPlaced, seenUnplaced, seenLiveOnly, seenHidden, seenHiddenLive}},
		{"a limited member", model.BrowserActor(limited), []string{seenPlaced}},
	})
	rig.makePrivate(t)
	require("while a project is private", []row{
		{"its owner", model.BrowserActor(brokerTestPerson), []string{seenPlaced, seenUnplaced, seenLiveOnly, seenHidden, seenHiddenLive}},
		{"a full member outside it", model.BrowserActor(full), []string{seenPlaced, seenUnplaced, seenLiveOnly}},
		{"a limited member", model.BrowserActor(limited), []string{seenPlaced}},
		{"a hidden session itself", hiddenItself, []string{seenPlaced, seenUnplaced, seenLiveOnly, seenHidden}},
	})
	for _, login := range []string{full, limited} {
		listed := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents", nil, login)
		requireTaken(t, "list the live sessions as "+login, listed, http.StatusOK)
		seen, err := rig.served.seenSessions(rig.asCaller(t, model.BrowserActor(login)), []string{seenLiveOnly, seenHiddenLive})
		if err != nil {
			t.Fatal(err)
		}
		for _, session := range []string{seenLiveOnly, seenHiddenLive} {
			if shown := strings.Contains(listed.Body.String(), `"session_id":"`+session+`"`); shown != seen[session] {
				t.Errorf("the agents list shows %s to %s %t, and seenSessions gives it back %t", session, login, shown, seen[session])
			}
		}
	}
}

type seenSessionReads struct {
	mu   sync.Mutex
	sent []string
}

func (reads *seenSessionReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	name := map[string]string{
		storedSessionsStatement:   "stored sessions",
		access.RosterSessionsSQL:  "listed sessions",
		routeRosterQuery:          "live list",
		sessionIsStoredStatement:  "stored row",
		sessionFillEndedStatement: "session fill",
		everyProjectStatement:     "every project",
		agentFactsStatement:       "agent facts",
	}[data.SQL]
	if name != "" {
		reads.mu.Lock()
		reads.sent = append(reads.sent, name)
		reads.mu.Unlock()
	}
	return ctx
}

func (*seenSessionReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (reads *seenSessionReads) take() []string {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	sent := reads.sent
	reads.sent = nil
	return sent
}

// TestSeenSessionsReadAHiddenAndAnUnknownSessionAlike holds the cost that seenSessions states, and that
// the reads of a hidden id are those of an id that nobody knows.
func TestSeenSessionsReadAHiddenAndAnUnknownSessionAlike(t *testing.T) {
	t.Parallel()
	reads := &seenSessionReads{}
	rig := newSeenSessionsRig(t, reads)
	full := rig.asCaller(t, model.BrowserActor(followerReaders[0].login))
	require := func(ctx context.Context, name string, ids, want []string) {
		t.Helper()
		reads.take()
		if _, err := rig.served.seenSessions(ctx, ids); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := reads.take(); !slices.Equal(got, want) {
			t.Errorf("%s reads %q, want %q", name, got, want)
		}
	}
	require(full, "an unknown id while nothing is private", []string{seenNever}, []string{"stored sessions", "session fill", "live list"})
	require(full, "a stored session while nothing is private", []string{seenPlaced}, []string{"stored sessions"})
	reopenSessionFill(t, rig.database)
	require(full, "an unknown id before the fill has ended", []string{seenNever}, []string{"stored sessions", "session fill"})
	rig.makePrivate(t)
	outside := rig.asCaller(t, model.BrowserActor(followerReaders[0].login))
	require(outside, "stored sessions", []string{seenPlaced, seenUnplaced}, []string{"stored sessions"})
	unanswered := []string{"stored sessions", "listed sessions", "live list"}
	for name, ids := range map[string][]string{
		"a hidden session": {seenHidden}, "a hidden live session": {seenHiddenLive}, "an unknown id": {seenNever},
		"every session at once": everySeenSession,
	} {
		require(outside, name, ids, unanswered)
	}
	const unproven = "a-limited-members-session-of-an-incomplete-history"
	seedExec(t, rig.database, "the limited member's session", `insert into agent_sessions (id, person) values ($1, $2)`, unproven, followerReaders[1].login)
	limited := rig.asCaller(t, model.BrowserActor(followerReaders[1].login))
	for name, id := range map[string]string{"their session of an incomplete history": unproven, "an unknown id": seenNever} {
		require(limited, "to a limited member, "+name, []string{id}, unanswered)
	}
}

// TestAListAsksForTheLiveAgentsOnlyWhereAnIDHasNoRow holds which ids sessionsInList shows, and the cost that it states.
func TestAListAsksForTheLiveAgentsOnlyWhereAnIDHasNoRow(t *testing.T) {
	t.Parallel()
	reads := &seenSessionReads{}
	rig := newSeenSessionsRig(t, reads)
	require := func(name string, caller model.Actor, ids, want []string, cost ...string) {
		t.Helper()
		ctx := rig.asCaller(t, caller)
		viewer, err := rig.served.requestViewer(ctx)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		reads.take()
		seen, err := rig.served.sessionsInList(ctx, ids, viewer)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if sent := reads.take(); !slices.Equal(sent, cost) {
			t.Errorf("%s reads %q, want %q", name, sent, cost)
		}
		slices.Sort(want)
		if got := slices.Sorted(maps.Keys(seen)); !slices.Equal(got, want) {
			t.Errorf("%s shows %q, want %q", name, got, want)
		}
	}
	full, limited := model.BrowserActor(followerReaders[0].login), model.BrowserActor(followerReaders[1].login)
	require("a list while nothing is private", full, everySeenSession, slices.Clone(everySeenSession))
	rig.makePrivate(t)
	require("a list for a member of every project", model.BrowserActor(brokerTestPerson), everySeenSession, slices.Clone(everySeenSession), "listed sessions", "every project")
	require("a list of stored sessions", full, []string{seenPlaced, seenUnplaced, seenHidden}, []string{seenPlaced, seenUnplaced}, "listed sessions")
	require("a list with ids without a row", full, everySeenSession, []string{seenPlaced, seenUnplaced, seenLiveOnly}, "listed sessions", "every project", "live list")
	require("a list for a limited member", limited, everySeenSession, []string{seenPlaced}, "listed sessions")
	unrecorded := model.Actor{Kind: "session", ID: seenNever, Owner: &followerReaders[0].login,
		Credential: &model.Credential{Session: seenNever, Projects: []string{brokerTestProject}}}
	require("a list for an agent without a row that is in it", unrecorded, []string{seenNever, seenHidden}, []string{seenNever}, "listed sessions")
}

// TestALimitedMembersOwnSessionIsJudgedOneWay holds the session list, the stored row, the content and
// the follower rule to one answer about a limited member's session of no project: it is theirs only
// where its complete history names them alone. Otherwise it answers as a colleague's session and an
// unknown id do. The session itself is in its own list in each state.
func TestALimitedMembersOwnSessionIsJudgedOneWay(t *testing.T) {
	t.Parallel()
	const own, colleagues = "a-limited-members-own-session", "a-colleagues-unplaced-session"
	ids := []string{own, colleagues, seenNever}
	for _, state := range []struct {
		name                         string
		complete, seenBefore, theirs bool
	}{
		{name: "an incomplete history"},
		{name: "a complete history", complete: true, theirs: true},
		{name: "a complete history, and a session older than its row", complete: true, seenBefore: true},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			rig := newSeenSessionsRig(t, nil)
			if state.complete {
				storetest.CompleteSessionHistory(t, rig.database)
			}
			member := followerReaders[1].login
			seedExec(t, rig.database, "the two unplaced sessions", `insert into agent_sessions (id, person, seen_before) values ($1, $2, $5), ($3, $4, $5)`,
				own, member, colleagues, followerReaders[0].login, state.seenBefore)
			rig.makePrivate(t)
			var want []string
			if state.theirs {
				want = []string{own}
			}

			ctx := rig.asCaller(t, model.BrowserActor(member))
			viewer, err := rig.served.requestViewer(ctx)
			if err != nil {
				t.Fatal(err)
			}
			listed, err := rig.served.projectVisibleSessions(ctx, ids, viewer)
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Sorted(maps.Keys(listed)); !slices.Equal(got, want) {
				t.Errorf("the session list shows %q, want %q", got, want)
			}
			stored, err := storedSessions(ctx, rig.served.deps.Store.Pool, ids, viewer)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(stored, want) {
				t.Errorf("the stored sessions are %q, want %q", stored, want)
			}
			var row, content bool
			if err := rig.served.deps.Store.Pool.QueryRow(ctx, `select exists (select from agent_sessions where id = $1), `+access.SessionContentClause("$1", "$2"),
				own, access.VisibilityArgument(viewer)).Scan(&row, &content); err != nil {
				t.Fatal(err)
			}
			if row != state.theirs || content != state.theirs {
				t.Errorf("the member reads the session's row %t and its content %t, want %t for both", row, content, state.theirs)
			}

			itself := model.Actor{Kind: "session", ID: own, Owner: &member, Credential: &model.Credential{Session: own, Projects: []string{brokerTestProject}}}
			ctx = rig.asCaller(t, itself)
			if viewer, err = rig.served.requestViewer(ctx); err != nil {
				t.Fatal(err)
			}
			if listed, err = rig.served.projectVisibleSessions(ctx, ids, viewer); err != nil {
				t.Fatal(err)
			}
			if got := slices.Sorted(maps.Keys(listed)); !slices.Equal(got, []string{own}) {
				t.Errorf("the proven session's list shows %q, want itself alone", got)
			}

			token := mintPersonalToken(t, rig.handler, member, "a limited member's own", []string{model.ScopePerson}, brokerTestProject).Token
			issue := rig.issue(t, brokerTestProject, "A limited member's agent", nil)
			ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Ship?"}))
			root := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A thread."}))
			for _, surface := range []struct {
				base string
				put  int
			}{
				{"/api/v1/asks/" + ask, http.StatusNoContent},
				{"/api/v2/asks/" + ask, http.StatusOK},
				{"/api/v1/comments/" + root, http.StatusNoContent},
			} {
				for caller, send := range map[string]func(method, path string) *httptest.ResponseRecorder{
					"the member": func(method, path string) *httptest.ResponseRecorder {
						return dispatchRequest(t, rig.handler, method, path, nil, member)
					},
					"the member's token": func(method, path string) *httptest.ResponseRecorder {
						return agentRequest(t, rig.handler, method, path, map[string]any{}, token)
					},
				} {
					refusals := map[string]string{}
					for _, session := range ids {
						path := surface.base + "/followers/" + session
						for _, step := range []struct {
							method, code   string
							taken, refused int
						}{
							{http.MethodPut, "FOLLOWER_INPUT", surface.put, http.StatusBadRequest},
							{http.MethodDelete, "FOLLOWER_NOT_FOUND", http.StatusNoContent, http.StatusNotFound},
						} {
							response := send(step.method, path)
							if state.theirs && session == own {
								requireTaken(t, caller+": "+step.method+" "+path, response, step.taken)
								continue
							}
							if response.Code != step.refused || responseCode(t, response) != step.code {
								t.Errorf("%s: %s %s: %d %s, want %d %s", caller, step.method, path, response.Code, response.Body, step.refused, step.code)
							}
							if first, sent := refusals[step.method]; sent && first != response.Body.String() {
								t.Errorf("%s: %s %s answers %s, and another unseen id %s", caller, step.method, path, response.Body, first)
							}
							refusals[step.method] = response.Body.String()
						}
					}
				}
			}
		})
	}
}

// TestASelfNamedSessionReadsItsStoredRowOnlyWhereItIsNotSeen holds what a self-follow costs: nothing
// for a caller who sees every row, and the owner's read only after the caller's own read said no.
func TestASelfNamedSessionReadsItsStoredRowOnlyWhereItIsNotSeen(t *testing.T) {
	t.Parallel()
	reads := &seenSessionReads{}
	rig := newSeenSessionsRig(t, reads)
	require := func(ctx context.Context, name, session string, follow, taken bool, want ...string) {
		t.Helper()
		caller := followerCaller{person: true, named: &model.Actor{Kind: "session", ID: session}}
		reads.take()
		got, err := rig.served.seesFollower(ctx, caller, session, follow)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if sent := reads.take(); got != taken || !slices.Equal(sent, want) {
			t.Errorf("%s: taken=%t after reading %q, want taken=%t after %q", name, got, sent, taken, want)
		}
	}
	full, limited := followerReaders[0].login, followerReaders[1].login
	require(rig.asCaller(t, model.BrowserActor(full)), "a new agent while nothing is private", seenNever, true, true)
	require(rig.asCaller(t, model.BrowserActor(full)), "the remove of an id without a row while nothing is private", seenNever, false, true)
	rig.makePrivate(t)
	outside, listed := rig.asCaller(t, model.BrowserActor(full)), rig.asCaller(t, model.BrowserActor(limited))
	require(outside, "a visible session", seenPlaced, true, true, "listed sessions")
	require(outside, "a full member's new agent", seenNever, true, true, "listed sessions")
	require(listed, "a limited member's new agent", seenNever, true, true, "listed sessions", "stored row")
	require(outside, "a hidden session", seenHidden, true, false, "listed sessions", "stored row")
	recorded, unrecorded := []string{"listed sessions"}, []string{"listed sessions", "every project", "live list"}
	require(outside, "the remove of a visible session", seenPlaced, false, true, recorded...)
	require(outside, "the remove of a hidden session", seenHidden, false, false, recorded...)
	require(outside, "the remove of an id without a row", seenNever, false, false, unrecorded...)
	require(outside, "the remove of a live agent without a row", seenLiveOnly, false, true, unrecorded...)
}

// TestAFieldNamesAnAgentWithoutARowToFullMembersAlone holds which ids a field shows that holds an id alone, such as the
// holder of a role, and what that costs. It never asks for the live agents, so a holder stays when its session ends.
func TestAFieldNamesAnAgentWithoutARowToFullMembersAlone(t *testing.T) {
	t.Parallel()
	const own = "a-limited-members-own-session"
	reads := &seenSessionReads{}
	rig := newSeenSessionsRig(t, reads)
	storetest.CompleteSessionHistory(t, rig.database)
	seedExec(t, rig.database, "the limited member's session", `insert into agent_sessions (id, person) values ($1, $2)`, own, followerReaders[1].login)
	ids := append(slices.Clone(everySeenSession), own, legionDaemonSessionPrefix+privateTestProject)
	require := func(name string, caller model.Actor, want []string, cost ...string) {
		t.Helper()
		ctx := rig.asCaller(t, caller)
		viewer, err := rig.served.requestViewer(ctx)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		reads.take()
		shows, err := shownSessionsTo(ctx, rig.served.deps.Store.Pool, viewer, ids)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if sent := reads.take(); !slices.Equal(sent, cost) {
			t.Errorf("%s reads %q, want %q", name, sent, cost)
		}
		if got := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !shows(id) }); !slices.Equal(got, want) {
			t.Errorf("%s reads the ids %q, want %q", name, got, want)
		}
	}
	full, limited := model.BrowserActor(followerReaders[0].login), model.BrowserActor(followerReaders[1].login)
	require("a full member while nothing is private", full, ids)
	rig.makePrivate(t)
	outside := []string{seenPlaced, seenUnplaced, seenLiveOnly, seenNever, own}
	require("a member of every project", model.BrowserActor(brokerTestPerson), ids, "agent facts")
	require("a full member", full, outside, "agent facts")
	require("a limited member", limited, []string{seenPlaced, own}, "listed sessions", "agent facts")
	hiddenItself := model.Actor{Kind: "session", ID: seenHidden, Owner: &followerReaders[0].login,
		Credential: &model.Credential{Session: seenHidden, Projects: []string{brokerTestProject}}}
	require("a hidden agent", hiddenItself, []string{seenPlaced, seenUnplaced, seenLiveOnly, seenHidden, seenNever, own}, "agent facts")
}

// TestSeenSessionsFailWhileTheListenerDoesNotAnswer holds that a session with no stored row is not
// called unseen on the word of a listener that said nothing.
func TestSeenSessionsFailWhileTheListenerDoesNotAnswer(t *testing.T) {
	t.Parallel()
	for name, silent := range map[string]func(http.ResponseWriter){
		"unreachable": func(w http.ResponseWriter) { http.Error(w, "listener restarting", http.StatusServiceUnavailable) },
		"refilling":   func(w http.ResponseWriter) { answerListRefilling(w, "7") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSeenSessionsRig(t, nil, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/v1/sessions" {
					return false
				}
				silent(w)
				return true
			})
			ctx := rig.asCaller(t, model.BrowserActor(followerReaders[0].login))
			if seen, err := rig.served.seenSessions(ctx, []string{seenPlaced}); err != nil || !seen[seenPlaced] {
				t.Errorf("a stored session needs the listener: %v, %v", seen, err)
			}
			_, err := rig.served.seenSessions(ctx, []string{seenPlaced, seenNever})
			var refilling *envoy.RefillingError
			if name == "refilling" {
				if !errors.As(err, &refilling) || refilling.RetryAfter != "7" {
					t.Errorf("a refilling listener gives %v, want its RefillingError after 7 seconds", err)
				}
			} else if !errors.Is(err, envoy.ErrUnavailable) {
				t.Errorf("an unreachable listener gives %v, want ErrUnavailable", err)
			}
		})
	}
}
