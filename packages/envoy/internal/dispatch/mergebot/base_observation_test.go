package mergebot_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestMergeBotReadySurvivesMainMovingAfterThePullRequestPush(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := newBotWindow(t, mergebot.ModePrint)
	base := w.h.Origin.SHA("main")

	nextBase := w.h.Commit(base, "main adds an unrelated file", map[string]string{"base-advance.txt": "main\n"})
	w.h.PushMain(base, nextBase)
	w.h.Reconcile()
	w.h.Pass()
	w.bot.Step(t.Context())
	groups := w.groups(t)
	if len(groups) != 1 || !slices.Equal(botMembers(groups[0]), []int{1}) || groups[0].BaseSHA != nextBase || len(groups[0].LeftOut) != 0 {
		t.Fatalf("after main moved, groups = %+v; want ready #1 on current main, %s", groups, nextBase)
	}

	// The pushed head is judged independently after main moved.
	nextHead := w.h.Commit(w.head, "push another change to the pull request", map[string]string{"p.txt": "p2\n"})
	w.h.Push(1, nextHead)
	w.h.Approve(1, nextHead)
	w.h.CI.Failed(nextHead, "pr-title", "private-names")
	w.h.Settle(1, nextHead)
	w.h.Reconcile()
	w.h.Pass()
	w.bot.Step(t.Context())
	groups = w.groups(t)
	if last := groups[len(groups)-1]; len(last.Members) != 1 || last.Members[0].Number != 1 || last.Members[0].Head != nextHead || len(last.LeftOut) != 0 {
		t.Fatalf("after the pull request was pushed, last group = %+v; want ready #1 at %s", last, nextHead)
	}
}

func TestMergeBotDoesNotReuseAnAffirmativeReadAfterTheBaseMoves(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModePrint)
	w.h.Pass()
	w.bot.Step(t.Context())
	if got := w.groups(t); len(got) != 1 || !slices.Equal(botMembers(got[0]), []int{1}) {
		t.Fatalf("control: the original head and base were not admitted: %+v", got)
	}

	var old mergewindow.GitHubReadiness
	if err := w.h.Store.Pool.QueryRow(t.Context(), `select github_readiness from pull_request_window_facts
		where repo=$1 and number=1`, mergewindowtest.Repo).Scan(&old); err != nil {
		t.Fatal(err)
	}
	base := w.h.Origin.SHA("main")
	nextBase := w.h.Commit(base, "main adds a file", map[string]string{"main.txt": "main\n"})
	w.h.PushMain(base, nextBase)
	w.h.Reconcile()
	// Keep the affirmative payload from the old base despite the later write
	// to the same subject. A reader that uses only its head and branch name
	// will mistake that payload for a current observation.
	w.h.Exec(`update pull_request_window_facts set github_readiness=$2 where repo=$1 and number=1`, mergewindowtest.Repo, old)
	w.h.Exec(`update pull_request_window_facts set cross_repository=false, updated_at=clock_timestamp()
		where repo=$1 and number=1`, mergewindowtest.Repo)
	w.h.Pass()
	w.bot.Step(t.Context())
	groups := w.groups(t)
	if len(groups) != 2 || groups[1].BaseSHA != nextBase || len(groups[1].Members) != 0 {
		t.Fatalf("the old base's affirmative read was used after the base moved: %+v", groups)
	}

	w.h.ReadGitHubSweep()
	w.h.Pass()
	w.bot.Step(t.Context())
	if got := w.groups(t); len(got) != 3 || got[2].BaseSHA != nextBase || !slices.Equal(botMembers(got[2]), []int{1}) {
		t.Fatalf("a fresh observation on the current base did not restore admission: %+v", got)
	}
}

func TestAnotherEvaluatorCannotRenewGitHubCoverageWithAnOrdinaryRead(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModePrint)
	w.h.Pass()
	w.bot.Step(t.Context())
	if got := w.groups(t); len(got) != 1 || !slices.Equal(botMembers(got[0]), []int{1}) {
		t.Fatalf("control: initial coverage did not admit the head: %+v", got)
	}

	// Age only the GitHub sweep. Wall time remains current, so a mistaken
	// renewal by the ordinary reconcile would make coverage usable again.
	w.h.Exec(`update merge_window_repositories set complete_read_at=null, github_readiness_complete_at=$2 where repo=$1`,
		mergewindowtest.Repo, w.h.Clock.Now().Add(-mergewindow.GitHubReadBound-time.Minute))
	reconcile := delivery.NewWindowReconcile(w.h.Store.Pool, w.h.GitHubClient(), w.h.CI, []string{mergewindowtest.Repo}, nil).
		WithEventFeed(delivery.CaughtUpWindowEventFeed())
	if err := reconcile.Repair(t.Context()); err != nil {
		t.Fatal(err)
	}
	var ordinaryRead *time.Time
	if err := w.h.Store.Pool.QueryRow(t.Context(), `select complete_read_at from merge_window_repositories where repo=$1`, mergewindowtest.Repo).
		Scan(&ordinaryRead); err != nil || ordinaryRead == nil {
		t.Fatalf("control: the ordinary reconcile did not record a complete read: %v, %v", ordinaryRead, err)
	}
	w.h.Evaluator.Build = "another release"
	w.mu.Lock()
	w.failing = true
	w.mu.Unlock()
	w.h.Pass()
	w.bot.Step(t.Context())
	w.requireHooked(t, "the new evaluator's pass", 2)
	if got := w.groups(t); len(got) != 1 {
		t.Fatalf("the new evaluator recorded a group from expired coverage: %+v", got)
	}

	w.h.ReadGitHubSweep()
	w.h.Pass()
	w.bot.Step(t.Context())
	if got := w.groups(t); len(got) != 2 || len(got[1].Members) != 0 ||
		len(got[1].LeftOut) != 1 || got[1].LeftOut[0].Reason != mergebot.LeftOutIssueResultsNotPassed {
		t.Fatalf("a complete GitHub sweep did not restore the result recheck: %+v", got)
	}
}
