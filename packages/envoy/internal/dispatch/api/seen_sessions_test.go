package api

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func newSeenSessionsRig(t *testing.T, tracer pgx.QueryTracer, intercepts ...func(http.ResponseWriter, *http.Request) bool) *privateProjectRig {
	t.Helper()
	listener, _ := newBroadcastListener(t, `[{"session_id":"`+seenLiveOnly+`"},{"session_id":"`+seenHiddenLive+`"}]`, intercepts...)
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context(), envoyURL: listener.URL, tracer: tracer})
	for _, reader := range followerReaders {
		seedMember(t, rig.database, rig.deps, reader.login, reader.kind, reader.project)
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
	rig.makePrivate(t)
	outside, listed := rig.asCaller(t, model.BrowserActor(full)), rig.asCaller(t, model.BrowserActor(limited))
	require(outside, "a visible session", seenPlaced, true, true, "listed sessions")
	require(outside, "a full member's new agent", seenNever, true, true, "listed sessions")
	require(listed, "a limited member's new agent", seenNever, true, true, "listed sessions", "stored row")
	require(outside, "a hidden session", seenHidden, true, false, "listed sessions", "stored row")
	require(outside, "the remove of a hidden session", seenHidden, false, false, "listed sessions")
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
