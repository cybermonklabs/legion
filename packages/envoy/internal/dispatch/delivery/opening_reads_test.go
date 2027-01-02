package delivery

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestAnOpenedPullRequestOwesOneReadOfItsCI(t *testing.T) {
	t.Parallel()
	const first, second = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	pool, ctx := deliveryTestPool(t)
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), nil, NewAttributor())
	for _, step := range []struct {
		action, state, head, at string
		owes                    bool
	}{
		{"opened", "open", first, "2026-02-01T00:00:00Z", true},
		{"edited", "open", first, "2026-02-02T00:00:00Z", true},
		{"synchronize", "open", second, "2026-02-03T00:00:00Z", false},
		{"closed", "closed", second, "2026-02-04T00:00:00Z", false},
		{"reopened", "open", second, "2026-02-05T00:00:00Z", true},
	} {
		if _, err := intake.recordPullRequestHead(ctx, map[string]string{
			"kind": "pr", "action": step.action, "state": step.state, "merged": "false", "repo": "acme/widgets", "number": "7",
			"title": "the work", "body": "", "head_ref": "topic", "head_repo": "acme/widgets", "head_sha": step.head, "before": first,
			"base_ref": "main", "url": "https://github.com/acme/widgets/pull/7", "updated_at": step.at,
			"pull_repository_id": "11", "pull_request_id": "70",
		}, 7); err != nil {
			t.Fatalf("record the %s event: %v", step.action, err)
		}
		var state, head string
		var marked, owes bool
		if err := pool.QueryRow(ctx, `select state, head_sha, ci_read_whole_sha is not null, coalesce(ci_read_whole_sha = head_sha and ci_read_sha is distinct from head_sha, false)
			from pull_request_heads where repo = 'acme/widgets' and number = 7`).Scan(&state, &head, &marked, &owes); err != nil {
			t.Fatal(err)
		}
		if state != step.state || head != step.head || marked != step.owes || owes != step.owes {
			t.Fatalf("after %s the row is %s at %s, marked %t and owes a read %t, want %s at %s and %t for both", step.action, state, head, marked, owes, step.state, step.head, step.owes)
		}
	}
}
