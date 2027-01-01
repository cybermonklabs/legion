//go:build testhooks

package issues_test

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/roleservicetest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const rosterMachine = "example-dispatch"

type toldHolderPages struct {
	mu    sync.Mutex
	after map[string]native.RoleHoldersAnswer
}

func (p *toldHolderPages) tell(after string, page native.RoleHoldersAnswer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.after == nil {
		p.after = map[string]native.RoleHoldersAnswer{}
	}
	p.after[after] = page
}

func (p *toldHolderPages) withhold(after string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.after, after)
}

func (p *toldHolderPages) Read(context.Context, string, []byte) (envoybus.RoleServiceAnswer, error) {
	return envoybus.RoleServiceAnswer{}, errors.New("a list asks who holds one role")
}

func (p *toldHolderPages) Holders(_ context.Context, authority string, body []byte) (envoybus.RoleServiceAnswer, error) {
	if err := roleservicetest.CallRefusal(rosterMachine, authority); err != nil {
		return envoybus.RoleServiceAnswer{}, err
	}
	request, err := native.DecodeRoleHoldersRequest(body)
	if err != nil {
		return envoybus.RoleServiceAnswer{}, err
	}
	p.mu.Lock()
	page, told := p.after[request.After]
	p.mu.Unlock()
	if !told {
		return envoybus.RoleServiceAnswer{}, context.DeadlineExceeded
	}
	answer, err := native.EncodeRoleHoldersAnswer(page)
	return envoybus.RoleServiceAnswer{Body: answer}, err
}

func holdersPage(next string, holders ...native.RoleHeldBy) native.RoleHoldersAnswer {
	return native.RoleHoldersAnswer{
		Result: native.RoleHoldersResultPage, Next: next, Holders: holders,
		Small: native.RoleGroupState{Side: native.RoleGroupSideService, Number: 1}, Rest: native.RoleGroupState{Side: native.RoleGroupSideService, Number: 1},
	}
}

func heldBy(role, session string) native.RoleHeldBy {
	return native.RoleHeldBy{
		HeldRole: native.HeldRole{Role: role, Project: contracts.NoProject, HolderEpoch: 1}, Session: session, ClientInstanceID: "process-of-" + session,
	}
}

func rolesOfAgents(t *testing.T, handler http.Handler, version string) map[string][]string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/agents", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the %s list of agents: status=%d body=%s", version, response.Code, response.Body.String())
	}
	var agents []core.AgentResponseForTest
	if version == "v1" {
		agents = apitest.DecodeBody[[]core.AgentResponseForTest](t, response)
	} else {
		agents = apitest.DecodeBody[core.PageForTest[core.AgentResponseForTest]](t, response).Items
	}
	roles := map[string][]string{}
	for _, agent := range agents {
		roles[agent.SessionID] = agent.Roles
	}
	return roles
}

func requireRolesOfAgents(t *testing.T, handler http.Handler, want map[string][]string) {
	t.Helper()
	for _, version := range []string{"v1", "v2"} {
		if got := rolesOfAgents(t, handler, version); !maps.EqualFunc(got, want, slices.Equal) {
			t.Errorf("the %s list gives the agents the roles %v, want %v", version, got, want)
		}
	}
}

func rosterServer(t *testing.T, roster *apitest.FakeRoster, pages *toldHolderPages) http.Handler {
	t.Helper()
	caller, err := envoy.NewRoleCaller(rosterMachine)
	if err != nil {
		t.Fatal(err)
	}
	held := clocktest.Held()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: testserver.RosterListenerURL(t, roster), Clock: held, RolesAtService: true,
		RoleHolders: envoy.NewRoleReader(caller, pages, held, slog.New(slog.DiscardHandler)),
	})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = 0, 0
	return handler
}

