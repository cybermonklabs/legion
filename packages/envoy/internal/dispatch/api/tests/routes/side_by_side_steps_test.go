//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routetour"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

var _ func(group string, steps func() []testserver.TourStep) = routetour.AddTourSteps

// A file of this package adds steps from outside testserver, as the --steps file of
// cmd/dispatch-side-by-side does. It fills a copy of the tour's registry: the tests beside it read the
// tour's while this one runs, and a step added there would be sent by each side-by-side run. The write
// it adds has a name that sorts before those of its route's own steps, and it is sent for itself alone:
// each caller's valid request of the route, and the write sent within a run, stay the route's own.
func TestAFileOfThisPackageAddsAStepThatTheRecorderListsAndRecords(t *testing.T) {
	t.Parallel()
	const file, route, name = "side_by_side_steps_test.go", "GET /api/v2/issues/{key}", "as a steps file adds it"
	const written, first, handedOn, reworded = "PATCH /api/v2/asks/{id}", "a case of a steps file", `"asked_of":"alice"`, `{"question":"What does the steps file ask?"}`
	registry := routetour.CopyTourRegistry()
	key := ""
	registry.AddTourSteps("a steps file", func() []testserver.TourStep {
		return []testserver.TourStep{{
			Method: http.MethodGet, Pattern: "/issues/{key}", Name: name, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				key = tour.Issue(t).Key
				return testserver.TourRequest{Path: map[string]string{"key": key}, As: testserver.TourPerson("alice")}
			},
		}, {
			Method: http.MethodPatch, Pattern: "/asks/{id}", Name: first, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"id": tour.Ask(t, tour.Issue(t))}, Body: json.RawMessage(reworded), As: testserver.TourPerson("alice")}
			},
		}}
	})
	steps := withinRuns(registry.Steps())
	added := slices.DeleteFunc(slices.Clone(steps), func(step testserver.TourStep) bool { return step.File != file })
	want := []sidebyside.Step{{Mount: route, Name: name, File: file}, {Mount: written, Name: first, File: file}}
	if listed := sideBySideStepList(added); !slices.Equal(listed, want) {
		t.Fatalf("the recorder lists %+v of the steps file, want %+v", listed, want)
	}
	own := slices.DeleteFunc(steps, func(step testserver.TourStep) bool { return step.File == file })
	if !slices.Equal(sideBySideStepList(own), sideBySideStepList(withinRuns(routetour.WrittenSteps()))) {
		t.Error("the steps that the recorder sends beside those of the steps file are not the tour's own in their order")
	}
	if !slices.Equal(sideBySideStepList(registry.TourSteps()), sideBySideStepList(routetour.TourSteps())) {
		t.Error("the steps that the callers' requests are made from are not the tour's own")
	}
	lines, unbuilt := recordTourSteps(t, added)
	if len(unbuilt) != 0 {
		t.Errorf("the recorder names %+v as not sent, want none", unbuilt)
	}
	sent := ownStepLines(lines)
	if len(sent) != 2 || len(sent[name]) != 1 || len(sent[first]) != 1 {
		t.Fatalf("the recorder records the steps' own requests %+v, want one of the step %q and one of the step %q", sent, name, first)
	}
	line := sent[name][0]
	if line.Mount != route || line.Target != "/api/v2/issues/"+key || line.Caller != "the person alice" {
		t.Errorf("the step is recorded as %s to %s as %s, want %s of the issue %s as alice", line.Mount, line.Target, line.Caller, route, key)
	}
	if line.Answer.Status != http.StatusOK || !strings.Contains(string(line.Answer.Body), `"`+key+`"`) {
		t.Errorf("the step is recorded with the answer %d %s, want 200 and the issue %s", line.Answer.Status, line.Answer.Body, key)
	}
	if line := sent[first][0]; line.Mount != written || string(line.Body) != reworded {
		t.Errorf("the write is recorded as %s with the body %s, want %s with %s", line.Mount, line.Body, written, reworded)
	}
	w := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{Public: true}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	lines, _ = recordMounts(t, w, []string{written}, func(t *testing.T, rec *sideBySideRecording, mount callerfixture.CallerMount, _ callerfixture.CallerRequest) {
		rec.Callers(t, w, mount, callerfixture.CallerTourWrite(callerfixture.CallerTourWrites(registry.TourSteps())[written], written), callerfixture.CapturedCallers())
	})
	callers := map[string]bool{}
	for _, line := range lines {
		if line.Setup > 0 || !line.Sent() {
			continue
		}
		callers[line.Caller] = true
		if !strings.Contains(string(line.Body), handedOn) {
			t.Errorf("%s sends the body %s, want that of the route's own first step, with %s", line.Caller, line.Body, handedOn)
		}
	}
	if !callers["cookie"] || !callers["session-own"] {
		t.Errorf("the callers %v sent their valid request, want each one", callers)
	}
}

