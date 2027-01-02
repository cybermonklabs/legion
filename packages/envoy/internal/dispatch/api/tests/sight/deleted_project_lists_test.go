//go:build testhooks

package sight_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// unreachedDeletedWrites names each write that neither the owner nor the project's agent reaches, so the walk below sees no
// PROJECT_DELETED of it.
var unreachedDeletedWrites = map[string]string{
	"POST /api/v1/projects/{key}/results": "only the token of a CI run posts results",
}

// callersOfOtherWrites says, for each refusal that the owner and the project's agent meet before PROJECT_DELETED, whose write it is.
var callersOfOtherWrites = map[string]string{
	"FENCE_WRITER":           "the project's own Legion daemon",
	"NOTICE_DAEMON_REQUIRED": "the project's own Legion daemon",
	"PRIVACY_STORE_REQUIRED": "a listed privacy store",
	"RESULTS_SCOPE_REQUIRED": "a CI job",
	"ROLE_HOLDER_FORBIDDEN":  "a Legion daemon",
	"RUN_REPORT_FORBIDDEN":   "the worker of the launch, or its daemon",
	"STEP_WRITER":            "the session that holds the step, or its daemon",
}

type deletedListRead struct {
	route  string
	target string
	reader string
}

type deletedListAnswer struct {
	held []string
	body string
}

