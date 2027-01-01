//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func stepsOfEachHeaderThatARuleReads(handler http.Handler, request func(path string) *http.Request, taken int) []testserver.AddressStep {
	with := func(query, header, value string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			sent := request(path)
			if query != "" {
				sent.URL.RawQuery = strings.TrimPrefix(sent.URL.RawQuery+"&"+query, "&")
			}
			sent.Header.Set(header, value)
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, sent)
			return answer
		}
	}
	return []testserver.AddressStep{
		{What: "a write that another person pressed", Status: http.StatusConflict, Code: contracts.DispatchLoginChanged, Send: with("", contracts.DispatchLoginHeader, "bob")},
		{What: "a write for a run of the command bar that does not exist", Status: http.StatusNotFound, Code: "GOING_REQUEST_NOT_FOUND", Send: with("", contracts.GoingRunHeader, uuid.NewString())},
		{What: "a write at a past time", Status: http.StatusBadRequest, Code: "INVALID_QUERY", Send: with("as_of=2026-01-01T00:00:00Z", contracts.DispatchLoginHeader, "alice")},
		{What: "a write with an If-Match, which it does not read", Status: taken, Send: with("", "If-Match", `"another-state"`)},
	}
}

func TestTheHeadersThatARuleReadsCountAlikeAtBothAddressesOfADocument(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAddressRig(t)
	for method, taken := range map[string]int{http.MethodPatch: http.StatusOK, http.MethodDelete: http.StatusNoContent} {
		t.Run(method, func(t *testing.T) {
			walked := func(address string) []string {
				issue := apitest.TitleIssue(t, rig.Handler, method+" with each header").Key
				document := apitest.EmptyDocument(t, rig.Handler, issue, "Untouched notes").ID
				var body any
				if method == http.MethodPatch {
					body = map[string]any{"name": "Pressed notes"}
				}
				names := strings.NewReplacer("/api/v2/"+address, "its-address", document, "its-id", issue, "its-issue")
				return rig.Walk(t, method+" /api/v2/"+address+"/{id}", "/api/v2/"+address+"/"+document, names,
					stepsOfEachHeaderThatARuleReads(rig.Handler, func(path string) *http.Request {
						return apitest.NewDispatchRequest(t, method, path, body, "alice")
					}, taken))
			}
			testserver.RequireAlike(t, walked("artifacts"), walked("documents"))
		})
	}
}
