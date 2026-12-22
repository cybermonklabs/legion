package delivery

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The merges GitHub writes name the pull request they merge in one of two shapes, and only there:
// a squash merge -- the merge queue's too, which is every first-parent commit of this repository's
// main -- ends its subject with ` (#N)`, and a merge commit begins `Merge pull request #N from `. A
// number a subject mentions anywhere else names no merge, and neither does a subject with none.
func TestPushMergedNumberReadsTheSubjectsGitHubsMergesWrite(t *testing.T) {
	t.Parallel()
	for subject, want := range map[string]int64{
		"fix(daemon): a forward merge after the approval asks no new review (#6192)":                   6192,
		"test(envoy): cmd/listener's role keep tests are fast at their cause (TICKET-1) (#6077)":       6077,
		"feat(loadtest): the load-test harness of #2402 lands on main (TICKET-2) (#6284)":              6284,
		"Merge pull request #6301 from example-org/no-open-pr-poll":                                    6301,
		"  fix: a subject GitHub's own trim leaves no space around (#77)  ":                            77,
		"feat(loadtest): the load-test harness of #2402 lands on main":                                 0,
		"Revert \"fix: the thing\"; see #6192":                                                         0,
		"chore: bump (#0)":                                                                             0,
		"Merge branch 'main' into topic":                                                               0,
		"":                                                                                             0,
		"fix: a number of ten digits is no pull request a link reads (#1234567890)":                    0,
		"Merge pull request #12 from a fork, and the squash suffix too (#13)":                          12,
		"docs: GitHub writes the number last, so a parenthesis before it names nothing (#14) and more": 0,
	} {
		if got := pushMergedNumber(subject); got != want {
			t.Errorf("pushMergedNumber(%q) = %d, want %d", subject, got, want)
		}
	}
}

// pushHeads stores the open, merged and closed rows the push tests read, each stamped read an hour
// ago: open #81 on base main with head topic, open #83 on base release, merged #82 and closed #84
// both on base main, and open #85 with head other.
func pushHeads(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	read := time.Now().Add(-time.Hour)
	eventAt := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		number      int
		state, base string
		head        string
	}{
		{81, "open", "main", "topic"},
		{82, "merged", "main", "topic-82"},
		{83, "open", "release", "topic-83"},
		{84, "closed", "main", "topic-84"},
		{85, "open", "main", "other"},
	} {
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: row.number, HeadSHA: fmt.Sprintf("%040d", row.number), HeadRef: row.head,
			BaseRef: row.base, State: row.state, AttributionSource: string(sourceNone), AttributionComplete: true,
			Title: "the work", URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", row.number),
			EventAt: &eventAt, CheckedAt: &read,
		}); err != nil {
			t.Fatalf("store the %s row #%d: %v", row.state, row.number, err)
		}
	}
}

// unreadHeadNumbers is the numbers of acme/widgets' rows left unread, in number order.
func unreadHeadNumbers(t *testing.T, ctx context.Context, pool *store.Pool) []int {
	t.Helper()
	rows, err := pool.Query(ctx, `select number from pull_request_heads where repo = 'acme/widgets' and checked_at is null order by number`)
	if err != nil {
		t.Fatalf("read the unread rows: %v", err)
	}
	defer rows.Close()
	var numbers []int
	for rows.Next() {
		var number int
		if err := rows.Scan(&number); err != nil {
			t.Fatalf("read an unread row: %v", err)
		}
		numbers = append(numbers, number)
	}
	return numbers
}

