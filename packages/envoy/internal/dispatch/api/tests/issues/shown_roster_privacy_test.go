//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	hiddenHolder  = "holder-of-the-private-project"
	silentHolder  = "silent-holder-of-the-private-project"
	endedHolder   = "ended-holder-of-the-private-project"
	visibleHolder = "holder-of-the-public-project"
	unknownHolder = "holder-that-nobody-knows"

	fullOutsider    = "bob@example.com"
	limitedOutsider = "carol@example.com"
)

type shownRosterRig struct {
	*testserver.PrivateProjectRig
	listed atomic.Pointer[[]byte]
}

func newShownRosterRig(t *testing.T) *shownRosterRig {
	t.Helper()
	rig := &shownRosterRig{}
	rig.list(t)
	listener, _ := apitest.NewBroadcastListener(t, `[]`, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/v1/sessions" {
			return false
		}
		_, _ = w.Write(*rig.listed.Load())
		return true
	})
	rig.PrivateProjectRig = testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	rosters := api.ServerRostersForTest(rig.Served)
	(*core.RosterCacheTtlForTest(rosters)), (*core.RosterCacheSilenceTTLForTest(rosters)) = 0, 0
	testserver.SeedMember(t, rig.Database, rig.Deps, fullOutsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, limitedOutsider, "restricted", apitest.BrokerTestProject)
	for session, project := range map[string]string{
		hiddenHolder: apitest.PrivateTestProject, silentHolder: apitest.PrivateTestProject, endedHolder: apitest.PrivateTestProject,
		visibleHolder: apitest.BrokerTestProject,
	} {
		apitest.SeedExec(t, rig.Database, "the project of "+session,
			`insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, $2, true, $3)`, session, project, apitest.BrokerTestPerson)
	}
	return rig
}

func listedAgent(session, state string, lastSeen int64, roles ...string) map[string]any {
	return map[string]any{"session_id": session, "title": "", "state": state, "last_seen": lastSeen, "roles": append([]string{}, roles...)}
}

func (rig *shownRosterRig) list(t *testing.T, agents ...map[string]any) {
	t.Helper()
	listed, err := json.Marshal(append([]map[string]any{}, agents...))
	if err != nil {
		t.Fatalf("encode the listener's answer: %v", err)
	}
	rig.listed.Store(&listed)
}

func (rig *shownRosterRig) read(t *testing.T, path, login string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
	apitest.RequireTaken(t, "GET "+path+" as "+login, response, http.StatusOK)
	return response.Body.String()
}

var issueListPaths = []string{
	"/api/v1/issues?limit=100&project=" + apitest.BrokerTestProject,
	"/api/v1/issues?project=" + apitest.BrokerTestProject,
	"/api/v2/issues?limit=100&project=" + apitest.BrokerTestProject,
}

func oneIssuePaths(key string) []string {
	return []string{"/api/v1/issues/" + key, "/api/v2/issues/" + key + "?include=reach"}
}

func (rig *shownRosterRig) answers(t *testing.T, login string, keys []string) map[string]string {
	t.Helper()
	paths := append([]string{}, issueListPaths...)
	for _, key := range keys {
		paths = append(paths, oneIssuePaths(key)...)
	}
	bodies := make(map[string]string, len(paths))
	for _, path := range paths {
		bodies[path] = rig.read(t, path, login)
	}
	return bodies
}

func (rig *shownRosterRig) requireShown(t *testing.T, when, login string, shown func(issue map[string]any) string, want map[string]string) {
	t.Helper()
	require := func(path, body, key string) {
		t.Helper()
		issue := issueIn(t, body, key)
		if issue == nil {
			t.Errorf("%s, %s answers %s without %s: %s", when, path, login, key, body)
			return
		}
		if got := shown(issue); got != want[key] {
			t.Errorf("%s, %s shows %s that %s is %q, want %q", when, path, login, key, got, want[key])
		}
	}
	for _, path := range issueListPaths {
		body := rig.read(t, path, login)
		for key := range want {
			require(path, body, key)
		}
	}
	for key := range want {
		for _, path := range oneIssuePaths(key) {
			require(path, rig.read(t, path, login), key)
		}
	}
}

func issueIn(t *testing.T, body, key string) map[string]any {
	t.Helper()
	var answer any
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	var find func(value any) map[string]any
	find = func(value any) map[string]any {
		var members []any
		switch value := value.(type) {
		case map[string]any:
			if value["key"] == key {
				return value
			}
			for _, member := range value {
				members = append(members, member)
			}
		case []any:
			members = value
		}
		for _, member := range members {
			if issue := find(member); issue != nil {
				return issue
			}
		}
		return nil
	}
	return find(answer)
}

