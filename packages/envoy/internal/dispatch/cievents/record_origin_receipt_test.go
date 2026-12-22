package cievents

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// uncoveredReceipt writes a receipt of kind for context at sha whose copy no applied delivery
// answers, so ci_receipt_uncovered holds it.
func uncoveredReceipt(t *testing.T, pool *store.Pool, sha, kind, context, delivery string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt,
		delivery_guid, stream_epoch, raw_seq, received_at) values (lower($1), 1, $2, $3, 0, $4, 0, $5, $6, 10, now())`,
		testRepo, sha, kind, context, delivery, testEpoch); err != nil {
		t.Fatal(err)
	}
}

// namedRunAt is a completed success check run of run named name, whose suite GitHub created at
// created.
func namedRunAt(t *testing.T, run testRun, name string, created time.Time, seq uint64) Message {
	t.Helper()
	return delivery(t, recorded(t, "completed", run, func(_, checkRun map[string]any) {
		checkRun["name"] = name
		checkRun["started_at"] = created.Format(time.RFC3339Nano)
		checkRun["check_suite"].(map[string]any)["created_at"] = created.Format(time.RFC3339Nano)
	}), seq)
}

// A receipt of a commit status whose copy Dispatch has not applied holds only that status: its gap
// is a status's (Gap.FromStatus), so the check selection's view (Head.Checks) leaves it out and a
// check run of the same name still decides, while the merge window's input (Head.Statuses) serves no
// status of the context until the receipt is answered. A receipt of a check run, whose context names
// no status, holds the head for its own sake and stays in the view.
//
// Mutant: the receipt's gap left unmarked (the view keeps the status receipt; fails).
func TestAStatusReceiptHoldsOnlyItsStatus(t *testing.T) {
	pool, _ := testPool(t)
	late := time.Now().UTC().Add(-time.Minute)
	sha := headSHA(80)
	statusAt(t, pool, sha, "build", 800, late, 2)
	applyEach(t, pool, namedRunAt(t, testRun{id: 801, suite: 8010, sha: sha, repo: testRepo}, "build", late, 3))
	uncoveredReceipt(t, pool, sha, contracts.GithubStatusKind, "build", "receipt-status")
	head := readHead(t, pool, testRepo, sha)
	held := slices.IndexFunc(head.Missing, func(gap Gap) bool { return gap.Reason == GapCICopyNotApplied && gap.Name == "build" })
	if held < 0 || !head.Missing[held].FromStatus {
		t.Fatalf("the status receipt's gap is missing or not a status's: %+v", head.Missing)
	}
	if slices.ContainsFunc(head.Statuses, func(status cievidence.Status) bool { return status.Context == "build" }) {
		t.Errorf("the merge window's input serves the status of build while its receipt is unanswered: %+v", head.Statuses)
	}
	if slices.ContainsFunc(head.Checks().Touching("build"), func(gap Gap) bool { return gap.Reason == GapCICopyNotApplied }) {
		t.Errorf("the check-only view keeps the status receipt's gap on build: %+v", head.Checks().Touching("build"))
	}
	input, _ := SelectionInput(head, DispatchChecks{})
	if reason, touched := input.Unread("build", 0); touched && strings.Contains(reason, "whose copy Dispatch has not applied") {
		t.Errorf("build, a passing check run beside a status receipt, reads unread for %q", reason)
	}

	byRun := headSHA(81)
	applyEach(t, pool, namedRunAt(t, testRun{id: 811, suite: 8110, sha: byRun, repo: testRepo}, "build", late, 4))
	uncoveredReceipt(t, pool, byRun, contracts.GithubCheckRun, "", "receipt-run")
	other := readHead(t, pool, testRepo, byRun)
	if !slices.ContainsFunc(other.Checks().Touching("build"), func(gap Gap) bool { return gap.Reason == GapCICopyNotApplied && !gap.FromStatus }) {
		t.Errorf("a check run's receipt does not hold the check-only view: %+v", other.Missing)
	}
}
