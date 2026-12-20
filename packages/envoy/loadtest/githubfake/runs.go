package githubfake

import (
	"crypto/sha256"
	"encoding/binary"
	"net/http"
	"time"
)

// workflowRuns is GET /repos/{owner}/{repo}/actions/workflows/{workflow}/runs. A listing of one
// head on one branch (head_sha and branch, as the merge-group cancel lists a group's runs) answers
// the one unfinished run of that workflow at that head, created a minute before the read, of the
// event the listing names (merge_group where it names none); a listing filtered to another status
// than in_progress, and any other listing, answers none: the fake holds no run of its own, so the
// cancel finds the group's run, decides on it and sends its force-cancel, which the fake counts.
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
