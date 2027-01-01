//go:build testhooks

package checks_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func TestResultEventsConcealThePrivateRecordingIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Visible issue with verification", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Private recording issue", map[string]any{"parent": parent})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+parent, "verification.md", siblingChecks)
	record := func(issue string) string {
		t.Helper()
		body := apitest.ResultBody("k1", "fail", apitest.HeadCommit, map[string]any{"request_id": "step/one", "ran": false})
		delete(body, "role")
		response := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/results", body)
		apitest.RequireTaken(t, "record a result against the visible issue's check", response, http.StatusCreated)
		id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
		if id == "" {
			t.Fatalf("result has no ID: %s", response.Body)
		}
		return id
	}
	visibleResult, hiddenResult := record(parent), record(child)
	retract := rig.AsPerson(t, http.MethodPost, "/api/v1/results/"+hiddenResult+"/retract", map[string]any{"reason": "The reported result was mistaken."})
	apitest.RequireTaken(t, "retract the child's result", retract, http.StatusCreated)
	rig.MakePrivate(t)
	for _, authorized := range []bool{true, false} {
		read := func(path string) *httptest.ResponseRecorder {
			t.Helper()
			var response *httptest.ResponseRecorder
			if authorized {
				response = rig.AsPerson(t, http.MethodGet, path, nil)
			} else {
				response = rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
			}
			apitest.RequireTaken(t, path, response, http.StatusOK)
			return response
		}
		readEvents := read("/api/v1/issues/" + parent + "/events")
		seen := map[string]bool{}
		seenVisible := false
		for _, event := range apitest.DecodeBody[[]apitest.FeedEvent](t, readEvents) {
			if event.Type != "result.recorded" && event.Type != "result.retracted" {
				continue
			}
			var fields struct {
				Result     string  `json:"result_id"`
				Issue      *string `json:"issue"`
				CheckIssue string  `json:"check_issue"`
			}
			if err := json.Unmarshal(event.Payload, &fields); err != nil {
				t.Fatal(err)
			}
			if fields.Result == visibleResult {
				seenVisible = true
				if fields.Issue == nil || *fields.Issue != parent {
					t.Errorf("visible result's issue is missing: %s", event.Payload)
				}
			}
			if fields.Result == hiddenResult {
				seen[event.Type] = true
				for _, said := range map[string][]string{
					"result.recorded": {`"verdict"`, apitest.HeadCommit, `"request_id"`, `"attempt_id"`, `"ran"`}, "result.retracted": {"mistaken", apitest.HeadCommit},
				}[event.Type] {
					if bytes.Contains(event.Payload, []byte(said)) != authorized {
						t.Errorf("%s for authorized=%t holds %q: %t: %s", event.Type, authorized, said, !authorized, event.Payload)
					}
				}
				if fields.CheckIssue != parent || authorized && (fields.Issue == nil || *fields.Issue != child) ||
					!authorized && (fields.Issue != nil || bytes.Contains(event.Payload, []byte(`"issue"`))) {
					t.Errorf("%s for authorized=%t: %s", event.Type, authorized, event.Payload)
				}
			}
		}
		if !seenVisible || !seen["result.recorded"] || !seen["result.retracted"] {
			t.Errorf("wrong result events for authorized=%t: %s", authorized, readEvents.Body)
		}
	}
}

