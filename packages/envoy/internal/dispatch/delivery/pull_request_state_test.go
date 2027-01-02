package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var statelessPullRequestActions = []string{
	"assigned", "auto_merge_disabled", "auto_merge_enabled", "converted_to_draft", "demilestoned",
	"dequeued", "edited", "enqueued", "labeled", "locked", "milestoned", "ready_for_review",
	"review_request_removed", "review_requested", "stacked", "synchronize", "unassigned",
	"unlabeled", "unlocked",
}

func pullRequestStateEvent(issue, action, state string, number int, updatedAt string) map[string]any {
	body := pullRequestWebhook(issue, action, number, fmt.Sprintf("%040x", number), "main",
		fmt.Sprintf("%040x", 0xa0000+number), updatedAt, updatedAt)
	if state != "merged" {
		pullRequest := body["pull_request"].(map[string]any)
		pullRequest["state"], pullRequest["merged"], pullRequest["merged_at"], pullRequest["merge_commit_sha"] = state, false, nil, nil
	}
	return body
}

type stateIntake struct {
	t     *testing.T
	ctx   context.Context
	pool  *store.Pool
	inner *Intake
}

func newStateIntake(t *testing.T) stateIntake {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	return stateIntake{t: t, ctx: ctx, pool: pool,
		inner: newIntake(tuningFor(t), nil, pool, nil, newFakeGitHub(t).newTestClient(), events.NewBroker(), nil, NewAttributor())}
}

func (s stateIntake) deliver(number int, body map[string]any) {
	s.t.Helper()
	s.deliverPayload(number, envelopePayload(s.t, body))
}

func (s stateIntake) deliverPayload(number int, payload map[string]string) {
	s.t.Helper()
	if _, err := s.inner.recordPullRequestHead(s.ctx, payload, number); err != nil {
		s.t.Fatalf("record the %s envelope of #%d: %v", payload["action"], number, err)
	}
}

func (s stateIntake) subjects(issue string) []int {
	s.t.Helper()
	heads, err := NewAttributor().HeadsAttributedTo(s.ctx, s.pool, issue, HeadAnswers{}, nil, nil)
	if err != nil {
		s.t.Fatalf("HeadsAttributedTo(%s): %v", issue, err)
	}
	numbers := make([]int, 0, len(heads))
	for _, head := range heads {
		numbers = append(numbers, head.Number)
	}
	return numbers
}

func (s stateIntake) reconcileAnswering(issue, state, updatedAt string) int32 {
	s.t.Helper()
	fake := newFakeGitHub(s.t)
	var reads atomic.Int32
	fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		number, _ := strconv.Atoi(r.PathValue("number"))
		mustEncode(s.t, w, pullRequestStateEvent(issue, "", state, number, updatedAt)["pull_request"])
	})
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(s.t, w, []any{})
	})
	reconcile := NewReconcile(s.pool, fake.newTestClient(), nil, NewAttributor())
	now := time.Now()
	waits := clocktest.New(now)
	reconcile.clock = waits
	var err error
	movePastPageRetries(s.t, waits, func() { err = reconcile.reconcilePullRequestHeads(s.ctx, now) })
	if err != nil {
		s.t.Fatalf("reconcile the pull request heads: %v", err)
	}
	return reads.Load()
}

func TestAClosedPullRequestStaysClosedWhateverEventFollows(t *testing.T) {
	t.Parallel()
	intake := newStateIntake(t)
	for i, action := range statelessPullRequestActions {
		number := 6400 + i
		issue := seedHeadIssue(t, intake.ctx, intake.pool, number)
		intake.deliver(number, pullRequestStateEvent(issue, "opened", "open", number, "2026-11-23T21:39:22Z"))
		intake.deliver(number, pullRequestStateEvent(issue, "closed", "closed", number, "2026-11-23T21:58:13Z"))
		if closed := readHead(t, intake.ctx, intake.pool, "acme/widgets", number); closed.State != "closed" {
			t.Fatalf("after the close #%d is stored %q, want closed", number, closed.State)
		}
		intake.deliver(number, pullRequestStateEvent(issue, action, "closed", number, "2026-11-23T21:59:00Z"))
		stored := readHead(t, intake.ctx, intake.pool, "acme/widgets", number)
		if subjects := intake.subjects(issue); stored.State != "closed" || len(subjects) != 0 {
			t.Errorf("a %q event after the close stores #%d %q, and %s's head set holds %v: a closed pull request is a subject again",
				action, number, stored.State, issue, subjects)
		}
	}
}

