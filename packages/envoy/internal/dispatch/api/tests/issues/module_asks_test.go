//go:build testhooks

package issues_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(issueKeyPathRowsByModule, "issueKeyPathRowsByModule", map[string]func() []issueKeyRow{
	"asks": func() []issueKeyRow {
		person := testserver.TourPerson("alice")
		return []issueKeyRow{
			issueKeyPathRow("POST /api/v1/issues/{key}/_test/ask-repair", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(person, issueKeyPath, issueKeyFixedBody(nil))),
			issueKeyPathRow("POST /api/v2/_test/issues/{key}/ask-repair", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(person, issueKeyPath, issueKeyFixedBody(nil))),
		}
	},
})