func TestTheRosterJoinsBothSides(t *testing.T) {
	t.Parallel()
	const (
		bothSides, listAlone       = "both-sides", "list-alone"
		serviceAlone, stoppedHolds = "service-alone", "stopped-holds"
		former, present            = "ses-former", "ses-present"
	)
	roster := &apitest.FakeRoster{}
	roster.Set(former, bothSides, listAlone)
	roster.Set(present)
	pages := &toldHolderPages{}
	first := holdersPage(bothSides, heldBy(bothSides, present))
	second := holdersPage("", heldBy(serviceAlone, present), heldBy(stoppedHolds, "ses-stopped"))
	pages.tell("", first)
	pages.tell(bothSides, second)

	handler := rosterServer(t, roster, pages)
	issues := map[string]string{}
	for _, role := range []string{bothSides, listAlone, serviceAlone, stoppedHolds} {
		issues[role] = apitest.RoutedIssueKey(t, handler, "role:"+role)
	}
	requireJoined := func(t *testing.T) {
		t.Helper()
		requireReach(t, handler, issues[bothSides], "live", present, "")
		requireReach(t, handler, issues[listAlone], "live", former, "")
		requireReach(t, handler, issues[serviceAlone], "live", present, "")
		requireReach(t, handler, issues[stoppedHolds], "no_holder", "", "")
		requireRolesOfAgents(t, handler, map[string][]string{former: {listAlone}, present: {bothSides, serviceAlone}})
	}
	requireUnread := func(t *testing.T) {
		t.Helper()
		for role, issue := range issues {
			t.Log(role)
			requireReach(t, handler, issue, "unknown", "", "unreachable")
		}
		for _, version := range []string{"v1", "v2"} {
			if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/agents", nil, "alice"); response.Code != http.StatusServiceUnavailable ||
				!strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
				t.Errorf("the %s list of agents answers %d %s, want 503 ENVOY_UNAVAILABLE", version, response.Code, response.Body.String())
			}
		}
	}

	t.Run("both sides answer", requireJoined)
	t.Run("the second page gets no answer", func(t *testing.T) {
		pages.withhold(bothSides)
		requireUnread(t)
		pages.tell(bothSides, second)
		requireJoined(t)
	})
	t.Run("the role service cannot say", func(t *testing.T) {
		pages.tell("", native.RoleHoldersAnswer{Result: native.RoleHoldersResultUnavailable, RetryAfterMs: 1000})
		requireUnread(t)
		pages.tell("", first)
		requireJoined(t)
	})
	t.Run("the listener does not answer", func(t *testing.T) {
		roster.Down.Store(true)
		requireUnread(t)
		roster.Down.Store(false)
		requireJoined(t)
	})

	const unread = "no-answer"
	lacking := holdersPage("", heldBy(bothSides, present), heldBy(serviceAlone, present))
	lacking.Unreadable = []native.RoleName{{Project: contracts.NoProject, Role: unread}}
	earlier := holdersPage(bothSides, heldBy(bothSides, present))
	earlier.Unreadable = lacking.Unreadable
	later := holdersPage("", heldBy(unread, former), heldBy(serviceAlone, present))
	for _, row := range []struct {
		name         string
		before, ends string
		listenerSays string
		answers      map[string]native.RoleHoldersAnswer
		holder       string
	}{
		{name: "its last holder is still listed", before: former, holder: former},
		{name: "its last holder has ended", before: former, ends: former},
		{name: "nobody is known to have held it"},
		{name: "only the listener's list names a session for it", listenerSays: present},
		{
			name: "a later page names its holder", holder: former,
			answers: map[string]native.RoleHoldersAnswer{"": earlier, bothSides: later},
		},
	} {
		t.Run("the role service cannot read one role, "+row.name, func(t *testing.T) {
			t.Parallel()
			roster, pages := &apitest.FakeRoster{}, &toldHolderPages{}
			roster.Set(former)
			roster.Set(present)
			if row.listenerSays != "" {
				roster.Set(row.listenerSays, unread)
			}
			cannotRead := func() {
				pages.tell("", lacking)
				for after, page := range row.answers {
					pages.tell(after, page)
				}
			}
			if row.before == "" {
				cannotRead()
			} else {
				pages.tell("", holdersPage("", heldBy(bothSides, present), heldBy(unread, row.before), heldBy(serviceAlone, present)))
			}
			handler := rosterServer(t, roster, pages)
			issues := map[string]string{}
			for _, role := range []string{bothSides, unread, serviceAlone} {
				issues[role] = apitest.RoutedIssueKey(t, handler, "role:"+role)
			}
			if row.before != "" {
				requireReach(t, handler, issues[unread], "live", row.before, "")
				cannotRead()
			}
			want := map[string][]string{former: nil, present: {bothSides, serviceAlone}}
			if row.ends != "" {
				roster.End(row.ends)
				delete(want, row.ends)
			}
			requireReach(t, handler, issues[bothSides], "live", present, "")
			if row.holder == "" {
				requireReach(t, handler, issues[unread], "unknown", "", "unreachable")
			} else {
				requireReach(t, handler, issues[unread], "live", row.holder, "")
				want[row.holder] = []string{unread}
			}
			requireReach(t, handler, issues[serviceAlone], "live", present, "")
			requireRolesOfAgents(t, handler, want)
		})
	}
}
