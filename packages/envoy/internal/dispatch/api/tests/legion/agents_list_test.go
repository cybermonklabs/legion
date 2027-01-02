//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	listRunning = "ses-list-running"
	listEnded   = "ses-list-ended"
	listNever   = "ses-list-never"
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

func (rig agentsListRig) recordEnded(t *testing.T, session string) string {
	t.Helper()
	issue := testserver.CreateTestIssue(t, rig.handler, "ENDED", "An issue of last week")
	apitest.SeedExec(t, rig.database, "an event that the session wrote last week", `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ($1, 1000, 'message.created', jsonb_build_object('kind', 'session', 'id', $2::text), '{}', false, '2026-09-13T12:00:00Z')`, issue, session)
	apitest.SeedExec(t, rig.database, "the title that the session wrote under", `
		insert into session_titles (session_id, title, titled_at) values ($1, 'The ended planner', '2026-09-13T12:00:00Z')`, session)
	return issue
}

func (rig agentsListRig) silence() {
	rig.listener.Mu.Lock()
	defer rig.listener.Mu.Unlock()
	rig.listener.RefuseList = func(w http.ResponseWriter, _ string) bool {
		http.Error(w, "the listener is down", http.StatusServiceUnavailable)
		return true
	}
}

type agentsListAnswer struct {
	statesAnswer
	Unread []string `json:"unread"`
}

func agentsListOf(t *testing.T, what string, response *httptest.ResponseRecorder) agentsListAnswer {
	t.Helper()
	apitest.WantStatus(t, what, response, http.StatusOK)
	testserver.NewTourContract(t).Hold(t, testserver.TableRoute(t, "GET /api/v2/agents"), response)
	return apitest.DecodeBody[agentsListAnswer](t, response)
}

func (rig agentsListRig) list(t *testing.T, query string) agentsListAnswer {
	t.Helper()
	return agentsListOf(t, "GET /api/v2/agents?"+query, rig.Read(t, "/api/v2/agents?"+query, ""))
}

func TestTheAgentsListTellsARunningAnEndedAndAnUnknownSessionApart(t *testing.T) {
	t.Parallel()
	rig := newAgentsListRig(t, testserver.TestServerOptions{},
		apitest.StatesSession(listRunning, apitest.StatesSeen, "reviewer"), apitest.StatesSession("ses-list-other", apitest.StatesSeen))
	rig.recordEnded(t, listEnded)

	answer := rig.list(t, "ids="+strings.Join([]string{listRunning, listNever, listEnded, listRunning}, ","))
	if ids := answer.sessionIDs(); !slices.Equal(ids, []string{listEnded, listRunning}) || answer.Total != 2 || answer.Unread != nil {
		t.Fatalf("the list names %v of %d and could not read %v, want %s and %s of 2 and nothing unread", ids, answer.Total, answer.Unread, listEnded, listRunning)
	}
	running, _ := answer.item(listRunning)
	if running["state"] != "live" || running["last_seen"] != float64(apitest.StatesSeen) || running["dir"] != "/w/"+listRunning {
		t.Errorf("the running session's row is %v, want it live with what the listener says of it", running)
	}
	ended, _ := answer.item(listEnded)
	if ended["state"] != "gone" || ended["title"] != "The ended planner" || ended["last_activity"] != "2026-09-13T12:00:00Z" ||
		!reflect.DeepEqual(ended["roles"], []any{}) {
		t.Errorf("the ended session's row is %v, want it gone with the title it wrote under and its last event", ended)
	}

	alone := rig.Read(t, "/api/v2/agents?ids="+listNever, "")
	if want := `{"items":[],"total":0,"limit":50,"offset":0}`; alone.Code != http.StatusOK || strings.TrimSpace(alone.Body.String()) != want {
		t.Errorf("the list of a session that never was answers %d %s, want 200 %s", alone.Code, alone.Body, want)
	}

	rig.change(t, sessionsWithout(listRunning))
	if left := rig.list(t, "ids="+listRunning); len(left.Items) != 0 {
		t.Errorf("the list names %v after the session left and wrote nothing, want no row", left.Items)
	}
}

func TestTheAgentsListSaysWhichSessionsTheListenerKnowsByTheirRecordsAlone(t *testing.T) {
	t.Parallel()
	recorded := apitest.StatesSession(listRunning, apitest.StatesSeen)
	recorded["from_record"], recorded["state"] = true, "unresponsive"
	rig := newAgentsListRig(t, testserver.TestServerOptions{}, recorded, apitest.StatesSession("ses-list-box", apitest.StatesSeen))
	rig.recordEnded(t, listEnded)
	for query, rows := range map[string]int{"": 2, "ids=" + strings.Join([]string{listRunning, "ses-list-box", listEnded}, ","): 3} {
		answer := rig.list(t, query)
		told := map[any]any{}
		for _, item := range answer.Items {
			if from, named := item["from_record"]; named {
				told[item["session_id"]] = from
			}
		}
		if len(answer.Items) != rows || !reflect.DeepEqual(told, map[any]any{listRunning: true}) {
			t.Errorf("GET /api/v2/agents?%s lists %v and says from_record of %v, want %d rows and true for %s alone", query, answer.sessionIDs(), told, rows, listRunning)
		}
	}
}

func TestTheAgentsListFindsTheHolderOfARole(t *testing.T) {
	t.Parallel()
	rig := newAgentsListRig(t, testserver.TestServerOptions{},
		apitest.StatesSession("ses-b-holder", apitest.StatesSeen, listRole), apitest.StatesSession("ses-c-other", apitest.StatesSeen+1, "another-role"))
	rig.recordEnded(t, listEnded)
	for query, want := range map[string][]string{
		"role=" + listRole:                                                         {"ses-b-holder"},
		"role=" + listRole + "&role=another-role":                                  {"ses-b-holder", "ses-c-other"},
		"role=" + listRole + "&ids=ses-c-other," + listEnded:                       {"ses-b-holder", "ses-c-other", listEnded},
		"role=" + listRole + "&ids=ses-b-holder":                                   {"ses-b-holder"},
		"role=a-role-nobody-holds":                                                 {},
		"role=" + listRole + "&role=another-role&sort=-last_seen&ids=" + listEnded: {"ses-c-other", "ses-b-holder", listEnded},
	} {
		if answer := rig.list(t, query); !slices.Equal(answer.sessionIDs(), want) || answer.Total != len(want) {
			t.Errorf("GET /api/v2/agents?%s lists %v of %d, want %v", query, answer.sessionIDs(), answer.Total, want)
		}
	}
}

