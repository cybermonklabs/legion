package delivery

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
)

// ciRetentionNow is the moment the retention tests run the retention at.
var ciRetentionNow = time.Date(2026, time.December, 9, 12, 0, 0, 0, time.UTC)

// The heads of the retention tests: the open and the merged head of an issue's pull requests, a
// head no pull request has whose newest revision is 8 days old and one whose newest revision is 6
// days old, and an enrolled head no revision has reached.
const (
	ciKeptOpenHead     = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	ciKeptMergedHead   = "a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2"
	ciEightDaysOldHead = "a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3"
	ciSixDaysOldHead   = "a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4"
	ciEnrolledHead     = "a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5"
)

// TestAHeadTheResultsReadCanReadIsKeptAtAnyAge: An issue holds an open pull request and a
// merged one, and the newest revision of each head is 30 days old, with check runs and commit
// statuses. The results read can read both heads, the open one as every read selects it and the
// merged one at a read that names its commit (`?at=`), so the retention deletes nothing of either.
func TestAHeadTheResultsReadCanReadIsKeptAtAnyAge(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 91)
	mergedAt := ciRetentionNow.Add(-40 * 24 * time.Hour)
	for _, row := range []PullRequestHead{
		{Repo: "acme/widgets", Number: 91, HeadSHA: ciKeptOpenHead, HeadRef: "legion/" + issue, BaseRef: "main",
			State: "open", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true},
		{Repo: "acme/widgets", Number: 92, HeadSHA: ciKeptMergedHead, HeadRef: "legion/" + issue, BaseRef: "main",
			State: "merged", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
			EventAt: &mergedAt, MergedAt: &mergedAt},
	} {
		if err := UpsertPullRequestHead(ctx, pool, nil, row); err != nil {
			t.Fatalf("store %s#%d: %v", row.Repo, row.Number, err)
		}
	}
	heads := []CIHead{CIHeadOf("acme/widgets", ciKeptOpenHead), CIHeadOf("acme/widgets", ciKeptMergedHead)}
	for _, head := range heads {
		writeCIHeadRevision(t, ctx, pool, head, ciRetentionNow.Add(-30*24*time.Hour))
	}

	deleted, err := NewAttributor().DeleteCIHeadsTheResultsReadCannotRead(ctx, pool, ciRetentionNow)
	if err != nil {
		t.Fatalf("run the retention: %v", err)
	}
	if deleted != 0 {
		t.Errorf("the retention deleted %d heads, want none: the results read can read both heads", deleted)
	}
	for _, head := range heads {
		wantCIHeadRows(t, ctx, pool, head, ciRowsOfARevision, "the results read can read the head, so the copy keeps it at any age")
	}
}

// TestAHeadTheResultsReadCannotReadIsDeletedSevenDaysAfterItsNewestRevision: No pull request
// has any head of the copy. The newest revision of one head is 8 days old, and the retention
// deletes its rows in all four tables together; the newest revision of another is 6 days old, and
// its rows stay. A head a results read enrolled 30 days ago, which no revision has reached, holds
// no revision to age by, and stays for the backfill to ask intake for.
func TestAHeadTheResultsReadCannotReadIsDeletedSevenDaysAfterItsNewestRevision(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	old, recent := CIHeadOf("acme/widgets", ciEightDaysOldHead), CIHeadOf("acme/widgets", ciSixDaysOldHead)
	writeCIHeadRevision(t, ctx, pool, old, ciRetentionNow.Add(-8*24*time.Hour))
	writeCIHeadRevision(t, ctx, pool, recent, ciRetentionNow.Add(-6*24*time.Hour))
	enrolled := CIHeadOf("acme/widgets", ciEnrolledHead)
	if err := EnrollCIHeads(ctx, pool, []CIHead{enrolled}, ciRetentionNow.Add(-30*24*time.Hour)); err != nil {
		t.Fatalf("enroll %s@%s: %v", enrolled.Repo, enrolled.HeadSHA, err)
	}

	deleted, err := NewAttributor().DeleteCIHeadsTheResultsReadCannotRead(ctx, pool, ciRetentionNow)
	if err != nil {
		t.Fatalf("run the retention: %v", err)
	}
	if deleted != 1 {
		t.Errorf("the retention deleted %d heads, want 1: the head whose newest revision is 8 days old", deleted)
	}
	wantCIHeadRows(t, ctx, pool, old, ciHeadRows{}, "no read can read the head, and its newest revision is more than 7 days old")
	wantCIHeadRows(t, ctx, pool, recent, ciRowsOfARevision, "its newest revision is less than 7 days old")
	wantCIHeadRows(t, ctx, pool, enrolled, ciHeadRows{heads: 1}, "no revision of the head has arrived, so it has none to age by")
}

