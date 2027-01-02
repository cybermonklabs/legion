//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	listRunning = "ses-list-running"
	listEnded   = "ses-list-ended"
	listRole    = "role-list-t"
)

type agentsListRig struct {
	*statesRig
	database *store.Store
}

func newAgentsListRig(t *testing.T, options testserver.TestServerOptions, sessions ...map[string]any) agentsListRig {
	t.Helper()
	listenerURL, listener := testserver.NewFakeListener(t, nil, sessions)
	options.EnvoyURL = listenerURL
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	return agentsListRig{&statesRig{handler: handler, served: served, listener: listener}, database}
}

func agentsListOf(t *testing.T, what string, response *httptest.ResponseRecorder) statesAnswer {
	t.Helper()
	apitest.WantStatus(t, what, response, http.StatusOK)
	testserver.NewTourContract(t).Hold(t, testserver.TableRoute(t, "GET /api/v2/agents"), response)
	return apitest.DecodeBody[statesAnswer](t, response)
}

func (rig agentsListRig) list(t *testing.T, query string) statesAnswer {
	t.Helper()
	return agentsListOf(t, "GET /api/v2/agents?"+query, rig.Read(t, "/api/v2/agents?"+query, ""))
}

func TestTheAgentsListSaysWhichSessionsTheListenerKnowsByTheirRecordsAlone(t *testing.T) {
	t.Parallel()
	recorded := apitest.StatesSession(listRunning, apitest.StatesSeen)
	recorded["from_record"], recorded["state"] = true, "unresponsive"
	rig := newAgentsListRig(t, testserver.TestServerOptions{}, recorded, apitest.StatesSession("ses-list-box", apitest.StatesSeen))
	apitest.SeedExec(t, rig.database, "a file of a session that has ended", fileOfSession, listEnded)
	answer := rig.list(t, "")
	told := map[any]any{}
	for _, item := range answer.Items {
		if from, named := item["from_record"]; named {
			told[item["session_id"]] = from
		}
	}
	if len(answer.Items) != 2 || !reflect.DeepEqual(told, map[any]any{listRunning: true}) {
		t.Errorf("GET /api/v2/agents lists %v and says from_record of %v, want the two running sessions and true for %s alone", answer.sessionIDs(), told, listRunning)
	}
}

