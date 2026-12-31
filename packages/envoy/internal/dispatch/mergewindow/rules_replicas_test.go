package mergewindow_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A replica whose read of the rules failed waits before it reads them again, and decides nothing
// while it waits: another replica that read the rules since may have decided under them, and the
// waiting replica's unread rules say nothing that decision does not know. At the stored time it
// reads them again.
//
// Fails where the waiting replica decides its pull requests unread over the decision another
// replica made under the rules it read after the failure.
func TestARulesReadBackoffOfOneReplicaKeepsAnotherReplicasDecision(t *testing.T) {
	t.Parallel()
	h, head := readyUnderRules(t)
	failing, reading := h.Evaluator, replica(h.Evaluator)
	h.Pass()
	requireReady(t, h, head)
	h.GitHub.FailRulesReads(1, http.StatusServiceUnavailable)
	start := h.Clock.Now()
	failing.Pass(t.Context())
	if got := lastDecision(t, h); got.verdict != "unread" {
		t.Fatalf("setup: after a failed read of the rules #1's decision is %+v, want unread", got)
	}
	reading.Pass(t.Context())
	decided := lastDecision(t, h)
	if decided.verdict != "free" {
		t.Fatalf("setup: the replica that read the rules decided %+v, want #1 free", decided)
	}
	reads, _ := h.GitHub.RulesReads()
	// The harness's clock runs with the wall clock: the pass starts from the time the failed pass
	// started, so it runs before the stored time however long the passes took.
	h.Clock.Set(start)
	failing.Pass(t.Context())
	if again, _ := h.GitHub.RulesReads(); again != reads {
		t.Fatalf("the replica read the rules %d times before its stored time, want none", again-reads)
	}
	if got := lastDecision(t, h); got != decided {
		t.Fatalf("the replica that waits to read the rules again decided %+v over the other replica's %+v", got, decided)
	}
}

// fixedRules answers rules that require the check required alone, of the Version required.
type fixedRules struct{ required string }

func (f fixedRules) ReadBranchRules(_ context.Context, _, branch string) (mergewindow.GitHubReadinessRules, error) {
	return mergewindow.GitHubReadinessRules{Ref: branch, Required: []string{f.required},
		Checks: mergewindow.BranchRules{Read: true, Version: f.required}}, nil
}

// A decision records the rules it read on the repository's row, where the intake reads which checks
// are required. A holder of the window's lease that lost it records nothing: its late read would
// replace the rules its successor recorded.
//
// Fails where the record of the rules is not fenced by the generation of the lease.
func TestARulesRecordOfAHolderThatLostTheLeaseKeepsItsSuccessorsRules(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	ctx := t.Context()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Exec(`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do update set default_branch = 'main'`, mergewindowtest.Repo)
	former, successor := replica(h.Evaluator), replica(h.Evaluator)
	former.Rules, successor.Rules = fixedRules{"former-check"}, fixedRules{"successor-check"}
	formerFence, err := duty.AdvanceGeneration(ctx, h.Store.Pool, "merge-window")
	if err != nil {
		t.Fatal(err)
	}
	formerCtx, endFormer := duty.WithFence(ctx, formerFence)
	defer endFormer()
	successorFence, err := duty.AdvanceGeneration(ctx, h.Store.Pool, "merge-window")
	if err != nil {
		t.Fatal(err)
	}
	successorCtx, endSuccessor := duty.WithFence(ctx, successorFence)
	defer endSuccessor()
	recorded := func() []string {
		t.Helper()
		var required []string
		if err := h.Store.Pool.QueryRow(ctx, `select required_checks from merge_window_repositories where repo = $1`,
			mergewindowtest.Repo).Scan(&required); err != nil {
			t.Fatal(err)
		}
		return required
	}
	successor.ReadBranchRules(successorCtx, mergewindowtest.Repo, mergewindow.Snapshot{DefaultBranch: "main"})
	if got := recorded(); !slices.Equal(got, []string{"successor-check"}) {
		t.Fatalf("control: the successor recorded the required checks %v, want [successor-check]", got)
	}
	former.ReadBranchRules(formerCtx, mergewindowtest.Repo, mergewindow.Snapshot{DefaultBranch: "main"})
	if got := recorded(); !slices.Equal(got, []string{"successor-check"}) {
		t.Fatalf("the former holder's late read recorded the required checks %v over its successor's [successor-check]", got)
	}
}