func TestTheAgentsListHidesAHiddenSessionAsOneThatNeverWas(t *testing.T) {
	t.Parallel()
	const seen, hiddenEnded, hiddenRole = "session-of-SEEN-0001", "session-of-HIDDEN-ended", "a-role-in-a-hidden-session"
	listener, _ := apitest.SessionsListener(t, `[
		{"session_id":"`+seen+`","title":"seen","machine_id":"example-listener","roles":["`+listRole+`","legion-hidden-tester"],"last_seen":200},
		{"session_id":"`+apitest.SightHiddenSession+`","title":"hidden","machine_id":"example-listener","roles":["`+hiddenRole+`"],"last_seen":200}]`)
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener}), func(f *routedrives.SightFixture) {
		for session, project := range map[string]string{seen: apitest.SightSeen, hiddenEnded: apitest.SightHidden} {
			apitest.SeedExec(t, f.Rig.Database, "place a session in "+project, `insert into session_projects (session_id, project_key) values ($1, $2)`, session, project)
		}
	})
	apitest.SeedExec(t, f.Rig.Database, "a file of the ended hidden session", `insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'photo-png', 'photo.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))`, hiddenEnded)
	asControl := func(path string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, apitest.SightControl)
	}
	ofAnotherProject := f.Rig.AgentOf(t, apitest.SightControl, apitest.SightSeen)
	outside := map[string]func(path string) *httptest.ResponseRecorder{
		"a person outside the project": func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, apitest.SightOutsider)
		},
		"a member's agent with a token of another project": func(path string) *httptest.ResponseRecorder {
			return ofAnotherProject(http.MethodGet, path, nil)
		},
	}
	for _, read := range []struct{ hidden, unknown, control string }{
		{"ids=" + apitest.SightHiddenSession, "ids=" + listNever, apitest.SightHiddenSession},
		{"ids=" + hiddenEnded, "ids=" + listNever, hiddenEnded},
		{"role=" + hiddenRole, "role=a-role-nobody-holds", apitest.SightHiddenSession},
		{"role=legion-hidden-tester", "role=a-role-nobody-holds", seen},
		{"limit=0&ids=" + apitest.SightHiddenSession, "limit=0&ids=" + listNever, ""},
	} {
		member := agentsListOf(t, "a member's read of "+read.hidden, asControl("/api/v2/agents?"+read.hidden))
		if member.Total != 1 || read.control != "" && !slices.Equal(member.sessionIDs(), []string{read.control}) {
			t.Errorf("a member reads %v of %d for %s, want %s, so what the others get proves nothing", member.sessionIDs(), member.Total, read.hidden, read.control)
		}
		for who, get := range outside {
			hidden, unknown := get("/api/v2/agents?"+read.hidden), get("/api/v2/agents?"+read.unknown)
			if hidden.Code != http.StatusOK || hidden.Code != unknown.Code || hidden.Body.String() != unknown.Body.String() {
				t.Errorf("%s reads %d %s for %s, want what %s answers: %d %s", who, hidden.Code, hidden.Body, read.hidden, read.unknown, unknown.Code, unknown.Body)
			}
		}
	}
	for who, get := range outside {
		both := agentsListOf(t, who, get("/api/v2/agents?ids="+apitest.SightHiddenSession+","+seen+","+hiddenEnded))
		if row, _ := both.item(seen); !slices.Equal(both.sessionIDs(), []string{seen}) || both.Total != 1 || !reflect.DeepEqual(row["roles"], []any{listRole}) {
			t.Errorf("%s reads %v of %d with the roles %v, want %s alone, without its role of the hidden project", who, both.sessionIDs(), both.Total, row["roles"], seen)
		}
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
	list, each := "include=pod&ids="+strings.Join(ids, ","), "id="+strings.Join(ids, "&id=")
	owners := f.Rig.AsPerson(t, http.MethodGet, "/api/v2/agents?"+list, nil).Body.String()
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
		{"/api/v2/agents?ids=" + strings.Join(ids, ","), true},
		{"/api/v2/agents?" + list, true},
		{"/api/v2/agents?role=" + sealedRole, false},
		{"/api/v2/agents/states?" + each, true},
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
			"/api/v2/agents":                    {seen, hidden, hiddenHeld, hiddenRole},
			"/api/v2/agents?role=" + hiddenHeld: {hidden, hiddenHeld},
			"/api/v2/agents?" + list:            {seen, hidden, hiddenEnded, hiddenHeld, hiddenRole, hiddenPod},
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
	for _, query := range []string{"", "?ids=pod", "?role=" + listRole, "?limit=0"} {
		refused := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/agents"+query, nil, apitest.SightRestricted)
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.RestrictedMember.Name() {
			t.Errorf("GET /api/v2/agents%s as a restricted member: %d %s, want 403 RESTRICTED_MEMBER", query, refused.Code, refused.Body)
		}
		agentsListOf(t, "a full member's read of "+query, apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/agents"+query, nil, apitest.SightOutsider))
	}
}

func TestTheAgentsListReadsNothingOfSessionsItWasNotAskedFor(t *testing.T) {
	t.Parallel()
	sessions := []map[string]any{apitest.StatesSession(listRunning, apitest.StatesSeen, listRole)}
	for index := range 300 {
		sessions = append(sessions, apitest.StatesSession(fmt.Sprintf("ses-crowd-%03d", index), apitest.StatesSeen))
	}
	sent := &storetest.SentStatements{}
	rig := newAgentsListRig(t, testserver.TestServerOptions{Store: storetest.SentStore(t, storetest.Open(t), sent)}, sessions...)
	issue := rig.recordEnded(t, listEnded)
	apitest.SeedExec(t, rig.database, "a private project, so that the list asks which sessions its caller sees",
		`insert into projects (key, name, owner, visibility, default_assignee) values ('HIDE', 'Hidden', 'bob', 'private', 'bob')`)
	apitest.SeedExec(t, rig.database, "the sessions' projects marked filled", `insert into session_projects_filled default values on conflict do nothing`)
	apitest.SeedExec(t, rig.database, "each session's project", `insert into session_projects (session_id, project_key)
		select session, (select project_key from issues where key = $1) from unnest(array[$2, $3]::text[] || array(select 'ses-crowd-' || lpad(n::text, 3, '0') from generate_series(0, 299) n)) session`,
		issue, listRunning, listEnded)
	named := func(query string) (named []string) {
		t.Helper()
		before := sent.StatementCount()
		rig.list(t, query)
		for _, statement := range sent.StatementsSince(before) {
			for argument := range 8 {
				values, _ := statement.Strings(argument)
				for _, value := range values {
					if strings.HasPrefix(value, "ses-") && !slices.Contains(named, value) {
						named = append(named, value)
					}
				}
			}
		}
		slices.Sort(named)
		return named
	}
	if whole := named("limit=1"); len(whole) < 300 {
		t.Fatalf("UNKNOWN: the statements of the whole list name %d sessions, want all, so what the others name proves nothing", len(whole))
	}
	for query, want := range map[string][]string{
		"ids=" + listRunning + "," + listEnded:              {listEnded, listRunning},
		"role=" + listRole:                                  {listRunning},
		"include=asks&ids=" + listRunning + "," + listEnded: {listEnded, listRunning},
	} {
		if got := named(query); !slices.Equal(got, want) {
			t.Errorf("the statements of GET /api/v2/agents?%s name %v, want %v alone", query, got, want)
		}
	}

	apitest.SeedExec(t, rig.database, "ten asks of each other session and three of the named ones", `insert into asks (issue_key, author, question)
		select $1, jsonb_build_object('kind', 'session', 'id', session), 'Which way?' from (
			select 'ses-crowd-' || lpad(n::text, 3, '0') as session from generate_series(0, 299) n, generate_series(1, 10)
			union all select unnest(array[$2, $2, $3]::text[])) asked`, issue, listRunning, listEnded)
	apitest.SeedExec(t, rig.database, "the statistics of the asks", `analyze asks`)
	for query, want := range map[string]float64{
		"ids=" + listRunning + "," + listEnded: 3,
		"limit=1":                              10,
		"ids=" + listNever:                     0,
		"limit=0":                              0,
		"limit=0&ids=" + listRunning:           0,
	} {
		before, counted, read := sent.StatementCount(), false, 0.0
		rig.list(t, "include=asks&"+query)
		for _, statement := range sent.StatementsSince(before) {
			if !strings.Contains(statement.SQL, "user_ask_snooze") {
				continue
			}
			counted = true
			plan, _ := apitest.AnalyzeSent(t, rig.database, statement)
			for _, node := range plan.EveryNode() {
				if node.RelationName == "asks" {
					read += (node.Rows + node.RemovedByFilter) * node.Loops
				}
			}
		}
		if read != want || counted != (want > 0) {
			t.Errorf("GET /api/v2/agents?include=asks&%s reads %v asks for its counts (a count was sent: %t), want %v: those of its page", query, read, counted, want)
		}
	}
}

func TestTheAgentsListCutsNamedSessionsAsAnyPageAndCountsWithoutRows(t *testing.T) {
	t.Parallel()
	var sessions []map[string]any
	var ids []string
	for index := range core.DefaultListLimit + 10 {
		ids = append(ids, fmt.Sprintf("ses-many-%03d", index))
		sessions = append(sessions, apitest.StatesSession(ids[index], apitest.StatesSeen))
	}
	rig := newAgentsListRig(t, testserver.TestServerOptions{}, sessions...)
	byID := "ids=" + strings.Join(ids, ",")
	for _, read := range []struct {
		query string
		rows  int
		limit int
	}{
		{byID, core.DefaultListLimit, core.DefaultListLimit}, {byID + "&limit=100", len(ids), 100}, {byID + "&limit=7", 7, 7}, {byID + "&limit=0", 0, 0}, {"", core.DefaultListLimit, core.DefaultListLimit}, {"limit=0", 0, 0},
	} {
		answer := rig.list(t, read.query)
		if len(answer.Items) != read.rows || answer.Total != len(ids) || answer.Limit != read.limit {
			t.Errorf("GET /api/v2/agents?%.20s… answers %d rows of %d at limit %d, want %d of %d at %d",
				read.query, len(answer.Items), answer.Total, answer.Limit, read.rows, len(ids), read.limit)
		}
	}
}

func TestTheAgentsListRefusesABadQuery(t *testing.T) {
	t.Parallel()
	rig := newAgentsListRig(t, testserver.TestServerOptions{}, apitest.StatesSession(listRunning, apitest.StatesSeen))
	names := make([]string, 101)
	for index := range names {
		names[index] = fmt.Sprintf("ses-%d", index)
	}
	long := strings.Repeat("s", core.KnownSessionIDMax+1)
	for query, want := range map[string]apicode.Code{
		"ids=" + strings.Join(names, ","):                             apicode.CapExceeded,
		"ids=" + strings.Join(names[:100], ",") + "&role=" + listRole: apicode.CapExceeded,
		"ids=":                              apicode.InvalidInput,
		"ids=" + listRunning + ",":          apicode.InvalidInput,
		"ids=" + long:                       apicode.CapExceeded,
		"ids=" + listRunning + ",,x":        apicode.InvalidInput,
		"role=":                             apicode.InvalidInput,
		"role=" + long:                      apicode.CapExceeded,
		"include=turns":                     apicode.InvalidQuery,
		"include=pod":                       apicode.InvalidInput,
		"include=pod&role=" + listRole:      apicode.InvalidInput,
		"id=" + listRunning:                 apicode.QueryKeyUnknown,
		"ids=" + listRunning + "&limit=201": apicode.InvalidLimit,
	} {
		response := rig.Read(t, "/api/v2/agents?"+query, "")
		if response.Code != http.StatusBadRequest {
			t.Errorf("GET /api/v2/agents?%.60s: %d %.300s, want 400 %s", query, response.Code, response.Body, want.Name())
			continue
		}
		if code, text := testserver.RefusalOf(t, response); code != want.Name() {
			t.Errorf("GET /api/v2/agents?%.60s: %s %q, want %s", query, code, text, want.Name())
		}
	}
	names[0], names[1], names[2] = listRunning, "no%20session", "a%07b"
	if named := rig.list(t, "ids="+strings.Join(names[:100], ",")); !slices.Equal(named.sessionIDs(), []string{listRunning}) {
		t.Errorf("one session among 99 names of none, two of them no session id, lists %v, want %s alone", named.sessionIDs(), listRunning)
	}
}

func TestTheAgentsListBringsThePodsOfNamedSessionsOnRequest(t *testing.T) {
	t.Parallel()
	reader := &apitest.FakePodReader{BindingsField: map[string]podview.Binding{listRunning: {Pod: "example-pod-a"}, listEnded: {Pod: "example-pod-b"}}}
	rig := newAgentsListRig(t, testserver.TestServerOptions{PodView: reader},
		apitest.StatesSession(listRunning, apitest.StatesSeen), apitest.StatesSession("ses-list-box", apitest.StatesSeen))
	rig.recordEnded(t, listEnded)
	ids := "ids=" + strings.Join([]string{listRunning, "ses-list-box", listEnded}, ",")

	for _, item := range rig.list(t, ids).Items {
		if _, brought := item["pod"]; brought {
			t.Errorf("the list brings the pod of %v unasked", item["session_id"])
		}
	}
	answer := rig.list(t, ids+"&include=pod")
	const readAt = "2026-12-22T17:00:00Z"
	want := map[string]any{
		"pod": "example-pod-a", "state": "running", "restarts": nil, "cpu_cores": 0.5, "cpu_limit_cores": 4.0,
		"memory_bytes": nil, "memory_limit_bytes": nil, "disk_bytes": nil, "disk_limit_bytes": 53687091200.0, "measured_at": readAt,
		"last_turn_at": readAt, "turns_read_at": readAt, "spend_usd": 804.28, "spend_read_at": readAt,
		"logs_url": "https://console.cloud.google.com/logs/query;query=example-pod-a",
	}
	if running, _ := answer.item(listRunning); !reflect.DeepEqual(running["pod"], any(want)) {
		t.Errorf("the running session's pod is %v, want %v", running["pod"], want)
	}
	for _, without := range []string{"ses-list-box", listEnded} {
		if item, listed := answer.item(without); !listed || item["pod"] != nil {
			t.Errorf("the row of %s is %v, want it listed without a pod", without, item)
		}
	}
	if answer.Unread != nil {
		t.Errorf("the list could not read %v, want nothing unread", answer.Unread)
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

const (
	waitStays, waitByRole, waitEnded = "session-of-SEEN-0001", "session-of-SEEN-0002", "session-of-HIDDEN-ended"
	waitStayingPod, waitOtherPod     = "example-pod-a", "example-pod-b"
	waitRole, waitTitleAfter         = "legion-hidden-tester", "A title of after the read"
)

// newWaitRig lists sessions of two public projects, and answers what changes one project and a title of it. heard is
// whether the server hears of that change at once.
func newWaitRig(t *testing.T, reader *eventfulPodReader) (read func(query, login string) (agentsListAnswer, string), change func(heard bool)) {
	t.Helper()
	listener, _ := apitest.SessionsListener(t, `[
		{"session_id":"`+waitStays+`","title":"stays","machine_id":"example-listener","roles":["`+waitRole+`"],"last_seen":200},
		{"session_id":"`+waitByRole+`","title":"by role","machine_id":"example-listener","roles":["`+waitRole+`"],"last_seen":200},
		{"session_id":"`+apitest.SightHiddenSession+`","title":"other","machine_id":"example-listener","roles":[],"last_seen":200}]`)
	reader.BindingsField = map[string]podview.Binding{waitStays: {Pod: waitStayingPod}, apitest.SightHiddenSession: {Pod: waitOtherPod}}
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener, PodView: reader}), nil)
	for session, project := range map[string]string{waitStays: apitest.SightSeen, waitByRole: apitest.SightSeen, waitEnded: apitest.SightHidden} {
		apitest.SeedExec(t, f.Rig.Database, "place a session in "+project, `insert into session_projects (session_id, project_key) values ($1, $2)`, session, project)
	}
	apitest.SeedExec(t, f.Rig.Database, "a file of the ended session", `insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'photo-png', 'photo.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))`, waitEnded)
	apitest.SeedExec(t, f.Rig.Database, "the title of the ended session", `insert into session_titles (session_id, title, titled_at) values ($1, 'A title of before', now())`, waitEnded)
	f.HiddenNoLonger(t)
	api.ServerSocketAccessForTest(f.Rig.Served).Invalidate()
	read = func(query, login string) (agentsListAnswer, string) {
		t.Helper()
		response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/agents?include=pod&"+query, nil, login)
		return agentsListOf(t, login+" reads "+query, response), response.Body.String()
	}
	return read, func(heard bool) {
		apitest.AccessWrite(t, f.Rig.Database, "change who reads the project", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, f.Rig.Deps.Events, apitest.SightHidden, model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
		apitest.SeedExec(t, f.Rig.Database, "a new title of the ended session", `update session_titles set title = $2 where session_id = $1`, waitEnded, waitTitleAfter)
		if heard {
			api.ServerSocketAccessForTest(f.Rig.Served).Invalidate()
		}
	}
}

func TestTheAgentsListIsDecidedAfterItsPodsAreRead(t *testing.T) {
	t.Parallel()
	query := "role=" + waitRole + "&ids=" + strings.Join([]string{waitStays, apitest.SightHiddenSession, waitEnded}, ",")
	every := []string{waitEnded, apitest.SightHiddenSession, waitStays, waitByRole}
	atBindings := func(reader *eventfulPodReader, event func()) { reader.atBindings = event }
	atSeries := func(reader *eventfulPodReader, event func()) { reader.atSeries = event }
	for name, row := range map[string]struct {
		during func(reader *eventfulPodReader, event func())
		heard  bool
	}{
		"the bindings": {atBindings, true}, "the bindings, before the server hears of it": {atBindings, false},
		"the series": {atSeries, true}, "the series, before the server hears of it": {atSeries, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reader := &eventfulPodReader{}
			read, change := newWaitRig(t, reader)
			if before, body := read(query, apitest.SightOutsider); before.Total != len(every) {
				t.Fatalf("UNKNOWN: before the change the list holds %s, want %v, so what it leaves out after proves nothing", body, every)
			}
			happened := false
			row.during(reader, func() { change(row.heard); happened = true })
			after, body := read(query, apitest.SightOutsider)
			if !happened {
				t.Fatal("UNKNOWN: the change did not happen during the read")
			}
			stays, _ := after.item(waitStays)
			if pod, _ := stays["pod"].(map[string]any); !slices.Equal(after.sessionIDs(), []string{waitStays}) || after.Total != 1 || after.Unread != nil ||
				pod["pod"] != waitStayingPod || !reflect.DeepEqual(stays["roles"], []any{}) {
				t.Errorf("the list holds %s, want %s alone, with its pod and no role", body, waitStays)
			}
			for _, left := range []string{waitByRole, apitest.SightHiddenSession, waitEnded, waitTitleAfter, waitOtherPod} {
				if strings.Contains(body, `"`+left+`"`) {
					t.Errorf("the list still holds %q: %s", left, body)
				}
			}
			if member, text := read(query, apitest.SightControl); member.Total != len(every) || !strings.Contains(text, waitTitleAfter) || !strings.Contains(text, waitOtherPod) {
				t.Errorf("a member reads %s, want all of %v with the new title and both pods", text, every)
			}
		})
	}
}

