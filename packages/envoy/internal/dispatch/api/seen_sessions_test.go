package api

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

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

func endSessionFill(t *testing.T, database *store.Store) {
	t.Helper()
	seedExec(t, database, "the end of the fill of the stored sessions", `insert into key_fills (table_name, done_at) values ('agent_sessions', now())
		on conflict (table_name) do update set done_at = excluded.done_at`)
}

const (
	seenPlaced     = "seen-session-of-the-shown-project"
	seenUnplaced   = "seen-session-of-no-project"
	seenLiveOnly   = "seen-session-that-only-the-listener-lists"
	seenHidden     = "seen-session-of-the-hidden-project"
	seenHiddenLive = "seen-live-session-of-the-hidden-project"
	seenNever      = "seen-session-that-nobody-knows"
)

type seenSessionReads struct {
	mu   sync.Mutex
	sent []string
}

var everySeenSession = []string{seenPlaced, seenUnplaced, seenLiveOnly, seenHidden, seenHiddenLive, seenNever}

const seenNever = "seen-session-that-nobody-knows"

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

const seenPlaced = "seen-session-of-the-shown-project"

func (rig *privateProjectRig) asCaller(t *testing.T, caller model.Actor) context.Context {
	t.Helper()
	return rig.served.requestContext(withRequestViewer(t.Context(), caller))
}

const seenHidden = "seen-session-of-the-hidden-project"

const seenUnplaced = "seen-session-of-no-project"

func seedStoredSessions(t *testing.T, database *store.Store, sessions ...string) {
	t.Helper()
	seedExec(t, database, "the stored sessions "+strings.Join(sessions, ", "),
		`insert into agent_sessions (id) select unnest($1::text[]) on conflict (id) do nothing`, sessions)
}