// TestADeletedProjectIsInNoListUntilItIsRestored deletes HIDDEN, a public project with a row of every kind, and holds three things. Each
// list that leaves deleted projects out holds no id and no key of HIDDEN for a person or an agent who sees it, and holds them all again
// after the restore. An address of HIDDEN that somebody wrote in the text of a live item is that item's own word, and stays. Each write at HIDDEN is 409 PROJECT_DELETED. An issue, an artifact and an agent of HIDDEN still open.
func TestADeletedProjectIsInNoListUntilItIsRestored(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	f := routedrives.SightFixtureWhilePublicOn(t, sightTourRig(tour), func(f *routedrives.SightFixture) { plantSight(t, tour, f) })
	hidden, _ := (&sightWalk{t: t, tour: tour, f: f}).idsOf(apitest.SightHidden)
	hidden = append(hidden, f.Hidden.Document, f.Hidden.Ask, f.Hidden.Comment, f.Hidden.Message)
	routes := core.RoutesAndEntries(slices.DeleteFunc(testserver.ServedRoutes(f.Rig.Served), core.ApiRouteForTest.AtSecondAddress))
	readers := []string{apitest.SightControl, f.HiddenSession}
	ask := func(route core.ApiRouteForTest, call apitest.SightCall, reader string) *httptest.ResponseRecorder {
		if reader == f.HiddenSession {
			asked := f.At(route, call.Target, testserver.RouteProbeBodyValue(route))
			return f.ServeAgent(t, f.HiddenAgent, asked.Method, asked.Target, asked.Body, uuid.NewString())
		}
		return f.Serve(route, call, reader)
	}
	typed := slices.Clone(f.Typed)
	slices.SortFunc(typed, func(a, b string) int { return len(b) - len(a) })
	held := func(words []string, call apitest.SightCall, body string) []string {
		for _, address := range typed {
			body = apitest.WithoutEcho(body, address)
			if _, cut, inside := strings.Cut(strings.TrimPrefix(address, "dispatch://"), "/"); inside {
				body = strings.ReplaceAll(body, "/"+cut, "")
			}
		}
		found := sightHeld(words, call, body)
		slices.Sort(found)
		return slices.Compact(found)
	}
	lists := func(wanted map[deletedListRead]deletedListAnswer) map[deletedListRead]deletedListAnswer {
		t.Helper()
		answers := map[deletedListRead]deletedListAnswer{}
		for _, route := range routes {
			if !route.LeavesOutDeleted {
				continue
			}
			words := hidden
			if strings.HasSuffix(route.Pattern, "/projects") {
				words = append(slices.Clone(hidden), apitest.SightHidden)
			}
			for _, call := range f.Calls(route, f.Hidden) {
				for _, reader := range readers {
					read := deletedListRead{sightRouteName(route), call.Target, reader}
					if _, want := wanted[read]; wanted != nil && !want {
						continue
					}
					response := ask(route, call, reader)
					if response.Code >= http.StatusInternalServerError {
						t.Fatalf("%s at %s as %s: %d %.400s", read.route, read.target, reader, response.Code, response.Body)
					}
					if response.Code != http.StatusOK {
						continue
					}
					answers[read] = deletedListAnswer{held(words, call, response.Body.String()), response.Body.String()}
				}
			}
		}
		return answers
	}

	before, telling, counted := lists(nil), map[string]bool{}, map[deletedListRead]bool{}
	for read, answer := range before {
		if len(answer.held) > 0 {
			telling[read.route] = true
		}
	}
	for read, answer := range before {
		switch {
		case len(answer.held) > 0:
		case telling[read.route]:
			delete(before, read)
		default:
			counted[read] = true
		}
	}

	const project = "/api/v2/projects/" + apitest.SightHidden
	owner := func(method, path string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, f.Rig.Handler, method, path, nil, apitest.BrokerTestPerson)
	}
	apitest.WantAccess(t, "delete a project that Legion works on", owner(http.MethodDelete, project), http.StatusConflict, apicode.ProjectInUse)
	apitest.SeedExec(t, f.Rig.Database, "remove the address of HIDDEN's Legion daemon", `delete from legion_settings where project = $1`, apitest.SightHidden)
	apitest.RequireTaken(t, "delete HIDDEN", owner(http.MethodDelete, project), http.StatusNoContent)

	moved := map[string]bool{}
	for read, answer := range lists(before) {
		if len(answer.held) > 0 {
			t.Errorf("%s at %s as %s holds %q of a deleted project: %.400s", read.route, read.target, read.reader, answer.held, answer.body)
		}
		if counted[read] && answer.body != before[read].body {
			moved[read.route] = true
		}
	}
	for _, route := range routes {
		if name := sightRouteName(route); route.LeavesOutDeleted && !telling[name] && !moved[name] {
			t.Errorf("%s answers the same before and after the delete and shows nothing of HIDDEN, so this test proves nothing of it", name)
		}
	}

	refused, met := 0, map[string]bool{}
	for _, route := range routes {
		if !usecases.RefusesDeletedProject(route) {
			continue
		}
		name, codes := sightRouteName(route), []string{}
		for _, writer := range []string{apitest.BrokerTestPerson, f.HiddenSession} {
			response := ask(route, apitest.SightCall{Target: f.Path(route, f.Hidden, false)}, writer)
			codes = append(codes, apitest.GateRefusalOf(response).Code)
			if response.Code < http.StatusBadRequest || response.Code >= http.StatusInternalServerError {
				t.Errorf("%s as %s writes to a deleted project: %d %.400s", name, writer, response.Code, response.Body)
			}
		}
		whose := unreachedDeletedWrites[name]
		if whose == "" && codes[0] == codes[1] {
			whose = callersOfOtherWrites[codes[0]]
			met[codes[0]] = whose != ""
		}
		if reached := slices.Contains(codes, apicode.ProjectDeleted.Name()); reached == (whose != "") {
			t.Errorf("%s at a deleted project answers %q to its owner and its agent, and it is a write of %q", name, codes, whose)
		}
		refused++
	}
	if refused == 0 {
		t.Error("no write was sent to the deleted project")
	}
	for code := range callersOfOtherWrites {
		if !met[code] {
			t.Errorf("no write at a deleted project answers %s, so callersOfOtherWrites needs no line for it", code)
		}
	}

	for _, path := range []string{"/api/v2/issues/" + f.Hidden.Issue, "/api/v2/issues/" + f.Hidden.Issue + "?exclude=artifacts", "/api/v2/artifacts/" + f.Hidden.Document} {
		read := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, apitest.SightControl)
		apitest.RequireTaken(t, "read "+path, read, http.StatusOK)
		deletion := apitest.DecodeBody[struct {
			ProjectDeletion *struct {
				DeletedAt string `json:"deleted_at"`
				DeletedBy struct {
					ID string `json:"id"`
				} `json:"deleted_by"`
			} `json:"project_deletion"`
		}](t, read).ProjectDeletion
		if deletion == nil || deletion.DeletedAt == "" || deletion.DeletedBy.ID != apitest.BrokerTestPerson {
			t.Errorf("%s says of the delete of its project %+v, want who and when: %.400s", path, deletion, read.Body)
		}
	}
	const agents = "/api/v2/agents?limit=200"
	if listed := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, agents, nil, apitest.SightControl); !strings.Contains(listed.Body.String(), apitest.SightHiddenSession) {
		t.Errorf("%s names no agent that wrote in a deleted project: %d %.400s", agents, listed.Code, listed.Body)
	}

	apitest.RequireTaken(t, "restore HIDDEN", owner(http.MethodPost, project+"/restores"), http.StatusOK)
	after := lists(before)
	for read, answer := range before {
		if !slices.Equal(after[read].held, answer.held) {
			t.Errorf("%s at %s as %s holds %q after the restore, want %q", read.route, read.target, read.reader, after[read].held, answer.held)
		}
		if moved[read.route] && after[read].body != answer.body {
			t.Errorf("%s at %s as %s answers %.400s after the restore, want %.400s", read.route, read.target, read.reader, after[read].body, answer.body)
		}
	}
}