// The tour's own step of the route has a world that the run does not serve, so nothing of the route is sent
// within a run and its refusals are named as a gap. A step from outside stands in for neither.
func TestAStepFromOutsideIsSentForItselfAloneOnARouteWhoseOwnStepIsNot(t *testing.T) {
	t.Parallel()
	const file, route, why = "side_by_side_steps_test.go", "PUT /api/v2/going-runs/{id}/plan-review", "the step sets up a tour of its own"
	registry := routetour.CopyTourRegistry()
	registry.AddTourSteps("a steps file", func() []testserver.TourStep {
		return []testserver.TourStep{{
			Method: http.MethodPut, Pattern: "/going-runs/{id}/plan-review", Name: "as a steps file adds it", Status: http.StatusOK,
			Setup: func(t *testing.T, _ *testserver.RouteTour) testserver.TourRequest {
				t.Error("the step from outside is set up for a request that is not its own")
				return testserver.TourRequest{}
			},
		}}
	})
	added := slices.DeleteFunc(withinRuns(registry.Steps()), func(step testserver.TourStep) bool { return step.File != file })
	if len(added) != 1 || strings.Contains(added[0].Name, "within a run") {
		t.Fatalf("the recorder lists %+v of the steps file, want its one step alone", sideBySideStepList(added))
	}
	rec := &sideBySideRecording{}
	rec.recordRefusals(t, nil, map[string][]testserver.TourStep{route: added}, []sidebyside.Unbuilt{{Mount: route, Reason: why}}, t.Logf)
	var want []sidebyside.UnmadeFor
	for _, refusal := range tourRefusals[route] {
		want = append(want, sidebyside.UnmadeFor{Mount: route, Unmade: sidebyside.Unmade{Kind: sidebyside.KindRefusal, Detail: refusal.Name, Reason: "a gap: " + why}})
	}
	if len(want) == 0 || !slices.Equal(rec.unmade, want) {
		t.Errorf("the recorder names %+v as not sent, want each refusal of the route, %+v", rec.unmade, want)
	}
}

// The run compares what GET /api/v2/reference-reads answers for each single read it can serve. A read
// that the program's list gains is sent with no edit here, and is named with the reason where the tour
// makes nothing that it can read.
func TestTheRecorderSendsEachReadOfReferenceReadsOrNamesWhyNot(t *testing.T) {
	t.Parallel()
	const route, answeredToday = "GET /api/v2/reference-reads", 10
	const unmade, unrouted = "GET /api/v1/glossaries/{term}", "GET /api/v1/glossaries"
	written, toured := map[string]bool{}, map[string]bool{}
	for _, step := range routetour.WrittenSteps() {
		if step.Route() == route {
			written[step.Name] = true
		}
	}
	for _, step := range routetour.TourSteps() {
		if step.Route() == route {
			toured[step.Name] = true
		}
	}
	for _, read := range graph.ReferenceReadRoutes {
		if name := "read " + read; !written[name] || toured[name] {
			t.Errorf("the step %q is written: %v, and is of the route tour: %v; want it written for the side-by-side run alone", name, written[name], toured[name])
		}
	}
	reads := append(slices.Clone(graph.ReferenceReadRoutes), unmade, unrouted)
	lines, unbuilt := recordTourSteps(t, testserver.ReferenceReadSteps(reads))
	why := map[string]string{}
	for _, step := range unbuilt {
		if step.Failed || step.Mount != route || step.Reason == "" {
			t.Errorf("the step %+v, want it named on %s with a reason, and not as failed", step, route)
		}
		why[step.Step] = step.Reason
	}
	sent, answered := ownStepLines(lines), 0
	for _, read := range reads {
		name := "read " + read
		recorded := len(sent[name]) == 1 && sent[name][0].Answer.Status == http.StatusOK && singleReadStatus(t, sent[name][0]) == http.StatusOK
		if recorded == (why[name] != "") {
			t.Errorf("%s: recorded with a 200 for the read: %v, and named with the reason %q; want one of the two", name, recorded, why[name])
		}
		if recorded {
			answered++
		}
	}
	if answered < answeredToday {
		t.Errorf("%d reads are answered 200, want %d or more: %v", answered, answeredToday, why)
	}
	if reason := why["read "+unmade]; !strings.Contains(reason, "glossaries/{term}") || len(sent["read "+unmade]) != 0 {
		t.Errorf("a read of a record the tour does not make is named %q and sent %d times, want its wildcard named and nothing sent", reason, len(sent["read "+unmade]))
	}
	if reason := why["read "+unrouted]; !strings.Contains(reason, "400") {
		t.Errorf("a read that the route refuses is named %q, want its 400", reason)
	}
}

func singleReadStatus(t *testing.T, line sidebyside.Request) int {
	t.Helper()
	var page struct {
		Items []struct {
			Status int `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(line.Answer.Body, &page); err != nil || len(page.Items) != 1 {
		t.Fatalf("%s: the answer is no page of one read: %v: %s", line.Step, err, line.Answer.Body)
	}
	return page.Items[0].Status
}

func recordTourSteps(t *testing.T, tour []testserver.TourStep) ([]sidebyside.Request, []sidebyside.Unbuilt) {
	t.Helper()
	w := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{Public: true}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	rec, written := recordInMemory(t, w)
	var mounts []string
	for _, step := range tour {
		mounts = append(mounts, step.Route())
	}
	steps, unbuilt := sideBySideSteps(sidebyside.Selection{Mounts: mounts}, sideBySideWorld{server: w.Server}, tour)
	unbuilt = append(unbuilt, rec.sendSteps(t, w, steps, t.Logf)...)
	return decodeLines(t, written), unbuilt
}

func ownStepLines(lines []sidebyside.Request) map[string][]sidebyside.Request {
	own := map[string][]sidebyside.Request{}
	for _, line := range lines {
		if line.Kind == sidebyside.KindStep && line.Setup == 0 && line.Sent() {
			own[line.Step] = append(own[line.Step], line)
		}
	}
	return own
}