func memberOr(issue map[string]any, name string) map[string]any {
	if nested, ok := issue[name].(map[string]any); ok {
		return nested
	}
	return issue
}

func shownReach(issue map[string]any) string {
	fields := memberOr(issue, "reach")
	return fmt.Sprint(fields["route_status"], " ", fields["route_holder"])
}

func shownLiveness(issue map[string]any) string {
	fields := memberOr(memberOr(issue, "reach"), "claim_liveness")
	return fmt.Sprintf("%v seen=%t takeable=%t", fields["holder_state"], fields["last_seen"] != nil, fields["takeable_at"] != nil)
}

func TestARouteToAHiddenAgentReadsAsARouteToNobody(t *testing.T) {
	t.Parallel()
	rig := newShownRosterRig(t)
	const beside = "holder-of-the-public-project-beside-the-hidden-one"
	apitest.SeedExec(t, rig.Database, "the project of "+beside,
		`insert into agent_sessions (id, project_key, placed_by_broker) values ($1, $2, true)`, beside, apitest.BrokerTestProject)
	namesHidden := "legion-" + strings.ToLower(apitest.PrivateTestProject) + "-tester"
	visible := []map[string]any{listedAgent(beside, "live", 100, "shared-role"), listedAgent(visibleHolder, "live", 100, "visible-role", namesHidden)}
	rig.list(t, append([]map[string]any{listedAgent(hiddenHolder, "live", 200, "hidden-role", "shared-role")}, visible...)...)

	const nobody = model.RouteNoHolder + " <nil>"
	heldBy := func(session string) string { return model.RouteLive + " " + session }
	inside, outside := map[string]string{}, map[string]string{}
	var keys []string
	for _, each := range []struct{ route, inside, outside string }{
		{"role:hidden-role", heldBy(hiddenHolder), nobody},
		{"role:shared-role", heldBy(hiddenHolder), heldBy(beside)},
		{"role:visible-role", heldBy(visibleHolder), heldBy(visibleHolder)},
		{"role:" + namesHidden, heldBy(visibleHolder), nobody},
		{"role:vacant-role", nobody, nobody},
		{"session:" + hiddenHolder, heldBy(hiddenHolder), nobody},
		{"session:" + visibleHolder, heldBy(visibleHolder), heldBy(visibleHolder)},
		{"session:" + unknownHolder, nobody, nobody},
	} {
		key := rig.Issue(t, apitest.BrokerTestProject, "Routed to "+each.route, nil)
		apitest.SeedExec(t, rig.Database, "the route of "+key, `update issues set route = $2 where key = $1`, key, each.route)
		keys = append(keys, key)
		inside[key], outside[key] = each.inside, each.outside
	}
	requireFiltered := func(t *testing.T, when, login string, want map[string]string) {
		t.Helper()
		for _, status := range []string{model.RouteLive, model.RouteNoHolder} {
			for _, list := range append([]string{"/api/v2/issues?limit=100&claim=takeable&project=" + apitest.BrokerTestProject}, issueListPaths...) {
				path := list + "&route_status=" + status
				body := rig.read(t, path, login)
				for _, key := range keys {
					if got, wanted := issueIn(t, body, key) != nil, strings.HasPrefix(want[key], status+" "); got != wanted {
						t.Errorf("%s, %s lists %s to %s: %t, want %t, as the issue reads %q", when, path, key, login, got, wanted, want[key])
					}
				}
			}
		}
	}

	for _, login := range []string{apitest.BrokerTestPerson, fullOutsider} {
		rig.requireShown(t, "while everything is public", login, shownReach, inside)
		requireFiltered(t, "while everything is public", login, inside)
	}
	rig.MakePrivate(t)

	readers := []struct {
		login string
		want  map[string]string
	}{{apitest.BrokerTestPerson, inside}, {fullOutsider, outside}, {limitedOutsider, outside}}
	t.Run("the fields", func(t *testing.T) {
		for _, reader := range readers {
			rig.requireShown(t, "with a private project", reader.login, shownReach, reader.want)
		}
	})
	t.Run("the route_status filter", func(t *testing.T) {
		for _, reader := range readers {
			requireFiltered(t, "with a private project", reader.login, reader.want)
		}
	})
	t.Run("the same bytes once the hidden agent is gone", func(t *testing.T) {
		outsiders := []string{fullOutsider, limitedOutsider}
		beforeItLeft := map[string]map[string]string{}
		for _, login := range outsiders {
			beforeItLeft[login] = rig.answers(t, login, keys)
		}
		rig.list(t, visible...)
		for _, login := range outsiders {
			for path, body := range rig.answers(t, login, keys) {
				if body != beforeItLeft[login][path] {
					t.Errorf("%s answers %s\n%s\nwhile the hidden agent runs, and\n%s\nonce it is gone", path, login, beforeItLeft[login][path], body)
				}
			}
		}
	})
}

