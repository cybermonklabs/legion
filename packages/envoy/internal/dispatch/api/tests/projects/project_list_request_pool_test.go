//go:build testhooks

package projects_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheProjectListAnswersTheSameInEachStateOfRowSecurity reads the list of projects, with a public project and a private
// one, beside a request pool: with row security off, with it off and somebody limited, and with it on. Each caller gets the
// projects that they see, a total of those alone and the same number of open questions in all three states, and the database
// role shows that the list ran as a request. A question on a closed issue or on a deleted document counts in none of them.
// The default assignees need the person scope. At the end, the questions of the private project and then the public project
// itself are hidden from the role of requests: the count and the total go down, so the route reads both in that role.
func TestTheProjectListAnswersTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const (
		outsider, listed, unlisted, nowhere = "erin@example.com", "carol@example.com", "dave@example.com", "frank@example.com"
		ownDaemon                           = "the private project's own daemon"
		ownScope                            = "a token under its person's own scope"
		limitedAgent                        = "an agent of the limited member on the list"
		public, private                     = apitest.BrokerTestProject, apitest.PrivateTestProject
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	ask := func(on, question string) {
		t.Helper()
		apitest.RequireTaken(t, question, rig.AsPerson(t, http.MethodPost, "/api/v2/"+on+"/asks", map[string]any{"question": question}), http.StatusCreated)
	}
	openAsks := map[string]int{public: 2, private: 3}
	for project, open := range openAsks {
		issue := rig.Issue(t, project, "An open issue", nil)
		for number := range open - 1 {
			ask("issues/"+issue, fmt.Sprintf("Which way does the open issue go, number %d?", number))
		}
		closed := rig.Issue(t, project, "A closed issue", nil)
		ask("issues/"+closed, "Which way did the closed issue go?")
		apitest.CloseOverItsOpenAsk(t, rig.Database, closed)
		handbook := testserver.CreateProjectDocument(t, rig.Handler, project, "Handbook", "# Handbook\n\nHow the tools are kept.\n")
		ask("artifacts/"+handbook.ID, "Who keeps the tools?")
		deleted := testserver.CreateProjectDocument(t, rig.Handler, project, "Old handbook", "# Old handbook\n\nHow the tools were kept.\n")
		ask("artifacts/"+deleted.ID, "Who kept the tools?")
		apitest.SeedExec(t, rig.Database, "a deleted document of "+project, `
			insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}', 1)`, deleted.ID)
	}
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	daemon := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, private)
	daemon.Person = apitest.UnlistedPerson
	rig.Broker.Says(ownDaemon, daemon)
	rig.Broker.Says(ownScope, apitest.PersonScopedTokenAnswer(rig.Caller.Jkt))
	agent := apitest.LiveNamedToken(rig.Caller.Jkt)
	agent.Person, agent.Projects = listed, []string{private}
	rig.Broker.Says(limitedAgent, agent)

	const path = "/api/v2/projects"
	type caller struct {
		name        string
		send        func(target string) *httptest.ResponseRecorder
		personScope bool
		sees        []string
	}
	person := func(name, login string, sees ...string) caller {
		return caller{name, func(target string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, login)
		}, true, sees}
	}
	token := func(name, token string, sees ...string) caller {
		return caller{name, func(target string) *httptest.ResponseRecorder {
			return rig.Send(t, token, http.MethodGet, target, nil)
		}, false, sees}
	}
	personToken := token(ownScope, ownScope, public)
	personToken.personScope = true
	both := []string{public, private}
	slices.Sort(both)
	member := person("a member", apitest.BrokerTestPerson, both...)
	full := []caller{
		member,
		person("a full member who isn't on the list", outsider, public),
		token("a member's token for the public project", apitest.ScopedToken, public),
		token("a member's token for the private project", apitest.NamingToken, both...),
		personToken,
		token(ownDaemon+", whose person isn't on the list", ownDaemon, both...),
	}
	limited := []caller{
		person("a limited member on the private project's list", listed, private),
		person("a limited member on the public project's list", unlisted, public),
		person("a limited member on no list", nowhere),
		token(limitedAgent, limitedAgent, private),
	}

	type project struct {
		Key             string  `json:"key"`
		OpenAsks        int     `json:"open_asks"`
		DefaultAssignee *string `json:"default_assignee"`
	}
	type page struct {
		Items []project `json:"items"`
		Total int       `json:"total"`
	}
	read := func(who string, answer *httptest.ResponseRecorder) (page, string) {
		t.Helper()
		apitest.RequireTaken(t, who, answer, http.StatusOK)
		read := apitest.DecodeBody[page](t, answer)
		lines := []string{}
		for _, item := range read.Items {
			lines = append(lines, fmt.Sprintf("%s %d", item.Key, item.OpenAsks))
		}
		return read, fmt.Sprintf("%s of %d", strings.Join(lines, ", "), read.Total)
	}
	want := func(keys []string, total int) string {
		lines := []string{}
		for _, key := range keys {
			lines = append(lines, fmt.Sprintf("%s %d", key, openAsks[key]))
		}
		return fmt.Sprintf("%s of %d", strings.Join(lines, ", "), total)
	}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, listed, "restricted", private)
		testserver.SeedMember(t, rig.Database, rig.Deps, unlisted, "restricted", public)
		testserver.SeedMember(t, rig.Database, rig.Deps, nowhere, "restricted", "")
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		callers := full
		if state.Policies {
			callers = slices.Concat(full, limited)
		}
		state.RequireRole(t, "the list of projects", func() {
			for _, caller := range callers {
				who := "while " + state.Name + ", " + caller.name
				answer := caller.send(path)
				if _, got := read(who, answer); got != want(caller.sees, len(caller.sees)) {
					t.Errorf("%s: %s, want %s", who, got, want(caller.sees, len(caller.sees)))
				}
				if strings.Contains(answer.Body.String(), "default_assignee") {
					t.Errorf("%s: the list names default assignees that nobody asked for: %s", who, answer.Body)
				}
				for _, other := range both {
					if !slices.Contains(caller.sees, other) && strings.Contains(answer.Body.String(), other) {
						t.Errorf("%s: the list names %s: %s", who, other, answer.Body)
					}
				}
				for offset := range len(both) + 1 {
					rest := caller.sees[min(offset, len(caller.sees)):]
					one := caller.send(fmt.Sprintf("%s?limit=1&offset=%d", path, offset))
					if _, got := read(who, one); got != want(rest[:min(1, len(rest))], len(caller.sees)) {
						t.Errorf("%s, one project from %d: %s, want %s", who, offset, got, want(rest[:min(1, len(rest))], len(caller.sees)))
					}
				}

				assigned := caller.send(path + "?include=default_assignee")
				if !caller.personScope {
					apitest.RequireRefused(t, assigned, http.StatusForbidden, apicode.OAuthScopeRequired.Name())
					continue
				}
				listing, got := read(who, assigned)
				if got != want(caller.sees, len(caller.sees)) {
					t.Errorf("%s, with the default assignees: %s, want %s", who, got, want(caller.sees, len(caller.sees)))
				}
				for _, item := range listing.Items {
					if item.DefaultAssignee == nil || *item.DefaultAssignee != apitest.BrokerTestPerson {
						t.Errorf("%s: the default assignee of %s is %v, want %s: %s", who, item.Key, item.DefaultAssignee, apitest.BrokerTestPerson, assigned.Body)
					}
				}
			}
		})
	})

	own := apitest.DecodeBody[apitest.AgentTokenResponse](t, apitest.WantStatus(t, "a limited member's own token", apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
		"/api/v2/me/agent-tokens", map[string]any{"name": "an agent", "scopes": []string{model.ScopePerson}, "projects": []string{private}}, listed), http.StatusCreated)).Token
	if _, got := read("a limited member's own token", apitest.AgentRequest(t, rig.Handler, http.MethodGet, path+"?include=default_assignee", nil, own)); got != want([]string{private}, 1) {
		t.Errorf("a limited member's own token: %s, want %s", got, want([]string{private}, 1))
	}

	storetest.HideFromRequests(t, rig.Database, "asks", `project_key = '`+private+`'`)
	openAsks[private] = 0
	if _, got := read("a member", member.send(path)); got != want(both, 2) {
		t.Errorf("with the private project's questions hidden from the role of requests: %s, want %s", got, want(both, 2))
	}
	storetest.HideFromRequests(t, rig.Database, "projects", `key = '`+public+`'`)
	if _, got := read("a member", member.send(path)); got != want([]string{private}, 1) {
		t.Errorf("with the public project hidden from the role of requests: %s, want %s", got, want([]string{private}, 1))
	}
}