// A branch push that says an open pull request may have closed or merged without its `closed`
// event reaching Dispatch leaves that row unread, for the reconcile's next pass to read once
// (ListStalePullRequestHeads): a push to the row's base branch whose subject is a merge GitHub
// wrote naming it, in either shape, and the deletion of the row's head branch. A push to another
// branch, a subject that only mentions the number, a push that moves the head branch on, and a row
// already merged or closed leave every row as it was. The repository is matched without case.
func TestABranchPushThatSaysAPullRequestClosedLeavesItsOpenRowUnread(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	pushHeads(t, ctx, pool)
	const moved = "1111111111111111111111111111111111111111"
	sha1Deleted, sha256Deleted := strings.Repeat("0", 40), strings.Repeat("0", 64)
	for _, c := range []struct {
		name, repository, branch, after, subject string
		want                                     []int
	}{
		{"a squash merge on the base branch", "acme/widgets", "main", moved, "fix: the work (#81)", []int{81}},
		{"a merge commit on the base branch", "acme/widgets", "main", moved, "Merge pull request #81 from acme/topic", []int{81}},
		{"the repository spelled in GitHub's casing", "Acme/Widgets", "main", moved, "fix: the work (#81)", []int{81}},
		{"a squash merge on another branch than the row's base", "acme/widgets", "release", moved, "fix: the work (#81)", nil},
		{"a subject that mentions the number and merges another", "acme/widgets", "main", moved, "feat: the harness of #81 lands (#99)", nil},
		{"a merge of a pull request already merged", "acme/widgets", "main", moved, "fix: the work (#82)", nil},
		{"a merge of a pull request already closed", "acme/widgets", "main", moved, "fix: the work (#84)", nil},
		{"the head branch deleted", "acme/widgets", "topic", sha1Deleted, "", []int{81}},
		{"the head branch of a SHA-256 repository deleted", "acme/widgets", "topic", sha256Deleted, "", []int{81}},
		{"the head branch pushed on", "acme/widgets", "topic", moved, "fix: more work", nil},
		{"another repository's branch deleted", "acme/gadgets", "topic", sha1Deleted, "", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = now() - interval '1 hour'`); err != nil {
				t.Fatalf("stamp every row read again: %v", err)
			}
			left, err := NewAttributor().LeaveClosedHeadsUnread(ctx, pool, c.repository, c.branch, c.after, c.subject)
			if err != nil {
				t.Fatalf("the push's check: %v", err)
			}
			got := unreadHeadNumbers(t, ctx, pool)
			if len(got) != len(c.want) || int(left) != len(c.want) || (len(got) == 1 && got[0] != c.want[0]) {
				t.Fatalf("the push left %d rows unread, %v, want %v", left, got, c.want)
			}
		})
	}
}

// The push reaches the rows through the intake's own path for a push envelope, and a `closed`
// event that arrives after it stamps the row with GitHub's state, so the reconcile reads nothing:
// the repair costs a GitHub call only where the event never came. Without the event the row is in
// the reconcile's next batch.
func TestAPushEnvelopeLeavesAnOpenRowUnreadUntilItsClosedEventStampsIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	pushHeads(t, ctx, pool)
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), nil, nil, NewAttributor())
	if err := intake.handlePushEnvelope(ctx, map[string]string{
		"repo": "acme/widgets", "ref": "refs/heads/main", "after": "2222222222222222222222222222222222222222",
		"head_subject": "fix: the work (#81)",
	}); err != nil {
		t.Fatalf("the push envelope: %v", err)
	}
	if got := unreadHeadNumbers(t, ctx, pool); len(got) != 1 || got[0] != 81 {
		t.Fatalf("after the push the unread rows are %v, want [81]", got)
	}
	stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil || len(stale) != 1 || stale[0].Number != 81 {
		t.Fatalf("the reconcile's batch after the push is %+v (%v), want #81 alone", stale, err)
	}

	read := time.Now()
	eventAt := time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 81, HeadSHA: fmt.Sprintf("%040d", 81), HeadRef: "topic", BaseRef: "main",
		State: "merged", AttributionSource: string(sourceNone), AttributionComplete: true, Title: "the work",
		URL: "https://github.com/acme/widgets/pull/81", EventAt: &eventAt, CheckedAt: &read, FromEvent: true,
	}); err != nil {
		t.Fatalf("the closed event's write: %v", err)
	}
	if got := unreadHeadNumbers(t, ctx, pool); len(got) != 0 {
		t.Fatalf("after the closed event the unread rows are %v, want none", got)
	}
	if stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch); err != nil || len(stale) != 0 {
		t.Fatalf("the reconcile's batch after the closed event is %+v (%v), want none", stale, err)
	}
}
