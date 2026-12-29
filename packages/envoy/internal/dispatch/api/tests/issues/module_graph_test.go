//go:build testhooks

package issues_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(issueKeyBodyRowsByModule, "issueKeyBodyRowsByModule", map[string]func() []issueKeyRow{
	"graph": func() []issueKeyRow {
		return []issueKeyRow{
			issueKeyAnswered("POST /api/v2/issues/{key}/lenses", "on", http.StatusNotFound, "NOT_FOUND", fromStep("", pathIssueProject), setting(map[string]any{"on": "dispatch://$/spec"})),
			issueKeyAnswered("POST /api/v2/issues/{key}/lenses", "triggered_by", http.StatusNotFound, "NOT_FOUND", fromStep("", pathIssueProject), setting(map[string]any{"triggered_by": "dispatch://$"})),
		}
	},
})
