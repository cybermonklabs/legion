package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ci_head_backfill_test.go holds the copy of intake's CI evidence to its backfill and its
// retention (ci_head_retention.go): the copy keeps the rows of every head the results read can
// read, at any age, and deletes the rows of each other head CIHeadRetainedFor after its newest
// revision, in all three tables together.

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

// ciHeadRows is how many rows each table of the copy holds of one head.
type ciHeadRows struct {
	heads, checks, statuses int
}

// ciRowsOfARevision is what writeCIHeadRevision leaves of a head: its row, two check runs and two
// commit statuses.
var ciRowsOfARevision = ciHeadRows{heads: 1, checks: 2, statuses: 2}

// newerCIObservation is the order the retention tests apply revisions by: each of their heads
// takes one revision whose observations name each key once, so no two observations are compared.
func newerCIObservation[T any](_, _ T) bool { return true }

// writeCIHeadRevision applies revision 1 of head at revisionAt through ApplyCIHeadRevision, in a
// transaction of its own, with two check runs and two commit statuses, so the head holds rows in
// each table of the copy.
func writeCIHeadRevision(t *testing.T, ctx context.Context, pool *store.Pool, head CIHead, revisionAt time.Time) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the revision of %s@%s: %v", head.Repo, head.HeadSHA, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rev := CIHeadRevision{
		Head: head, Revision: 1, Settled: true, Complete: true, RevisionAt: revisionAt,
		Checks: []CopiedCheck{
			{AppID: 15368, CheckRunID: 1, AppSlug: "github-actions", CheckSuiteID: 11, WorkflowEvent: "pull_request",
				Name: "go-checks", Status: "completed", Conclusion: "success", StartedAt: revisionAt.Add(-time.Minute),
				CompletedAt: revisionAt, URL: "https://github.com/" + head.Repo + "/runs/1"},
			{AppID: 15368, CheckRunID: 2, AppSlug: "github-actions", CheckSuiteID: 11, WorkflowEvent: "pull_request",
				Name: "lint", Status: "completed", Conclusion: "failure", StartedAt: revisionAt.Add(-time.Minute),
				CompletedAt: revisionAt, URL: "https://github.com/" + head.Repo + "/runs/2", OutputTitle: "lint failed"},
		},
		Statuses: []CopiedStatus{
			{Context: "deploy/preview", State: "success", CreatedAt: revisionAt, StatusID: 21, CreatorLogin: "octocat", CreatorID: 583231},
			{Context: "docs/build", State: "pending", CreatedAt: revisionAt, StatusID: 22},
		},
	}
	applied, err := ApplyCIHeadRevision(ctx, tx, rev, newerCIObservation[CopiedCheck], newerCIObservation[CopiedStatus])
	if err != nil || !applied.Applied {
		t.Fatalf("apply revision 1 of %s@%s = %+v, %v; want it applied", head.Repo, head.HeadSHA, applied, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the revision of %s@%s: %v", head.Repo, head.HeadSHA, err)
	}
}

// readCIHeadRows is how many rows each table of the copy holds of head.
func readCIHeadRows(t *testing.T, ctx context.Context, pool *store.Pool, head CIHead) ciHeadRows {
	t.Helper()
	var rows ciHeadRows
	if err := pool.QueryRow(ctx, `
		select (select count(*) from ci_heads where repo = $1 and head_sha = $2),
			(select count(*) from ci_head_checks where repo = $1 and head_sha = $2),
			(select count(*) from ci_head_statuses where repo = $1 and head_sha = $2)`,
		head.Repo, head.HeadSHA).Scan(&rows.heads, &rows.checks, &rows.statuses); err != nil {
		t.Fatalf("count the rows of %s@%s: %v", head.Repo, head.HeadSHA, err)
	}
	return rows
}

// wantCIHeadRows fails the test for each table of the copy that holds another number of rows of
// head than want says, naming the table, so a retention that deletes a head from one table and
// leaves it in another fails on the table it left.
func wantCIHeadRows(t *testing.T, ctx context.Context, pool *store.Pool, head CIHead, want ciHeadRows, why string) {
	t.Helper()
	got := readCIHeadRows(t, ctx, pool, head)
	for _, table := range []struct {
		name      string
		got, want int
	}{
		{"ci_heads", got.heads, want.heads},
		{"ci_head_checks", got.checks, want.checks},
		{"ci_head_statuses", got.statuses, want.statuses},
	} {
		if table.got != table.want {
			t.Errorf("%s holds %d rows of %s@%s after the retention, want %d: %s", table.name, table.got, head.Repo, head.HeadSHA, table.want, why)
		}
	}
}

// TestAHeadTheResultsReadCanReadIsKeptAtAnyAge: R3. An issue holds an open pull request and a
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

	deleted, err := unrenamed().DeleteCIHeadsTheResultsReadCannotRead(ctx, pool, ciRetentionNow)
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

// TestAHeadTheResultsReadCannotReadIsDeletedSevenDaysAfterItsNewestRevision: R3. No pull request
// has any head of the copy. The newest revision of one head is 8 days old, and the retention
// deletes its rows in all three tables together; the newest revision of another is 6 days old, and
// its rows stay. A head a results read enrolled 30 days ago, which no revision has reached, holds
// no revision to age by, and stays for the backfill to ask intake for.
func TestAHeadTheResultsReadCannotReadIsDeletedSevenDaysAfterItsNewestRevision(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	old, recent := CIHeadOf("acme/widgets", ciEightDaysOldHead), CIHeadOf("acme/widgets", ciSixDaysOldHead)
	writeCIHeadRevision(t, ctx, pool, old, ciRetentionNow.Add(-8*24*time.Hour))
	writeCIHeadRevision(t, ctx, pool, recent, ciRetentionNow.Add(-6*24*time.Hour))
	enrolled := CIHeadOf("acme/widgets", ciEnrolledHead)
	if _, err := RecordCIParity(ctx, pool, nil, []CIHead{enrolled}, ciRetentionNow.Add(-30*24*time.Hour)); err != nil {
		t.Fatalf("enroll %s@%s: %v", enrolled.Repo, enrolled.HeadSHA, err)
	}

	deleted, err := unrenamed().DeleteCIHeadsTheResultsReadCannotRead(ctx, pool, ciRetentionNow)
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
