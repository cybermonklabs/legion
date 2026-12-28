package delivery

import (
	"encoding/json"
	"fmt"
	"testing"
)

// dequeuedEvent is a pull_request.dequeued event as the events table stores it: the issue it is
// appended to and its payload, read as a reader outside this package reads it.
type dequeuedEvent struct {
	issue   string
	payload struct {
		Repository string `json:"repository"`
		Number     int    `json:"number"`
		Head       string `json:"head"`
		Reason     string `json:"reason"`
	}
}

func dequeuedEvents(t *testing.T, s stateIntake) []dequeuedEvent {
	t.Helper()
	rows, err := s.pool.Query(s.ctx, `select issue_key, payload from events where type = 'pull_request.dequeued' order by id`)
	if err != nil {
		t.Fatalf("read the dequeued events: %v", err)
	}
	defer rows.Close()
	var found []dequeuedEvent
	for rows.Next() {
		var event dequeuedEvent
		var payload []byte
		if err := rows.Scan(&event.issue, &payload); err != nil {
			t.Fatalf("read a dequeued event: %v", err)
		}
		if err := json.Unmarshal(payload, &event.payload); err != nil {
			t.Fatalf("decode the dequeued event %s: %v", payload, err)
		}
		found = append(found, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the dequeued events: %v", err)
	}
	return found
}

func dequeueOf(issue string, number int, state, reason, updatedAt string) map[string]any {
	body := pullRequestStateEvent(issue, "dequeued", state, number, updatedAt)
	body["reason"] = reason
	return body
}

func (s stateIntake) deliverAs(delivery string, number int, body map[string]any) {
	s.t.Helper()
	payload := envelopePayload(s.t, body)
	if _, err := s.inner.recordPullRequestHead(withDeliveryID(s.ctx, delivery), payload, number); err != nil {
		s.t.Fatalf("record the %s envelope of #%d as delivery %s: %v", payload["action"], number, delivery, err)
	}
}

// A merge-queue removal of a pull request attributed to an issue appends one
// pull_request.dequeued event on that issue's stream: GitHub's dequeued envelope alone decides it,
// with no read of GitHub, and the head write's claim on its delivery keeps a redelivery of the same
// GitHub delivery from appending a second. A removal by the pull request's merge (reason MERGE), a
// removal of a merged or closed pull request, and a removal of a pull request credited to no issue
// append none.
func TestAMergeQueueRemovalAppendsOneDequeuedEventOnTheIssueOfItsPullRequest(t *testing.T) {
	t.Parallel()
	s := newStateIntake(t)
	const number = 6600
	issue := seedHeadIssue(t, s.ctx, s.pool, number)
	head := fmt.Sprintf("%040x", number)
	s.deliver(number, pullRequestStateEvent(issue, "opened", "open", number, "2026-12-27T21:00:00Z"))
	if found := dequeuedEvents(t, s); len(found) != 0 {
		t.Fatalf("an opened pull request appended %+v, want no dequeued event", found)
	}

	removal := dequeueOf(issue, number, "open", "CI_FAILURE", "2026-12-27T21:10:00Z")
	s.deliverAs("dequeue-ci-failure", number, removal)
	found := dequeuedEvents(t, s)
	if len(found) != 1 || found[0].issue != issue || found[0].payload.Repository != "acme/widgets" ||
		found[0].payload.Number != number || found[0].payload.Head != head || found[0].payload.Reason != "CI_FAILURE" {
		t.Fatalf("the removal of #%d appended %+v, want one event on %s naming acme/widgets#%d at %s for CI_FAILURE",
			number, found, issue, number, head)
	}
	s.deliverAs("dequeue-ci-failure", number, removal)
	if found := dequeuedEvents(t, s); len(found) != 1 {
		t.Fatalf("a redelivery of the same GitHub delivery left %d dequeued events, want 1", len(found))
	}

	s.deliverAs("dequeue-manual", number, dequeueOf(issue, number, "open", "MANUAL", "2026-12-27T21:20:00Z"))
	if found := dequeuedEvents(t, s); len(found) != 2 || found[1].payload.Reason != "MANUAL" {
		t.Fatalf("a second removal in another delivery left %+v, want a second event for MANUAL", found)
	}

	s.deliverAs("dequeue-merge", number, dequeueOf(issue, number, "open", "MERGE", "2026-12-27T21:30:00Z"))
	if found := dequeuedEvents(t, s); len(found) != 2 {
		t.Fatalf("a removal by the merge left %d dequeued events, want still 2", len(found))
	}

	const merged = number + 1
	mergedIssue := seedHeadIssue(t, s.ctx, s.pool, merged)
	s.deliver(merged, pullRequestStateEvent(mergedIssue, "opened", "open", merged, "2026-12-27T21:00:00Z"))
	s.deliverAs("dequeue-merged", merged, dequeueOf(mergedIssue, merged, "merged", "", "2026-12-27T21:10:00Z"))

	const closed = number + 2
	closedIssue := seedHeadIssue(t, s.ctx, s.pool, closed)
	s.deliver(closed, pullRequestStateEvent(closedIssue, "opened", "open", closed, "2026-12-27T21:00:00Z"))
	s.deliverAs("dequeue-closed", closed, dequeueOf(closedIssue, closed, "closed", "MANUAL", "2026-12-27T21:10:00Z"))

	const stranger = number + 3
	s.deliver(stranger, pullRequestStateEvent("NOBODY-1", "opened", "open", stranger, "2026-12-27T21:00:00Z"))
	s.deliverAs("dequeue-stranger", stranger, dequeueOf("NOBODY-1", stranger, "open", "CI_FAILURE", "2026-12-27T21:10:00Z"))
	if stored := readHead(t, s.ctx, s.pool, "acme/widgets", stranger); stored.IssueKey != nil {
		t.Fatalf("the control #%d is credited to %s, want no issue", stranger, *stored.IssueKey)
	}

	if found := dequeuedEvents(t, s); len(found) != 2 {
		t.Fatalf("the removals of a merged, a closed and an unattributed pull request left %+v, want only #%d's two events",
			found, number)
	}
}
