//go:build testhooks

package issues_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(storedTextReads, "storedTextReads", map[string]storedTextRead{
	"GET /api/v2/asks/{id}": {also: []string{"/api/v2/asks/$resolvedAsk?include=thread"}, why: "the drive names an answered ask, which carries no resolution"},
})

var _ = issueKeyPathRowsByModule.Add("issueKeyPathRowsByModule", map[string][]issueKeyRow{
	"asks": {
		issueKeyPathRow("POST /api/v1/issues/{key}/_test/ask-repair", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(testserver.TourPerson("alice"), issueKeyPath, issueKeyFixedBody(nil))),
		issueKeyPathRow("POST /api/v2/_test/issues/{key}/ask-repair", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(testserver.TourPerson("alice"), issueKeyPath, issueKeyFixedBody(nil))),
	},
})