func TestAReopenedPullRequestIsOpenAgain(t *testing.T) {
	t.Parallel()
	intake := newStateIntake(t)
	const number = 6457
	issue := seedHeadIssue(t, intake.ctx, intake.pool, number)
	step := func(action, state, updatedAt, want string, wantSubjects int) {
		t.Helper()
		intake.deliver(number, pullRequestStateEvent(issue, action, state, number, updatedAt))
		stored := readHead(t, intake.ctx, intake.pool, "acme/widgets", number)
		if subjects := intake.subjects(issue); stored.State != want || len(subjects) != wantSubjects {
			t.Fatalf("after the %s event #%d is stored %q and %s's head set holds %v, want %s and %d head(s)",
				action, number, stored.State, issue, subjects, want, wantSubjects)
		}
	}
	step("opened", "open", "2026-11-23T21:39:22Z", "open", 1)
	if _, err := intake.pool.Exec(intake.ctx, `update pull_request_heads set ci_read_sha = head_sha
		where repo = 'acme/widgets' and number = $1`, number); err != nil {
		t.Fatalf("stamp the initial head as read: %v", err)
	}
	step("closed", "closed", "2026-11-23T21:58:13Z", "closed", 0)
	step("labeled", "closed", "2026-11-23T21:59:00Z", "closed", 0)
	step("reopened", "open", "2026-11-23T22:05:00Z", "open", 1)
	var read *string
	if err := intake.pool.QueryRow(intake.ctx, `select ci_read_sha from pull_request_heads
		where repo = 'acme/widgets' and number = $1`, number).Scan(&read); err != nil || read != nil {
		t.Fatalf("CI read stamp after reopening the same head = %v, %v; want no stamp", read, err)
	}
	step("labeled", "open", "2026-11-23T22:06:00Z", "open", 1)
	step("closed", "closed", "2026-11-23T22:10:00Z", "closed", 0)
}

func TestAStateConflictAnEventCannotOrderIsSettledByAReadOfGitHub(t *testing.T) {
	t.Parallel()
	type event struct{ action, state, updatedAt string }
	for i, tc := range []struct {
		name   string
		events []event
		github string
	}{
		{
			name: "a label's copy from before a reopen, delivered after the reopen",
			events: []event{
				{"opened", "open", "2026-11-23T21:00:00Z"}, {"closed", "closed", "2026-11-23T21:05:00Z"},
				{"reopened", "open", "2026-11-23T21:10:00Z"}, {"labeled", "closed", "2026-11-23T21:10:00Z"},
			},
			github: "open",
		},
		{
			name: "a label's copy from before a close, delivered after the close",
			events: []event{
				{"opened", "open", "2026-11-23T21:00:00Z"},
				{"closed", "closed", "2026-11-23T21:10:00Z"}, {"labeled", "open", "2026-11-23T21:10:00Z"},
			},
			github: "closed",
		},
		{
			name:   "a close in the same second as the open, in order",
			events: []event{{"opened", "open", "2026-11-23T21:10:00Z"}, {"closed", "closed", "2026-11-23T21:10:00Z"}},
			github: "closed",
		},
		{
			name: "a label's copy with no event time from before a reopen, delivered after the reopen",
			events: []event{
				{"opened", "open", "2026-11-23T21:00:00Z"}, {"closed", "closed", "2026-11-23T21:05:00Z"},
				{"reopened", "open", "2026-11-23T21:10:00Z"}, {"labeled", "closed", ""},
			},
			github: "open",
		},
		{
			name: "a label's copy from before a close, delivered twice after the close",
			events: []event{
				{"opened", "open", "2026-11-23T21:00:00Z"}, {"closed", "closed", "2026-11-23T21:10:00Z"},
				{"labeled", "open", "2026-11-23T21:10:00Z"}, {"labeled", "open", "2026-11-23T21:10:00Z"},
			},
			github: "closed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			intake := newStateIntake(t)
			number := 6480 + i
			issue := seedHeadIssue(t, intake.ctx, intake.pool, number)
			for _, e := range tc.events {
				intake.deliver(number, pullRequestStateEvent(issue, e.action, e.state, number, e.updatedAt))
			}
			unsettled := readHead(t, intake.ctx, intake.pool, "acme/widgets", number)
			if subjects := intake.subjects(issue); unsettled.State != "open" || unsettled.CheckedAt != nil || len(subjects) != 1 {
				t.Fatalf("after the same-second conflict #%d is stored %q checked at %v and %s's head set holds %v, want open, unchecked and #%d",
					number, unsettled.State, unsettled.CheckedAt, issue, subjects, number)
			}
			intake.reconcileAnswering(issue, tc.github, "2026-11-23T21:10:00Z")
			settled := readHead(t, intake.ctx, intake.pool, "acme/widgets", number)
			wantSubjects := map[string]int{"open": 1, "closed": 0}[tc.github]
			wantRead := tc.github == "open"
			if subjects := intake.subjects(issue); settled.State != tc.github || (settled.CheckedAt != nil) != wantRead || len(subjects) != wantSubjects {
				t.Fatalf("after the reconcile #%d is stored %q checked at %v and %s's head set holds %v, want %s as GitHub answers, read %v, and %d head(s)",
					number, settled.State, settled.CheckedAt, issue, subjects, tc.github, wantRead, wantSubjects)
			}
		})
	}
}