func TestTheAgentsListNamesUnreadPodsOnlyBesideASessionThatRuns(t *testing.T) {
	t.Parallel()
	reader := &eventfulPodReader{FakePodReader: apitest.FakePodReader{BindingErr: errors.New("Monitoring failed")}}
	read, change := newWaitRig(t, reader)
	query := "ids=" + apitest.SightHiddenSession
	if before, body := read(query, apitest.SightOutsider); before.Total != 1 || !slices.Equal(before.Unread, []string{"pod"}) {
		t.Fatalf("with the session in it the list is %s, want the session and pod unread", body)
	}
	reader.atBindings = func() { change(true) }
	if after, body := read(query, apitest.SightOutsider); after.Total != 0 || len(after.Items) != 0 || after.Unread != nil {
		t.Errorf("without the session in it the list is %s, want no row, a total of 0 and nothing unread", body)
	}
}

func TestTheAgentsListWaitsForNoPodsThatItCannotAnswer(t *testing.T) {
	t.Parallel()
	reader := &eventfulPodReader{FakePodReader: apitest.FakePodReader{BindingsField: map[string]podview.Binding{listRunning: {Pod: "example-pod-a"}}}}
	rig := newAgentsListRig(t, testserver.TestServerOptions{PodView: reader}, apitest.StatesSession(listRunning, apitest.StatesSeen))
	rig.recordEnded(t, listEnded)
	reads := func(query string, want int) {
		t.Helper()
		before := reader.bindingReads
		rig.list(t, "include=pod&"+query)
		if got := reader.bindingReads - before; got != want {
			t.Errorf("GET /api/v2/agents?include=pod&%s asks %d times which session runs in which pod, want %d", query, got, want)
		}
	}
	reads("ids="+listRunning+","+listEnded, 1)
	reads("ids="+listEnded, 0)
	reads("ids="+listNever, 0)
	reads("limit=0&ids="+listRunning, 0)
	rig.silence()
	testserver.ExpireStoredRoster(t, rig.served)
	reads("ids="+listRunning+","+listEnded, 0)
}

