//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func refusalWithoutExperiment(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	body := maps.Clone(request.Body.(map[string]any))
	delete(body, "experiment")
	delete(body, "variant")
	request.Body = body
	return request
}

func refusalStepOfAnotherIssue(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	run := uuid.NewString()
	tour.WriteStep(t, tour.Issue(t), run, apitest.TourStepStart())
	request.Path = maps.Clone(request.Path)
	request.Path["id"] = run
	return request
}

func TestV2StepWriteOfWhatTheRecordHoldsWritesNothing(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	route := tour.StepRoute(t, testserver.TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}"})
	issue := tour.Issue(t)
	run := uuid.NewString()
	started := tour.WriteStep(t, issue, run, apitest.TourStepStart())

	again := tour.Request(t, route, testserver.StepWriteOf(issue, run, apitest.TourStepStart()), "")
	response := tour.AnsweredWhileTheRowIsHeld(t, workflowstore.KindStep, run, again, "the start again")
	if response.Code != http.StatusOK {
		t.Fatalf("the start again: %d %s, want 200 with the record", response.Code, response.Body.String())
	}
	if answer := apitest.DecodeBody[model.StepRecord](t, response); answer.ID != started.ID || answer.Result != "" ||
		answer.StartedAt == nil || !answer.StartedAt.Equal(*started.StartedAt) {
		t.Fatalf("the start again answered %+v, want the record as it was started, %+v", answer, started)
	}

	ended := tour.WriteStep(t, issue, run, apitest.TourStepEnd())
	if ended.Result != "passed" || ended.EndedAt == nil || ended.Role != "implementer" {
		t.Fatalf("the end answered %+v, want the started record ended passed", ended)
	}

	broken := tour.Send(t, route, testserver.StepWriteOf(issue, run, apitest.WithFields(apitest.TourStepEnd(), map[string]any{
		"answers": []map[string]any{apitest.ModelCalls(apitest.ModelA, 0)},
	})), "")
	if code, text := testserver.RefusalOf(t, broken); broken.Code != apicode.StepInput.Status() || code != apicode.StepInput.Name() {
		t.Errorf("the end again with an answer of 0 calls answered %d %s %q, want %d %s",
			broken.Code, code, text, apicode.StepInput.Status(), apicode.StepInput.Name())
	}
	set := tour.WriteStep(t, issue, run, apitest.WithFields(apitest.TourStepEnd(), map[string]any{"set_model": apitest.ModelA}))
	if set.SetModel != apitest.ModelA || set.Answers != nil {
		t.Errorf("the end again with set_model %s answered set_model %q and answers %v, want set_model %s and answers null",
			apitest.ModelA, set.SetModel, set.Answers, apitest.ModelA)
	}
	answers := []model.StepAnswer{{Model: apitest.ModelA, Calls: 41}, {Model: apitest.ModelB, Calls: 3}}
	counted := tour.WriteStep(t, issue, run, apitest.WithFields(apitest.TourStepEnd(), map[string]any{
		"answers": []map[string]any{apitest.ModelCalls(apitest.ModelA, 41), apitest.ModelCalls(apitest.ModelB, 3)},
	}))
	if counted.SetModel != apitest.ModelA || !reflect.DeepEqual(counted.Answers, answers) {
		t.Errorf("the end again with answers answered set_model %q and answers %v, want set_model %s and answers %v",
			counted.SetModel, counted.Answers, apitest.ModelA, answers)
	}
	listed := tour.Send(t, tour.StepRoute(t, testserver.TourStep{Method: http.MethodGet, Pattern: "/issues/{key}/steps"}),
		testserver.TourRequest{Path: map[string]string{"key": issue.Key}, As: testserver.TourPerson("alice")}, "")
	if read := apitest.DecodeBody[core.PageForTest[model.StepRecord]](t, listed); listed.Code != http.StatusOK || read.Total != 1 ||
		len(read.Items) != 1 || read.Items[0].ID != run || read.Items[0].Result != "passed" ||
		read.Items[0].SetModel != apitest.ModelA || !reflect.DeepEqual(read.Items[0].Answers, answers) {
		t.Fatalf("the list answered %d %s, want the one run, ended passed, on set model %s with answers %v",
			listed.Code, listed.Body.String(), apitest.ModelA, answers)
	}
}

