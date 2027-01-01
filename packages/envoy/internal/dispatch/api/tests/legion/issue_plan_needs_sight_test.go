//go:build testhooks

package legion_test

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type servedNeeds struct {
	Needs *[]string `json:"needs"`
}

type servedPlanRoute struct {
	Tasks    []servedNeeds `json:"tasks"`
	Items    []servedNeeds `json:"items"`
	Evidence *struct {
		Plans []struct {
			Tasks []servedNeeds `json:"tasks"`
		} `json:"plans"`
	} `json:"blocker_evidence"`
}

func (served servedPlanRoute) lists() [][]string {
	rows := append(slices.Clone(served.Tasks), served.Items...)
	if served.Evidence != nil {
		for _, plan := range served.Evidence.Plans {
			rows = append(rows, plan.Tasks...)
		}
	}
	lists := make([][]string, len(rows))
	for i, row := range rows {
		if row.Needs != nil {
			lists[i] = *row.Needs
		}
	}
	return lists
}

func namesWord(body, word string) bool {
	return regexp.MustCompile(`(^|[^A-Za-z0-9])` + regexp.QuoteMeta(word) + `([^0-9]|$)`).MatchString(body)
}

//nolint:paralleltest // The fixture installs and removes a process-wide document writer schema.
func TestEachPlanRouteHidesANeedOfAnIssueTheReaderCannotSee(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	private, public := testserver.DefaultDependencyIssue(t, tour), testserver.DefaultDependencyIssue(t, tour)
	private.SetPlan(t, apitest.GraphTask("hidden-input"))
	public.SetPlan(t, apitest.GraphTask("shown-input"))
	type form struct {
		name                  string
		waiter                testserver.TaskWorkflowRig
		privateRef, publicRef string
	}
	forms := []form{
		{"issue-form", testserver.DefaultDependencyIssue(t, tour), "dispatch://" + private.Issue.Key, "dispatch://" + public.Issue.Key},
		{"task-form", testserver.DefaultDependencyIssue(t, tour), "dispatch://" + private.Issue.Key + "/tasks/default/hidden-input", "dispatch://" + public.Issue.Key + "/tasks/default/shown-input"},
	}
	write := func(generation int) {
		t.Helper()
		for _, form := range forms {
			apitest.WantStatus(t, form.name+": write the plan", form.waiter.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), form.waiter.Daemon,
				map[string]any{"source": "default", "generation": generation, "tasks": []map[string]any{apitest.GraphTask("wait", form.privateRef, form.publicRef)}}), http.StatusOK)
		}
	}
	broker := testserver.NewBrokerCaller(t)
	person := func(login string) func(form) testserver.TourCaller {
		return func(form) testserver.TourCaller { return testserver.TourPerson(login) }
	}
	tokenOf := func(form form) testserver.TourCaller {
		return testserver.TourCaller{Broker: broker, Token: "limited-reader-" + form.name}
	}
	for _, form := range forms {
		answer := apitest.LiveNamedToken(broker.Jkt)
		answer.Projects = []string{core.LegionProjectOfForTest(form.waiter.Issue.Key)}
		tour.BrokerSays(tokenOf(form).Token, answer)
	}
	readers := []struct {
		name   string
		caller func(form) testserver.TourCaller
		sees   bool
	}{
		{"authorized-alice", person("alice"), true},
		{"limited-bob", person("bob"), false},
		{"limited-token", tokenOf, false},
	}
	get := func(t *testing.T, path string, caller testserver.TourCaller, status int) string {
		t.Helper()
		return apitest.WantStatus(t, "GET "+path, tour.Serve(tour.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: path}}),
			testserver.TourRequest{As: caller}, "")), status).Body.String()
	}
	check := func(t *testing.T, stage string, versions int, closed bool) {
		for _, form := range forms {
			v1, v2 := "/api/v1/issues/"+form.waiter.Issue.Key, "/api/v2/issues/"+form.waiter.Issue.Key
			for _, route := range []struct {
				name, path string
				lists      int
			}{{"v1-steps", v1 + "/steps", 1}, {"v2-step-tasks", v2 + "/step-tasks", 1}, {"v2-blocker_evidence", v2 + "?include=blocker_evidence", versions}} {
				for _, reader := range readers {
					t.Run(stage+"/"+route.name+"/"+form.name+"/"+reader.name, func(t *testing.T) {
						sees := reader.sees || !closed
						response := apitest.WantStatus(t, "GET "+route.path, tour.Serve(tour.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: route.path}}),
							testserver.TourRequest{As: reader.caller(form)}, "")), http.StatusOK)
						body := response.Body.String()
						lists := apitest.DecodeBody[servedPlanRoute](t, response).lists()
						full := strings.Contains(body, `"`+form.privateRef+`"`)
						bare := namesWord(body, private.Issue.Key)
						project := namesWord(body, core.LegionProjectOfForTest(private.Issue.Key))
						want := []string{form.publicRef}
						if sees {
							want = []string{form.privateRef, form.publicRef}
						}
						if len(lists) != route.lists {
							t.Errorf("%d need lists, want %d: %s", len(lists), route.lists, body)
						}
						for i, list := range lists {
							if !slices.Equal(list, want) {
								t.Errorf("need list %d = %v, want %v", i, list, want)
							}
						}
						if full != sees {
							t.Errorf("the private reference is in the body = %t, want %t", full, sees)
						}
						if bare != sees {
							t.Errorf("the private key %s is anywhere in the body = %t, want %t", private.Issue.Key, bare, sees)
						}
						if !sees && project {
							t.Errorf("the private project is named: %s", body)
						}
						if !strings.Contains(body, `"`+form.publicRef+`"`) {
							t.Errorf("the visible reference is missing: %s", body)
						}
					})
				}
			}
		}
	}
	write(1)
	check(t, "before-private", 1, false)
	makeSightProjectPrivate(t, tour, core.LegionProjectOfForTest(private.Issue.Key))
	for _, reader := range readers {
		status := http.StatusNotFound
		if reader.sees {
			status = http.StatusOK
		}
		for _, form := range forms {
			get(t, "/api/v2/issues/"+private.Issue.Key, reader.caller(form), status)
			get(t, "/api/v2/issues/"+form.waiter.Issue.Key, reader.caller(form), http.StatusOK)
		}
	}
	write(2)
	check(t, "after-private", 2, true)
}