func TestAFailedReadOfThePodsIsLoggedAsEachRouteAnswersIt(t *testing.T) {
	t.Parallel()
	bound := map[string]podview.Binding{listRunning: {Pod: "example-pod-a"}}
	for name, reader := range map[string]*apitest.FakePodReader{
		"the bindings": {BindingErr: errors.New("Monitoring failed")},
		"the series":   {BindingsField: bound, Err: errors.New("query the pods' series: 403 Forbidden")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logs := new(logtest.Recorder)
			rig := newAgentsListRig(t, testserver.TestServerOptions{PodView: reader, Logger: slog.New(logs)}, apitest.StatesSession(listRunning, apitest.StatesSeen))
			// Each log line that a read writes, without the line of the request, and whether it names a refusal.
			refusalIn := func(path string, status int) map[string]bool {
				t.Helper()
				before := len(logs.Records())
				apitest.WantStatus(t, "GET "+path, rig.Read(t, path, ""), status)
				refusals := map[string]bool{}
				for _, record := range logs.Records()[before:] {
					if fields := apitest.RefusalRecordFields(record); strings.Contains(record.Message, "cannot read") {
						refusals[record.Message] = fields["code"] == apicode.PodViewUnavailable.Name() && fields["status"] == "503"
						if fields["operation"] == "" || fields["error_types"] == "" {
							t.Errorf("GET %s logs %q with %v, want the route and the cause", path, record.Message, fields)
						}
					}
				}
				return refusals
			}
			listed := refusalIn("/api/v2/agents?include=pod&ids="+listRunning, http.StatusOK)
			if refusal, logged := listed["dispatch: cannot read the pods of the listed agents"]; !logged || refusal {
				t.Errorf("the list, which answers 200, logs %v, want the pods it cannot read and no refusal", listed)
			}
			for message, refusal := range listed {
				if refusal {
					t.Errorf("the list, which answers 200, logs a refusal: %q", message)
				}
			}
			refused := refusalIn("/api/v2/agents/pods?id="+listRunning, http.StatusServiceUnavailable)
			if !slices.Contains(slices.Collect(maps.Values(refused)), true) {
				t.Errorf("GET /api/v2/agents/pods, which answers 503, logs %v, want its refusal", refused)
			}
		})
	}
}

