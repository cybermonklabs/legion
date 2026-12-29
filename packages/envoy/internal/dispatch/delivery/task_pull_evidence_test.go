package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestTaskPullAttributionUsesEitherCapturedCommitSource(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedGadgetsIssue(t, ctx, pool, 1)
	for _, tc := range []struct {
		name     string
		messages []string
		keys     *commitKeys
		want     bool
	}{
		{name: "raw messages", messages: []string{"Fix the work\n\nDispatch: " + issue}, want: true},
		{name: "cached keys", keys: &commitKeys{trailerKeys: []string{issue}}, want: true},
		{name: "unread commits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := withTestFactIDs(attributionFacts{
				Repo: "acme/gadgets", URL: "https://github.com/acme/gadgets/pull/61", HeadRef: "topic",
				Title: "A pull request", Body: "Follow the work in " + issue + ".",
				CommitMessages: tc.messages, commits: tc.keys,
				pull: PullRequestKey{Repo: "acme/gadgets", Number: 61},
			})
			head := PullRequestHead{attributionCheck: &headAttributionCheck{
				attributor: &Attributor{}, facts: facts, headRepo: facts.Repo,
			}}
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			stands, err := TaskPullAttributedTo(ctx, tx, head, issue)
			if err != nil || stands != tc.want {
				t.Fatalf("the captured attribution stands = %t, err = %v, want %t", stands, err, tc.want)
			}
		})
	}
}

func TestTaskPullAttributionPreservesACheckedHeadsReadInputs(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 61)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	head := withReadInputs(attributedHeadRow(61, nil, sourceNone))
	head.EventAt, head.CheckedAt = &now, &now
	head.BaseSHA = "6161616161616161616161616161616161616161"
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatalf("store the checked head: %v", err)
	}
	if heads, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch); err != nil || len(heads) != 0 {
		t.Fatalf("before task binding, stale heads = %+v, err = %v, want none", heads, err)
	}

	broker := events.NewBroker()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockDeliveryEvidence(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := LockPullRequestHead(ctx, tx, head.Repo, head.Number); err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
		values ($1, $2, $3, 'produce')`, head.Repo, head.Number, issue); err != nil {
		t.Fatalf("bind the pull request to its task: %v", err)
	}
	if err := RecordTaskPullAttribution(ctx, tx, broker, head.Repo, head.Number, issue); err != nil {
		t.Fatalf("record the task binding's attribution: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var credited, digest *string
	var source string
	var complete bool
	var checkedAt *time.Time
	if err := pool.QueryRow(ctx, `
		select issue_key, attribution_source, attribution_complete, checked_at, read_inputs_digest
		from pull_request_heads where repo = $1 and number = $2`,
		head.Repo, head.Number).Scan(&credited, &source, &complete, &checkedAt, &digest); err != nil {
		t.Fatal(err)
	}
	if creditedTo(credited) != issue || source != "task_binding" || !complete {
		t.Errorf("task binding left issue %q, source %q, complete %t, want %s, task_binding, complete",
			creditedTo(credited), source, complete, issue)
	}
	if checkedAt == nil || !checkedAt.Equal(now) {
		t.Errorf("task binding left checked_at = %v, want %v", checkedAt, now)
	}
	if digest == nil || *digest != *head.readInputs {
		t.Errorf("task binding left read_inputs_digest = %v, want %q", digest, *head.readInputs)
	}
	if heads, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch); err != nil || len(heads) != 0 {
		t.Errorf("after task binding, stale heads = %+v, err = %v, want none", heads, err)
	}
	moves := attributionEvents(t, ctx, pool, issue)
	if len(moves) != 1 {
		t.Fatalf("task binding recorded %d attribution events, want 1", len(moves))
	}
	move := moves[0].Payload
	if move.Repo != head.Repo || move.Number != head.Number || move.From != nil ||
		creditedTo(move.To) != issue || move.Source != "task_binding" {
		t.Errorf("task binding recorded attribution %+v, want the pull request to move from nobody to %s by task_binding", move, issue)
	}
}
