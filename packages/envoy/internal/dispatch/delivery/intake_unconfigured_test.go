package delivery

import (
	"context"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func openedForKey(number int, key, sha string) map[string]string {
	return map[string]string{
		"kind": "pr", "action": "opened", "merged": "false", "repo": deliveryRepo,
		"number": fmt.Sprint(number), "title": "feat: a widget",
		"body": "Dispatch: " + key, "author": "legion-implementer[bot]",
		"url":      fmt.Sprintf("https://github.com/%s/pull/%d", deliveryRepo, number),
		"head_ref": "legion/" + key, "head_repo": deliveryRepo, "head_sha": sha, "base_ref": "main",
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	}
}

func headRows(t *testing.T, ctx context.Context, pool *store.Pool, number int) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from pull_request_heads where repo = $1 and number = $2`,
		deliveryRepo, number).Scan(&rows); err != nil {
		t.Fatalf("count the head rows of %s#%d: %v", deliveryRepo, number, err)
	}
	return rows
}

func TestAnIntakeRecordsAPullRequestsHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 58)
	fake := newFakeGitHub(t)
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), NewAttributor())
	startIntake(t, intake)
	awaitPushBound(t, natsClient, "", "the intake did not bind its durable")

	const number = 5801
	sha := "5801580158015801580158015801580158015801"
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", number, openedForKey(number, key, sha))
	waitFor(t, func() bool { return headRows(t, ctx, pool, number) == 1 }, func() string {
		return fmt.Sprintf("%s#%d has %d head rows after its opened envelope, want 1\n%s",
			deliveryRepo, number, headRows(t, ctx, pool, number), intakeStateReport(t, natsClient))
	})
	head := readHead(t, ctx, pool, deliveryRepo, number)
	if head.IssueKey == nil || *head.IssueKey != key || head.State != "open" || head.HeadSHA != sha {
		t.Fatalf("the head row of %s#%d = %+v, want open at %s and attributed to %s", deliveryRepo, number, head, sha, key)
	}
	newest, found, err := NewestPullRequestHead(ctx, pool, key, HeadAnswers{})
	if err != nil || !found || newest.Number != number || newest.HeadSHA != sha {
		t.Fatalf("NewestPullRequestHead(%s) = %+v, found %t, %v; want %s#%d at %s", key, newest, found, err, deliveryRepo, number, sha)
	}

	const merged = 5802
	mergedEnvelope := openedForKey(merged, key, "5802580258025802580258025802580258025802")
	mergedEnvelope["action"], mergedEnvelope["merged"], mergedEnvelope["author"] = "closed", "true", "octocat"
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", merged, mergedEnvelope)
	awaitAcknowledged(t, natsClient)
	if rows := headRows(t, ctx, pool, merged); rows != 1 {
		t.Fatalf("%s#%d, merged, has %d head rows, want 1", deliveryRepo, merged, rows)
	}
	if mints := fake.tokenMints.Load(); mints != 0 {
		t.Fatalf("minted %d installation tokens, want none: the branch attributes the pull requests", mints)
	}
}

func TestAFirstBindStartsAtTheStreamsNextMessageAndATakeOverKeepsThatStart(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 59)
	fake := newFakeGitHub(t)
	publisher := intakeTestClient(t)

	const before, after = 5901, 5902
	stored := publishPullRequestEnvelope(t, publisher, "acme", "widgets", before, openedForKey(before, key, "5901590159015901590159015901590159015901"))

	firstClient := intakeTestClient(t)
	first := newIntake(tuningFor(t), firstClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), NewAttributor())
	firstCtx, stopFirst := context.WithCancel(t.Context())
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		first.Run(firstCtx)
	}()
	t.Cleanup(func() {
		stopFirst()
		<-firstDone
	})
	bound := awaitPushBound(t, publisher, "", "the first bind did not bind the durable")
	if bound.Config.DeliverPolicy != natsgo.DeliverByStartSequencePolicy || bound.Config.OptStartSeq != stored+1 {
		t.Fatalf("the first bind created the durable with deliver policy %v at start %d, want an explicit start at %d, the message after the one the stream held",
			bound.Config.DeliverPolicy, bound.Config.OptStartSeq, stored+1)
	}
	stopFirst()
	<-firstDone

	second := newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), NewAttributor())
	startIntake(t, second)
	awaitPushBound(t, publisher, bound.Config.DeliverSubject, "the take-over did not bind the durable afresh")
	publishPullRequestEnvelope(t, publisher, "acme", "widgets", after, openedForKey(after, key, "5902590259025902590259025902590259025902"))
	awaitAcknowledged(t, publisher)
	if rows := headRows(t, ctx, pool, after); rows != 1 {
		t.Fatalf("%s#%d, opened after the take-over, has %d head rows, want 1", deliveryRepo, after, rows)
	}
	if rows := headRows(t, ctx, pool, before); rows != 0 {
		t.Fatalf("%s#%d, opened before the first bind, has %d head rows, want 0: the take-over replayed the stream from before the durable's start", deliveryRepo, before, rows)
	}
}