func TestAMergedPullRequestStaysMerged(t *testing.T) {
	t.Parallel()
	intake := newStateIntake(t)
	const number = 6490
	issue := seedHeadIssue(t, intake.ctx, intake.pool, number)
	intake.deliver(number, pullRequestStateEvent(issue, "opened", "open", number, "2026-11-23T21:00:00Z"))
	intake.deliver(number, pullRequestStateEvent(issue, "closed", "merged", number, "2026-11-23T21:10:00Z"))
	stampLegacyAttributionRule(t, intake.ctx, intake.pool, "acme/widgets", number)
	merged := readHead(t, intake.ctx, intake.pool, "acme/widgets", number)
	earlierHead := pullRequestStateEvent(issue, "labeled", "open", number, "2026-11-23T21:10:00Z")
	earlierHead["pull_request"].(map[string]any)["head"].(map[string]any)["sha"] = "9b406e9cfc000000000000000000000000000000"
	intake.deliver(number, pullRequestStateEvent(issue, "closed", "closed", number, "2026-11-23T21:10:00Z"))
	intake.deliver(number, earlierHead)
	stored := readHead(t, intake.ctx, intake.pool, "acme/widgets", number)
	if stored.State != "merged" || stored.HeadSHA != merged.HeadSHA || stored.attributionRule != 0 ||
		stored.CheckedAt == nil || merged.CheckedAt == nil || !stored.CheckedAt.Equal(*merged.CheckedAt) {
		t.Fatalf("after copies from before the merge #%d is %q at %s, rule %d, checked at %v; want merged at %s, rule 0, checked at %v",
			number, stored.State, stored.HeadSHA, stored.attributionRule, stored.CheckedAt, merged.HeadSHA, merged.CheckedAt)
	}
	offered, err := ListStalePullRequestHeads(intake.ctx, intake.pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	if len(offered) != 1 || offered[0].Number != number {
		t.Fatalf("the reconcile is offered %+v, want #%d, a merged row an older rule judged", offered, number)
	}
}

func TestAMergeInTheRowsOwnSecondIsStoredMerged(t *testing.T) {
	t.Parallel()
	intake := newStateIntake(t)
	const number = 6495
	issue := seedHeadIssue(t, intake.ctx, intake.pool, number)
	intake.deliver(number, pullRequestStateEvent(issue, "opened", "open", number, "2026-11-23T21:00:00Z"))
	intake.deliver(number, pullRequestStateEvent(issue, "dequeued", "open", number, "2026-11-23T21:10:00Z"))
	intake.deliver(number, pullRequestStateEvent(issue, "closed", "merged", number, "2026-11-23T21:10:00Z"))
	stored := readHead(t, intake.ctx, intake.pool, "acme/widgets", number)
	merge := readMerge(t, intake.ctx, intake.pool, "acme/widgets", number)
	if want := fmt.Sprintf("%040x", 0xa0000+number); stored.State != "merged" || merge.mergeCommitSHA != want {
		t.Fatalf("a merge in the row's own second stores #%d %q with merge commit %q, want merged with %s",
			number, stored.State, merge.mergeCommitSHA, want)
	}
}

func TestAnEnvelopeWithNoStateStoresWhatItsActionSays(t *testing.T) {
	t.Parallel()
	intake := newStateIntake(t)
	const number = 6460
	issue := seedHeadIssue(t, intake.ctx, intake.pool, number)
	for _, event := range []struct{ action, state, updatedAt, want string }{
		{"opened", "open", "2026-11-23T21:39:22Z", "open"},
		{"closed", "closed", "2026-11-23T21:58:13Z", "closed"},
		{"reopened", "open", "2026-11-23T22:05:00Z", "open"},
	} {
		payload := envelopePayload(t, pullRequestStateEvent(issue, event.action, event.state, number, event.updatedAt))
		delete(payload, "state")
		intake.deliverPayload(number, payload)
		if stored := readHead(t, intake.ctx, intake.pool, "acme/widgets", number); stored.State != event.want {
			t.Fatalf("a %s envelope with no state stores #%d %q, want %s", event.action, number, stored.State, event.want)
		}
	}
}

func TestAGuessedStateLeavesTheRowUnreadForTheNextPass(t *testing.T) {
	t.Parallel()
	intake := newStateIntake(t)
	const number = 6465
	issue := seedHeadIssue(t, intake.ctx, intake.pool, number)
	intake.deliver(number, pullRequestStateEvent(issue, "opened", "open", number, "2026-11-23T21:00:00Z"))
	intake.deliver(number, pullRequestStateEvent(issue, "closed", "closed", number, "2026-11-23T21:10:00Z"))
	if closed := readHead(t, intake.ctx, intake.pool, "acme/widgets", number); closed.State != "closed" || closed.CheckedAt == nil {
		t.Fatalf("after the close #%d is %q checked at %v, want closed and read", number, closed.State, closed.CheckedAt)
	}
	for _, at := range []string{"2026-11-23T21:11:00Z", "2026-11-23T21:12:00Z"} {
		payload := envelopePayload(t, pullRequestStateEvent(issue, "labeled", "closed", number, at))
		delete(payload, "state")
		intake.deliverPayload(number, payload)
	}
	guessed := readHead(t, intake.ctx, intake.pool, "acme/widgets", number)
	if guessed.State != "open" || guessed.CheckedAt != nil {
		t.Fatalf("after two labels with no state #%d is %q checked at %v, want the guess open and unread",
			number, guessed.State, guessed.CheckedAt)
	}
	if reads := intake.reconcileAnswering(issue, "closed", "2026-11-23T21:12:00Z"); reads != 1 {
		t.Fatalf("the pass after the guess read #%d %d times, want once", number, reads)
	}
	if stored := readHead(t, intake.ctx, intake.pool, "acme/widgets", number); stored.State != "closed" {
		t.Fatalf("after the reconcile's pass #%d is stored %q, want closed", number, stored.State)
	}
	if reads := intake.reconcileAnswering(issue, "closed", "2026-11-23T21:12:00Z"); reads != 0 {
		t.Fatalf("the pass after that read #%d %d times, want none: the read stamped the row", number, reads)
	}
}

func TestAnOlderHeadInTheRowsOwnSecondLeavesTheRowUnread(t *testing.T) {
	t.Parallel()
	intake := newStateIntake(t)
	const number = 6475
	const at = "2026-11-23T21:10:00Z"
	issue := seedHeadIssue(t, intake.ctx, intake.pool, number)
	newer := fmt.Sprintf("%040x", number)
	intake.deliver(number, pullRequestStateEvent(issue, "synchronize", "open", number, at))
	if read := readHead(t, intake.ctx, intake.pool, "acme/widgets", number); read.HeadSHA != newer || read.CheckedAt == nil {
		t.Fatalf("after the newer copy #%d is at %s checked at %v, want %s and read", number, read.HeadSHA, read.CheckedAt, newer)
	}
	older := pullRequestStateEvent(issue, "synchronize", "open", number, at)
	older["pull_request"].(map[string]any)["head"].(map[string]any)["sha"] = "9b406e9cfc000000000000000000000000000000"
	intake.deliver(number, older)
	if stale := readHead(t, intake.ctx, intake.pool, "acme/widgets", number); stale.CheckedAt != nil {
		t.Fatalf("after the older copy of the same second #%d is at %s checked at %v, want it unread: its head cannot be ordered against the newer one",
			number, stale.HeadSHA, stale.CheckedAt)
	}
	if reads := intake.reconcileAnswering(issue, "open", at); reads != 1 {
		t.Fatalf("the pass after the older copy read #%d %d times, want once", number, reads)
	}
	if stored := readHead(t, intake.ctx, intake.pool, "acme/widgets", number); stored.HeadSHA != newer {
		t.Fatalf("after the first pass #%d is at %s, want GitHub's head %s", number, stored.HeadSHA, newer)
	}
	if reads := intake.reconcileAnswering(issue, "open", at); reads != 1 {
		t.Fatalf("the second pass read #%d %d times, want once: the first read disagreed with the older head in its own second", number, reads)
	}
	if stored := readHead(t, intake.ctx, intake.pool, "acme/widgets", number); stored.HeadSHA != newer || stored.CheckedAt == nil {
		t.Fatalf("after the second pass #%d is at %s checked at %v, want GitHub's head %s, read", number, stored.HeadSHA, stored.CheckedAt, newer)
	}
	if reads := intake.reconcileAnswering(issue, "open", at); reads != 0 {
		t.Fatalf("a third pass read #%d %d times, want none: the row settled at GitHub's head", number, reads)
	}
	intake.deliver(number, pullRequestStateEvent(issue, "labeled", "open", number, at))
	if again := readHead(t, intake.ctx, intake.pool, "acme/widgets", number); again.CheckedAt == nil {
		t.Fatalf("a copy of the same second at the head #%d holds left it unread, want the read kept", number)
	}
}

func TestARefusedEventCannotChangeAnotherPullsLifetime(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"closed", "synchronize"} {
		t.Run(action, func(t *testing.T) {
			intake := newStateIntake(t)
			const repo, number = "acme/widgets", 6487
			issue := seedHeadIssue(t, intake.ctx, intake.pool, number)
			intake.deliver(number, pullRequestStateEvent(issue, "opened", "open", number, "2026-11-23T21:00:00Z"))
			push := envelopePayload(t, pullRequestStateEvent(issue, "synchronize", "open", number, "2026-11-23T21:10:00Z"))
			former, current, other := sha("a"), sha("b"), sha("c")
			push["before"], push["head_sha"] = former, current
			intake.deliverPayload(number, push)
			checkLifetime := func(boundary string) {
				t.Helper()
				var gotHead, state string
				var stillOpen bool
				var formerHeads []string
				if err := intake.pool.QueryRow(intake.ctx, `select h.head_sha, h.state, h.closed_at is null,
					array(select f.head_sha from pull_request_former_heads f where f.repo = h.repo and f.number = h.number order by f.head_sha)
					from pull_request_heads h where h.repo = $1 and h.number = $2`, repo, number).
					Scan(&gotHead, &state, &stillOpen, &formerHeads); err != nil {
					t.Fatal(err)
				}
				if gotHead != current || state != "open" || !stillOpen || !slices.Equal(formerHeads, []string{former}) {
					t.Fatalf("%s: head=%s state=%s still open=%t former heads=%v, want %s open with only %s",
						boundary, gotHead, state, stillOpen, formerHeads, current, former)
				}
			}
			checkLifetime("before the conflicting event")
			blocked := envelopePayload(t, pullRequestStateEvent(issue, action, "open", number, "2026-11-23T21:20:00Z"))
			if action == "closed" {
				blocked["state"] = "closed"
			}
			blocked["pull_repository_id"], blocked["pull_request_id"] = "32", "0"
			blocked["before"], blocked["head_sha"] = other, sha("d")
			intake.deliverPayload(number, blocked)
			checkLifetime("after the conflicting event")
		})
	}
}

