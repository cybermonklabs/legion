package githubfake

import (
	"crypto/sha256"
	"encoding/binary"
	"net/http"
	"time"
)

func (c *call) workflowRuns() answer {
	q := c.request.URL.Query()
	head, branch := q.Get("head_sha"), q.Get("branch")
	status := q.Get("status")
	if head == "" || branch == "" || (status != "" && status != "in_progress") {
		return emptyListOf("workflow_runs")(c)
	}
	event := q.Get("event")
	if event == "" {
		event = "merge_group"
	}
	sum := sha256.Sum256([]byte(c.repository() + "/" + c.params["workflow"] + "@" + head))
	id := int64(binary.BigEndian.Uint32(sum[:4]))
	return jsonAnswer(http.StatusOK, map[string]any{"total_count": 1, "workflow_runs": []any{map[string]any{
		"id": id, "head_branch": branch, "head_sha": head, "status": "in_progress", "event": event,
		"created_at": time.Now().UTC().Add(-time.Minute).Truncate(time.Second), "display_title": "Merge group " + head[:min(7, len(head))],
		"path": ".github/workflows/" + c.params["workflow"], "actor": map[string]string{"login": "github-actions[bot]"},
	}}})
}
