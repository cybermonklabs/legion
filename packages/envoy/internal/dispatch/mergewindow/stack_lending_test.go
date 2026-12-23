package mergewindow_test

import (
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// TestTheWindowsStackLendingNamesEveryEligibleReadyUpperLayer records all candidates for stack
// 7 on main, in lower- then lender-pull-request order, without selecting by the window's ranks.
// A layer of the lower layer's own issue lends nothing; an unready layer or one whose stack was
// not read lends nothing. Neither layer may have no issue or an unread rank.
func TestTheWindowsStackLendingNamesEveryEligibleReadyUpperLayer(t *testing.T) {
	t.Parallel()
	lent := func(lower, upper int, lowerIssue, upperIssue string) deliveryrank.StackLending {
		return deliveryrank.StackLending{Issue: lowerIssue,
			PullRequest: deliveryrank.PullRequestRef{Repository: "acme/widgets", Number: lower},
			Lender:      upperIssue, LenderPullRequest: deliveryrank.PullRequestRef{Repository: "acme/widgets", Number: upper},
			Stack: deliveryrank.StackRef{Repository: "acme/widgets", Number: 7, Trunk: "main"}}
	}
	layer := func(n int, base string, r mergewindow.DeliveryRank, change ...func(*mergewindow.PullRequest)) mergewindow.PullRequest {
		return pull(n, r, append([]func(*mergewindow.PullRequest){layerOf(7, base)}, change...)...)
	}
	notApproved := func(p *mergewindow.PullRequest) { p.Approvals = nil }
	stackUnread := func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} }
	rankUnread := mergewindow.DeliveryRank{Unread: "the dependency closure exceeds the delivery rank issue limit"}
	for _, row := range []struct {
		name string
		s    mergewindow.Snapshot
		want []deliveryrank.StackLending
	}{
		{"a ready upper layer lends to the layer below it, which lends nothing to itself",
			window(layer(1, "main", issueAt("ACME", 40)), layer(2, "b1", issueAt("ACME", 20))),
			[]deliveryrank.StackLending{lent(1, 2, "ACME-40", "ACME-20")}},
		{"a layer of the lower layer's own issue is not an eligible lender",
			window(layer(1, "main", issueAt("ACME", 40)), layer(2, "b1", issueAt("ACME", 20)), layer(3, "b2", issueAt("ACME", 40))),
			[]deliveryrank.StackLending{lent(1, 2, "ACME-40", "ACME-20"), lent(2, 3, "ACME-20", "ACME-40")}},
		{"a higher-ranked later upper layer does not displace another candidate",
			window(layer(3, "b2", issueAt("ACME", 10)), layer(1, "main", issueAt("ACME", 40)), layer(2, "b1", issueAt("ACME", 20))),
			[]deliveryrank.StackLending{lent(1, 2, "ACME-40", "ACME-20"), lent(1, 3, "ACME-40", "ACME-10"), lent(2, 3, "ACME-20", "ACME-10")}},
		{"a higher-ranked earlier upper layer does not suppress another candidate",
			window(layer(1, "main", issueAt("ACME", 40)), layer(2, "b1", issueAt("ACME", 10)), layer(3, "b2", issueAt("ACME", 20))),
			[]deliveryrank.StackLending{lent(1, 2, "ACME-40", "ACME-10"), lent(1, 3, "ACME-40", "ACME-20"), lent(2, 3, "ACME-10", "ACME-20")}},
		{"equal-ranked upper layers are both candidates",
			window(layer(3, "b2", issueAt("ACME", 20)), layer(1, "main", issueAt("ACME", 40)), layer(2, "b1", issueAt("ACME", 20))),
			[]deliveryrank.StackLending{lent(1, 2, "ACME-40", "ACME-20"), lent(1, 3, "ACME-40", "ACME-20")}},
		{"a lender of the lower layer's own issue lends nothing",
			window(layer(1, "main", issueAt("ACME", 40)), layer(2, "b1", issueAt("ACME", 40))), nil},
		{"an upper layer that is not ready lends nothing",
			window(layer(1, "main", issueAt("ACME", 40)), layer(2, "b1", issueAt("ACME", 20), notApproved)), nil},
		{"an upper layer whose stack was not read lends nothing",
			window(layer(1, "main", issueAt("ACME", 40)), layer(2, "b1", issueAt("ACME", 20), stackUnread)), nil},
		{"a lower layer of no issue is named in no lending",
			window(layer(1, "main", noIssue), layer(2, "b1", issueAt("ACME", 20))), nil},
		{"a lower layer whose rank was not read is named in no lending",
			window(layer(1, "main", rankUnread), layer(2, "b1", issueAt("ACME", 20))), nil},
		{"an upper layer of no issue is named in no lending",
			window(layer(1, "main", issueAt("ACME", 40)), layer(2, "b1", noIssue)), nil},
		{"an upper layer whose rank was not read is named in no lending",
			window(layer(1, "main", issueAt("ACME", 40)), layer(2, "b1", rankUnread)), nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := mergewindow.StackLendingOf(row.s); !reflect.DeepEqual(got, row.want) {
				t.Fatalf("stack lending = %#v, want %#v", got, row.want)
			}
		})
	}
}

