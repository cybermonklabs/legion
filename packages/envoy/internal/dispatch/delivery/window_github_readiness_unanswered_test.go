package delivery

import (
	"testing"
	"time"
)

// A read that GitHub did not answer for a pull request counts nothing where the stored read of that
// pull request began at or after it: the newer read answered it. A read that began after the stored
// one counts its attempt.
//
// Fails where recordReadinessUnanswered counts every pull request a read left unanswered: an older
// read's omission then holds a pull request that a newer read answered for 30 s.
func TestAnUnansweredReadCountsNothingWhereANewerReadAnswered(t *testing.T) {
	t.Parallel()
	rig := startLandingCensusRig(t, false, 7)
	ctx := t.Context()
	var readAt time.Time
	if err := rig.r.pool.QueryRow(ctx, `select (github_readiness->>'read_at')::timestamptz from pull_request_window_facts
		where repo = 'acme/widgets' and number = 7`).Scan(&readAt); err != nil {
		t.Fatal(err)
	}
	unanswered := func() int {
		t.Helper()
		var n int
		if err := rig.r.pool.QueryRow(ctx, `select coalesce((github_readiness_fence->>'unanswered')::int, 0) from pull_request_window_facts
			where repo = 'acme/widgets' and number = 7`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, started := range []time.Time{readAt.Add(-time.Second), readAt} {
		if err := rig.r.recordReadinessUnanswered(ctx, "acme/widgets", []int{7}, started); err != nil {
			t.Fatal(err)
		}
		if got := unanswered(); got != 0 {
			t.Fatalf("a read begun at %s, not after the stored read of %s, counted %d unanswered reads of #7; want 0",
				started.Format(time.RFC3339Nano), readAt.Format(time.RFC3339Nano), got)
		}
	}
	if err := rig.r.recordReadinessUnanswered(ctx, "acme/widgets", []int{7}, readAt.Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if got := unanswered(); got != 1 {
		t.Fatalf("control: a read begun after the stored read counted %d unanswered reads of #7; want 1", got)
	}
}
