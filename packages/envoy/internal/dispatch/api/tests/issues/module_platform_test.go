//go:build testhooks

package issues_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

var _ = issueKeyPathRowsByModule.Add("issueKeyPathRowsByModule", map[string][]issueKeyRow{
	"platform": {
		issueKeyPathRow("POST /api/v1/issues/{key}/_test/events", http.StatusNotFound, "ISSUE_NOT_FOUND", issueKeyRequest(testserver.TourPerson("alice"), issueKeyPath, issueKeyFixedBody(map[string]any{"type": issues.TestEventArtifactRemovedForTest}))),
		issueKeyPathRow("POST /api/v2/_test/issues/{key}/events", http.StatusNotFound, "ISSUE_NOT_FOUND", issueKeyRequest(testserver.TourPerson("alice"), issueKeyPath, issueKeyFixedBody(map[string]any{"type": issues.TestEventArtifactRemovedForTest}))),
	},
})
