package asof_test

import (
	"encoding/json"
	"slices"
	"testing"
)

// TestAnEventsNeedsKeyLeavesTheIssueLinksShadowToBlockedBy holds that the needs member an issue
// event carries beside blocked_by, with the same list, does no harm to the issue_links shadow:
// at each cut it answers the list blocked_by names, for an event with blocked_by alone as for one
// with both keys.
func TestAnEventsNeedsKeyLeavesTheIssueLinksShadowToBlockedBy(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	made := when(t, "2026-12-01T00:00:00Z")
	w.project("NEEDS", "alice", made)
	issue := newIssue("NEEDS-1", "NEEDS", 1, "A waiting issue", made)
	w.insertIssue(issue)
	// A write refuses a blocker that is no issue, and the issue_links shadow reads each target's
	// row as the table's policy does, so the blockers the events name exist.
	for number, key := range []string{"NEEDS-2", "NEEDS-3"} {
		w.insertIssue(newIssue(key, "NEEDS", number+2, "A blocker", made))
	}
	for _, row := range []struct {
		at, kind string
		fields   map[string]any
		want     []string
	}{
		{"2026-12-01T00:01:00Z", "issue.created", map[string]any{"blocked_by": []string{"NEEDS-2"}}, []string{"NEEDS-2"}},
		{"2026-12-01T00:02:00Z", "issue.updated", map[string]any{"needs": []string{"NEEDS-3"}, "blocked_by": []string{"NEEDS-3"}}, []string{"NEEDS-3"}},
		{"2026-12-01T00:03:00Z", "issue.updated", map[string]any{"needs": []string{}, "blocked_by": []string{}}, []string{}},
	} {
		var payload map[string]any
		if err := json.Unmarshal(w.encode(issue), &payload); err != nil {
			t.Fatal(err)
		}
		delete(payload, "needs")
		delete(payload, "blocked_by")
		for field, value := range row.fields {
			payload[field] = value
		}
		w.event(issueOwned(issue.Key), row.kind, alice, payload, when(t, row.at))
		var got []string
		if err := w.database.Pool.QueryRow(atCut(t, row.at), `select coalesce(array_agg(target_key order by target_key), '{}')
			from issue_links where issue_key = $1 and kind = 'blocked_by'`, issue.Key).Scan(&got); err != nil || !slices.Equal(got, row.want) {
			t.Fatalf("dependencies at %s = %v, want %v, err=%v", row.at, got, row.want, err)
		}
	}
}