func TestTheAgentsReadsHideOtherProjectsFromATokenBoundToOne(t *testing.T) {
	t.Parallel()
	const (
		other                              = "SEALED"
		seen, hidden, hiddenEnded          = "session-of-SEEN-0001", apitest.SightHiddenSession, "session-of-HIDDEN-ended"
		sealed, sealedEnded                = "session-of-SEALED-0001", "session-of-SEALED-ended"
		hiddenHeld, hiddenRole, sealedRole = "a-role-in-a-hidden-session", "legion-hidden-tester", "legion-sealed-tester"
		hiddenPod, sealedPod               = "example-pod-b", "example-pod-c"
	)
	listener, _ := apitest.SessionsListener(t, `[
		{"session_id":"`+seen+`","title":"seen","machine_id":"example-listener","roles":["`+hiddenRole+`","`+sealedRole+`"],"last_seen":200},
		{"session_id":"`+hidden+`","title":"hidden","machine_id":"example-listener","roles":["`+hiddenHeld+`"],"last_seen":200},
		{"session_id":"`+sealed+`","title":"sealed","machine_id":"example-listener","roles":[],"last_seen":200}]`)
	pods := &apitest.FakePodReader{BindingsField: map[string]podview.Binding{seen: {Pod: "example-pod-a"}, hidden: {Pod: hiddenPod}, sealed: {Pod: sealedPod}}}
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener, PodView: pods}), nil)
	apitest.RequireTaken(t, "file a second project", f.Rig.AsPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": other, "name": "A second hidden project"}), http.StatusCreated)
	apitest.AccessWrite(t, f.Rig.Database, "make "+other+" private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, f.Rig.Deps.Events, other, model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	for session, project := range map[string]string{seen: apitest.SightSeen, hiddenEnded: apitest.SightHidden, sealed: other, sealedEnded: other} {
		apitest.SeedExec(t, f.Rig.Database, "place a session in "+project, `insert into session_projects (session_id, project_key) values ($1, $2)`, session, project)
	}
	for _, ended := range []string{hiddenEnded, sealedEnded} {
		apitest.SeedExec(t, f.Rig.Database, "a file of "+ended, `insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'photo-png', 'photo.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))`, ended)
	}

	caller := testserver.NewBrokerCaller(t)
	daemon, agent := testserver.LiveDaemonTokenOf(caller.Jkt, apitest.SightHidden), apitest.LiveNamedToken(caller.Jkt)
	daemon.Person, agent.Person, agent.Projects = apitest.SightOutsider, apitest.SightOutsider, []string{apitest.SightHidden}
	const daemonToken, agentToken = "the-daemon-of-the-project", "an-agent-bound-to-the-project"
	f.Rig.Broker.Says(daemonToken, daemon)
	f.Rig.Broker.Says(agentToken, agent)

	ids := []string{seen, hidden, hiddenEnded, sealed, sealedEnded}
	ofSealed := []string{sealed, sealedEnded, sealedRole, sealedPod}
	ofBoth := append([]string{hidden, hiddenEnded, hiddenHeld, hiddenRole, hiddenPod}, ofSealed...)
	names := func(body, name string) bool { return strings.Contains(body, `"`+name+`"`) }
	each := "id=" + strings.Join(ids, "&id=")
	owners := ""
	for _, path := range []string{"/api/v2/agents", "/api/v2/agents/pods?" + each, "/api/v2/known-sessions?" + each} {
		owners += f.Rig.AsPerson(t, http.MethodGet, path, nil).Body.String()
	}
	for _, name := range append([]string{seen}, ofBoth...) {
		if !names(owners, name) {
			t.Fatalf("the owner of both projects does not read %s, so what the tokens do not read proves nothing: %.900s", name, owners)
		}
	}
	for _, read := range []struct {
		target string
		rows   bool
	}{
		{"/api/v1/agents", true},
		{"/api/v2/agents", true},
		{"/api/v2/agents/states?" + each, true},
		{"/api/v2/agents/states?role=" + sealedRole, false},
		{"/api/v2/known-sessions?" + each, true},
		{"/api/v2/agents/pods?" + each, true},
	} {
		for token, hides := range map[string][]string{daemonToken: ofSealed, agentToken: ofBoth} {
			answer := f.Rig.Serve(caller.Presenting(t, http.MethodGet, read.target, token, nil))
			apitest.RequireTaken(t, "GET "+read.target+" with "+token, answer, http.StatusOK)
			body := answer.Body.String()
			if names(body, seen) != read.rows {
				t.Errorf("GET %s names %s to %s: %t, want %t: %.900s", read.target, seen, token, !read.rows, read.rows, body)
			}
			for _, name := range hides {
				if names(body, name) {
					t.Errorf("GET %s names %s, which is of a project hidden from it, to %s: %.900s", read.target, name, token, body)
				}
			}
		}
	}
	t.Run("a daemon reads the agents and the pods of its project", func(t *testing.T) {
		for target, of := range map[string][]string{
			"/api/v2/agents": {seen, hidden, hiddenHeld, hiddenRole},
			"/api/v2/agents/states?role=" + hiddenHeld: {hidden, hiddenHeld},
			"/api/v2/agents/pods?" + each:              {seen, hidden, hiddenPod},
			"/api/v2/known-sessions?" + each:           {seen, hidden, hiddenEnded},
		} {
			answer := f.Rig.Serve(caller.Presenting(t, http.MethodGet, target, daemonToken, nil))
			apitest.RequireTaken(t, "GET "+target, answer, http.StatusOK)
			body := answer.Body.String()
			for _, name := range of {
				if !names(body, name) {
					t.Errorf("GET %s does not name %s: %.900s", target, name, body)
				}
			}
		}
	})
}

func TestARestrictedMemberReadsNoListOfAgents(t *testing.T) {
	t.Parallel()
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: apitest.PodsListener(t)}), nil)
	for _, query := range []string{"", "?limit=0"} {
		refused := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/agents"+query, nil, apitest.SightRestricted)
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.RestrictedMember.Name() {
			t.Errorf("GET /api/v2/agents%s as a restricted member: %d %s, want 403 RESTRICTED_MEMBER", query, refused.Code, refused.Body)
		}
		agentsListOf(t, "a full member's read of "+query, apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/agents"+query, nil, apitest.SightOutsider))
	}
}