func TestAnIssueThatTwoEventsOfOneSecondDisputeIsSettledByAReadOfGitHub(t *testing.T) {
	t.Parallel()
	intake := newStateIntake(t)
	const number = 6476
	const at = "2026-11-23T21:10:00Z"
	first, last := seedHeadIssue(t, intake.ctx, intake.pool, number), seedHeadIssue(t, intake.ctx, intake.pool, number+1)
	want := func(step, issue string, read bool) {
		t.Helper()
		row := readHead(t, intake.ctx, intake.pool, "acme/widgets", number)
		if creditedTo(row.IssueKey) != issue || (row.CheckedAt != nil) != read {
			t.Errorf("after %s #%d is credited to %q, read %t; want %q, read %t", step, number, creditedTo(row.IssueKey), row.CheckedAt != nil, issue, read)
		}
	}
	intake.deliver(number, pullRequestStateEvent(last, "edited", "open", number, at))
	want("the last edit of the second", last, true)
	intake.deliver(number, pullRequestStateEvent(last, "labeled", "open", number, at))
	want("another event of that second with the same title", last, true)
	intake.deliver(number, pullRequestStateEvent(first, "edited", "open", number, at))
	want("the first edit of the second, which arrives late", first, false)
	for _, reads := range []int32{1, 0} {
		if got := intake.reconcileAnswering(last, "open", at); got != reads {
			t.Errorf("a pass read #%d %d times, want %d", number, got, reads)
		}
		want("the pass", last, true)
	}
}

