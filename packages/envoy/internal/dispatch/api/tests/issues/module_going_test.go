//go:build testhooks

package issues_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = issueKeyBodyRowsByModule.Add("issueKeyBodyRowsByModule", map[string][]issueKeyRow{
	"going": {
		issueKeyWriting(issueKeyAnswered("POST /api/v2/going-runs", "context.issue", http.StatusCreated, "", fromStep("", noProject), setting(map[string]any{"context.issue": "$"})),
			"going_runs", "going_run_grants", "graph_nodes", "graph_tuples", "backlink_pending", "person_nodes"),
		issueKeyWriting(issueKeyAnswered("POST /api/v2/going-requests", "context.issue", http.StatusCreated, "", fromStep("", noProject), setting(map[string]any{"context.issue": "$"})),
			"going_requests", "going_events", "graph_nodes", "graph_tuples", "backlink_pending", "person_nodes", "text_trees"),
	},
	"assistantruns": {
		issueKeyWriting(issueKeyAnswered("POST /api/v2/assistant-runs", "context.issue", http.StatusCreated, "", fromStep("a run", noProject), setting(map[string]any{"context.issue": "$"})),
			"going_runs", "going_run_grants", "graph_nodes", "graph_tuples", "backlink_pending", "person_nodes"),
	},
})

func issueKeyWriting(row issueKeyRow, tables ...string) issueKeyRow {
	row.writes = tables
	return row
}

var _ = apitest.AddRows(storedTextReads, "storedTextReads", map[string]storedTextRead{
	"GET /api/v2/assistant-runs/{id}": {target: "/api/v2/assistant-runs/$goingRun",
		why: "a read whose stream can store the end of a question stands in the registry of the GETs that write"},
})
