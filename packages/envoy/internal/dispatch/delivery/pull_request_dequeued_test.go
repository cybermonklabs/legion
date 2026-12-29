package delivery

import (
	"encoding/json"
	"testing"
)

func TestDispatchRecordsOnlyTheAuthorizedCurrentPullDequeue(t *testing.T) {
	t.Parallel()
	s := newStateIntake(t)
	const number = 6600
	const head = "00000000000000000000000000000000000019c8"
	issue := seedHeadIssue(t, s.ctx, s.pool, number)
	opened := pullRequestStateEvent(issue, "opened", "open", number, "2026-12-27T21:00:00Z")
	s.deliver(number, opened)
	var boundIssue string
	if err := s.pool.QueryRow(s.ctx, `select issue_key from pull_request_heads where repo = 'acme/widgets' and number = $1`, number).Scan(&boundIssue); err != nil || boundIssue != issue {
		t.Fatalf("opened head issue = %q, %v, want %s", boundIssue, err, issue)
	}
	if _, err := s.pool.Exec(s.ctx, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
		values ('acme/widgets', $1, $2, 'default/merge')`, number, issue); err != nil {
		t.Fatal(err)
	}

	readEvents := func(want int) {
		t.Helper()
		var found int
		if err := s.pool.QueryRow(s.ctx, `select count(*) from events where type = 'pull_request.dequeued'`).Scan(&found); err != nil || found != want {
			t.Fatalf("Dispatch stored %d dequeue events, %v, want %d", found, err, want)
		}
	}
	deliver := func(id, reason, observedAt string, alter func(map[string]string)) {
		t.Helper()
		body := pullRequestStateEvent(issue, "dequeued", "open", number, observedAt)
		payload := envelopePayload(t, body)
		payload["reason"] = reason
		if alter != nil {
			alter(payload)
		}
		if _, err := s.inner.recordPullRequestHead(withDeliveryID(s.ctx, id), payload, number); err != nil {
			t.Fatalf("record the provider delivery %s: %v", id, err)
		}
		if got := appliedEffects(t, s.ctx, s.pool, id)["pull_request_head"]; got != 1 {
			t.Fatalf("Dispatch recorded %d head-write receipts for %s, want one", got, id)
		}
	}
	readEvents(0)
	deliver("provider-merge", "MERGE", "2026-12-27T21:03:00Z", nil)
	readEvents(0)
	deliver("provider-stale", "CI_FAILURE", "2026-12-27T20:59:00Z", func(payload map[string]string) {
		payload["head_sha"] = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	})
	readEvents(0)
	deliver("provider-other-pull-id", "CI_FAILURE", "2026-12-27T21:02:00Z", func(payload map[string]string) {
		payload["pull_request_id"] = "10101"
	})
	readEvents(0)
	unreceipted := envelopePayload(t, pullRequestStateEvent(issue, "dequeued", "open", number, "2026-12-27T21:02:00Z"))
	unreceipted["reason"] = "CI_FAILURE"
	s.deliverPayload(number, unreceipted)
	readEvents(0)
	incomplete := func(payload map[string]string) {
		payload["body_truncated"] = "true"
		delete(payload, "body_inputs")
	}
	seedProjectRepositoryID(t, s.ctx, s.pool, deliveryProject, "acme/widgets", 9301)
	deliver("provider-no-authority", "CI_FAILURE", "2026-12-27T21:04:00Z", incomplete)
	readEvents(0)
	seedProjectRepositoryID(t, s.ctx, s.pool, deliveryProject, "acme/widgets", 31)
	deliver("provider-current", "CI_FAILURE", "2026-12-27T21:05:00Z", incomplete)
	readEvents(1)
	var owner, actorKind, actorID string
	var raw []byte
	if err := s.pool.QueryRow(s.ctx, `select issue_key, actor->>'kind', actor->>'id', payload from events
		where type = 'pull_request.dequeued'`).Scan(&owner, &actorKind, &actorID, &raw); err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Repository string `json:"repository"`
		Number     int    `json:"number"`
		Head       string `json:"head"`
		Reason     string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if owner != issue || actorKind != "system" || actorID != "pull-request-dequeued" || payload.Repository != "acme/widgets" ||
		payload.Number != number || payload.Head != head || payload.Reason != "CI_FAILURE" {
		t.Fatalf("Dispatch wrote dequeue event for %s by %s/%s with %s", owner, actorKind, actorID, raw)
	}
	deliver("provider-current", "CI_FAILURE", "2026-12-27T21:05:00Z", incomplete)
	readEvents(1)
}

func TestDispatchRecordsAnAuthorizedDelayedDequeueAtTheCurrentHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		laterEnqueue bool
		want         int
	}{
		{name: "later metadata", want: 1},
		{name: "later queue transition", laterEnqueue: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStateIntake(t)
			const number = 6601
			const head = "00000000000000000000000000000000000019c9"
			issue := seedHeadIssue(t, s.ctx, s.pool, number)
			s.deliver(number, pullRequestStateEvent(issue, "opened", "open", number, "2026-12-27T21:00:00Z"))
			s.deliver(number, pullRequestStateEvent(issue, "edited", "open", number, "2026-12-27T21:08:00Z"))
			var attributed bool
			var headSHA, owner string
			if err := s.pool.QueryRow(s.ctx, `select attribution_complete, issue_key, head_sha from pull_request_heads
				where repo='acme/widgets' and number=$1`, number).Scan(&attributed, &owner, &headSHA); err != nil ||
				!attributed || owner != issue || headSHA != head {
				t.Fatalf("same-head edit stored complete attribution = %t, owner %q, head %q, error %v", attributed, owner, headSHA, err)
			}
			if tc.laterEnqueue {
				if _, err := s.pool.Exec(s.ctx, `insert into merge_window_events (repo, number, head, kind, source, source_id, event_at, recorded_at)
					values ('acme/widgets', $1, $2, 'added_to_merge_queue', 'github', '', '2026-12-27 21:07Z', now())`, number, head); err != nil {
					t.Fatal(err)
				}
			}
			payload := envelopePayload(t, pullRequestStateEvent(issue, "dequeued", "open", number, "2026-12-27T21:04:00Z"))
			payload["reason"] = "CI_FAILURE"
			for range 2 {
				if _, err := s.inner.recordPullRequestHead(withDeliveryID(s.ctx, "delayed-current-head"), payload, number); err != nil {
					t.Fatal(err)
				}
				if got := appliedEffects(t, s.ctx, s.pool, "delayed-current-head")["pull_request_head"]; got != 1 {
					t.Fatalf("the delayed delivery has %d head-write receipts, want one", got)
				}
				var count int
				if err := s.pool.QueryRow(s.ctx, `select count(*) from events where issue_key=$1
					and type='pull_request.dequeued' and payload->>'head'=$2`, issue, head).Scan(&count); err != nil || count != tc.want {
					t.Fatalf("the delayed delivery at the still-current head recorded %d events, want %d: %v", count, tc.want, err)
				}
				var retained bool
				if err := s.pool.QueryRow(s.ctx, `select event_at = '2026-12-27 21:08Z' from pull_request_heads
					where repo='acme/widgets' and number=$1`, number).Scan(&retained); err != nil || !retained {
					t.Fatalf("the delayed delivery left the later head metadata in place = %t: %v", retained, err)
				}
			}
		})
	}
}
