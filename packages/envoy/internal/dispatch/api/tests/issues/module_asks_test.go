//go:build testhooks

package issues_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(storedTextReads, "storedTextReads", map[string]storedTextRead{
	"GET /api/v2/asks": {
		also: []string{
			"/api/v2/asks?project=$project&include=thread&limit=10&state=answered",
			"/api/v2/asks?project=$project&include=thread&limit=10&state=resolved",
			"/api/v2/asks?project=$project&include=thread&limit=10&state=all",
		},
		atTheCut: []string{"/api/v2/asks?project=$project&include=thread&limit=10&sort=created_at"},
		why: "an answered or resolved ask carries its answer, its thread's answers and its resolution's reason, which no open ask does; " +
			"a past time answers the asks open then, in the order of created_at",
	},
	"GET /api/v2/asks/{id}": {also: []string{"/api/v2/asks/$resolvedAsk?include=thread"}, why: "the drive names an answered ask, which carries no resolution"},
})

var _ = issueKeyPathRowsByModule.Add("issueKeyPathRowsByModule", map[string][]issueKeyRow{
	"asks": {
		issueKeyPathRow("POST /api/v1/issues/{key}/_test/ask-repair", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(testserver.TourPerson("alice"), issueKeyPath, issueKeyFixedBody(nil))),
		issueKeyPathRow("POST /api/v2/_test/issues/{key}/ask-repair", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(testserver.TourPerson("alice"), issueKeyPath, issueKeyFixedBody(nil))),
	},
})

var _ = issueKeyBodyRowsByModule.Add("issueKeyBodyRowsByModule", map[string][]issueKeyRow{
	"asks": {
		issueKeyAnswered("POST /api/v2/issues/{key}/asks", "under", http.StatusBadRequest, "UNDER_INPUT", fromStep("", pathIssueProject),
			setting(map[string]any{"under": "dispatch://$"})),
		issueKeyAnswered("POST /api/v2/artifacts/{id}/asks", "under", http.StatusBadRequest, "INVALID_ASK", fromStep("", noProject),
			setting(map[string]any{"under": "dispatch://$"})),
		issueKeyAnswered("POST /api/v2/issues/{key}/asks", "responds_to", http.StatusBadRequest, "UNDER_INPUT", fromStep("", pathIssueProject),
			setting(map[string]any{"responds_to": "dispatch://$"})),
		issueKeyAnswered("POST /api/v2/artifacts/{id}/asks", "responds_to", http.StatusBadRequest, "INVALID_ASK", fromStep("", noProject),
			setting(map[string]any{"responds_to": "dispatch://$"})),
		issueKeyAnswered("POST /api/v2/issues/{key}/asks", "after", http.StatusBadRequest, "INVALID_ASK", fromStep("", pathIssueProject),
			setting(map[string]any{"after": "dispatch://$"})),
		issueKeyAnswered("POST /api/v2/artifacts/{id}/asks", "after", http.StatusBadRequest, "INVALID_ASK", fromStep("", noProject),
			setting(map[string]any{"after": "dispatch://$"})),
		issueKeyAnswered("POST /api/v2/asks", "issue", http.StatusNotFound, "ISSUE_NOT_FOUND", fromStep("on an issue", noProject),
			setting(map[string]any{"issue": "$"})),
		issueKeyAnswered("POST /api/v2/asks", "under", http.StatusNotFound, "NOT_FOUND", fromStep("on an issue", noProject),
			setting(map[string]any{"under": "dispatch://$"})),
		issueKeyAnswered("POST /api/v2/asks", "responds_to", http.StatusNotFound, "NOT_FOUND", fromStep("on an issue", noProject),
			setting(map[string]any{"responds_to": "dispatch://$"})),
		issueKeyAnswered("POST /api/v2/asks", "after", http.StatusBadRequest, "INVALID_INPUT", fromStep("on an issue", noProject),
			setting(map[string]any{"after": "dispatch://$"})),
	},
})