func TestAReadInTheRowsOwnSecondThatDisagreesLeavesTheRowUnread(t *testing.T) {
	t.Parallel()
	intake := newStateIntake(t)
	const number, merged = 6485, 6486
	const at = "2026-11-23T21:20:00Z"
	issue := seedHeadIssue(t, intake.ctx, intake.pool, number)
	intake.deliver(number, pullRequestStateEvent(issue, "opened", "open", number, "2026-11-23T21:00:00Z"))
	opened := envelopePayload(t, pullRequestStateEvent(issue, "opened", "open", merged, "2026-11-23T21:00:00Z"))
	opened["pull_repository_id"], opened["pull_request_id"] = "31", strconv.Itoa(merged)
	intake.deliverPayload(merged, opened)
	intake.deliver(number, pullRequestStateEvent(issue, "closed", "closed", number, at))
	finalized := envelopePayload(t, pullRequestStateEvent(issue, "closed", "merged", merged, at))
	finalized["pull_repository_id"], finalized["pull_request_id"] = "31", strconv.Itoa(merged)
	intake.deliverPayload(merged, finalized)
	requirePullProviderIDs(t, intake.ctx, intake.pool, "acme/widgets", merged, 31, merged)
	second := time.Date(2026, 11, 23, 21, 20, 0, 0, time.UTC)
	readAt := time.Now()
	for _, pull := range []int{number, merged} {
		if err := UpsertPullRequestHead(intake.ctx, intake.pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: pull, HeadSHA: fmt.Sprintf("%040x", pull), HeadRef: "legion/" + issue,
			BaseRef: "main", State: "open", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
			EventAt: &second, CheckedAt: &readAt,
		}); err != nil {
			t.Fatalf("write the stale read of #%d: %v", pull, err)
		}
	}
	if stale := readHead(t, intake.ctx, intake.pool, "acme/widgets", number); stale.CheckedAt != nil {
		t.Fatalf("after a read of the close's own second that says open #%d is %q checked at %v, want it unread", number, stale.State, stale.CheckedAt)
	}
	if kept := readHead(t, intake.ctx, intake.pool, "acme/widgets", merged); kept.State != "merged" {
		t.Fatalf("after a read that says open #%d is stored %q, want merged: a merge is final", merged, kept.State)
	}
	if reads := intake.reconcileAnswering(issue, "closed", at); reads != 1 {
		t.Fatalf("the pass after the stale read read %d pull requests, want #%d once", reads, number)
	}
	if stored := readHead(t, intake.ctx, intake.pool, "acme/widgets", number); stored.State != "closed" {
		t.Fatalf("after the pass #%d is %q, want closed", number, stored.State)
	}
	if subjects := intake.subjects(issue); slices.Contains(subjects, number) {
		t.Fatalf("%s's head set holds %v after the pass, want #%d gone", issue, subjects, number)
	}
	if reads := intake.reconcileAnswering(issue, "closed", at); reads != 0 {
		t.Fatalf("a second pass read %d pull requests, want none: a closed row is read no more", reads)
	}
}

