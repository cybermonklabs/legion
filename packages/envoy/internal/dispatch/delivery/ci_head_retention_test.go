package delivery

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
	heads := []CIHead{CIHeadOf(refs.Renames{}, "acme/widgets", ciKeptOpenHead), CIHeadOf(refs.Renames{}, "acme/widgets", ciKeptMergedHead)}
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

// TestAHeadTheResultsReadCannotReadIsDeletedSevenDaysAfterItsNewestRevision: No pull request
// has any head of the copy. The newest revision of one head is 8 days old, and the retention
// deletes its rows in all three tables together; the newest revision of another is 6 days old, and
// its rows stay. A head a results read enrolled 30 days ago, which no revision has reached, holds
// no revision to age by, and stays for the backfill to ask intake for.
func TestAHeadTheResultsReadCannotReadIsDeletedSevenDaysAfterItsNewestRevision(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	old, recent := CIHeadOf(refs.Renames{}, "acme/widgets", ciEightDaysOldHead), CIHeadOf(refs.Renames{}, "acme/widgets", ciSixDaysOldHead)
	writeCIHeadRevision(t, ctx, pool, old, ciRetentionNow.Add(-8*24*time.Hour))
	writeCIHeadRevision(t, ctx, pool, recent, ciRetentionNow.Add(-6*24*time.Hour))
	enrolled := CIHeadOf(refs.Renames{}, "acme/widgets", ciEnrolledHead)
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

// TestAMismatchNoReadHasSeenFor14DaysIsDeletedByThePass: Two differences of one check at one
// head are first recorded 15 days before the backfill's pass. A writer's read sees one again
// 13 days before the pass, so only the other has expired. This distinguishes last_seen from
// first_seen when an unchanged difference is repeatedly observed.
func TestAMismatchNoReadHasSeenFor14DaysIsDeletedByThePass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	head := CIHeadOf(refs.Renames{}, "acme/widgets", ciEightDaysOldHead)
	for _, field := range []string{"ci.state", "ci.case"} {
		row := CIParityRow{IssueKey: "RET-1", CheckBlockID: "c-ci", Head: head, Field: field, CopyValue: "pass", GitHubValue: "fail"}
		if _, err := RecordCIParity(ctx, pool, []CIParityRow{row}, nil, ciRetentionNow.Add(-15*24*time.Hour)); err != nil {
			t.Fatalf("record the difference of %s: %v", field, err)
		}
	}
	recent := CIParityRow{IssueKey: "RET-1", CheckBlockID: "c-ci", Head: head, Field: "ci.case", CopyValue: "pass", GitHubValue: "fail"}
	if _, err := RecordCIParity(ctx, pool, []CIParityRow{recent}, nil, ciRetentionNow.Add(-13*24*time.Hour)); err != nil {
		t.Fatalf("observe the difference again: %v", err)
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