func TestAPlanOrAStepIDOfAHiddenIssueIsRefusedWithoutThatIssuesName(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	hidden, own := testserver.DefaultDependencyIssue(t, tour), testserver.DefaultDependencyIssue(t, tour)
	step := apitest.ImplementerStart(nil)
	delete(step, "actor")
	records := []struct {
		path, code string
		body       map[string]any
	}{
		{"/plans/" + uuid.NewString(), contracts.PlanOtherIssueCode, map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{apitest.GraphTask("work")}}},
		{"/steps/" + uuid.NewString(), contracts.StepOtherIssueCode, step},
	}
	refusedBody := func(path, code string, body map[string]any) string {
		refused := apitest.WantStatus(t, "write "+path+" under another issue", own.Call(t, http.MethodPut, path, own.Daemon, body), http.StatusConflict)
		if !strings.Contains(refused.Body.String(), `"`+code+`"`) || !strings.Contains(refused.Body.String(), own.Issue.Key) {
			t.Errorf("PUT %s answers %s, want %s naming %s", path, refused.Body, code, own.Issue.Key)
		}
		return refused.Body.String()
	}
	for _, record := range records {
		apitest.WantStatus(t, "make "+record.path, hidden.Call(t, http.MethodPut, record.path, hidden.Daemon, record.body), http.StatusOK)
		if body := refusedBody(record.path, record.code, record.body); !strings.Contains(body, hidden.Issue.Key) {
			t.Errorf("PUT %s answers %s, want the name of %s, which every daemon sees", record.path, body, hidden.Issue.Key)
		}
	}
	makeSightProjectPrivate(t, tour, core.LegionProjectOfForTest(hidden.Issue.Key))
	for _, record := range records {
		if body := refusedBody(record.path, record.code, record.body); strings.Contains(body, hidden.Issue.Key) || !strings.Contains(body, "another issue") {
			t.Errorf("PUT %s answers a daemon that does not see %s: %s", record.path, hidden.Issue.Key, body)
		}
	}
}