func TestAReadInTheRowsOwnSecondThatSaysMergedStampsTheRow(t *testing.T) {
	t.Parallel()
	intake := newStateIntake(t)
	const number = 6487
	const at = "2026-11-23T21:30:00Z"
	issue := seedHeadIssue(t, intake.ctx, intake.pool, number)
	intake.deliver(number, pullRequestStateEvent(issue, "synchronize", "open", number, at))
	if open := readHead(t, intake.ctx, intake.pool, "acme/widgets", number); open.State != "open" || open.CheckedAt == nil {
		t.Fatalf("after the push #%d is %q checked at %v, want open and read", number, open.State, open.CheckedAt)
	}
	second := time.Date(2026, 11, 23, 21, 30, 0, 0, time.UTC)
	readAt := time.Now()
	if err := UpsertPullRequestHead(intake.ctx, intake.pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: fmt.Sprintf("%040x", number), HeadRef: "legion/" + issue,
		BaseRef: "main", State: "merged", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
		EventAt: &second, CheckedAt: &readAt, MergeCommitSHA: "6487000000000000000000000000000000006487", MergedAt: &second,
	}); err != nil {
		t.Fatalf("write the read that says #%d merged: %v", number, err)
	}
	if stored := readHead(t, intake.ctx, intake.pool, "acme/widgets", number); stored.State != "merged" || stored.CheckedAt == nil {
		t.Fatalf("after a read of the push's own second that says merged #%d is %q checked at %v, want merged and read",
			number, stored.State, stored.CheckedAt)
	}
	if reads := intake.reconcileAnswering(issue, "closed", at); reads != 0 {
		t.Fatalf("the pass after the read read %d pull requests, want none: the merge is stamped", reads)
	}
}