func TestTheAgentsListCutsAPageAndCountsWithoutRows(t *testing.T) {
	t.Parallel()
	const running = routing.DefaultListLimit + 10
	var sessions []map[string]any
	for index := range running {
		sessions = append(sessions, apitest.StatesSession(fmt.Sprintf("ses-many-%03d", index), apitest.StatesSeen))
	}
	rig := newAgentsListRig(t, testserver.TestServerOptions{}, sessions...)
	for query, want := range map[string]struct{ rows, limit int }{
		"": {routing.DefaultListLimit, routing.DefaultListLimit}, "limit=100": {running, 100}, "limit=7": {7, 7}, "limit=0": {0, 0},
	} {
		if answer := rig.list(t, query); len(answer.Items) != want.rows || answer.Total != running || answer.Limit != want.limit {
			t.Errorf("GET /api/v2/agents?%s answers %d rows of %d at limit %d, want %d of %d at %d",
				query, len(answer.Items), answer.Total, answer.Limit, want.rows, running, want.limit)
		}
	}
}

func TestTheAgentsListRefusesABadQuery(t *testing.T) {
	t.Parallel()
	rig := newAgentsListRig(t, testserver.TestServerOptions{}, apitest.StatesSession(listRunning, apitest.StatesSeen))
	for query, want := range map[string]apicode.Code{
		"ids=" + listRunning: apicode.QueryKeyUnknown,
		"id=" + listRunning:  apicode.QueryKeyUnknown,
		"role=" + listRole:   apicode.QueryKeyUnknown,
		"include=asks":       apicode.QueryKeyUnknown,
		"include=pod":        apicode.QueryKeyUnknown,
		"limit=201":          apicode.InvalidLimit,
	} {
		response := rig.Read(t, "/api/v2/agents?"+query, "")
		if response.Code != http.StatusBadRequest {
			t.Errorf("GET /api/v2/agents?%s: %d %.300s, want 400 %s", query, response.Code, response.Body, want.Name())
			continue
		}
		if code, text := testserver.RefusalOf(t, response); code != want.Name() {
			t.Errorf("GET /api/v2/agents?%s: %s %q, want %s", query, code, text, want.Name())
		}
	}
}

// eventfulPodReader runs atBindings and atSeries once, each inside its read.
type eventfulPodReader struct {
	apitest.FakePodReader
	atBindings, atSeries func()
	bindingReads         int
}

func (reader *eventfulPodReader) Bindings(ctx context.Context) (map[string]podview.Binding, error) {
	reader.bindingReads++
	runOnce(&reader.atBindings)
	return reader.FakePodReader.Bindings(ctx)
}

func (reader *eventfulPodReader) Read(ctx context.Context, sessions []podview.Session) ([]podview.Reading, error) {
	runOnce(&reader.atSeries)
	return reader.FakePodReader.Read(ctx, sessions)
}

func runOnce(event *func()) {
	if run := *event; run != nil {
		*event = nil
		run()
	}
}

func TestOpenAsksOfTheAgentsReadsCountAsTheOtherCountsOfAsksDo(t *testing.T) {
	t.Parallel()
	const session = "session-of-SEEN-0001"
	listener, _ := apitest.SessionsListener(t, `[{"session_id":"`+session+`","title":"seen","machine_id":"example-listener","last_seen":200}]`)
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener}), func(f *routedrives.SightFixture) {
		apitest.SeedExec(t, f.Rig.Database, "place the session in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, session, apitest.SightSeen)
	})
	for _, issue := range []string{f.Seen.Issue, f.Hidden.Issue} {
		apitest.SeedExec(t, f.Rig.Database, "an ask on "+issue, `insert into asks (issue_key, author, question)
			values ($1, jsonb_build_object('kind', 'session', 'id', $2::text), 'Which way?')`, issue, session)
	}
	boundToSeen := f.Rig.AgentOf(t, apitest.SightControl, apitest.SightSeen)
	type agent struct {
		SessionID string `json:"session_id"`
		OpenAsks  int    `json:"open_asks"`
	}
	for _, reader := range []struct {
		who  string
		get  func(path string) *httptest.ResponseRecorder
		want int
	}{
		{"a member of both projects", func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, apitest.SightControl)
		}, 2},
		{"a member of one", func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, apitest.SightOutsider)
		}, 1},
		{"an agent of one", func(path string) *httptest.ResponseRecorder { return boundToSeen(http.MethodGet, path, nil) }, 1},
	} {
		want := []agent{{session, reader.want}}
		answer := apitest.WantStatus(t, reader.who+" reads /api/v2/agents", reader.get("/api/v2/agents"), http.StatusOK)
		if page := apitest.DecodeBody[core.PageForTest[agent]](t, answer); !slices.Equal(page.Items, want) {
			t.Errorf("%s reads %v from GET /api/v2/agents, want %v", reader.who, page.Items, want)
		}
		answer = apitest.WantStatus(t, reader.who+" reads /api/v1/agents", reader.get("/api/v1/agents"), http.StatusOK)
		if rows := apitest.DecodeBody[[]agent](t, answer); !slices.Equal(rows, want) {
			t.Errorf("%s reads %v from GET /api/v1/agents, want %v", reader.who, rows, want)
		}
	}
}

