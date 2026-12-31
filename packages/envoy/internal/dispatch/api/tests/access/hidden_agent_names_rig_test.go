//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	secretAgent = apitest.SightHiddenSession
	seenAgent   = "session-of-SEEN-0001"
	noAgent     = "session-of-NOBODY-0001"
	unplaced    = "session-of-NOWHERE-0001"
	ownRowOnly  = "session-of-OWNROW-0001"
	storedApart = "session-of-STORED-APART-0001"
	workedApart = "session-of-WORKED-APART-0001"
	storedBare  = "session-of-STORED-BARE-0001"
	secretTitle = "harbour rebuild"
	seenTitle   = "lighthouse repair"
	strayTitle  = "quarry survey"
	ownRowTitle = "granary repaint"
	storedTitle = "orchard census"
	workedTitle = "tannery audit"
	secretRole  = "legion-hidden-tester"
	openRole    = "reviewer"
	noSuchRole  = "legion-nosuch-tester"
	emptyRole   = "unheld-role"
)

var agentTitles = map[string]string{secretAgent: secretTitle, seenAgent: seenTitle, unplaced: strayTitle, ownRowOnly: ownRowTitle,
	storedApart: storedTitle, workedApart: workedTitle}

type agentListener struct {
	mu        sync.Mutex
	down      bool
	onLookup  func()
	interests map[string][]string
	holders   map[string]string
	liveness  map[string]any
}

func (l *agentListener) set(change func(*agentListener)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	change(l)
}

func agentOrigin(title string) map[string]any {
	place := strings.Fields(title)[0]
	return map[string]any{"session_title": title, "cwd": "/srv/" + place, "machine": place + "-machine", "host": place + "-host",
		"tmux": place + "-tmux", "pane": place + "-pane"}
}

func (l *agentListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	down, onLookup, liveness := l.down, l.onLookup, l.liveness
	l.mu.Unlock()
	answer := func(status int, body any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	record := func(session string) map[string]any {
		origin := agentOrigin(agentTitles[session])
		body := map[string]any{"session_id": session, "title": agentTitles[session], "dir": origin["cwd"], "machine_id": origin["machine"],
			"host": origin["host"], "roles": []string{}, "capabilities": []string{"btw"}, "state": "live", "last_seen": time.Now().UnixMilli()}
		maps.Copy(body, liveness)
		return body
	}
	if down {
		answer(http.StatusServiceUnavailable, map[string]any{"error": "the listener cannot read " + r.URL.Path})
		return
	}
	switch path := r.URL.Path; {
	case strings.HasPrefix(path, "/v1/registry/"):
		session := strings.TrimPrefix(path, "/v1/registry/")
		if onLookup != nil {
			onLookup()
		}
		if agentTitles[session] == "" {
			answer(http.StatusNotFound, map[string]any{"error": "no live session " + session})
			return
		}
		answer(http.StatusOK, record(session))
	case path == "/v1/sessions":
		answer(http.StatusOK, []map[string]any{record(secretAgent), record(seenAgent)})
	case strings.HasPrefix(path, "/v1/roles/"):
		role := strings.TrimPrefix(path, "/v1/roles/")
		holder, held := l.holders[role]
		if !held {
			answer(http.StatusNotFound, map[string]any{"error": "no holder for role " + role, "reason": "unclaimed"})
			return
		}
		body := record(holder)
		body["role"], body["holder"], body["holder_state"] = role, holder, "live"
		answer(http.StatusOK, body)
	case path == "/v1/interests/":
		rows := []map[string]any{}
		for _, session := range slices.Sorted(maps.Keys(l.interests)) {
			if topics := apitest.ListenerTopicsMatching(l.interests[session], r.URL.Query().Get("subject")); len(topics) != 0 {
				rows = append(rows, map[string]any{"session_id": session, "topics": topics, "updated_at": time.Now().UnixMilli()})
			}
		}
		answer(http.StatusOK, rows)
	case r.Method == http.MethodPost && path == "/v1/messages/send":
		var send struct {
			TargetSession string `json:"target_session"`
		}
		_ = json.NewDecoder(r.Body).Decode(&send)
		answer(http.StatusOK, map[string]any{"event_id": "envelope-for-" + send.TargetSession, "recipient": send.TargetSession})
	default:
		answer(http.StatusNotFound, map[string]any{"error": "not found"})
	}
}

type agentWorld struct {
	*testserver.SightFixture
	listener     *agentListener
	problemClaim http.Handler
	statements   *apitest.PoolStatements
}

func newAgentWorld(t *testing.T, whilePublic func(*agentWorld)) *agentWorld {
	t.Helper()
	statements := &apitest.PoolStatements{}
	return newTracedAgentWorld(t, statements, func(w *agentWorld) {
		w.statements = statements
		whilePublic(w)
	})
}

func newTracedAgentWorld(t *testing.T, tracer pgx.QueryTracer, whilePublic func(*agentWorld)) *agentWorld {
	t.Helper()
	holders := map[string]string{secretRole: secretAgent, openRole: secretAgent}
	world := &agentWorld{listener: &agentListener{holders: holders, interests: map[string][]string{}}}
	server := httptest.NewServer(world.listener)
	testcleanup.Add(t, server.Close)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, EnvoyURL: server.URL, NoAgentPublisher: true, Tracer: tracer})
	roles := apitest.HeldRoles{Holders: holders}
	api.ServerDepsForTest(rig.Served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: rig.Database, RoleClaims: roles, Sessions: roles}, ids)
	}
	world.problemClaim = inProblemForm(t, rig, http.MethodPut, "/api/v2/issues/{key}/claim")
	testserver.SightFixtureOn(t, rig, func(f *testserver.SightFixture) {
		world.SightFixture = f
		world.place(t, seenAgent, apitest.SightSeen)
		for _, person := range []string{apitest.SightControl, apitest.SightOutsider, apitest.SightRestricted} {
			testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "")
		}
		world.tie(t, secretAgent, apitest.SightControl)
		world.tie(t, seenAgent, apitest.SightControl)
		world.followedBy(secretAgent, seenAgent)
		whilePublic(world)
	})
	return world
}