func TestTheAgentsListRefusesPodsToALimitedTokenAndListsForIt(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, session, code string, get func(path string) *httptest.ResponseRecorder) {
		t.Helper()
		today := get("/api/v2/agents/pods?id=" + session)
		refused := get("/api/v2/agents?include=pod&ids=" + session)
		wantCode, wantText := testserver.RefusalOf(t, today)
		if gotCode, gotText := testserver.RefusalOf(t, refused); today.Code != http.StatusForbidden || wantCode != code ||
			refused.Code != today.Code || gotCode != wantCode || gotText != wantText {
			t.Errorf("include=pod answers %d %s, want what the read of the pods answers, 403 %s: %d %s", refused.Code, refused.Body, code, today.Code, today.Body)
		}
		for _, query := range []string{"ids=" + session, "limit=1"} {
			agentsListOf(t, "the list without pods", get("/api/v2/agents?"+query))
		}
	}
	t.Run("a read-only token", func(t *testing.T) {
		t.Parallel()
		world := routedrives.NewDriveRig(t)
		api.ServerDepsForTest(world.Rig.Served).PodView = testserver.AgentPodDemandReader(t, world.Rig.Database.Pool)
		reader, writer := world.BrokerSend("a read-only token", world.ReadOnly), world.BrokerSend("a writing token", world.Writer)
		check(t, apitest.DriveSession, apicode.ReadOnlyToken.Name(), func(path string) *httptest.ResponseRecorder { return world.Rig.Serve(reader.Request(t, path)) })
		demand := func() (count int) {
			if err := world.Raw.Pool.QueryRow(t.Context(), `select count(*) from podview_metric_cache`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			return count
		}
		if before := demand(); before != 0 {
			t.Errorf("the refused reads left %d rows of demand, want none", before)
		}
		agentsListOf(t, "a writing token's read of the pods", world.Rig.Serve(writer.Request(t, "/api/v2/agents?include=pod&ids="+apitest.DriveSession)))
		if after := demand(); after != 1 {
			t.Errorf("a writing token's read left %d rows of demand, want one, so none after a refusal proves nothing", after)
		}
	})
	t.Run("a delegated token", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewDelegationAPIRigOn(t, nil, testserver.TestServerOptions{EnvoyURL: apitest.PodsListener(t), PodView: &apitest.FakePodReader{}})
		check(t, rig.Subject, apicode.DelegationOnlyToken.Name(), func(path string) *httptest.ResponseRecorder { return rig.Send(t, http.MethodGet, path, nil, "") })
	})
}

