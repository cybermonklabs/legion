//go:build testhooks

package access_test

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

	fullOutsider    = "bob@example.com"
	limitedOutsider = "carol@example.com"
)

var everySeenSession = []string{seenPlaced, seenUnplaced, seenLiveOnly, seenHidden, seenHiddenLive, seenNever}

func seedStoredSessions(t *testing.T, database *store.Store, sessions ...string) {
	t.Helper()
	apitest.SeedExec(t, database, "the stored sessions "+strings.Join(sessions, ", "),
		`insert into agent_sessions (id) select unnest($1::text[]) on conflict (id) do nothing`, sessions)
}

func endSessionFill(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "the end of the fill of the stored sessions", `insert into key_fills (table_name, done_at) values ('agent_sessions', now())
		on conflict (table_name) do update set done_at = excluded.done_at`)
}

func newSeenSessionsRig(t *testing.T, tracer pgx.QueryTracer, intercepts ...func(http.ResponseWriter, *http.Request) bool) *testserver.PrivateProjectRig {
	t.Helper()
	listener, _ := apitest.NewBroadcastListener(t, `[{"session_id":"`+seenLiveOnly+`"},{"session_id":"`+seenHiddenLive+`"}]`, intercepts...)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context(), EnvoyURL: listener.URL, Tracer: tracer})
	for login, kind := range map[string]string{fullOutsider: "full", limitedOutsider: "restricted"} {
		project := ""
		if kind == "restricted" {
			project = apitest.BrokerTestProject
		}
		testserver.SeedMember(t, rig.Database, rig.Deps, login, kind, project)
	}
	apitest.SeedExec(t, rig.Database, "the sessions of both projects", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, $5), ($3, $4, true, $5), ($6, $4, true, $5)`,
		seenPlaced, apitest.BrokerTestProject, seenHidden, apitest.PrivateTestProject, apitest.BrokerTestPerson, seenHiddenLive)
	seedStoredSessions(t, rig.Database, seenUnplaced)
	endSessionFill(t, rig.Database)
	return rig
}

func asCaller(t *testing.T, rig *testserver.PrivateProjectRig, caller model.Actor) context.Context {
	t.Helper()
	return rig.Served.RequestContext(core.WithRequestViewer(t.Context(), caller))
}

type seenSessionReads struct {
	mu   sync.Mutex
	sent []string
}

func (reads *seenSessionReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	name := map[string]string{
		core.StoredSessionsStatementForTest:   "stored sessions",
		access.RosterSessionsSQL:              "listed sessions",
		core.RouteRosterQueryForTest:          "live list",
		core.SessionIsStoredStatementForTest:  "stored row",
		core.SessionFillEndedStatementForTest: "session fill",
		core.EveryProjectStatementForTest:     "every project",
		core.AgentFactsStatementForTest:       "agent facts",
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

// TestAListAsksForTheLiveAgentsOnlyWhereAnIDHasNoRow holds which ids sessionsInList shows, and the cost that it states.
func TestAListAsksForTheLiveAgentsOnlyWhereAnIDHasNoRow(t *testing.T) {
	t.Parallel()
	reads := &seenSessionReads{}
	rig := newSeenSessionsRig(t, reads)
	require := func(name string, caller model.Actor, ids, want []string, cost ...string) {
		t.Helper()
		ctx := asCaller(t, rig, caller)
		viewer, err := rig.Served.RequestViewer(ctx)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		reads.take()
		seen, err := rig.Served.SessionsInList(ctx, ids, viewer)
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
	full, limited := model.BrowserActor(fullOutsider), model.BrowserActor(limitedOutsider)
	require("a list while nothing is private", full, everySeenSession, slices.Clone(everySeenSession))
	rig.MakePrivate(t)
	require("a list for a member of every project", model.BrowserActor(apitest.BrokerTestPerson), everySeenSession, slices.Clone(everySeenSession), "listed sessions", "every project")
	require("a list of stored sessions", full, []string{seenPlaced, seenUnplaced, seenHidden}, []string{seenPlaced, seenUnplaced}, "listed sessions")
	require("a list with ids without a row", full, everySeenSession, []string{seenPlaced, seenUnplaced, seenLiveOnly}, "listed sessions", "every project", "live list")
	require("a list for a limited member", limited, everySeenSession, []string{seenPlaced}, "listed sessions")
	unrecorded := model.Actor{Kind: "session", ID: seenNever, Owner: new(fullOutsider),
		Credential: &model.Credential{Session: seenNever, Projects: []string{apitest.BrokerTestProject}}}
	require("a list for an agent without a row that is in it", unrecorded, []string{seenNever, seenHidden}, []string{seenNever}, "listed sessions")
}

// TestAFieldNamesAnAgentWithoutARowToFullMembersAlone holds which ids a field shows that holds an id alone, such as the
// holder of a role, and what that costs. It never asks for the live agents, so a holder stays when its session ends.
func TestAFieldNamesAnAgentWithoutARowToFullMembersAlone(t *testing.T) {
	t.Parallel()
	const own = "a-limited-members-own-session"
	reads := &seenSessionReads{}
	rig := newSeenSessionsRig(t, reads)
	storetest.CompleteSessionHistory(t, rig.Database)
	apitest.SeedExec(t, rig.Database, "the limited member's session", `insert into agent_sessions (id, person) values ($1, $2)`, own, limitedOutsider)
	ids := append(slices.Clone(everySeenSession), own, core.LegionDaemonSessionPrefix+apitest.PrivateTestProject)
	require := func(name string, caller model.Actor, want []string, cost ...string) {
		t.Helper()
		ctx := asCaller(t, rig, caller)
		viewer, err := rig.Served.RequestViewer(ctx)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		reads.take()
		shows, err := core.ShownSessionsTo(ctx, rig.Served.Deps.Store.Pool, viewer, ids)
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
	full, limited := model.BrowserActor(fullOutsider), model.BrowserActor(limitedOutsider)
	require("a full member while nothing is private", full, ids)
	rig.MakePrivate(t)
	outside := []string{seenPlaced, seenUnplaced, seenLiveOnly, seenNever, own}
	require("a member of every project", model.BrowserActor(apitest.BrokerTestPerson), ids, "agent facts")
	require("a full member", full, outside, "agent facts")
	require("a limited member", limited, []string{seenPlaced, own}, "listed sessions", "agent facts")
	hiddenItself := model.Actor{Kind: "session", ID: seenHidden, Owner: new(fullOutsider),
		Credential: &model.Credential{Session: seenHidden, Projects: []string{apitest.BrokerTestProject}}}
	require("a hidden agent", hiddenItself, []string{seenPlaced, seenUnplaced, seenLiveOnly, seenHidden, seenNever, own}, "agent facts")
}