func TestV2PlanAndRatingWritesOfWhatTheyHoldWriteNothing(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	rating := tour.StepRoute(t, testserver.TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/rating"})
	issue := tour.Issue(t)
	plan, retro := uuid.NewString(), uuid.NewString()
	written := tour.WritePlan(t, issue, plan, apitest.TourDefaultPlan())
	tour.WriteStep(t, issue, retro, apitest.TourRetroStart())
	rated := tour.Send(t, rating, testserver.StepWriteOf(issue, retro, apitest.TourRating()), "")
	if record := apitest.DecodeBody[model.StepRecord](t, rated); rated.Code != http.StatusOK || record.Rating == nil || *record.Rating != 4 {
		t.Fatalf("the rating answered %d %s, want 200 with the record rated 4", rated.Code, rated.Body.String())
	}

	for _, again := range []struct {
		name, kind, id string
		route          core.ApiRouteForTest
		body           map[string]any
		stands         func(t *testing.T, answer *httptest.ResponseRecorder) bool
	}{
		{"the plan again", workflowstore.KindPlan, plan, tour.StepRoute(t, testserver.TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/plans/{id}"}), apitest.TourDefaultPlan(),
			func(t *testing.T, answer *httptest.ResponseRecorder) bool {
				return apitest.DecodeBody[model.PlanRecord](t, answer).ID == written.ID
			}},
		{"the rating again", workflowstore.KindStep, retro, rating, apitest.TourRating(),
			func(t *testing.T, answer *httptest.ResponseRecorder) bool {
				record := apitest.DecodeBody[model.StepRecord](t, answer)
				return record.ID == retro && record.Rating != nil && *record.Rating == 4 &&
					record.RatingReason != nil && *record.RatingReason == apitest.TourRating()["rating_reason"]
			}},
	} {
		t.Run(again.name, func(t *testing.T) {
			sending := tour.Request(t, again.route, testserver.StepWriteOf(issue, again.id, again.body), "")
			response := tour.AnsweredWhileTheRowIsHeld(t, again.kind, again.id, sending, again.name)
			if response.Code != http.StatusOK || !again.stands(t, response) {
				t.Fatalf("%s: %d %s, want 200 with the record as it stands", again.name, response.Code, response.Body.String())
			}
		})
	}

	apitest.CloseIssue(t, tour.Handler, issue.Key)
	listed := tour.Send(t, tour.StepRoute(t, testserver.TourStep{Method: http.MethodGet, Pattern: "/projects/{key}/plans"}),
		testserver.TourRequest{Path: map[string]string{"key": tour.ProjectOf(t, issue)}, As: testserver.TourPerson("alice")}, "")
	read := apitest.DecodeBody[core.PageForTest[model.FinishedIssue]](t, listed)
	if listed.Code != http.StatusOK || read.Total != 1 || len(read.Items) != 1 {
		t.Fatalf("the list answered %d %s, want the one finished issue", listed.Code, listed.Body.String())
	}
	if finished := read.Items[0]; finished.Issue != issue.Key || finished.Plan == nil || finished.Plan.ID != written.ID ||
		len(finished.Ratings) != 1 || finished.Ratings[0].Rating != 4 || finished.Ratings[0].StepID != retro {
		t.Fatalf("the list answered %s, want %s with plan %s and the retro's one rating, 4", listed.Body.String(), issue.Key, written.ID)
	}
}

// If this test fails because it is brittle, delete it.
func TestV2StepTasksMatchV1AndPage(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	route := tour.StepRoute(t, testserver.TourStep{Method: http.MethodGet, Pattern: "/issues/{key}/step-tasks"})
	issue := tour.Issue(t)
	implementing := tour.WriteTwoTasks(t, issue)
	unplanned := uuid.NewString()
	tour.WriteStep(t, issue, unplanned, apitest.TourTaskStart("unplanned", 1))
	of := func(key string, query url.Values) testserver.TourRequest {
		return testserver.TourRequest{Path: map[string]string{"key": key}, Query: query, As: testserver.TourPerson("alice")}
	}

	v1 := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/steps", nil, "alice")
	if v1.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues/%s/steps answered %d %s, want 200", issue.Key, v1.Code, v1.Body.String())
	}
	if link, want := v1.Header().Get("Link"), apitest.SuccessorLinkOf("/api/v2/issues/"+issue.Key+"/step-tasks"); link != want {
		t.Errorf("GET /api/v1/issues/%s/steps links %q, want %q", issue.Key, link, want)
	}
	v1Tasks := apitest.DecodeBody[struct {
		Tasks []any `json:"tasks"`
	}](t, v1).Tasks

	listed := tour.Send(t, route, of(issue.Key, nil), "")
	if listed.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/issues/%s/step-tasks answered %d %s, want 200", issue.Key, listed.Code, listed.Body.String())
	}
	want := []apitest.StepsTask{
		{Task: "a", Needs: &[]string{}, Planned: []string{"1 implementer running", "2 reviewer not started"}, Runs: []string{implementing}},
		{Task: "b", Needs: &[]string{"a"}, Planned: apitest.NotStarted("tester")},
		{Task: "unplanned", Runs: []string{unplanned}},
	}
	if got := apitest.StepsTasks(model.IssueSteps{Tasks: apitest.DecodeBody[core.PageForTest[model.StepTask]](t, listed).Items}); !reflect.DeepEqual(got, want) {
		t.Fatalf("GET /api/v2/issues/%s/step-tasks lists\n%+v\nwant\n%+v", issue.Key, got, want)
	}
	if read := apitest.DecodeBody[core.PageForTest[any]](t, listed); read.Total != len(want) || !reflect.DeepEqual(read.Items, v1Tasks) {
		t.Fatalf("GET /api/v2/issues/%s/step-tasks answered %s, want a total of %d and the tasks GET /api/v1/issues/%s/steps answers, %s",
			issue.Key, listed.Body.String(), len(want), issue.Key, v1.Body.String())
	}

	paged := tour.Send(t, route, of(issue.Key, url.Values{"limit": {"1"}, "offset": {"1"}}), "")
	if read := apitest.DecodeBody[core.PageForTest[any]](t, paged); paged.Code != http.StatusOK || read.Total != len(want) || read.Limit != 1 ||
		read.Offset != 1 || len(read.Items) != 1 || !reflect.DeepEqual(read.Items[0], v1Tasks[1]) {
		t.Fatalf("GET /api/v2/issues/%s/step-tasks?limit=1&offset=1 answered %d %s, want task b alone, of a total of %d",
			issue.Key, paged.Code, paged.Body.String(), len(want))
	}

	none := tour.Issue(t)
	empty := tour.Send(t, route, of(none.Key, nil), "")
	if read := apitest.DecodeBody[core.PageForTest[any]](t, empty); empty.Code != http.StatusOK || read.Total != 0 || read.Items == nil || len(read.Items) != 0 {
		t.Fatalf("GET /api/v2/issues/%s/step-tasks, an issue with no plan and no run, answered %d %s, want 200 and items []",
			none.Key, empty.Code, empty.Body.String())
	}
}