func TestTheAgentsListBringsAPersonsAskCountsOnRequest(t *testing.T) {
	t.Parallel()
	const quiet = "ses-list-quiet"
	rig := newAgentsListRig(t, testserver.TestServerOptions{}, apitest.StatesSession(listRunning, apitest.StatesSeen), apitest.StatesSession(quiet, apitest.StatesSeen))
	issue := rig.recordEnded(t, listEnded)
	handed := testserver.OpenAskAs(t, rig.handler, issue, listRunning, "Who signs it off?")
	apitest.WantStatus(t, "hand an ask to bob", apitest.DispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/asks/"+handed, map[string]any{"asked_of": "bob"}, "alice"), http.StatusOK)
	testserver.OpenAskAs(t, rig.handler, issue, listRunning, "Which way first?")
	testserver.OpenAskAs(t, rig.handler, issue, listEnded, "Which day?")

	for _, query := range []string{"", "ids=" + listRunning} {
		for _, item := range rig.list(t, query).Items {
			if _, brought := item["asks"]; brought {
				t.Errorf("GET /api/v2/agents?%s brings the asks of %v unasked", query, item["session_id"])
			}
		}
	}
	counts := func(waitingOnYou float64, issues ...any) any {
		return map[string]any{"waiting_on_you": waitingOnYou, "waiting_on_agent": 0.0, "issue_keys": append([]any{}, issues...)}
	}
	for login, want := range map[string]map[any]any{
		"alice": {listRunning: counts(1, issue), quiet: counts(0), listEnded: counts(1, issue)},
		"bob":   {listRunning: counts(1, issue), quiet: counts(0), listEnded: counts(0, issue)},
	} {
		for query, rows := range map[string]int{"include=asks": 2, "include=asks&ids=" + strings.Join([]string{listRunning, quiet, listEnded}, ","): 3} {
			answer := agentsListOf(t, query, apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/agents?"+query, nil, login))
			if len(answer.Items) != rows || answer.Unread != nil {
				t.Fatalf("GET /api/v2/agents?%s as %s lists %v and could not read %v, want %d rows", query, login, answer.sessionIDs(), answer.Unread, rows)
			}
			for _, item := range answer.Items {
				if !reflect.DeepEqual(item["asks"], want[item["session_id"]]) {
					t.Errorf("GET /api/v2/agents?%s as %s counts %v for %v, want %v", query, login, item["asks"], item["session_id"], want[item["session_id"]])
				}
			}
		}
	}
}

func TestTheAgentsListCountsNoAskOfAHiddenProject(t *testing.T) {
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
	for login, want := range map[string][]any{apitest.SightControl: {f.Hidden.Issue, f.Seen.Issue}, apitest.SightOutsider: {f.Seen.Issue}} {
		answer := agentsListOf(t, "the list as "+login, apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/agents?include=asks&ids="+session, nil, login))
		row, _ := answer.item(session)
		if asks, _ := row["asks"].(map[string]any); !reflect.DeepEqual(asks["issue_keys"], any(want)) {
			t.Errorf("%s reads the asks %v, want those on %v", login, row["asks"], want)
		}
	}
}

// TestTheAgentsReadsTallyWhatTheirReaderMayRead holds the open asks and the last activity of an agent to what its reader may read. Who
// does not see HIDDEN gets the time of the agent's newest event that they may read, not that of its later message to an agent of
// HIDDEN, nor that of an event on SEEN's issue which a credential of HIDDEN wrote. An agent that wrote nothing else has none.
func TestTheAgentsReadsTallyWhatTheirReaderMayRead(t *testing.T) {
	t.Parallel()
	const session, onlyHidden = "session-of-SEEN-0001", "session-of-SEEN-0002"
	listener, _ := apitest.SessionsListener(t, `[
		{"session_id":"`+session+`","title":"seen","machine_id":"example-listener","last_seen":200},
		{"session_id":"`+onlyHidden+`","title":"seen too","machine_id":"example-listener","last_seen":100}]`)
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener}), func(f *routedrives.SightFixture) {
		apitest.SeedExec(t, f.Rig.Database, "place the sessions in SEEN", `insert into session_projects (session_id, project_key) values ($1, $3), ($2, $3)`,
			session, onlyHidden, apitest.SightSeen)
	})
	for _, issue := range []string{f.Seen.Issue, f.Hidden.Issue} {
		apitest.SeedExec(t, f.Rig.Database, "an ask on "+issue, `insert into asks (issue_key, author, question)
			values ($1, jsonb_build_object('kind', 'session', 'id', $2::text), 'Which way?')`, issue, session)
	}
	first := time.Date(2026, time.September, 13, 12, 0, 0, 0, time.UTC)
	for hours, project := range []string{apitest.SightSeen, apitest.SightHidden} {
		apitest.InsertEventRow(t, f.Rig.Database, f.Seen.Issue, "comment.created", `{"kind":"session","id":"`+session+`","project":"`+project+`"}`, `{}`,
			first.Add(time.Duration(hours)*time.Hour))
	}
	last := first.Add(2 * time.Hour)
	for _, writer := range []string{session, onlyHidden} {
		var post string
		if err := f.Rig.Database.Pool.QueryRow(t.Context(), `insert into comments (direct_session_id, author, body)
			values ($1, jsonb_build_object('kind', 'session', 'id', $2::text), 'Soon.') returning id::text`, apitest.SightHiddenSession, writer).Scan(&post); err != nil {
			t.Fatalf("%s writes to the hidden agent: %v", writer, err)
		}
		apitest.SeedExec(t, f.Rig.Database, "the event of "+writer+"'s message", `insert into events (seq, type, actor, payload, notify, created_at)
			values (0, 'comment.created', jsonb_build_object('kind', 'session', 'id', $1::text), jsonb_build_object('id', $2::text, 'direct_session_id', $3::text), false, $4)`,
			writer, post, apitest.SightHiddenSession, last)
	}
	boundToSeen := f.Rig.AgentOf(t, apitest.SightControl, apitest.SightSeen)
	type agent struct {
		SessionID    string `json:"session_id"`
		OpenAsks     int    `json:"open_asks"`
		LastActivity string `json:"last_activity"`
	}
	ofBoth := []agent{{session, 2, last.Format(time.RFC3339)}, {onlyHidden, 0, last.Format(time.RFC3339)}}
	ofOne := []agent{{session, 1, first.Format(time.RFC3339)}, {onlyHidden, 0, ""}}
	readers := []struct {
		who  string
		get  func(path string) *httptest.ResponseRecorder
		want []agent
	}{
		{"a member of both projects", func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, apitest.SightControl)
		}, ofBoth},
		{"a member of one", func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, apitest.SightOutsider)
		}, ofOne},
		{"an agent of one", func(path string) *httptest.ResponseRecorder { return boundToSeen(http.MethodGet, path, nil) }, ofOne},
	}
	check := func(while string) {
		t.Helper()
		for _, reader := range readers {
			who := while + ", " + reader.who
			for _, path := range []string{"/api/v2/agents", "/api/v2/agents?ids=" + session + "," + onlyHidden} {
				answer := apitest.WantStatus(t, who+" reads "+path, reader.get(path), http.StatusOK)
				if page := apitest.DecodeBody[core.PageForTest[agent]](t, answer); !slices.Equal(page.Items, reader.want) {
					t.Errorf("%s reads %v from GET %s, want %v", who, page.Items, path, reader.want)
				}
			}
			answer := apitest.WantStatus(t, who+" reads /api/v1/agents", reader.get("/api/v1/agents"), http.StatusOK)
			if rows := apitest.DecodeBody[[]agent](t, answer); !slices.Equal(rows, reader.want) {
				t.Errorf("%s reads %v from GET /api/v1/agents, want %v", who, rows, reader.want)
			}
		}
	}
	check("while row security is off")
	storetest.TurnRowSecurityOn(t, f.Rig.Database)
	check("while row security is on")
}

