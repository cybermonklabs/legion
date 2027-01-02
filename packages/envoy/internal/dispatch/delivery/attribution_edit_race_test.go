package delivery

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestARateLimitedEditAfterTheMergeLeavesTheHeadRowUnread(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	const number = 507
	pull := firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + issues.bystander, branch: "topic",
		commits: []string{"Do the work\n\nDispatch: " + issues.own}, merged: true,
	}
	fake := newFakeGitHub(t)
	limited := false
	serveFirstSourcePullWith(t, fake, number, &pull, func(w http.ResponseWriter) bool {
		if !limited {
			return false
		}
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		return true
	})

	now := time.Now()
	if err := NewAttributor().RefreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, nil, "acme/gadgets", number, now); err != nil {
		t.Fatalf("read #%d: %v", number, err)
	}

	pull.body, pull.updated, limited = "The work, described.", "2026-11-28T13:30:00Z", true
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), NewAttributor())
	if err := intake.handlePullRequestEnvelope(ctx, firstSourceEnvelope(t, number, "edited", pull)); err != nil {
		t.Fatalf("handle the rate-limited edited envelope of #%d: %v", number, err)
	}
	if stored := readHead(t, ctx, pool, "acme/gadgets", number); creditedTo(stored.IssueKey) != issues.bystander || stored.CheckedAt != nil {
		t.Fatalf("the rate-limited envelope left #%d credited to %q and read at %v, want %s kept and the row unread: its write saw less than the read before it",
			number, creditedTo(stored.IssueKey), stored.CheckedAt, issues.bystander)
	}

	limited = false
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	if err := reconcile.reconcilePullRequestHeads(ctx, now); err != nil {
		t.Fatalf("re-read the pull request heads: %v", err)
	}
	if head := creditedTo(readHead(t, ctx, pool, "acme/gadgets", number).IssueKey); head != issues.own {
		t.Fatalf("after the edit and a pass #%d's head row is credited to %q, want %s, the issue the commit messages' trailer names",
			number, head, issues.own)
	}
}
