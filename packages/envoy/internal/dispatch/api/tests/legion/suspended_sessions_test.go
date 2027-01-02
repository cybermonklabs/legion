//go:build testhooks

package legion_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	suspendedPerson = "alice@example.com"
	suspendedSince  = "2027-01-02T09:00:00.5Z"
)

// recordSuspended stores the owner's record of session as the owner sent it: suspended since suspendedSince, with the
// person and the projects given.
func recordSuspended(t *testing.T, database *store.Store, session, person string, projects ...string) {
	t.Helper()
	apitest.SeedExec(t, database, "the owner's record of "+session, `
		insert into owner_session_records (session_id, person, atespace, actor_uid, state, suspended_since, title, host_label, projects, generation)
		values ($1, $2, 'person-alice', 'actor-' || $1, 'suspended', $3, 'The suspended planner', 'alice-devpods', $4, 1)
		on conflict (session_id) do update set person = excluded.person, projects = excluded.projects, state = 'suspended',
			suspended_since = excluded.suspended_since, generation = owner_session_records.generation + 1`,
		session, person, suspendedSince, append([]string{}, projects...))
}

func recordEndedByOwner(t *testing.T, database *store.Store, session string) {
	t.Helper()
	apitest.SeedExec(t, database, "the owner ends "+session, `update owner_session_records
		set state = 'ended', suspended_since = null, generation = generation + 1 where session_id = $1`, session)
}

func agentsRead(t *testing.T, handler http.Handler, target, login string) *httptest.ResponseRecorder {
	t.Helper()
	return testserver.ListRead(t, handler, target, apitest.ListReadOptions{Login: login})
}

// agentRowsOf answers the rows of a read of the lists of agents by their session ids, whichever list answered.
func agentRowsOf(t *testing.T, target string, response *httptest.ResponseRecorder) map[string]map[string]any {
	t.Helper()
	apitest.WantStatus(t, "GET "+target, response, http.StatusOK)
	var items []map[string]any
	if strings.HasPrefix(target, "/api/v1/agents") && !strings.Contains(target, "/states") {
		items = apitest.DecodeBody[[]map[string]any](t, response)
	} else {
		items = apitest.DecodeBody[statesAnswer](t, response).Items
	}
	rows := make(map[string]map[string]any, len(items))
	for _, item := range items {
		id, _ := item["session_id"].(string)
		rows[id] = item
	}
	return rows
}

// A session whose actor's owner holds it suspended is listed suspended under its own id in GET /api/v1/agents, GET
// /api/v2/agents and /agents/states, with since when: from its registration where the listener still lists it
// unresponsive, and from the record alone where the listener no longer lists it. A live session is live whatever the
// record says, and an ended record lists nothing.
func TestTheListsOfAgentsShowASuspendedSessionFromItsOwnersRecord(t *testing.T) {
	t.Parallel()
	const live, stalled, gone = "ses-suspended-live", "ses-suspended-stalled", "ses-suspended-gone"
	unresponsive := apitest.StatesSession(stalled, apitest.StatesSeen-1)
	unresponsive["state"] = envoy.StateUnresponsive
	rig := newAgentsListRig(t, testserver.TestServerOptions{}, apitest.StatesSession(live, apitest.StatesSeen), unresponsive)
	for _, session := range []string{live, stalled, gone} {
		recordSuspended(t, rig.database, session, suspendedPerson)
	}
	wantSuspended := func(t *testing.T, target, session string, row map[string]any, fromRecord bool) {
		t.Helper()
		if row["state"] != "suspended" || !strings.Contains(target, "/states") && row["suspended_since"] != suspendedSince {
			t.Errorf("GET %s lists %s as %v, want it suspended since %s", target, session, row, suspendedSince)
		}
		if fromRecord {
			if row["from_record"] != true || row["title"] != "The suspended planner" || row["host"] != "alice-devpods" ||
				row["machine_label"] != "alice-devpods" || !reflect.DeepEqual(row["capabilities"], []any{}) || row["dir"] != "" {
				t.Errorf("GET %s lists %s as %v, want the record's title and machine group, from_record and no capability", target, session, row)
			}
		} else if row["dir"] != "/w/"+session || row["from_record"] != nil {
			t.Errorf("GET %s lists %s as %v, want its registration", target, session, row)
		}
	}
	states := "/api/v2/agents/states?id=" + live + "&id=" + stalled + "&id=" + gone
	for _, target := range []string{"/api/v1/agents", "/api/v2/agents", "/api/v2/agents?ids=" + gone + "," + stalled + "," + live, states} {
		rows := agentRowsOf(t, target, agentsRead(t, rig.handler, target, suspendedPerson))
		if len(rows) != 3 {
			t.Fatalf("GET %s lists %v, want %s, %s and %s", target, rows, live, stalled, gone)
		}
		if row := rows[live]; row["state"] != envoy.StateLive || row["suspended_since"] != nil {
			t.Errorf("GET %s lists %s as %v, want it live without suspended_since", target, live, row)
		}
		wantSuspended(t, target, stalled, rows[stalled], false)
		wantSuspended(t, target, gone, rows[gone], true)
	}
	for _, target := range []string{"/api/v1/agents", "/api/v2/agents", states} {
		rows := agentRowsOf(t, target, agentsRead(t, rig.handler, target, "bob@example.com"))
		if _, listed := rows[live]; !listed || len(rows) != 1 {
			t.Errorf("GET %s lists %v to another person, want %s alone: the records name no project", target, slices.Sorted(maps.Keys(rows)), live)
		}
	}

	for _, session := range []string{stalled, gone} {
		recordEndedByOwner(t, rig.database, session)
	}
	for _, target := range []string{"/api/v1/agents", "/api/v2/agents", states} {
		rows := agentRowsOf(t, target, agentsRead(t, rig.handler, target, suspendedPerson))
		if _, listed := rows[gone]; listed || len(rows) != 2 {
			t.Errorf("GET %s lists %v once the owner ended the sessions, want %s and %s", target, slices.Sorted(maps.Keys(rows)), live, stalled)
		}
		if row := rows[stalled]; row["state"] != envoy.StateUnresponsive || row["suspended_since"] != nil {
			t.Errorf("GET %s lists %s as %v once its record ended, want it unresponsive as the listener says", target, stalled, row)
		}
	}
}

