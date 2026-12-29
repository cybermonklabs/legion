//go:build testhooks

package issues_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(issueKeyPathRowsByModule, "issueKeyPathRowsByModule", map[string]func() []issueKeyRow{
	"platform": func() []issueKeyRow {
		person := testserver.TourPerson("alice")
		return []issueKeyRow{
			issueKeyPathRow("POST /api/v1/issues/{key}/_test/events", http.StatusNotFound, "ISSUE_NOT_FOUND", issueKeyRequest(person, issueKeyPath, issueKeyFixedBody(map[string]any{"type": api.TestEventArtifactRemovedForTest}))),
			issueKeyPathRow("POST /api/v2/_test/issues/{key}/events", http.StatusNotFound, "ISSUE_NOT_FOUND", issueKeyRequest(person, issueKeyPath, issueKeyFixedBody(map[string]any{"type": api.TestEventArtifactRemovedForTest}))),
		}
	},
})
