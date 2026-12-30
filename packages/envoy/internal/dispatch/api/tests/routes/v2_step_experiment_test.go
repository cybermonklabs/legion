//go:build testhooks

package routes_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheV2ExperimentWriteNamesTheVariantTheV2ReadsAnswer(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of an experiment")
	other := apitest.CreateAdvancingIssue(t, handler, map[string]any{"project": "LEG", "title": "A run of another issue", "force": true}, "alice").Key
	daemon := apitest.DaemonSessionOf("LEG")
	run, elsewhere := uuid.NewString(), uuid.NewString()
	experimentOf := func(key, id string) string { return "/api/v2/issues/" + key + "/steps/" + id + "/experiment" }
	pair := func(experiment, variant string) map[string]any {
		body := map[string]any{"actor": daemon}
		if experiment != "" {
			body["experiment"] = experiment
		}
		if variant != "" {
			body["variant"] = variant
		}
		return body
	}
	named := func(experiment, variant *string) string {
		if experiment == nil || variant == nil {
			return fmt.Sprintf("%v/%v", experiment, variant)
		}
		return *experiment + "/" + *variant
	}

	for key, id := range map[string]string{issue: run, other: elsewhere} {
		if started := apitest.DaemonStepRequest(t, handler, "/api/v2/issues/"+key+"/steps/"+id, apitest.ImplementerStart(daemon)); started.Code != http.StatusOK {
			t.Fatalf("start the run %s of %s on /api/v2: status=%d body=%s, want 200", id, key, started.Code, started.Body.String())
		}
	}
	written := apitest.DaemonStepRequest(t, handler, experimentOf(issue, run), pair("planning", "b"))
	if written.Code != http.StatusOK {
		t.Fatalf("write the variant of %s on /api/v2: status=%d body=%s, want 200", run, written.Code, written.Body.String())
	}
	if answer := apitest.DecodeBody[model.StepRecord](t, written); answer.ID != run || named(answer.Experiment, answer.Variant) != "planning/b" {
		t.Fatalf("the /api/v2 write answers %s, want the run %s with the variant planning/b", apitest.AsJSON(t, answer), run)
	}
	requireTheRun := func(when string) {
		t.Helper()
		listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/steps", nil, "alice")
		if listed.Code != http.StatusOK {
			t.Fatalf("GET /api/v2/issues/%s/steps %s: status=%d body=%s", issue, when, listed.Code, listed.Body.String())
		}
		steps := apitest.DecodeBody[core.PageForTest[model.StepRecord]](t, listed).Items
		if len(steps) != 1 || steps[0].ID != run || named(steps[0].Experiment, steps[0].Variant) != "planning/b" || steps[0].StartedAt == nil {
			t.Fatalf("GET /api/v2/issues/%s/steps %s lists %s, want the one run %s, started, with the variant planning/b", issue, when, apitest.AsJSON(t, steps), run)
		}
		if step := apitest.StepOf(t, handler, issue, run); named(step.Experiment, step.Variant) != "planning/b" {
			t.Fatalf("GET /api/v1/issues/%s/steps %s lists the variant %s, want planning/b as /api/v2 answers", issue, when, named(step.Experiment, step.Variant))
		}
	}
	requireTheRun("after the write")

	for _, again := range []struct{ name, variant string }{{"the same pair again", "b"}, {"a second variant", "a"}} {
		response := apitest.DaemonStepRequest(t, handler, experimentOf(issue, run), pair("planning", again.variant))
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s, want 200", again.name, response.Code, response.Body.String())
		}
		if answer := apitest.DecodeBody[model.StepRecord](t, response); named(answer.Experiment, answer.Variant) != "planning/b" {
			t.Fatalf("%s answers the variant %s, want the first, planning/b", again.name, named(answer.Experiment, answer.Variant))
		}
	}
	requireTheRun("after the pair again and a second variant")

	for _, refused := range []struct {
		name, target string
		body         map[string]any
		want         apicode.Code
	}{
		{"an undeclared query key", experimentOf(issue, run) + "?zz_undeclared=1", pair("planning", "c"), apicode.QueryKeyUnknown},
		// The proven daemon's token names its project, LEG, so withinProjectScope refuses a key no
		// issue has before the handler reads it, as the issue key census states for these writes.
		{"an issue that does not exist", experimentOf("LEG-99999", run), pair("planning", "c"), apicode.ProjectScope},
		{"a body naming neither", experimentOf(issue, run), pair("", ""), apicode.StepInput},
		{"a body naming the variant alone", experimentOf(issue, run), pair("", "c"), apicode.StepInput},
		{"an experiment outside the daemon's rule for names", experimentOf(issue, run), pair("Planning", "c"), apicode.StepInput},
		{"a writer other than the issue's daemon", experimentOf(issue, run),
			apitest.WithFields(pair("planning", "c"), map[string]any{"actor": apitest.DaemonSessionOf("OTHER")}), apicode.StepWriter},
		{"a run of another issue", experimentOf(issue, elsewhere), pair("planning", "c"), apicode.StepOtherIssue},
		{"a pair with no identity to an id no record has", experimentOf(issue, uuid.NewString()), pair("planning", "c"), apicode.StepNotFound},
	} {
		var response *httptest.ResponseRecorder
		switch refused.want {
		case apicode.StepWriter:
			response = apitest.SessionRequest(t, handler, http.MethodPut, refused.target, refused.body)
		default:
			response = apitest.DaemonStepRequest(t, handler, refused.target, refused.body)
		}
		code, text := testserver.RefusalOf(t, response)
		if response.Code != refused.want.Status() || code != refused.want.Name() {
			t.Errorf("%s: status=%d code=%s error=%q, want %d %s", refused.name, response.Code, code, text, refused.want.Status(), refused.want.Name())
		}
	}
	requireTheRun("after the refused writes")
	if step := apitest.StepOf(t, handler, other, elsewhere); step.Experiment != nil || step.Variant != nil {
		t.Fatalf("the refused write of a run of %s left it the variant %s, want none", other, named(step.Experiment, step.Variant))
	}

	apitest.CloseIssue(t, handler, issue)
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/LEG/plans", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/projects/LEG/plans: status=%d body=%s", listed.Code, listed.Body.String())
	}
	v2 := map[string]string{}
	for _, finished := range apitest.DecodeBody[core.PageForTest[model.FinishedIssue]](t, listed).Items {
		v2[finished.Issue] = named(finished.Experiment, finished.Variant)
	}
	v1 := map[string]string{}
	for _, finished := range apitest.ReadPlans(t, handler, "LEG", "").Issues {
		v1[finished.Issue] = named(finished.Experiment, finished.Variant)
	}
	if v2[issue] != "planning/b" || !maps.Equal(v2, v1) {
		t.Fatalf("GET /api/v2/projects/LEG/plans names the variants %v, want %s at planning/b as GET /api/v1/projects/LEG/plans names them, %v", v2, issue, v1)
	}
}