// TestAPassStoresTheStackLendingOfItsReadyUpperLayers: #2, of ACME-1, lends to #1, of ACME-3.
// Completion stores their relation with the time after posting the verdicts, not the pass's
// start: the clock moves only when the test moves it, and the post of #1's success moves it a
// second. The next completed pass replaces the stack read, and once #2 loses approval a completed
// pass clears the repository's lending. Each of those completions appends the lending it leaves on
// REPO, a project that names the repository as its default and holds no issue, under the pass's
// merge-window lease.
func TestAPassStoresTheStackLendingOfItsReadyUpperLayers(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Clock = clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
	h.Evaluator.Clock = h.Clock
	w := &writes{h: h}
	l1, l2 := openReadyStack(t, h)
	h.Exec(`insert into projects (key, name, default_assignee, default_repo) values ('REPO', 'Repo', 'alice', $1)`, mergewindowtest.Repo)
	requireLendingEvents := func(want int) {
		t.Helper()
		var got int
		if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from events where type = $1 and project_key = 'REPO'`,
			mergewindow.StackLendingChangedEventType).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%d stack lending events on REPO, want %d: one for each completed pass that changed the lending", got, want)
		}
	}
	started := h.Clock.Now()
	var postedAt time.Time
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: l1, Conclusion: "success", After: func() {
		h.Clock.Advance(time.Second)
		postedAt = h.Clock.Now()
	}})
	h.Pass()
	if postedAt.IsZero() || !postedAt.After(started) {
		t.Fatal("the verdict post did not advance the pass's clock")
	}
	w.require(t, "a ready stack", create(l1, "success", freeTitle(1)), create(l2, "success", freeTitle(2)))
	requireStackLending(t, h, postedAt, h.Clock.Now(), readyStackLending)
	requireLendingEvents(1)
	h.Clock.Advance(time.Second)
	h.Stack(2, 4, "main")
	before := h.Clock.Now()
	h.Pass()
	after := h.Clock.Now()
	replaced := readyStackLending
	replaced.Stack.Number = 4
	requireStackLending(t, h, before, after, replaced)
	requireLendingEvents(2)
	h.Dismiss(2)
	before = h.Clock.Now()
	h.Pass()
	after = h.Clock.Now()
	requireStackLending(t, h, before, after)
	requireLendingEvents(3)
}

// TestAPassThatCannotCompleteItsStackLendingKeepsTheLastCompletedLendingAndRunsAgain: a
// refused completion logs why and leaves completed empty with a retry time sooner than
// PassInterval. The delete and insert roll back together, preserving the last completed pass's
// exact lending and time; the clock moves only when the test moves it, so a pass completes at the
// moment the test read before it. The retry judges the same input again and stores its new stack.
func TestAPassThatCannotCompleteItsStackLendingKeepsTheLastCompletedLendingAndRunsAgain(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Clock = clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
	h.Evaluator.Clock = h.Clock
	var logged logtest.Buffer
	h.Evaluator.Log = slog.New(slog.NewJSONHandler(&logged, nil))
	openReadyStack(t, h)
	completedAt := h.Clock.Now()
	h.Pass()
	requireStackLending(t, h, completedAt, completedAt, readyStackLending)
	h.Clock.Advance(time.Second)
	h.Stack(2, 4, "main")
	publicationSQL(t, h, `alter table merge_window_stack_lending add constraint refuse_lending check (false) not valid`)
	failed := h.Clock.Now()
	next := h.Pass()
	if !strings.Contains(logged.String(), "dispatch: merge window: record the completed input") {
		t.Fatalf("the pass did not log the refused completion:\n%s", logged.String())
	}
	var completed string
	var retry *time.Time
	if err := h.Store.Pool.QueryRow(t.Context(), `select completed, retry_at from merge_window_passes where repo = $1`,
		mergewindowtest.Repo).Scan(&completed, &retry); err != nil {
		t.Fatal(err)
	}
	if completed != "" || retry == nil || !next.Before(failed.Add(mergewindow.PassInterval)) {
		t.Fatalf("after the failed write: completed %q, retry_at %v, next pass %s; want an incomplete input retried before %s",
			completed, retry, next, failed.Add(mergewindow.PassInterval))
	}
	requireStackLending(t, h, completedAt, completedAt, readyStackLending)
	publicationSQL(t, h, `alter table merge_window_stack_lending drop constraint refuse_lending`)
	// Past the stored retry time, which Postgres keeps to the microsecond.
	h.Clock.Set(next.Add(time.Millisecond))
	before := h.Clock.Now()
	h.Pass()
	after := h.Clock.Now()
	replaced := readyStackLending
	replaced.Stack.Number = 4
	requireStackLending(t, h, before, after, replaced)
}

// readyStackLending is the lending openReadyStack's stack stores, short of its pass's time.
var readyStackLending = deliveryrank.StackLending{Issue: "ACME-3",
	PullRequest: deliveryrank.PullRequestRef{Repository: mergewindowtest.Repo, Number: 1},
	Lender:      "ACME-1", LenderPullRequest: deliveryrank.PullRequestRef{Repository: mergewindowtest.Repo, Number: 2},
	Stack: deliveryrank.StackRef{Repository: mergewindowtest.Repo, Number: 3, Trunk: "main"}}

// openReadyStack opens a ready stack through the intake and answers its heads: #1, of ACME-3 at
// place 40, on l1 into main, its own read showing no stack, as a bottom layer opened before its
// stack does; and #2, of ACME-1 at place 20, on l2 into l1, a layer of stack 3 on main. Both are
// approved and pass ci-ok.
func openReadyStack(t *testing.T, h *mergewindowtest.Harness) (l1, l2 string) {
	t.Helper()
	base := h.Origin.SHA("main")
	l1 = h.Commit(base, "l1 edits s", map[string]string{"s.txt": "l1\n"})
	l2 = h.Commit(l1, "l2 adds a file", map[string]string{"l2.txt": "l2\n"})
	h.Issue("ACME-3", "ACME", 3, "0040")
	h.Issue("ACME-1", "ACME", 1, "0020")
	h.Open(1, "ACME-3", l1, "l1", "main")
	h.Deliver(map[string]any{"kind": "pr", "action": "opened", "number": "1", "head_sha": l1, "head_ref": "l1", "base_ref": "main", "draft": "false",
		"issue_key": "ACME-3", "title": "feat: pull request 1", "head_repo": mergewindowtest.Repo, "stack_read": "true"})
	h.Approve(1, l1)
	h.Settle(1, l1)
	h.Open(2, "ACME-1", l2, "l2", "l1")
	h.Stack(2, 3, "main")
	h.Approve(2, l2)
	h.Settle(2, l2)
	return l1, l2
}

// requireStackLending fails t unless the stored stack lending of the harness's repository is
// exactly want, in lower- then lender-pull-request order, each completed between before and after, as
// Postgres keeps a time to the microsecond.
func requireStackLending(t *testing.T, h *mergewindowtest.Harness, before, after time.Time, want ...deliveryrank.StackLending) {
	t.Helper()
	rows, err := h.Store.Pool.Query(t.Context(), `
		select lower_issue, lender_issue, repo, lower_pr, lender_pr, stack_number, stack_trunk, pass_at
		from merge_window_stack_lending where repo = $1 order by lower_pr, lender_pr`, mergewindowtest.Repo)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []deliveryrank.StackLending
	for rows.Next() {
		var l deliveryrank.StackLending
		if err := rows.Scan(&l.Issue, &l.Lender, &l.PullRequest.Repository, &l.PullRequest.Number,
			&l.LenderPullRequest.Number, &l.Stack.Number, &l.Stack.Trunk, &l.PassAt); err != nil {
			t.Fatal(err)
		}
		l.LenderPullRequest.Repository = l.PullRequest.Repository
		l.Stack.Repository = l.PullRequest.Repository
		got = append(got, l)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("stored stack lending %+v, want %+v", got, want)
	}
	for i, l := range got {
		if l.PassAt.Before(before.Truncate(time.Microsecond)) || l.PassAt.After(after.Truncate(time.Microsecond)) {
			t.Fatalf("stored stack lending %+v completed at %s, want the pass's completion time, between %s and %s", l, l.PassAt, before, after)
		}
		l.PassAt = time.Time{}
		if l != want[i] {
			t.Fatalf("stored stack lending %+v, want %+v", got, want)
		}
	}
}