// TestTheProjectListReadsWhatItsCallerSeesBesideTheProjects takes a private project from a caller after the router has read
// what they see and before the list reads its projects, in each state of row security. The list and its total leave that
// project out, as in the caller's next read.
func TestTheProjectListReadsWhatItsCallerSeesBesideTheProjects(t *testing.T) {
	t.Parallel()
	const (
		path          = "/api/v2/projects"
		full, limited = "erin@example.com", "carol@example.com"
		private       = apitest.PrivateTestProject
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	hook := &apitest.AfterTheViewerRead{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Tracer:   hook,
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	rig.MakePrivate(t)
	testserver.InEachRowSecurityState(t, rig.Database, &roles, func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", "")
	}, func(state testserver.RowSecurityState) {
		kinds := map[string]string{full: "full"}
		if state.Policies {
			kinds[limited] = "restricted"
		}
		for reader, kind := range kinds {
			who := "while " + state.Name + ", " + reader
			testserver.SeedMember(t, rig.Database, rig.Deps, reader, kind, private)
			hook.Act = func() {
				apitest.SeedExec(t, rig.Database, reader+" loses the private project",
					`delete from project_access where project_key = $1 and principal = $2`, private, reader)
			}
			state.RequireRole(t, "the list of projects", func() {
				read := func() *httptest.ResponseRecorder {
					answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, reader)
					apitest.RequireTaken(t, who, answer, http.StatusOK)
					return answer
				}
				if before := read(); !strings.Contains(before.Body.String(), private) {
					t.Fatalf("%s: the list leaves out %s before they lose it: %s", who, private, before.Body)
				}
				hook.Ran.Store(false)
				hook.Armed.Store(true)
				beside := read()
				if !hook.Ran.Load() {
					t.Fatalf("%s: the list read nothing of what its caller sees, so nothing was taken from them: %s", who, beside.Body)
				}
				if after := read(); strings.Contains(after.Body.String(), private) || beside.Body.String() != after.Body.String() {
					t.Errorf("%s: after they lose %s beside the list it answers %s, want what it answers next: %s", who, private, beside.Body, after.Body)
				}
			})
		}
	})
}
