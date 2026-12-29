//go:build testhooks

package issues_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(issueKeyBodyRowsByModule, "issueKeyBodyRowsByModule", map[string]func() []issueKeyRow{
	"going": func() []issueKeyRow {
		writing := func(row issueKeyRow, tables ...string) issueKeyRow {
			row.writes = tables
			return row
		}
		return []issueKeyRow{
			writing(issueKeyAnswered("POST /api/v2/going-runs", "context.issue", http.StatusCreated, "", fromStep("", noProject), setting(map[string]any{"context.issue": "$"})),
				"going_runs", "going_run_grants", "graph_nodes", "graph_tuples", "backlink_pending"),
			writing(issueKeyAnswered("POST /api/v2/going-requests", "context.issue", http.StatusCreated, "", fromStep("", noProject), setting(map[string]any{"context.issue": "$"})),
				"going_requests", "going_events", "graph_nodes", "graph_tuples", "backlink_pending", "text_trees"),
		}
	},
})