// Of a claim whose holder its reader may not see, the liveness tells whether the claim can be taken, since taking it
// would tell that too, and nothing else of the holder.
func TestAHiddenHoldersClaimTellsOnlyWhetherItCanBeTaken(t *testing.T) {
	t.Parallel()
	rig := newShownRosterRig(t)
	silent := listedAgent(silentHolder, "unresponsive", time.Now().UnixMilli())
	visible := listedAgent(visibleHolder, "live", 100)
	rig.list(t, listedAgent(hiddenHolder, "live", 200), silent, visible)

	const (
		held     = model.ClaimHolderUnknown + " seen=false takeable=false"
		takeable = model.ClaimHolderUnknown + " seen=false takeable=true"
	)
	inside, outside := map[string]string{}, map[string]string{}
	free := map[string]bool{}
	var keys []string
	for index, each := range []struct{ holder, project, inside, outside string }{
		{hiddenHolder, apitest.PrivateTestProject, "live seen=true takeable=false", held},
		{silentHolder, apitest.PrivateTestProject, "unresponsive seen=true takeable=true", held},
		{endedHolder, apitest.PrivateTestProject, "gone seen=false takeable=true", takeable},
		{visibleHolder, apitest.BrokerTestProject, "live seen=true takeable=false", "live seen=true takeable=false"},
	} {
		key := rig.Issue(t, apitest.BrokerTestProject, fmt.Sprintf("Claimed issue %d", index), nil)
		apitest.SeedExec(t, rig.Database, "the claim of "+key, `update issues set claimed_at = now(),
			claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text, 'project', $3::text) where key = $1`, key, each.holder, each.project)
		keys = append(keys, key)
		inside[key], outside[key], free[key] = each.inside, each.outside, each.holder == endedHolder
	}
	requireTakeable := func(when, login string) {
		t.Helper()
		body := rig.read(t, "/api/v2/issues?limit=100&claim=takeable&project="+apitest.BrokerTestProject, login)
		for _, key := range keys {
			if got := issueIn(t, body, key) != nil; got != free[key] {
				t.Errorf("%s, claim=takeable lists %s to %s: %t, want %t", when, key, login, got, free[key])
			}
		}
	}

	for _, login := range []string{apitest.BrokerTestPerson, fullOutsider} {
		rig.requireShown(t, "while everything is public", login, shownLiveness, inside)
		requireTakeable("while everything is public", login)
	}
	rig.MakePrivate(t)
	rig.requireShown(t, "with a private project", apitest.BrokerTestPerson, shownLiveness, inside)
	requireTakeable("with a private project", apitest.BrokerTestPerson)
	outsiders := []string{fullOutsider, limitedOutsider}
	beforeItFellSilent := map[string]string{}
	for _, login := range outsiders {
		rig.requireShown(t, "with a private project", login, shownLiveness, outside)
		requireTakeable("with a private project", login)
		for path, body := range rig.answers(t, login, keys) {
			for _, hidden := range []string{hiddenHolder, silentHolder, endedHolder} {
				if strings.Contains(body, hidden) {
					t.Errorf("%s names the hidden agent %s to %s: %s", path, hidden, login, body)
				}
			}
		}
		for _, path := range oneIssuePaths(keys[0]) {
			beforeItFellSilent[login+" "+path] = rig.read(t, path, login)
		}
	}
	rig.list(t, listedAgent(hiddenHolder, "unresponsive", time.Now().UnixMilli()), silent, visible)
	for _, login := range outsiders {
		for _, path := range oneIssuePaths(keys[0]) {
			if live, body := beforeItFellSilent[login+" "+path], rig.read(t, path, login); body != live {
				t.Errorf("%s answers %s\n%s\nwhile the hidden holder is live, and\n%s\nonce it is silent", path, login, live, body)
			}
		}
	}
}