// A suspended session shows to its own person always, and to another caller only where its owner's record names at
// least one project, each of them exists and the caller sees each of them: a member of a private project sees it and
// an outsider does not, as for a session that never was; a record that names no project, or a key that no project
// has, shows to its person alone, also while no project is private.
func TestASuspendedSessionShowsToThoseWhoSeeEachProjectOfItsRecord(t *testing.T) {
	t.Parallel()
	const (
		ofHidden, ofSeen, ofNone, ofUnknown = "session-of-HIDDEN-suspended", "session-of-SEEN-suspended", "session-of-none-suspended", "session-of-unknown-suspended"
		never                               = "session-that-never-was"
		person                              = "someone@example.com"
	)
	listener, _ := apitest.SessionsListener(t, `[]`)
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener}), nil)
	recordSuspended(t, f.Rig.Database, ofHidden, person, apitest.SightHidden)
	recordSuspended(t, f.Rig.Database, ofSeen, person, apitest.SightSeen)
	recordSuspended(t, f.Rig.Database, ofNone, person)
	recordSuspended(t, f.Rig.Database, ofUnknown, person, apitest.SightSeen, "NOSUCH")
	every := []string{ofHidden, ofSeen, ofNone, ofUnknown}
	read := func(target, login string) []string {
		t.Helper()
		return slices.Sorted(maps.Keys(agentRowsOf(t, target, apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, target, nil, login))))
	}
	targets := []string{"/api/v1/agents", "/api/v2/agents", "/api/v2/agents?ids=" + strings.Join(every, ","),
		"/api/v2/agents/states?id=" + strings.Join(every, "&id=")}
	require := func(when string, want map[string][]string) {
		t.Helper()
		for _, target := range targets {
			for login, sessions := range want {
				if got := read(target, login); !slices.Equal(got, slices.Sorted(slices.Values(sessions))) {
					t.Errorf("%s: GET %s lists %v to %s, want %v", when, target, got, login, sessions)
				}
			}
		}
	}
	require("while HIDDEN is private", map[string][]string{
		person:                every,
		apitest.SightControl:  {ofHidden, ofSeen},
		apitest.SightOutsider: {ofSeen},
	})
	for _, target := range []string{"/api/v2/agents?ids=" + ofHidden, "/api/v2/agents/states?id=" + ofHidden} {
		hidden := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, target, nil, apitest.SightOutsider)
		unknown := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, strings.ReplaceAll(target, ofHidden, never), nil, apitest.SightOutsider)
		if hidden.Code != unknown.Code || hidden.Body.String() != unknown.Body.String() {
			t.Errorf("GET %s answers the outsider %d %s, want what a session that never was answers: %d %s", target, hidden.Code, hidden.Body, unknown.Code, unknown.Body)
		}
	}
	f.HiddenNoLonger(t)
	require("while no project is private", map[string][]string{
		person:                every,
		apitest.SightControl:  {ofHidden, ofSeen},
		apitest.SightOutsider: {ofHidden, ofSeen},
	})
}