func TestTheAgentsListSaysWhileNoAbsenceIsKnownThatItCanLackASessionAtWork(t *testing.T) {
	t.Parallel()
	sessions := &apitest.NativeSessions{}
	rig := newAgentsListRig(t, testserver.TestServerOptions{EnvoyDirectory: testserver.NativeDirectory(sessions)})
	running := map[string]time.Time{listRunning: time.Now()}
	for _, stands := range []struct {
		readService string
		stand       func()
		want        any
	}{
		{"away", func() { sessions.Stand(apitest.ReadServiceAway(), running) }, true},
		{"back", func() { sessions.Stand(apitest.ReadServiceBack(), running) }, nil},
	} {
		stands.stand()
		testserver.ExpireStoredRoster(t, rig.served)
		for _, query := range []string{"", "limit=0"} {
			listed := rig.Read(t, "/api/v2/agents?"+query, "")
			answer := agentsListOf(t, "GET /api/v2/agents?"+query, listed)
			if said := apitest.DecodeBody[map[string]any](t, listed)["absence_unknown"]; said != stands.want || answer.Total != 1 {
				t.Errorf("with the read service %s GET /api/v2/agents?%s counts %d sessions and says absence_unknown %v, want the one that is live and %v",
					stands.readService, query, answer.Total, said, stands.want)
			}
		}
	}
}

func TestTheAgentsListCutsTheRowsOfTheV1ListInEachOrder(t *testing.T) {
	t.Parallel()
	sessions := []map[string]any{apitest.StatesSession("ses-old-a", apitest.StatesSeen), apitest.StatesSession("ses-old-b", apitest.StatesSeen+1, listRole), apitest.StatesSession("ses-old-c", apitest.StatesSeen)}
	rig := newAgentsListRig(t, testserver.TestServerOptions{}, sessions...)
	listed := rig.Read(t, "/api/v1/agents", "")
	var rows []json.RawMessage
	if err := json.Unmarshal(listed.Body.Bytes(), &rows); err != nil || len(rows) != 3 {
		t.Fatalf("GET /api/v1/agents answers %d %s, want three rows", listed.Code, listed.Body)
	}
	b, a, c := string(rows[0]), string(rows[1]), string(rows[2])
	for query, want := range map[string]string{
		"limit=200&offset=0&sort=-last_seen":      `{"items":[` + b + `,` + a + `,` + c + `],"total":3,"limit":200,"offset":0}`,
		"limit=2&offset=2&sort=-last_seen":        `{"items":[` + c + `],"total":3,"limit":2,"offset":2}`,
		"limit=200&offset=0":                      `{"items":[` + a + `,` + b + `,` + c + `],"total":3,"limit":200,"offset":0}`,
		"limit=2&offset=2":                        `{"items":[` + c + `],"total":3,"limit":2,"offset":2}`,
		"sort=session_id&limit=1&after=ses-old-a": `{"items":[` + b + `],"total":3,"limit":1,"offset":0}`,
	} {
		if response := rig.Read(t, "/api/v2/agents?"+query, ""); response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != want {
			t.Errorf("GET /api/v2/agents?%s: %d %s, want 200 %s", query, response.Code, response.Body, want)
		}
	}
}
