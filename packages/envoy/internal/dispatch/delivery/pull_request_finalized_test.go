package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestOnlyADequeueThatIsNoMergeLeavesTheQueue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		action, reason string
		left           bool
	}{
		{"dequeued", "CI_FAILURE", true},
		{"dequeued", "MANUAL", true},
		{"dequeued", "", true},
		{"dequeued", "MERGE", false},
		{"dequeued", "ALREADY_MERGED", false},
		{"enqueued", "", false},
		{"closed", "", false},
	} {
		if got := leftTheQueue(map[string]string{"action": row.action, "reason": row.reason}); got != row.left {
			t.Errorf("a %s with reason %q left the queue %v, want %v", row.action, row.reason, got, row.left)
		}
	}
}

func TestAPullRequestThatLeavesTheQueuePublishesItsFinalizationOncePerExit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 71)
	if _, err := pool.Exec(ctx, `insert into issue_engine_state (issue_key, mode) values ($1, 'a2')`, issue); err != nil {
		t.Fatal(err)
	}
	broker := events.NewBroker()
	head := PullRequestHead{
		Repo: "acme/widgets", Number: 71, HeadSHA: "7171717171717171717171717171717171717171", HeadRef: "topic",
		BaseRef: "main", State: "open", IssueKey: &issue, AttributionSource: "link", AttributionComplete: true,
		URL: "https://github.com/acme/widgets/pull/71",
	}
	if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatal(err)
	}
	count := func(outcome string) (events, obligations int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select
				(select count(*) from events where issue_key = $1 and type = $2 and payload->>'outcome' = $3),
				(select count(*) from work_obligations where issue_key = $1 and kind = 'pull_request_finalized')`,
			issue, engineevent.EventPullRequestFinalized, outcome).Scan(&events, &obligations); err != nil {
			t.Fatal(err)
		}
		return events, obligations
	}
	if published, owed := count(finalizedLeftQueue); published != 0 || owed != 0 {
		t.Fatalf("an open pull request in no queue published %d left_queue events and %d obligations, want 0", published, owed)
	}
	exit := head
	exit.leftQueue = true
	first := withReceivedAt(ctx, time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC))
	for range 2 {
		if err := UpsertPullRequestHead(first, pool, broker, exit); err != nil {
			t.Fatal(err)
		}
	}
	if published, owed := count(finalizedLeftQueue); published != 1 || owed != 1 {
		t.Fatalf("one exit from the queue, written twice, published %d left_queue events and %d obligations, want 1 and 1", published, owed)
	}
	if err := UpsertPullRequestHead(withReceivedAt(ctx, time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)), pool, broker, exit); err != nil {
		t.Fatal(err)
	}
	if published, owed := count(finalizedLeftQueue); published != 2 || owed != 2 {
		t.Fatalf("a second exit of the same head published %d left_queue events and %d obligations in all, want 2 and 2", published, owed)
	}
}

func TestADequeueEnvelopeThroughIntakePublishesLeftQueueOnlyWhenItIsNoMerge(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for index, row := range []struct {
		reason    string
		published int
	}{{"CI_FAILURE", 1}, {"MERGE", 0}} {
		number := 91 + index
		issue := seedGadgetsIssue(t, ctx, pool, number)
		if _, err := pool.Exec(ctx, `insert into issue_engine_state (issue_key, mode) values ($1, 'a2')`, issue); err != nil {
			t.Fatal(err)
		}
		pull := firstSourcePull{title: issue + " the work", branch: "legion/" + issue, commits: []string{"Do the work"}}
		fake := newFakeGitHub(t)
		serveFirstSourcePull(t, fake, number, &pull)
		intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
		settings := DeliverySettings{DeployRepo: "acme/widgets", PopulationAuthors: []string{"octocat"}}
		if _, err := intake.handlePullRequestEnvelope(ctx, &settings, firstSourceEnvelope(t, number, "opened", pull)); err != nil {
			t.Fatalf("handle the opened envelope of #%d: %v", number, err)
		}
		if opened := readHead(t, ctx, pool, gadgetsRepo, number); creditedTo(opened.IssueKey) != issue {
			t.Fatalf("the opened envelope credited #%d to %q, want %s", number, creditedTo(opened.IssueKey), issue)
		}
		pull.updated = "2026-11-28T13:05:00Z"
		dequeued := envelopePayload(t, map[string]any{
			"action": "dequeued", "reason": row.reason, "repository": map[string]any{"full_name": gadgetsRepo},
			"pull_request": firstSourcePullJSON(number, pull),
		})
		if dequeued["action"] != "dequeued" || dequeued["reason"] != row.reason {
			t.Fatalf("the envelope reads action %q and reason %q, want dequeued and %s", dequeued["action"], dequeued["reason"], row.reason)
		}
		if _, err := intake.handlePullRequestEnvelope(ctx, &settings, dequeued); err != nil {
			t.Fatalf("handle the dequeued envelope of #%d: %v", number, err)
		}
		var published int
		if err := pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type = $2 and payload->>'outcome' = $3`,
			issue, engineevent.EventPullRequestFinalized, finalizedLeftQueue).Scan(&published); err != nil {
			t.Fatal(err)
		}
		if published != row.published {
			t.Errorf("a dequeue of #%d with reason %s published %d left_queue finalizations, want %d", number, row.reason, published, row.published)
		}
	}
}