func TestNobodyButAPersonReadsTheAskCountsOfTheAgentsList(t *testing.T) {
	t.Parallel()
	rig := newAgentsListRig(t, testserver.TestServerOptions{}, apitest.StatesSession(listRunning, apitest.StatesSeen))
	for _, query := range []string{"include=asks", "include=pod,asks&ids=" + listRunning, "include=pod&include=asks&ids=" + listRunning} {
		refused := apitest.AgentRequest(t, rig.handler, http.MethodGet, "/api/v2/agents?"+query, nil, "agent-token")
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.Name() {
			t.Errorf("GET /api/v2/agents?%s with a token of no person: %d %s, want 403 OAUTH_SCOPE_REQUIRED", query, refused.Code, refused.Body)
		}
		rig.list(t, query)
	}
	agentsListOf(t, "the list without asks", apitest.AgentRequest(t, rig.handler, http.MethodGet, "/api/v2/agents", nil, "agent-token"))
	agentsListOf(t, "the pods without asks", apitest.AgentRequest(t, rig.handler, http.MethodGet, "/api/v2/agents?include=pod&ids="+listRunning, nil, "agent-token"))
}

func TestTheAgentsListCallsNoSessionEndedWithoutAFreshListOfThoseThatRun(t *testing.T) {
	t.Parallel()
	reader := &apitest.FakePodReader{BindingsField: map[string]podview.Binding{listRunning: {Pod: "example-pod-a"}}}
	rig := newAgentsListRig(t, testserver.TestServerOptions{PodView: reader}, apitest.StatesSession(listRunning, apitest.StatesSeen))
	issue := rig.recordEnded(t, listEnded)
	testserver.OpenAskAs(t, rig.handler, issue, listRunning, "Which way first?")
	ids := "ids=" + strings.Join([]string{listRunning, listEnded, listNever}, ",")
	states := func(answer agentsListAnswer) map[any]any {
		states := map[any]any{}
		for _, item := range answer.Items {
			states[item["session_id"]] = item["state"]
		}
		return states
	}
	if fresh := rig.list(t, ids); !reflect.DeepEqual(states(fresh), map[any]any{listRunning: "live", listEnded: "gone"}) || fresh.Unread != nil {
		t.Fatalf("with a fresh list the states are %v and %v is unread, want live and gone and nothing unread", states(fresh), fresh.Unread)
	}

	rig.silence()
	testserver.ExpireStoredRoster(t, rig.served)
	silent := rig.list(t, ids)
	if !reflect.DeepEqual(states(silent), map[any]any{listRunning: "unknown", listEnded: "unknown"}) || !slices.Equal(silent.Unread, []string{"state"}) {
		t.Errorf("with no list of those that run the states are %v and %v is unread, want unknown for both and state", states(silent), silent.Unread)
	}
	if silent = rig.list(t, ids+"&role="+listRole); len(silent.Items) != 2 || !slices.Equal(silent.Unread, []string{"state", "role"}) {
		t.Errorf("with a role and no list of those that run the answer holds %d sessions and %v is unread, want the 2 that ids names, state and role", len(silent.Items), silent.Unread)
	}
	if silent = rig.list(t, ids+"&include=pod,asks"); !slices.Equal(silent.Unread, []string{"state", "pod"}) {
		t.Errorf("with no list of those that run %v is unread, want state and pod", silent.Unread)
	}
	if row, _ := silent.item(listRunning); row["asks"] == nil {
		t.Errorf("with no list of those that run the row is %v, want its asks", row)
	}
	for _, query := range []string{"", "?role=" + listRole} {
		if refused := rig.Read(t, "/api/v2/agents"+query, ""); refused.Code != http.StatusServiceUnavailable {
			t.Errorf("GET /api/v2/agents%s with no list of those that run: %d %s, want 503", query, refused.Code, refused.Body)
		}
	}
}