// TestTheCopysRetentionDeletesAHeadsSuites keeps a referenced head's suites at the same age that
// an unreferenced head and its checks, statuses and suites are deleted together by cascade.
func TestTheCopysRetentionDeletesAHeadsSuites(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 93)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 93, HeadSHA: ciKeptOpenHead, HeadRef: "legion/" + issue, BaseRef: "main",
		State: "open", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
	}); err != nil {
		t.Fatalf("store the referenced pull request head: %v", err)
	}
	old := CIHeadOf("acme/widgets", ciEightDaysOldHead)
	kept := CIHeadOf("acme/widgets", ciKeptOpenHead)
	for _, head := range []CIHead{old, kept} {
		revision := ciTestRevision(cievidence.Head{Owner: "acme", Repo: "widgets", SHA: head.HeadSHA}, 1,
			[]cievidence.CheckRun{ciTestRun(1, cievidence.RunCompleted, cievidence.ConclusionSuccess, 1)},
			ciTestStatus(1, cievidence.StateSuccess, ciTestStart))
		revision.Record.CheckSuites = []cievidence.CheckSuite{
			{ID: 9101, WorkflowPath: ".github/workflows/ci.yaml", WorkflowRunID: 101,
				Attempts: []cievidence.WorkflowAttempt{{Number: 1, StartedAt: ciTestStart}}},
		}
		seedCIRevision(t, ctx, pool, revision)
		wantCIHeadRows(t, ctx, pool, head, ciHeadRows{heads: 1, checks: 1, statuses: 1, suites: 1}, "the revision has been applied")
	}
	if _, err := pool.Exec(ctx, `update ci_heads set revision_at = $1 where repo = $2 and head_sha = any($3::text[])`,
		ciRetentionNow.Add(-CIHeadRetainedFor-time.Hour), old.Repo, []string{old.HeadSHA, kept.HeadSHA}); err != nil {
		t.Fatalf("age both heads beyond the retention period: %v", err)
	}

	deleted, err := NewAttributor().DeleteCIHeadsTheResultsReadCannotRead(ctx, pool, ciRetentionNow)
	if err != nil {
		t.Fatalf("run the retention: %v", err)
	}
	if deleted != 1 {
		t.Errorf("the retention deleted %d heads, want only the unreferenced head", deleted)
	}
	wantCIHeadRows(t, ctx, pool, old, ciHeadRows{}, "the unreferenced head is past its retention period")
	wantCIHeadRows(t, ctx, pool, kept, ciHeadRows{heads: 1, checks: 1, statuses: 1, suites: 1}, "the results read can read this head at any age")
}

// TestAMismatchNoReadHasSeenFor14DaysIsDeletedByThePass holds the pass to the retention of
// ci_parity_mismatches, which this build no longer writes: a row a build before it last saw 15 days
// ago goes, and one it last saw 13 days ago stays.
func TestAMismatchNoReadHasSeenFor14DaysIsDeletedByThePass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	head := CIHeadOf("acme/widgets", ciEightDaysOldHead)
	for _, row := range []struct {
		field    string
		lastSeen time.Time
	}{
		{"ci.state", ciRetentionNow.Add(-15 * 24 * time.Hour)},
		{"ci.case", ciRetentionNow.Add(-13 * 24 * time.Hour)},
	} {
		if _, err := pool.Exec(ctx, `insert into ci_parity_mismatches
			(issue_key, check_block_id, repo, head_sha, field, copy_value, github_value, first_seen, last_seen)
			values ('RET-1', 'c-ci', $1, $2, $3, 'pass', 'fail', $4, $5)`,
			head.Repo, head.HeadSHA, row.field, ciRetentionNow.Add(-15*24*time.Hour), row.lastSeen); err != nil {
			t.Fatalf("store the difference of %s as a build before this one wrote it: %v", row.field, err)
		}
	}

	pass := startCIBackfill(t, pool, ciRetentionNow, &ciHeadAsks{}).passAt(t, ciRetentionNow)
	wantCIBackfillLine(t, pass, map[string]int{"mismatches_deleted": 1})
	rows, err := pool.Query(ctx, `select field from ci_parity_mismatches order by field`)
	if err != nil {
		t.Fatalf("read the differences: %v", err)
	}
	fields, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the differences: %v", err)
	}
	if want := []string{"ci.case"}; !slices.Equal(fields, want) {
		t.Errorf("after the pass ci_parity_mismatches holds the fields %v, want %v: the difference last seen 15 days ago goes and the one last seen 13 days ago stays", fields, want)
	}
}
