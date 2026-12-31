package mergewindow_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

// fixedRules answers rules that require the check required alone, of the Version required, and
// records the rules it read as the production reader does (delivery.RecordBranchRules).
type fixedRules struct{ required string }

func (f fixedRules) ReadBranchRules(_ context.Context, _, branch string) (mergewindow.GitHubReadinessRules, error) {
	return mergewindow.GitHubReadinessRules{Ref: branch, Required: []string{f.required},
		Checks: mergewindow.BranchRules{Read: true, Version: f.required}}, nil
}

func (fixedRules) RecordBranchRules(ctx context.Context, tx pgx.Tx, repo, branch string, rules mergewindow.GitHubReadinessRules, started time.Time) error {
	return delivery.RecordBranchRules(ctx, tx, repo, branch, rules, started)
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

// A ruleset wake holds the repository's row from before it writes its fence until it commits. A
// record of the rules that meets such a wake waits for it, then reads its fence: a read that
// started after the wake, within its settle margin, keeps the recorded rules unread. The wake is the
// intake's own (delivery.ApplyWindowEnvelope): an earlier wake, past its margin, leaves the
// repository's fence row, and the test holds that row, which stops the next wake at its fence with
// the repository's row locked.
//
// Fails where the record's update waits for the row with no lock taken before it: the update then
// judges the margin by a snapshot taken before the wake committed, which holds only the earlier
// fence, and marks the rules read.
func TestARulesRecordWaitsForARulesetWakeThatHoldsTheRepository(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	ctx := t.Context()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Exec(`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, reviews_read)
		values ($1, 'main', 'base', '{ci-ok}', now(), true)
		on conflict (repo) do update set default_branch = 'main', required_checks = '{ci-ok}', reviews_read = true`, mergewindowtest.Repo)
	h.DeliverRuleset(false)
	h.SettleRulesetWake()
	e := replica(h.Evaluator)
	e.Rules = fixedRules{"new-check"}
	fence, err := h.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fence.Rollback(context.WithoutCancel(ctx)) }()
	held, err := fence.Exec(ctx, `select from merge_window_readiness_policy_fences where repo = $1 and ruleset_id = $2 for update`,
		mergewindowtest.Repo, mergewindow.RulesetWakeFenceID)
	if err != nil {
		t.Fatal(err)
	}
	if held.RowsAffected() != 1 {
		t.Fatalf("setup: the test holds %d fence rows of the earlier wake, want one", held.RowsAffected())
	}
	woken := make(chan error, 1)
	go func() {
		woken <- delivery.ApplyWindowEnvelope(ctx, h.Store.Pool, []string{mergewindowtest.Repo}, h.RulesetDelivery(false))
	}()
	queued := testwait.Until(t, "the ruleset wake to queue behind the held fence row, or to answer (the count of waiters)", func() (int, bool) {
		if len(woken) > 0 {
			return 0, true
		}
		n, err := storetest.LockWaiters(ctx, fence)
		if err != nil {
			t.Fatal(err)
		}
		return n, n > 0
	})
	if queued == 0 {
		t.Fatalf("setup: the ruleset wake answered without waiting for the held fence row: %v", <-woken)
	}
	read := make(chan mergewindow.Snapshot, 1)
	go func() {
		read <- e.ReadBranchRules(ctx, mergewindowtest.Repo, mergewindow.Snapshot{DefaultBranch: "main"})
	}()
	waiting := testwait.Until(t, "the record of the rules to queue behind the wake, or to answer (the count of waiters behind the held row)", func() (int, bool) {
		if len(read) > 0 {
			return 0, true
		}
		n, err := storetest.LockWaiters(ctx, fence)
		if err != nil {
			t.Fatal(err)
		}
		return n, n > queued
	})
	if waiting <= queued {
		t.Fatal("setup: the record of the rules answered without waiting for the wake that holds the repository's row")
	}
	if err := fence.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the ruleset wake after the test lets its fence through", woken); err != nil {
		t.Fatalf("the ruleset wake: %v", err)
	}
	testwait.Receive(t, "the read of the rules after the wake commits", read)
	var required []string
	var reviewsRead bool
	if err := h.Store.Pool.QueryRow(ctx, `select required_checks, reviews_read from merge_window_repositories where repo = $1`,
		mergewindowtest.Repo).Scan(&required, &reviewsRead); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(required, []string{"new-check"}) {
		t.Fatalf("setup: the record that waited for the wake recorded the required checks %v, want [new-check]", required)
	}
	if reviewsRead {
		t.Fatal("a record of rules read within the settle margin of a ruleset wake it waited for marked them read")
	}
}
