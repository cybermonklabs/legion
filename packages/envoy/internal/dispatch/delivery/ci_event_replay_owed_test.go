package delivery

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
)

// A CI message a build parked, because it had no handler of its kind, marks owed the check states
// of the issue that holds an open pull request at its head once a later build replays it
// (cievents.Replayer.Batch marks the heads it changed through cievents.MarkOwed, as the intake's
// commit does): parking marks nothing, and the replay of a check_run at the head marks the issue
// once, so the settler reads the head again.
//
// Mutant: Replayer.Batch does not call cievents.MarkOwed (the replay marks nothing; fails).
func TestAReplayedCIMessageMarksTheIssueAtItsHeadOwed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	head := strings.Repeat("ef", 20)
	issue := seedHeadIssue(t, ctx, pool, 43)
	readAt := time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "octo-org/octo-repo", Number: 43, HeadSHA: head, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(deliverydata.AttributionSourceBranch), AttributionComplete: true, Title: "the work",
		URL: "https://github.com/octo-org/octo-repo/pull/43", EventAt: &readAt, CheckedAt: &readAt,
	}); err != nil {
		t.Fatalf("store octo-org/octo-repo#43 at %s: %v", head, err)
	}
	if _, err := pool.Exec(ctx, `delete from check_states_owed`); err != nil {
		t.Fatalf("clear the marks: %v", err)
	}
	marks := func() int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&count); err != nil {
			t.Fatalf("count the marks of %s: %v", issue, err)
		}
		return count
	}

	body := checkRunBodyAt(953, head, "failure")
	envelope := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: contracts.GithubCheckRun, Delivery: "delivery-replayed-owed"},
		[]byte(body))
	envelope.Topic = contracts.GithubCICopySubject("octo-org", "octo-repo", contracts.GithubCheckRun, "completed")
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("encode the envelope: %v", err)
	}
	raw := cievents.Raw{Subject: envelope.Topic, Data: data, StreamEpoch: 1766000000000001, StreamSeq: 1, PublishedAt: readAt}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	results, err := cievents.ApplyBatch(ctx, tx, cievents.NewRegistry(), []cievents.Raw{raw})
	if err != nil || len(results) != 1 || results[0].Parked == "" {
		_ = tx.Rollback(ctx)
		t.Fatalf("park the check_run with no handler: %+v, %v; want it parked", results, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := marks(); got != 0 {
		t.Fatalf("parking the check_run marked %s %d times, want none: nothing was applied", issue, got)
	}

	outcome, err := cievents.NewReplayer(cievents.Default(), nil).Batch(ctx, pool, time.Now())
	if err != nil || outcome.Rows != 1 {
		t.Fatalf("replay the parked check_run: %+v, %v; want one row replayed", outcome, err)
	}
	if got := marks(); got != 1 {
		t.Errorf("the replay of run 953 at %s marked %s %d times, want once", head, issue, got)
	}
}
