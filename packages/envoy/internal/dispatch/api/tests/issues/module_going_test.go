//go:build testhooks

package issues_test

import "net/http"

var _ = issueKeyBodyRowsByModule.Add("issueKeyBodyRowsByModule", map[string][]issueKeyRow{
	"going": {
		issueKeyWriting(issueKeyAnswered("POST /api/v2/going-runs", "context.issue", http.StatusCreated, "", fromStep("", noProject), setting(map[string]any{"context.issue": "$"})),
			"going_runs", "going_run_grants", "graph_nodes", "graph_tuples", "backlink_pending", "person_nodes"),
		issueKeyAnswered("POST /api/v2/going-lines", "context.issue", http.StatusOK, "", fromStep("", noProject), setting(map[string]any{"context.issue": "$"})),
		issueKeyWriting(issueKeyAnswered("POST /api/v2/going-requests", "context.issue", http.StatusCreated, "", fromStep("", noProject), setting(map[string]any{"context.issue": "$"})),
			"going_requests", "going_events", "graph_nodes", "graph_tuples", "backlink_pending", "person_nodes", "text_trees"),
		issueKeyWriting(issueKeyAnswered("POST /api/v2/going-runs", "context.issues[]", http.StatusCreated, "", fromStep("", noProject), setting(map[string]any{"context.issues": []any{"$"}})),
			"going_runs", "going_run_grants", "graph_nodes", "graph_tuples", "backlink_pending", "person_nodes"),
		issueKeyAnswered("POST /api/v2/going-lines", "context.issues[]", http.StatusOK, "", fromStep("", noProject), setting(map[string]any{"context.issues": []any{"$"}})),
		issueKeyWriting(issueKeyAnswered("POST /api/v2/going-requests", "context.issues[]", http.StatusCreated, "", fromStep("", noProject), setting(map[string]any{"context.issues": []any{"$"}})),
			"going_requests", "going_events", "graph_nodes", "graph_tuples", "backlink_pending", "person_nodes", "text_trees"),
	},
})

func issueKeyWriting(row issueKeyRow, tables ...string) issueKeyRow {
	row.writes = tables
	return row
}