// A session's current row shows only to a caller who sees each project that its registration names, in the lists of
// agents, their states and their pods: a session placed in a public project that registers again with the credential
// of a private project goes from an outsider's lists and stays in a member's, and shows its new values again once it
// registers with the public project's credential. A registration that names no project shows while no project is
// private, and otherwise only in the caller's own pod.
func TestARegistrationShowsOnlyToThoseWhoSeeEachOfItsProjects(t *testing.T) {
	t.Parallel()
	const moved, ownPod = "session-of-SEEN-moved", "session-of-the-outsiders-pod"
	registered := func(id, title string, projects ...string) map[string]any {
		session := map[string]any{"session_id": id, "title": title, "machine_id": "example-listener", "host": "pod-of-" + id,
			"roles": []string{}, "capabilities": []string{}, "state": envoy.StateLive, "last_seen": apitest.StatesSeen}
		if projects != nil {
			session["projects"] = projects
		}
		return session
	}
	listenerURL, listener := testserver.NewFakeListener(t, nil, []map[string]any{
		registered(moved, "title under HIDDEN", apitest.SightHidden), registered(ownPod, "the outsider's own"),
	})
	pods := &apitest.FakePodReader{BindingsField: map[string]podview.Binding{
		moved: {Pod: "pod-of-" + moved}, ownPod: {Pod: "pod-of-" + ownPod, Owner: apitest.SightOutsider},
	}}
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listenerURL, PodView: pods}),
		func(f *routedrives.SightFixture) {
			apitest.SeedExec(t, f.Rig.Database, "place the session in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, moved, apitest.SightSeen)
		})
	reregister := func(sessions ...map[string]any) {
		t.Helper()
		listener.Mu.Lock()
		listener.Sessions = sessions
		listener.Mu.Unlock()
		testserver.ExpireStoredRoster(t, f.Rig.Served)
	}
	query := "?id=" + moved + "&id=" + ownPod
	var paths []string
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		paths = append(paths, prefix+"/agents", prefix+"/agents/states", prefix+"/agents/pods")
	}
	require := func(when string, want map[string][]string) {
		t.Helper()
		for _, path := range paths {
			for login, sessions := range want {
				if got := slices.Sorted(slices.Values(agentsAnswered(t, f.Rig.Handler, path, query, login))); !slices.Equal(got, slices.Sorted(slices.Values(sessions))) {
					t.Errorf("%s: GET %s as %s answers %v, want %v", when, path, login, got, sessions)
				}
			}
		}
	}
	titleOf := func(path, login string) any {
		t.Helper()
		target := path
		if strings.HasSuffix(path, "/states") {
			target += query
		}
		return agentRowsOf(t, target, apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, target, nil, login))[moved]["title"]
	}

	require("registered with HIDDEN's credential", map[string][]string{
		apitest.SightOutsider: {ownPod},
		apitest.SightControl:  {moved},
	})
	reregister(registered(moved, "title under SEEN", apitest.SightSeen), registered(ownPod, "the outsider's own"))
	require("registered with SEEN's credential again", map[string][]string{
		apitest.SightOutsider: {moved, ownPod},
		apitest.SightControl:  {moved},
	})
	for _, path := range []string{"/api/v1/agents", "/api/v2/agents", "/api/v2/agents/states"} {
		if title := titleOf(path, apitest.SightOutsider); title != "title under SEEN" {
			t.Errorf("GET %s gives the outsider the title %v, want the new registration's", path, title)
		}
	}
	reregister(registered(moved, "title of no project"), registered(ownPod, "the outsider's own"))
	require("registered without projects while HIDDEN is private", map[string][]string{
		apitest.SightOutsider: {ownPod},
		apitest.SightControl:  {},
	})
	f.HiddenNoLonger(t)
	require("registered without projects while no project is private", map[string][]string{
		apitest.SightOutsider: {moved, ownPod},
		apitest.SightControl:  {moved, ownPod},
	})
}