func TestTheAgentsListStandsWhereItsPodsOrAsksFail(t *testing.T) {
	t.Parallel()
	bound := map[string]podview.Binding{listRunning: {Pod: "example-pod-a"}}
	for name, reader := range map[string]*apitest.FakePodReader{
		"the bindings fail":        {BindingErr: errors.New("Monitoring failed")},
		"no cluster is configured": {BindingErr: podview.ErrNoLocations},
		"the pods' series fail":    {BindingsField: bound, Err: errors.New("query the pods' series: 403 Forbidden")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAgentsListRig(t, testserver.TestServerOptions{PodView: reader}, apitest.StatesSession(listRunning, apitest.StatesSeen))
			answer := rig.list(t, "include=pod,asks&ids="+listRunning)
			row, listed := answer.item(listRunning)
			if !listed || row["state"] != "live" || row["pod"] != nil || row["asks"] == nil || !slices.Equal(answer.Unread, []string{"pod"}) {
				t.Errorf("the list holds %v and could not read %v, want the live session with its asks, and pod unread", answer.Items, answer.Unread)
			}
			if unseen := rig.list(t, "include=pod&ids="+listNever); unseen.Unread != nil {
				t.Errorf("the list of an unknown session could not read %v, want nothing that tells of the failure", unseen.Unread)
			}
		})
	}
	t.Run("the asks fail", func(t *testing.T) {
		t.Parallel()
		rig := newAgentsListRig(t, testserver.TestServerOptions{PodView: &apitest.FakePodReader{BindingsField: bound}}, apitest.StatesSession(listRunning, apitest.StatesSeen))
		apitest.SeedExec(t, rig.database, "take away what only the person's counts read", `alter table user_ask_snooze rename to user_ask_snooze_away`)
		answer := rig.list(t, "include=pod,asks&ids="+listRunning)
		row, listed := answer.item(listRunning)
		if !listed || row["state"] != "live" || row["pod"] == nil || row["asks"] != nil || !slices.Equal(answer.Unread, []string{"asks"}) {
			t.Errorf("the list holds %v and could not read %v, want the live session with its pod, and asks unread", answer.Items, answer.Unread)
		}
	})
}

func TestTheAgentsListEndsAtTheReadDeadlineWhereTheAskCountsHang(t *testing.T) {
	t.Parallel()
	rig := newAgentsListRig(t, testserver.TestServerOptions{}, apitest.StatesSession(listRunning, apitest.StatesSeen))
	tx, err := rig.database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(context.Background(), `lock table user_ask_snooze in access exclusive mode`); err != nil {
		t.Fatalf("lock what only the person's counts read: %v", err)
	}
	server, _ := apitest.AnswerSocketServer(t, rig.handler, httpanswer.Options{Bounds: httpanswer.Bounds{Read: apitest.ApiReadBound}})
	if whole := apitest.ReadThroughBoundary(t, server, http.MethodGet, "/api/v2/agents?ids="+listRunning); whole.Status != http.StatusOK {
		t.Fatalf("the list without the counts answers %d %s, want 200", whole.Status, whole.Body)
	}
	cut := apitest.ReadThroughBoundary(t, server, http.MethodGet, "/api/v2/agents?include=asks&ids="+listRunning)
	apitest.RequireReadTimeoutAnswer(t, cut, apitest.ApiReadBound, false)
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
