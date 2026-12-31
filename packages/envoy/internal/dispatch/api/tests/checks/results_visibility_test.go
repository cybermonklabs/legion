//go:build testhooks

package checks_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func TestResultEventsConcealThePrivateRecordingIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Visible issue with verification", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Private recording issue", map[string]any{"parent": parent})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+parent, "verification.md", siblingChecks)
	record := func(issue string) string {
		t.Helper()
		body := apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)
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

// A session whose project covers the check may not explain that a result replaces one recorded on an
// issue of a private project outside its list. The refusal is a problem that the row declares, and no
// explanation is stored.
//
// Control: a row that does not declare the code records the refusal as a violation.
func TestASupersessionOfAResultInAnUncoveredPrivateProjectIsADeclaredProjectScope(t *testing.T) {
	t.Parallel()
	const route = "PUT /api/v2/results/{id}/supersession"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Visible issue with verification", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Private recording issue", map[string]any{"parent": parent})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+parent, "verification.md", siblingChecks)
	record := func(issue string) string {
		t.Helper()
		return apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "bob@example.com",
			apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"run_branch": "main"})).ID
	}
	earlier, later := record(child), record(parent)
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
