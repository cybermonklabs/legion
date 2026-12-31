//go:build testhooks

package rest_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func recordResultV1(t *testing.T, handler http.Handler, issue string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	testserver.HoldRole(t, handler, issue, "implementer", "ses-implementer")
	body["actor"] = map[string]any{"kind": "session", "id": "ses-implementer"}
	return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results", body)
}

func TestABodyNumberAboveTheColumnsRangeIsRefusedNotAFault(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESB", "Body bounds", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	for _, count := range []string{"failed", "skipped", "excluded"} {
		fields := map[string]any{count: 2147483648}
		if count != "failed" {
			fields["failed"] = 1
		}
		if response := recordResultV1(t, handler, issue.Key, apitest.ResultBody("k1", "fail", apitest.HeadCommit, fields)); response.Code < 400 || response.Code >= 500 {
			t.Errorf("a result with %s 2147483648: status=%d body=%s, want a 4xx refusal of the caller's input", count, response.Code, response.Body.String())
		}
		fields[count] = 2147483647
		if response := recordResultV1(t, handler, issue.Key, apitest.ResultBody("k1", "fail", apitest.HeadCommit, fields)); response.Code != http.StatusCreated {
			t.Errorf("a result with %s 2147483647 (the control): status=%d body=%s, want 201", count, response.Code, response.Body.String())
		}
	}

	state := "/api/v1/me/issues/" + issue.Key + "/state"
	if response := apitest.DispatchRequest(t, handler, http.MethodPut, state, map[string]any{"last_read_seq": 2147483648}, "alice"); response.Code < 400 || response.Code >= 500 {
		t.Errorf("last_read_seq 2147483648: status=%d body=%s, want a 4xx refusal of the caller's input", response.Code, response.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPut, state, map[string]any{"last_read_seq": 2147483647}, "alice"); response.Code != http.StatusOK {
		t.Errorf("last_read_seq 2147483647 (the control): status=%d body=%s, want 200", response.Code, response.Body.String())
	}

	for _, count := range []string{"failed", "skipped", "excluded"} {
		fields := map[string]any{count: 2147483648}
		if count != "failed" {
			fields["failed"] = 1
		}
		results := "/api/v2/issues/" + issue.Key + "/results"
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, results, apitest.ResultBody("k1", "fail", apitest.HeadCommit, fields), "alice"); response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "RESULT_INPUT" {
			t.Errorf("a result under /api/v2 with %s 2147483648: status=%d body=%s, want 400 RESULT_INPUT", count, response.Code, response.Body.String())
		}
		fields[count] = 2147483647
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, results, apitest.ResultBody("k1", "fail", apitest.HeadCommit, fields), "alice"); response.Code != http.StatusCreated {
			t.Errorf("a result under /api/v2 with %s 2147483647 (the control): status=%d body=%s, want 201", count, response.Code, response.Body.String())
		}
	}
	mark := "/api/v2/me/marks/issue/" + issue.Key
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, mark, map[string]any{"last_read_seq": 2147483648}, "alice"); response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "INVALID_STATE" {
		t.Errorf("an issue mark's last_read_seq 2147483648: status=%d body=%s, want 400 INVALID_STATE", response.Code, response.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, mark, map[string]any{"last_read_seq": 2147483647}, "alice"); response.Code != http.StatusOK {
		t.Errorf("an issue mark's last_read_seq 2147483647 (the control): status=%d body=%s, want 200", response.Code, response.Body.String())
	}
}
