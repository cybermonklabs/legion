//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAnEventPositionAboveTheColumnsRangeIsRefusedNotAFault(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Event bounds", "A spec\n")
	apitest.CreateAdviceProject(t, handler, "NOTES")
	document := apitest.UploadDocument(t, handler, "/api/v1/projects/NOTES", "notes.md", "# Notes\n\nOne.\n")

	for _, list := range []string{
		"/api/v1/issues/" + issue.Key + "/events",
		"/api/v1/artifacts/" + document.Artifact.ID + "/events",
	} {
		for _, field := range []string{"after", "before"} {
			for _, position := range []int64{2147483648, 3000000000} {
				target := fmt.Sprintf("%s?%s=%d", list, field, position)
				response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
				if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "INVALID_QUERY" {
					t.Errorf("GET %s: status=%d body=%s, want 400 INVALID_QUERY", target, response.Code, response.Body.String())
				}
			}
			target := fmt.Sprintf("%s?%s=%d", list, field, 2147483647)
			if response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); response.Code != http.StatusOK {
				t.Errorf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
			}
		}
	}
}

func TestAnEventPositionAboveTheColumnsRangeIsRefusedNotAFaultUnderV2(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Event bounds", "A spec\n")
	apitest.CreateAdviceProject(t, handler, "NOTES")
	document := apitest.UploadDocument(t, handler, "/api/v1/projects/NOTES", "notes.md", "# Notes\n\nOne.\n")

	refused := func(target string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "POSITION_INVALID" {
			t.Errorf("GET %s: status=%d body=%s, want 400 POSITION_INVALID", target, response.Code, response.Body.String())
		}
	}
	for _, list := range []string{
		"/api/v2/issues/" + issue.Key + "/events",
		"/api/v2/artifacts/" + document.Artifact.ID + "/events",
	} {
		for _, field := range []string{"after", "before"} {
			for _, position := range []int64{2147483648, 3000000000} {
				refused(fmt.Sprintf("%s?%s=%d", list, field, position))
			}
		}
		refused(fmt.Sprintf("%s?after=%d", list, 2147483647))
		target := fmt.Sprintf("%s?before=%d", list, 2147483647)
		if response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); response.Code != http.StatusOK {
			t.Errorf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
		}
	}
}
