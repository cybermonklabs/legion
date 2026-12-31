//go:build testhooks

package checks_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/checkstest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestResultEventsConcealThePrivateRecordingIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Visible issue with verification", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Private recording issue", map[string]any{"parent": parent})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+parent, "verification.md", checkstest.SiblingChecks)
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
