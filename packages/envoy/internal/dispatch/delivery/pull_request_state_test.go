package delivery

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// These are the cases of #6055's pull_request_state_test.go that hold under this design, where
// the intake writes no state of an envelope's: each `pull_request` envelope only names the pull
// request, and the head row is GitHub's answer to a read of it (recordPullRequestHead). GitHub's
// answer before each event is set on the fake, as GitHub holds the pull request after that event.

// stateEvent records the head of one `pull_request` event of issue's pull request number, after
// GitHub has moved the pull request to state ("open" or "closed") at updatedAt. Its head is
// fmt.Sprintf("%040x", number) on the issue's branch.
func stateEvent(t *testing.T, intake *Intake, github *githubPulls, issue, action, state string, number int, updatedAt time.Time) {
	t.Helper()
	head, branch, body := fmt.Sprintf("%040x", number), "legion/"+issue, "Dispatch: "+issue
	github.set("acme/widgets", number, state, head, branch, body, updatedAt)
	if _, err := intake.recordPullRequestHead(t.Context(), prEnvelope("acme/widgets", number, action, head, branch, body, updatedAt), number); err != nil {
		t.Fatalf("record the %s event of #%d: %v", action, number, err)
	}
}

// stateSubjects is the pull requests issue's head set holds (HeadsAttributedTo, which the results
// route reads): the subjects of its `before_merge` checks.
func stateSubjects(t *testing.T, intake *Intake, issue string) []int {
	t.Helper()
	heads, err := unrenamed().HeadsAttributedTo(t.Context(), intake.pool, issue, HeadAnswers{})
	if err != nil {
		t.Fatalf("HeadsAttributedTo(%s): %v", issue, err)
	}
	numbers := make([]int, 0, len(heads))
	for _, head := range heads {
		numbers = append(numbers, head.Number)
	}
	return numbers
}

// A pull request reopened after a close is open again, and its issue's head set holds it again:
// the state is GitHub's at each event, so a close never freezes a row. A label after the reopen
// keeps it open, and a second close closes it again.
func TestAReopenedPullRequestIsOpenAgain(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	const number = 6457
	issue := seedHeadIssue(t, ctx, pool, number)
	fake := newFakeGitHub(t)
	github := serveGitHubPulls(t, fake, "acme/widgets")
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, unrenamed())
	for _, step := range []struct {
		action, state string
		updatedAt     time.Time
		want          string
		wantSubjects  int
	}{
		{"opened", "open", time.Date(2026, 11, 23, 21, 39, 22, 0, time.UTC), "open", 1},
		{"closed", "closed", time.Date(2026, 11, 23, 21, 58, 13, 0, time.UTC), "closed", 0},
		{"labeled", "closed", time.Date(2026, 11, 23, 21, 59, 0, 0, time.UTC), "closed", 0},
		{"reopened", "open", time.Date(2026, 11, 23, 22, 5, 0, 0, time.UTC), "open", 1},
		{"labeled", "open", time.Date(2026, 11, 23, 22, 6, 0, 0, time.UTC), "open", 1},
		{"closed", "closed", time.Date(2026, 11, 23, 22, 10, 0, 0, time.UTC), "closed", 0},
	} {
		stateEvent(t, intake, github, issue, step.action, step.state, number, step.updatedAt)
		stored := readHead(t, unrenamed(), ctx, pool, "acme/widgets", number)
		if subjects := stateSubjects(t, intake, issue); stored.State != step.want || len(subjects) != step.wantSubjects {
			t.Fatalf("after the %s event #%d is stored %q and %s's head set holds %v, want %s and %d head(s)",
				step.action, number, stored.State, issue, subjects, step.want, step.wantSubjects)
		}
	}
}

