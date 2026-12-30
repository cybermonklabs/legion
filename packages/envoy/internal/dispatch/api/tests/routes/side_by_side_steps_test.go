//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

var _ func(group string, steps func() []testserver.TourStep) = testserver.AddTourSteps

// A file of this package adds a step from outside testserver, as the --steps file of
// cmd/dispatch-side-by-side does. It fills a registry of its own: the tests beside it read the tour's
// while this one runs, and a step added there would be sent by each side-by-side run.
func TestAFileOfThisPackageAddsAStepThatTheRecorderListsAndRecords(t *testing.T) {
	t.Parallel()
	const route, name = "GET /api/v2/issues/{key}", "as a steps file adds it"
	var registry testserver.TourRegistry
	key := ""
	registry.AddTourSteps("a steps file", func() []testserver.TourStep {
		return []testserver.TourStep{{
			Method: http.MethodGet, Pattern: "/issues/{key}", Name: name, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				key = tour.Issue(t).Key
				return testserver.TourRequest{Path: map[string]string{"key": key}, As: testserver.TourPerson("alice")}
			},
		}}
	})
	want := []sidebyside.Step{{Mount: route, Name: name, File: "side_by_side_steps_test.go"}}
	if listed := sideBySideStepList(registry.Steps()); !slices.Equal(listed, want) {
		t.Fatalf("the recorder lists %+v, want %+v", listed, want)
	}
	lines, unbuilt := recordTourSteps(t, registry.Steps())
	if len(unbuilt) != 0 {
		t.Errorf("the recorder names %+v as not sent, want none", unbuilt)
	}
	sent := ownStepLines(lines)
	if len(sent) != 1 || len(sent[name]) != 1 {
		t.Fatalf("the recorder records the steps' own requests %+v, want one, of the step %q", sent, name)
	}
	line := sent[name][0]
	if line.Mount != route || line.Target != "/api/v2/issues/"+key || line.Caller != "the person alice" {
		t.Errorf("the step is recorded as %s to %s as %s, want %s of the issue %s as alice", line.Mount, line.Target, line.Caller, route, key)
	}
	if line.Answer.Status != http.StatusOK || !strings.Contains(string(line.Answer.Body), `"`+key+`"`) {
		t.Errorf("the step is recorded with the answer %d %s, want 200 and the issue %s", line.Answer.Status, line.Answer.Body, key)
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
	for _, step := range testserver.WrittenSteps() {
		if step.Route() == route {
			written[step.Name] = true
		}
	}
	for _, step := range testserver.TourSteps() {
		if step.Route() == route {
			toured[step.Name] = true
		}
	}
	for _, read := range api.ReferenceReadRoutesForTest {
		if name := "read " + read; !written[name] || toured[name] {
			t.Errorf("the step %q is written: %v, and is of the route tour: %v; want it written for the side-by-side run alone", name, written[name], toured[name])
		}
	}
	reads := append(slices.Clone(api.ReferenceReadRoutesForTest), unmade, unrouted)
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
	w := newCallerWrites(t, callerServer{public: true}, apitest.NewServiceTokenIssuer(t), newCallerIAP(t), callerQuiet)
	rec, written := recordInMemory(t, w)
	var mounts []string
	for _, step := range tour {
		mounts = append(mounts, step.Route())
	}
	steps, unbuilt := sideBySideSteps(sidebyside.Selection{Mounts: mounts}, sideBySideWorld{server: w.server}, tour)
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
