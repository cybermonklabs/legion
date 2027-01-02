package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestAnEditAfterTheMergeMovesTheHeadRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	const number = 502
	pull := firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + issues.bystander, branch: "topic",
		commits: []string{"Do the work"}, merged: true,
	}
	fake := newFakeGitHub(t)
	serveFirstSourcePull(t, fake, number, &pull)
	client := fake.newTestClient()

	if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, "acme/gadgets", number, time.Now()); err != nil {
		t.Fatalf("read #%d: %v", number, err)
	}

	pull.body, pull.updated = "Dispatch: "+issues.own, "2026-11-28T13:30:00Z"
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), NewAttributor())
	if err := intake.handlePullRequestEnvelope(ctx, firstSourceEnvelope(t, number, "edited", pull)); err != nil {
		t.Fatalf("handle the edited envelope of #%d: %v", number, err)
	}

	if head := creditedTo(readHead(t, ctx, pool, "acme/gadgets", number).IssueKey); head != issues.own {
		t.Fatalf("after the edit #%d's head row is credited to %q, want %s, the issue the edited trailer names", number, head, issues.own)
	}
}