func inProblemForm(t *testing.T, rig *testserver.BrokerTokenRig, method, pattern string) http.Handler {
	t.Helper()
	routes := api.ServerRoutesForTest(rig.Served)
	index := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool { return route.Method == method && route.Pattern == pattern })
	if index < 0 {
		t.Fatalf("the route table holds no %s %s", method, pattern)
	}
	route := routes[index]
	route.RefusalForm = core.RefusalProblem
	mux := http.NewServeMux()
	mux.Handle(method+" "+pattern, api.ServerRouteHandlerForTest(rig.Served, route))
	testcleanup.Add(t, func() {
		report, failed := testserver.HeldV2Report(testserver.TakeHeldV2RefusalsOf(method, pattern), func() (*testserver.TourContract, error) {
			rendered, err := api.RenderV2OpenAPIDocumentForTest([]core.ApiRouteForTest{route}, false)
			if err != nil {
				return nil, err
			}
			return testserver.TourContractOf("https://dispatch.test/a-claim-in-the-problem-form.json", rendered)
		})
		if failed {
			t.Errorf("a refusal of %s %s in the problem form holds to no schema of its document:\n%s", method, pattern, report)
		}
	})
	return mux
}

func (w *agentWorld) followedBy(sessions ...string) {
	w.listener.set(func(l *agentListener) {
		l.interests = map[string][]string{}
		for _, session := range sessions {
			l.interests[session] = []string{"notifications.dispatch.issue." + w.Seen.Issue + ".>"}
		}
	})
}

func (w *agentWorld) heldBy(role, session string) {
	w.listener.set(func(l *agentListener) {
		delete(l.holders, role)
		if session != "" {
			l.holders[role] = session
		}
	})
}

func (w *agentWorld) place(t *testing.T, session, project string) {
	t.Helper()
	w.placeApart(t, session, project, project)
}

func (w *agentWorld) placeApart(t *testing.T, session, stored, worked string) {
	t.Helper()
	apitest.SeedExec(t, w.Rig.Database, "store "+session+" in "+stored+" with work in "+worked, `
		with own as (
			insert into agent_sessions (id, project_key) values ($1, nullif($2, ''))
			on conflict (id) do update set project_key = excluded.project_key
		), filled as (
			insert into session_projects_filled (filled_at) select now() where not exists (select from session_projects_filled)
		)
		insert into session_projects (session_id, project_key) values ($1, $3)`, session, stored, worked)
}

func (w *agentWorld) tie(t *testing.T, session, person string) {
	t.Helper()
	apitest.SeedExec(t, w.Rig.Database, "forget the people of "+session, `delete from session_owners where session_id = $1`, session)
	apitest.SeedExec(t, w.Rig.Database, "tie "+session+" to "+person, `insert into session_owners (session_id, login) values ($1, $2)`, session, person)
}

func (w *agentWorld) as(t *testing.T, login, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, w.Rig.Handler, method, path, body, login)
}

func requireNamesNoSecret(t *testing.T, what, body string) {
	t.Helper()
	requireNamesNone(t, what, body, secretAgent, secretTitle, strings.Fields(secretTitle)[0], apitest.SightHidden)
}

func requireNamesNone(t *testing.T, what, body string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if at := strings.Index(strings.ToLower(body), strings.ToLower(secret)); at >= 0 {
			t.Errorf("%s names %q of an agent that its caller may not see: …%s…", what, secret, body[max(0, at-200):min(len(body), at+200)])
		}
	}
}
