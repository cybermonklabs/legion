//go:build testhooks

package legion_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// An approved agent write of an issue's claim that finds the issue moved since its plan read it is
// refused 409 ISSUE_CHANGED, as a problem, on PUT and DELETE /api/v2/issues/{key}/claim, and the
// route policy records no violation, since both rows declare the code.
func TestAPlannedClaimOfAnIssueThatMovedAnswersItsDeclaredIssueChanged(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CLMV", "name": "Claims",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", created.Code, created.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": "CLMV", "title": "Moved"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	key := apitest.DecodeBody[model.Issue](t, created).Key
	body, err := json.Marshal(map[string]any{"actor": apitest.SessionActor()})
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			stale := -1
			request := httptest.NewRequest(method, "/api/v2/issues/"+key+"/claim", bytes.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer agent-token")
			request = request.WithContext(context.WithValue(request.Context(), core.GoingMutationKeyForTest{},
				core.NewGoingRouteMutationForTest(core.GoingRouteMutationFieldsForTest{Item: key, Sequence: &stale})))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			code, _ := testserver.RefusalOf(t, response)
			if response.Code != http.StatusConflict || code != apicode.IssueChanged.Name() ||
				response.Header().Get("Content-Type") != apirefusal.ProblemContentType {
				t.Fatalf("%s /api/v2/issues/%s/claim under a stale plan answered %d %s under %q, want 409 ISSUE_CHANGED as a problem",
					method, key, response.Code, response.Body.String(), response.Header().Get("Content-Type"))
			}
			if violations := apitest.TakeRoutePolicyViolations(method + " /api/v2/issues/{key}/claim"); len(violations) != 0 {
				t.Errorf("%s /api/v2/issues/{key}/claim recorded %s", method, apitest.FormatRoutePolicyViolations(violations))
			}
		})
	}
}