// A merge whose event shares its second with the row's is stored merged, with its merge commit:
// an event of the stored answer's own second is read again (headReadCovers), and GitHub's answer
// to that later read says merged. The merge queue's `dequeued` and then the merge in one second
// is one such pair.
func TestAMergeInTheRowsOwnSecondIsStoredMerged(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	const number = 6495
	issue := seedHeadIssue(t, ctx, pool, number)
	fake := newFakeGitHub(t)
	github := serveGitHubPulls(t, fake, "acme/widgets")
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, unrenamed())
	opened, second := time.Date(2026, 11, 23, 21, 0, 0, 0, time.UTC), time.Date(2026, 11, 23, 21, 10, 0, 0, time.UTC)
	stateEvent(t, intake, github, issue, "opened", "open", number, opened)
	stateEvent(t, intake, github, issue, "dequeued", "open", number, second)
	want := fmt.Sprintf("%040x", 0xa0000+number)
	github.merge(number)
	github.mu.Lock()
	github.pulls[number]["merge_commit_sha"], github.pulls[number]["merged_at"] = want, second.Format(time.RFC3339)
	github.mu.Unlock()
	head, branch, body := fmt.Sprintf("%040x", number), "legion/"+issue, "Dispatch: "+issue
	merged := prEnvelope("acme/widgets", number, "closed", head, branch, body, second)
	merged["merged"] = "true"
	if _, err := intake.recordPullRequestHead(ctx, merged, number); err != nil {
		t.Fatalf("record the merge of #%d: %v", number, err)
	}
	stored := readHead(t, unrenamed(), ctx, pool, "acme/widgets", number)
	merge := readMerge(t, ctx, pool, "acme/widgets", number)
	if stored.State != "merged" || merge.mergeCommitSHA != want {
		t.Fatalf("a merge in the row's own second stores #%d %q with merge commit %q, want merged with %s",
			number, stored.State, merge.mergeCommitSHA, want)
	}
}

// A row that holds a closed pull request as open, as an event before this build could leave one,
// is closed at the reconcile's next read of it, and its issue's head set lets it go: the reconcile
// reads every open row again (ListStalePullRequestHeads) and stores the state GitHub answers.
func TestTheReconcileClosesAClosedPullRequestStoredOpen(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	const number = 6470
	issue := seedHeadIssue(t, ctx, pool, number)
	head, branch, body := fmt.Sprintf("%040x", number), "legion/"+issue, "Dispatch: "+issue
	stale, eventAt := time.Now().Add(-10*time.Minute), time.Date(2026, 11, 23, 21, 59, 0, 0, time.UTC)
	if err := unrenamed().UpsertPullRequestHead(ctx, pool, PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: head, HeadRef: branch, BaseRef: "main", State: "open",
		EventAt: &eventAt, CheckedAt: &stale, Texts: &PullRequestTexts{HeadRepo: "acme/widgets", BaseRef: "main",
			Body: body, CommitMessages: []string{}, MessagesRead: true},
	}); err != nil {
		t.Fatalf("store #%d open: %v", number, err)
	}
	fake := newFakeGitHub(t)
	github := serveGitHubPulls(t, fake, "acme/widgets")
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, unrenamed())
	if subjects := stateSubjects(t, intake, issue); len(subjects) != 1 {
		t.Fatalf("before the reconcile %s's head set holds %v, want #%d", issue, subjects, number)
	}
	github.set("acme/widgets", number, "closed", head, branch, body, eventAt)
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), unrenamed()).runOnce(ctx)
	stored := readHead(t, unrenamed(), ctx, pool, "acme/widgets", number)
	if subjects := stateSubjects(t, intake, issue); stored.State != "closed" || len(subjects) != 0 {
		t.Fatalf("after the reconcile #%d is stored %q and %s's head set holds %v, want it closed and none", number, stored.State, issue, subjects)
	}
}

// The intakes read every pull request an envelope names from GitHub with the GitHub App client the
// reconcile reads with (startIntakes, Reconcile.HasApp; cmd/dispatch hands both the same one), so a
// deployment with no App key starts no intake: it connects to nothing and stores no event's pull
// request, and its reconcile says it has no App either.
func TestTheIntakesStoreNoEventWithoutTheAppTheReconcileReadsWith(t *testing.T) {
	t.Parallel()
	connected := false
	stop, err := startIntakes(t.Context(), tuningFor(t), func(string) (*bus.Client, error) {
		connected = true
		return nil, errors.New("an intake connected with no GitHub App client")
	}, nil, IntakeLeases{}, nil, nil, nil, nil, unrenamed())
	if err != nil || connected {
		t.Fatalf("startIntakes with no GitHub App client: connected %v, error %v; want it idle", connected, err)
	}
	stop()
	if NewReconcile(nil, nil, nil, unrenamed()).HasApp() {
		t.Fatalf("a reconcile with no GitHub App client says it has the App")
	}
}