// TestAHiddenResultAnswersAsOneThatDoesNotExist takes a result that an issue of a private project recorded on the check of a visible
// issue. To a signed-in person outside that project, and to an agent whose token does not name it, the result's id answers on every
// route that takes one as an id does that no result has, so nobody learns from the answer that the result exists. Controls: the owner of
// the private project explains the same pair and takes the same result back.
func TestAHiddenResultAnswersAsOneThatDoesNotExist(t *testing.T) {
	t.Parallel()
	const stranger, missing = "carol", "3b8f3f0e-8b7c-4f7a-9d8e-1c2b3a4d5e6f"
	const why = "The replay used the same branch after the gateway recovered."
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	github.Carry("main", apitest.HeadCommit)
	rig := testserver.NewPrivateProjectRig(t, options)
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		testserver.SetDefaultRepository(t, rig.Handler, project, "acme/widgets")
	}
	parent := rig.Issue(t, apitest.BrokerTestProject, "Visible issue with verification", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Private recording issue", map[string]any{"parent": parent})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+parent, "verification.md", siblingChecks)
	record := func(issue string) string {
		t.Helper()
		body := apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"run_branch": "main"})
		delete(body, "role")
		return apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "bob", body).ID
	}
	hidden, later := record(child), record(parent)
	rig.MakePrivate(t)
	callers := []struct {
		name    string
		send    func(method, path string, body any) *httptest.ResponseRecorder
		status  int
		missing string
	}{
		{"a person outside the project", func(method, path string, body any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, method, path, body, stranger)
		}, http.StatusNotFound, "RESULT_NOT_FOUND"},
		{"an agent of another project", func(method, path string, body any) *httptest.ResponseRecorder {
			return rig.Send(t, apitest.ScopedToken, method, path, body)
		}, http.StatusForbidden, "PROJECT_SCOPE"},
	}
	for _, caller := range callers {
		for _, write := range []struct {
			name, method string
			path         func(result string) string
			body         func(result string) any
			status       int
			code         string
		}{
			{"take it back", http.MethodPost, func(result string) string { return "/api/v1/results/" + result + "/retract" },
				func(string) any { return map[string]any{"reason": "The reported result was mistaken."} }, caller.status, caller.missing},
			{"set its state", http.MethodPut, func(result string) string { return "/api/v2/results/" + result + "/state" },
				func(string) any {
					return map[string]any{"state": "retracted", "reason": "The reported result was mistaken."}
				}, caller.status, caller.missing},
			{"explain it as the later one", http.MethodPut, func(result string) string { return "/api/v2/results/" + result + "/supersession" },
				func(string) any { return apitest.SupersessionBody(later, why) }, caller.status, caller.missing},
			{"explain it as the earlier one", http.MethodPut, func(string) string { return "/api/v2/results/" + later + "/supersession" },
				func(result string) any { return apitest.SupersessionBody(result, why) }, http.StatusBadRequest, "RESULT_SUPERSESSION_INPUT"},
		} {
			t.Run(caller.name+"/"+write.name, func(t *testing.T) {
				of := func(result string) func() *httptest.ResponseRecorder {
					return func() *httptest.ResponseRecorder {
						return caller.send(write.method, write.path(result), write.body(result))
					}
				}
				rig.RefusedAsMissing(t, []string{parent, child}, write.status, write.code, hidden, missing, of(hidden), of(missing))
			})
		}
	}
	explained := rig.AsPerson(t, http.MethodPut, "/api/v2/results/"+later+"/supersession", apitest.SupersessionBody(hidden, why))
	apitest.RequireTaken(t, "the owner explains the pair", explained, http.StatusOK)
	taken := rig.AsPerson(t, http.MethodPost, "/api/v1/results/"+hidden+"/retract", map[string]any{"reason": "The reported result was mistaken."})
	apitest.RequireTaken(t, "the owner takes the result back", taken, http.StatusCreated)
}

// A session may not explain a result of its own project whose check stands on an issue of a private
// project outside its list. The refusal is a problem that the row declares, and no explanation is
// stored.
//
// Control: a row that does not declare the code records the refusal as a violation.
func TestASupersessionOnACheckInAnUncoveredPrivateProjectIsADeclaredProjectScope(t *testing.T) {
	t.Parallel()
	const route = "PUT /api/v2/results/{id}/supersession"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Private issue with verification", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Visible recording issue", map[string]any{"parent": parent})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+parent, "verification.md", siblingChecks)
	record := func(issue string) string {
		t.Helper()
		return apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "bob@example.com",
			apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"run_branch": "main"})).ID
	}
	earlier, later := record(parent), record(child)
	rig.MakePrivate(t)
	response := rig.Send(t, apitest.ScopedToken, http.MethodPut, "/api/v2/results/"+later+"/supersession",
		apitest.SupersessionBody(earlier, "The second measurement repeats the check in a repaired environment."))
	code, _ := testserver.RefusalOf(t, response)
	if response.Code != http.StatusForbidden || code != apicode.ProjectScope.Name() ||
		response.Header().Get("Content-Type") != apirefusal.ProblemContentType {
		t.Errorf("answered %d %s under %q, want 403 PROJECT_SCOPE as a problem",
			response.Code, response.Body.String(), response.Header().Get("Content-Type"))
	}
	if violations := apitest.TakeRoutePolicyViolations(route); len(violations) != 0 {
		t.Errorf("%s recorded %s", route, apitest.FormatRoutePolicyViolations(violations))
	}
	var stored int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from check_result_supersessions`).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("%d explanations are stored after the refusal: %v", stored, err)
	}
}