func TestTheReconcileClosesAClosedPullRequestStoredOpen(t *testing.T) {
	t.Parallel()
	intake := newStateIntake(t)
	const number = 6470
	issue := seedHeadIssue(t, intake.ctx, intake.pool, number)
	eventAt := time.Date(2026, 11, 23, 21, 59, 0, 0, time.UTC)
	if err := UpsertPullRequestHead(intake.ctx, intake.pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: fmt.Sprintf("%040x", number), HeadRef: "legion/" + issue,
		BaseRef: "main", State: "open", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
		EventAt: &eventAt,
	}); err != nil {
		t.Fatalf("store #%d open: %v", number, err)
	}
	if subjects := intake.subjects(issue); len(subjects) != 1 {
		t.Fatalf("before the reconcile %s's head set holds %v, want #%d", issue, subjects, number)
	}
	intake.reconcileAnswering(issue, "closed", "2026-11-23T21:59:00Z")
	stored := readHead(t, intake.ctx, intake.pool, "acme/widgets", number)
	if subjects := intake.subjects(issue); stored.State != "closed" || len(subjects) != 0 {
		t.Fatalf("after the reconcile #%d is stored %q and %s's head set holds %v, want it closed and none", number, stored.State, issue, subjects)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheIntakesStoreNoEventWithoutTheAppTheReconcileReadsWith(t *testing.T) {
	t.Parallel()
	connected := false
	stop, err := startIntakes(t.Context(), tuningFor(t), IntakeDeps{
		Connect: func(string) (*envoybustest.Client, error) {
			connected = true
			return nil, errors.New("an intake connected with no GitHub App client")
		},
		Attributor: NewAttributor(),
	})
	if err != nil || connected {
		t.Fatalf("startIntakes with no GitHub App client: connected %v, error %v; want it idle", connected, err)
	}
	stop()
}
