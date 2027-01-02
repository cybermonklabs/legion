package cireport

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	oldHead = "2222222222222222222222222222222222222222"
	group   = "3333333333333333333333333333333333333333"
	merge   = "4444444444444444444444444444444444444444"
)

// Decide answers checkID at revision from the reports of basis alone, with the list that they
// declare (FoldDeclarations of that one basis), as the callers of Evidence.Decide do for a basis
// with no older head.
func Decide(ctx context.Context, q Querier, issueKey, checkID string, revision int, basis Basis) (Answer, error) {
	evidence, err := ReadEvidence(ctx, q, issueKey, basis)
	if err != nil {
		return Answer{}, err
	}
	return evidence.Decide(checkID, revision, FoldDeclarations([]Evidence{evidence})[checkID]), nil
}

// SelectDeclarations reads each of candidates, newest first, and folds their lists
// (FoldDeclarations).
func SelectDeclarations(ctx context.Context, q Querier, issueKey string, candidates []Basis) (map[string][]string, error) {
	read := make([]Evidence, 0, len(candidates))
	for _, basis := range candidates {
		evidence, err := ReadEvidence(ctx, q, issueKey, basis)
		if err != nil {
			return nil, err
		}
		read = append(read, evidence)
	}
	return FoldDeclarations(read), nil
}

// The bases below have no reader in production yet: t-test-report-gates reads a check at a merge
// bot staging commit and at a landed main commit, in the check's branch scope and pinned to the
// repository identity its settings name, and moves them beside that reader. Until then these tests
// hold Decide's answers for them.

// Staging is the basis of attempt of the merge bot's staging run runID at commit.
func Staging(repository, commit string, runID int64, attempt int) Basis {
	return Basis{repository: repository, commit: commit, kind: "group", runID: runID, attempt: attempt}
}

// MainAt is the basis of the landed main commit.
func MainAt(repository, commit string) Basis {
	return Basis{repository: repository, commit: commit, kind: "main"}
}

// WithBranchScope restricts accepted bindings to the check's current scope. The caller resolves
// scope because it depends on the issue's entire set of checks, not just the check being read.
func (basis Basis) WithBranchScope(applies func(branch string) bool) Basis {
	basis.branchApplies = applies
	return basis
}

// WithRepositoryIdentity pins evidence to the repository's numeric GitHub ID that its settings
// name, and to its owner's where ownerID is not zero. Older identities with the same name stay in
// history. A zero id pins nothing.
func (basis Basis) WithRepositoryIdentity(id, ownerID int64) Basis {
	basis.repositoryID, basis.repositoryOwnerID = id, ownerID
	return basis
}

func wantState(t *testing.T, db *store.Store, basis Basis, want string) Answer {
	t.Helper()
	answer, err := Decide(t.Context(), db.Pool, issue, block, revision, basis)
	if err != nil {
		t.Fatal(err)
	}
	if answer.State != want {
		t.Fatalf("state = %q, want %q; answer = %+v", answer.State, want, answer)
	}
	return answer
}

func TestOneReportPassesACheckOnlyWhenEveryDeclaringTestPassed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ outcome, state string }{{"pass", "pass"}, {"not_run", "not_run"}, {"fail", "fail"}} {
		t.Run(row.outcome, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			insert(t, db, report(head, "pull_request", 10, 1), binding(testA, "pass", revision), binding(testB, row.outcome, revision))
			answer := wantState(t, db, PullRequestHead(repo, pullRequest, head), row.state)
			if answer.RunID != 10 || answer.RunAttempt != 1 || answer.RunKind != "pull_request" || !slices.Equal(answer.Tests, []Test{
				{TestID: testA, Outcome: "pass", Revision: revision, Freshness: "fresh"},
				{TestID: testB, Outcome: row.outcome, Revision: revision, Freshness: "fresh"},
			}) {
				t.Fatalf("answer = %+v; want run 10 attempt 1 and both fresh tests", answer)
			}
		})
	}
}

func TestPartialReportsAreNeverJoined(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	insert(t, db, report(head, "pull_request", 10, 1), binding(testA, "pass", revision), binding(testB, "not_run", revision))
	insert(t, db, report(head, "pull_request", 10, 2), binding(testA, "not_run", revision), binding(testB, "pass", revision))
	wantState(t, db, PullRequestHead(repo, pullRequest, head), "not_run")
}

func TestAnIncompleteInventoryGivesNoPass(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	insert(t, db, report(head, "pull_request", 10, 1), binding(testA, "pass", revision))
	insert(t, db, report(head, "pull_request", 10, 2), binding(testB, "pass", revision))
	wantState(t, db, PullRequestHead(repo, pullRequest, head), "not_run")
	insert(t, db, report(head, "pull_request", 10, 3), binding(testA, "pass", revision), binding(testB, "pass", revision))
	if answer := wantState(t, db, PullRequestHead(repo, pullRequest, head), "unknown"); answer.RunAttempt != 3 || answer.Reason == "" {
		t.Fatalf("answer = %+v; want attempt 3 withheld by the lists of attempts 1 and 2 at the same commit", answer)
	}
}

func TestAFailureThenAPassAtOneCommitIsUnknown(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	insert(t, db, report(head, "pull_request", 10, 1), binding(testA, "fail", revision))
	wantState(t, db, PullRequestHead(repo, pullRequest, head), "fail")
	for attempt := 2; attempt <= 3; attempt++ {
		insert(t, db, report(head, "pull_request", 10, attempt), binding(testA, "pass", revision))
		wantState(t, db, PullRequestHead(repo, pullRequest, head), "unknown")
	}
}

func TestConflictingPayloadsOfOneAttemptGiveNoPass(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	r := report(head, "pull_request", 10, 1)
	first, _ := insert(t, db, r, binding(testA, "pass", revision))
	r.PayloadSHA256 = strings.Repeat("a", 64)
	second, added := insert(t, db, r, binding(testA, "not_run", revision))
	if !added || first == second {
		t.Fatal("different payloads of the same attempt must be stored separately")
	}
	answer := wantState(t, db, PullRequestHead(repo, pullRequest, head), "unknown")
	if len(answer.Observations) != 2 || answer.Observations[0].ReportID != second || answer.Observations[1].ReportID != first ||
		!answer.Observations[0].AttemptConflict || !answer.Observations[1].AttemptConflict {
		t.Fatalf("observations = %+v, want two conflicting rows", answer.Observations)
	}
	insert(t, db, report(head, "pull_request", 10, 2), binding(testA, "pass", revision))
	if answer := wantState(t, db, PullRequestHead(repo, pullRequest, head), "pass"); answer.RunAttempt != 2 {
		t.Fatalf("answer = %+v; want the independent second attempt", answer)
	}
}

func TestTwoCallingWorkflowsKeepTheirAttemptsSeparate(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	const publisher = "acme/widgets/.github/workflows/publisher.yml@refs/heads/main"
	const workflow = ".github/workflows/verify.yml"
	const testMerge = "5555555555555555555555555555555555555555"
	first := report(head, "pull_request", 10, 1)
	first.TestedCommit, first.Workflow, first.Publisher = testMerge, workflow, publisher
	insert(t, db, first, binding(testA, "pass", revision))
	second := first
	second.Workflow = ".github/workflows/nightly.yml"
	second.PayloadSHA256 = strings.Repeat("e", 64)
	insert(t, db, second, binding(testA, "not_run", revision))

	answer := wantState(t, db, PullRequestHead(repo, pullRequest, head), "pass")
	if answer.TestedCommit != testMerge || answer.Workflow != workflow || answer.Publisher != publisher {
		t.Fatalf("decision provenance = %+v, want %s tested by %s and reported by %s", answer, testMerge, workflow, publisher)
	}
	if len(answer.Observations) != 2 || answer.Observations[0].AttemptConflict || answer.Observations[1].AttemptConflict {
		t.Fatalf("observations = %+v, want independent observations", answer.Observations)
	}
}

func TestAnAttemptConflictHoldsEvenWhereOnePayloadOmitsTheCheck(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	r := report(head, "pull_request", 10, 3)
	insert(t, db, r, binding(testA, "pass", revision))
	wantState(t, db, PullRequestHead(repo, pullRequest, head), "pass")
	r.PayloadSHA256 = strings.Repeat("b", 64)
	insert(t, db, r)
	answer := wantState(t, db, PullRequestHead(repo, pullRequest, head), "unknown")
	if len(answer.Observations) != 2 || len(answer.Observations[0].Tests) != 0 {
		t.Fatalf("observations = %+v; want the payload omitting the check too", answer.Observations)
	}
	declarations, err := SelectDeclarations(t.Context(), db.Pool, issue, []Basis{PullRequestHead(repo, pullRequest, head)})
	if err != nil || !slices.Equal(declarations[block], []string{testA}) {
		t.Fatalf("a conflicting omission returned the check to agent evidence: %v, %v", declarations, err)
	}
}

func TestTwoIssuesSharingABlockIdStayApart(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	other := binding(testB, "fail", revision)
	other.Issue = "ACME-2"
	insert(t, db, report(head, "pull_request", 10, 1), binding(testA, "pass", revision), other)
	basis := PullRequestHead(repo, pullRequest, head)
	wantState(t, db, basis, "pass")
	answer, err := Decide(t.Context(), db.Pool, other.Issue, block, revision, basis)
	if err != nil || answer.State != "fail" || len(answer.Tests) != 1 || answer.Tests[0].TestID != testB {
		t.Fatalf("ACME-2 answer = %+v, %v; want only its failing test", answer, err)
	}
}

func TestAStaleBindingWithholdsThePassBesideAPassingSibling(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	insert(t, db, report(head, "pull_request", 10, 1), binding(testA, "pass", revision), binding(testB, "pass", revision-1))
	answer := wantState(t, db, PullRequestHead(repo, pullRequest, head), "stale")
	if len(answer.Tests) != 2 || answer.Tests[1] != (Test{TestID: testB, Outcome: "pass", Revision: 17, Freshness: "stale"}) {
		t.Fatalf("tests = %+v; want test B's stale passing observation", answer.Tests)
	}
}

func TestTheDeclarationListFollowsTheMergeThenGroupThenNewestHead(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	basis := []Basis{MainAt(repo, merge), Staging(repo, group, 40, 2), PullRequestHead(repo, pullRequest, head), PullRequestHead(repo, pullRequest, oldHead)}
	want := func(testIDs ...string) {
		t.Helper()
		declarations, err := SelectDeclarations(t.Context(), db.Pool, issue, basis)
		if err != nil || !slices.Equal(declarations[block], testIDs) {
			t.Fatalf("declarations = %v, %v; want check %s with %v", declarations, err, block, testIDs)
		}
	}
	want()
	insert(t, db, atBlob(report(oldHead, "pull_request", 10, 1), "tree-1", "blob-1", testA), binding(testA, "pass", revision))
	want(testA)
	insert(t, db, atBlob(report(head, "pull_request", 20, 1), "tree-2", "blob-2", testB), binding(testB, "not_run", revision-1))
	want(testB)
	insert(t, db, atBlob(report(oldHead, "pull_request", 30, 1), "tree-1", "blob-1", testA), binding(testA, "fail", revision))
	want(testB)
	insert(t, db, atBlob(report(group, "group", 40, 2), "tree-3", "blob-3", testA), binding(testA, "pass", revision))
	want(testA)
	insert(t, db, report(group, "group", 40, 1), binding(testB, "pass", revision))
	want(testA)
	insert(t, db, report(group, "group", 40, 3), binding(testB, "pass", revision))
	want(testA)
	insert(t, db, report(group, "group", 41, 1), binding(testB, "pass", revision))
	want(testA)
	insert(t, db, atBlob(report(merge, "main", 50, 1), "tree-4", "blob-4", testB), binding(testB, "pass", revision))
	want(testB)
	// A later list of the same commit that does not say which files it read cannot show that the
	// declaring file changed, so its omission is a conflict and the declaration stays.
	insert(t, db, report(merge, "main", 50, 2))
	want(testB)
}

func TestAnUnrelatedAttemptAtTheSameCommitCannotDecideAnotherBasis(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	insert(t, db, report(group, "group", 10, 2), binding(testA, "pass", revision))
	if answer := wantState(t, db, Staging(repo, group, 10, 1), "none"); answer.Repository != "" || len(answer.MissingTests) != 0 {
		t.Fatalf("answer = %+v; want no deciding repository or missing tests without a report", answer)
	}
	wantState(t, db, Staging(repo, group, 10, 2), "pass")
	wantState(t, db, Staging(repo, group, 11, 2), "none")
	insert(t, db, report(merge, "pull_request", 20, 1), binding(testA, "pass", revision))
	wantState(t, db, MainAt(repo, merge), "none")
	wantState(t, db, PullRequestHead(repo, pullRequest, merge), "pass")
}

func TestAStagingAttemptCannotPassByOmittingAnotherAttemptsDeclaration(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	first := Staging(repo, group, 10, 1)
	second := Staging(repo, group, 10, 2)
	const testC = "//checks:c_test"
	incomplete := report(group, "group", 10, 1)
	incomplete.Repository = "Acme/Widgets"
	insert(t, db, incomplete, binding(testA, "pass", revision))
	wantState(t, db, first, "pass")
	insert(t, db, report(group, "group", 10, 2), binding(testC, "pass", revision), binding(testB, "pass", revision), binding(testA, "pass", revision))
	if answer := wantState(t, db, first, "unknown"); answer.RunAttempt != 1 || answer.Repository != "Acme/Widgets" || answer.Reason == "" ||
		!slices.Equal(answer.Tests, []Test{{TestID: "//checks:a_test", Outcome: "pass", Revision: 18, Freshness: "fresh"}}) {
		t.Fatalf("answer = %+v; want attempt 1's recorded test withheld by attempt 2's longer list", answer)
	}
	if answer := wantState(t, db, second, "unknown"); answer.RunAttempt != 2 || answer.Repository != "acme/widgets" || len(answer.Tests) != 3 {
		t.Fatalf("answer = %+v; want attempt 2's three passing tests withheld by attempt 1's shorter list", answer)
	}
	insert(t, db, report(group, "group", 10, 3), binding(testA, "pass", revision), binding(testB, "not_run", revision), binding(testC, "pass", revision))
	if answer := wantState(t, db, Staging(repo, group, 10, 3), "not_run"); len(answer.MissingTests) != 0 || len(answer.Tests) != 3 ||
		answer.Tests[1] != (Test{TestID: "//checks:b_test", Outcome: "not_run", Revision: 18, Freshness: "fresh"}) {
		t.Fatalf("answer = %+v; want the reported not_run observation, not an omission", answer)
	}
}

func TestIncompleteAttemptCannotPassByOmittingAStaleDeclaration(t *testing.T) {
	t.Parallel()
	t.Run("same-kind", func(t *testing.T) {
		t.Parallel()
		db := storetest.Open(t)
		insert(t, db, report(group, "group", 10, 1), binding(testA, "pass", revision))
		insert(t, db, report(group, "group", 10, 2), binding(testA, "pass", revision), binding(testB, "pass", revision-1))
		if first := wantState(t, db, Staging(repo, group, 10, 1), "unknown"); first.Reason == "" {
			t.Fatalf("attempt 1 = %+v; want it withheld by attempt 2's list, which also declares //checks:b_test", first)
		}
		second := wantState(t, db, Staging(repo, group, 10, 2), "stale")
		if len(second.MissingTests) != 0 {
			t.Fatalf("attempt 2 missing tests = %v; want none, since it reported the stale test", second.MissingTests)
		}
		insert(t, db, report(group, "group", 10, 3), binding(testA, "pass", revision), binding(testB, "pass", revision))
		wantState(t, db, Staging(repo, group, 10, 3), "unknown")
	})
	t.Run("other-kind", func(t *testing.T) {
		t.Parallel()
		db := storetest.Open(t)
		insert(t, db, report(merge, "group", 10, 1), binding(testB, "pass", revision-1))
		insert(t, db, report(merge, "main", 20, 1), binding(testA, "pass", revision))
		if answer := wantState(t, db, MainAt(repo, merge), "unknown"); answer.RunID != 20 || answer.Reason == "" {
			t.Fatalf("main answer = %+v; want run 20 withheld by the group list of the same commit", answer)
		}
	})
}

// A failure bound at an older check revision stays in the check's history and vetoes nothing. At
// one merge commit, a group failure of k1 at revision 17 and a main pass at revision 18, the current
// one, answer pass for the main basis, with the group failure among the observations; a group
// failure of another attempt at revision 18 there makes it unknown. The two lists name different
// blobs of the declaring file: lists of one blob that bind the test at two revisions conflict. At a
// pull request head, a failure at an older revision, in a run whose merge tree held the declaring
// file at another blob, does not veto the pass of a later run; a failure at the current revision
// does.
func TestAnOldRevisionFailureDoesNotVetoACurrentPass(t *testing.T) {
	t.Parallel()
	t.Run("a group failure at revision 17 beside a main pass at revision 18", func(t *testing.T) {
		t.Parallel()
		db := storetest.Open(t)
		basis := MainAt(repo, merge)
		insert(t, db, atBlob(report(merge, "group", 10, 1), "tree-1", "blob-1", testA), binding(testA, "fail", revision-1))
		insert(t, db, atBlob(report(merge, "main", 20, 1), "tree-2", "blob-2", testA), binding(testA, "pass", revision))
		answer := wantState(t, db, basis, "pass")
		groupFailure := Test{TestID: testA, Outcome: "fail", Revision: 17, Freshness: "stale"}
		if answer.RunID != 20 || !slices.ContainsFunc(answer.Observations, func(o Observation) bool {
			return o.RunKind == "group" && o.RunID == 10 && slices.Equal(o.Tests, []Test{groupFailure})
		}) {
			t.Fatalf("answer = run %d, observations %+v; want run 20's pass, with the group failure at revision 17 retained", answer.RunID, answer.Observations)
		}
		insert(t, db, atBlob(report(merge, "group", 10, 2), "tree-2", "blob-2", testA), binding(testA, "fail", revision))
		if answer := wantState(t, db, basis, "unknown"); answer.Reason == "" {
			t.Fatalf("the group failure at revision 18 gives no reason: %+v", answer)
		}
	})
	t.Run("a pull request head's failure at an older revision", func(t *testing.T) {
		t.Parallel()
		db := storetest.Open(t)
		basis := PullRequestHead(repo, pullRequest, head)
		insert(t, db, atBlob(report(head, "pull_request", 10, 1), "tree-1", "blob-1", testB), binding(testB, "fail", revision-1))
		answer := wantState(t, db, basis, "fail")
		oldFailure := Test{TestID: testB, Outcome: "fail", Revision: 17, Freshness: "stale"}
		if !slices.Equal(answer.Tests, []Test{oldFailure}) {
			t.Fatalf("stale failure tests = %+v; want %+v", answer.Tests, oldFailure)
		}
		insert(t, db, atBlob(report(head, "pull_request", 20, 1), "tree-2", "blob-2", testA, testB), binding(testA, "pass", revision), binding(testB, "pass", revision))
		answer = wantState(t, db, basis, "pass")
		if len(answer.Observations) != 2 || !slices.Equal(answer.Observations[1].Tests, []Test{oldFailure}) {
			t.Fatalf("observations = %+v; want the older failure retained", answer.Observations)
		}
		insert(t, db, atBlob(report(head, "pull_request", 30, 1), "tree-2", "blob-2", testA, testB), binding(testA, "fail", revision), binding(testB, "pass", revision))
		wantState(t, db, basis, "unknown")
	})
}

func TestAnOutOfScopeFailureDoesNotVetoACurrentPass(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	outside := binding(testA, "fail", revision)
	outside.Branch = "archive"
	inside := binding(testA, "pass", revision)
	inside.Branch = "release"
	otherBranch := inside
	otherBranch.Branch = "old"
	insert(t, db, report(merge, "group", 10, 1), outside)
	insert(t, db, report(merge, "main", 20, 1), inside, otherBranch)
	basis := MainAt(repo, merge).WithBranchScope(func(branch string) bool { return branch == "release" })
	answer := wantState(t, db, basis, "pass")
	if len(answer.Tests) != 1 || len(answer.Observations) != 2 || answer.Observations[1].Applicable || answer.Observations[1].State != "fail" {
		t.Fatalf("observations = %+v; want the out-of-scope failure visible without vetoing the pass", answer.Observations)
	}
	outside.Branch = "release"
	insert(t, db, report(merge, "group", 10, 2), outside)
	wantState(t, db, basis, "unknown")
}

func TestDeclarationScopeDoesNotRestoreAnOlderInventory(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	old := binding(testA, "pass", revision)
	old.Branch = "release"
	insert(t, db, atBlob(report(oldHead, "pull_request", 10, 1), "tree-1", "blob-1", testA), old)
	scope := func(branch string) bool { return branch == "release" }
	candidates := []Basis{PullRequestHead(repo, pullRequest, head).WithBranchScope(scope), PullRequestHead(repo, pullRequest, oldHead).WithBranchScope(scope)}
	inventory, err := SelectDeclarations(t.Context(), db.Pool, issue, candidates)
	if err != nil || !slices.Equal(inventory[block], []string{testA}) {
		t.Fatalf("before the new report: declarations = %v, %v; want the older declaration", inventory, err)
	}
	newBinding := binding(testB, "pass", revision)
	newBinding.Branch = "archive"
	insert(t, db, atBlob(report(head, "pull_request", 20, 1), "tree-2", "blob-2", testB), newBinding)
	inventory, err = SelectDeclarations(t.Context(), db.Pool, issue, candidates)
	if err != nil || inventory == nil || len(inventory) != 0 {
		t.Fatalf("after the new report: declarations = %v, %v; want an accepted empty inventory", inventory, err)
	}
}

func TestAReportAnswersOnlyForItsExactCommitAndRepository(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	insert(t, db, report(oldHead, "pull_request", 10, 1), binding(testA, "pass", revision))
	other := report(head, "pull_request", 20, 1)
	other.Repository, other.RepositoryID = "other/widgets", 2
	insert(t, db, other, binding(testA, "pass", revision))
	wantState(t, db, PullRequestHead(repo, pullRequest, head), "none")
	wantState(t, db, PullRequestHead("ACME/Widgets", pullRequest, oldHead), "pass")
	wantState(t, db, PullRequestHead(other.Repository, pullRequest, head), "pass")
}

func TestAReportOfAnotherProjectCannotReplaceADeclarationOrVetoAPass(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	insert(t, db, report(head, "pull_request", 10, 1), binding(testA, "pass", revision))
	private := report(head, "main", 20, 1)
	private.Project = "PRIVATE"
	insert(t, db, private, binding(testA, "fail", revision))
	empty := report(head, "pull_request", 30, 1)
	empty.Project = private.Project
	insert(t, db, empty)

	unscoped := PullRequestHead(repo, pullRequest, head)
	scoped := unscoped.WithProject("ACME")
	wantState(t, db, unscoped, "unknown")
	answer := wantState(t, db, scoped, "pass")
	if len(answer.Observations) != 1 {
		t.Fatalf("scoped observations = %+v; want only the ACME report", answer.Observations)
	}
	for _, row := range []struct {
		basis Basis
		want  []string
	}{
		{scoped, []string{testA}},
		{unscoped, []string{testA}},
	} {
		declarations, err := SelectDeclarations(t.Context(), db.Pool, issue, []Basis{row.basis})
		if err != nil || declarations == nil || !slices.Equal(declarations[block], row.want) {
			t.Fatalf("declarations = %v, %v; want accepted inventory with tests %v", declarations, err, row.want)
		}
	}
}

const repinnedRepositoryID = 5_000_000_002

func TestAFormerRepositoryIDCannotDecideOrVetoAtTheSameNamedCommit(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	old := report(merge, "main", 10, 1)
	old.Repository = "ACME/Widgets"
	insert(t, db, old, binding(testB, "fail", revision))

	basis := MainAt(repo, merge).WithRepositoryIdentity(repinnedRepositoryID, 10)
	answer := wantState(t, db, basis, "none")
	if len(answer.Observations) != 1 || answer.Observations[0].Applicable || answer.Observations[0].State != "fail" {
		t.Fatalf("old-only observations = %+v; want the old failure visible but inapplicable", answer.Observations)
	}
	inventory, err := SelectDeclarations(t.Context(), db.Pool, issue, []Basis{basis})
	if err != nil || inventory != nil {
		t.Fatalf("old-only declarations = %v, %v; want no report for the pinned ID", inventory, err)
	}

	current := report(merge, "main", 10, 1)
	current.RepositoryID = repinnedRepositoryID
	current.PayloadSHA256 = strings.Repeat("d", 64)
	insert(t, db, current, binding(testA, "pass", revision))
	answer = wantState(t, db, basis, "pass")
	if !slices.Equal(answer.Tests, []Test{
		{TestID: "//checks:a_test", Outcome: "pass", Revision: 18, Freshness: "fresh"},
	}) || len(answer.Observations) != 2 || !answer.Observations[0].Applicable ||
		answer.Observations[0].AttemptConflict || answer.Observations[1].Applicable || answer.Observations[1].State != "fail" {
		t.Fatalf("answer = %+v; want only the current repository to decide and the old failure in history", answer)
	}
	inventory, err = SelectDeclarations(t.Context(), db.Pool, issue, []Basis{basis})
	if err != nil || !slices.Equal(inventory[block], []string{"//checks:a_test"}) {
		t.Fatalf("declarations = %v, %v; want only the pinned repository's declaration", inventory, err)
	}
}

func TestAnEmptyInventoryOfAFormerRepositoryIDDoesNotRemoveADeclaration(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	current := atBlob(report(head, "pull_request", 10, 1), "tree-1", "blob-1", testA)
	current.RepositoryID = repinnedRepositoryID
	insert(t, db, current, binding(testA, "pass", revision))
	insert(t, db, atBlob(report(merge, "main", 20, 1), "tree-2", "blob-2"))

	bases := []Basis{MainAt(repo, merge).WithRepositoryIdentity(repinnedRepositoryID, 10), PullRequestHead(repo, pullRequest, head).WithRepositoryIdentity(repinnedRepositoryID, 10)}
	inventory, err := SelectDeclarations(t.Context(), db.Pool, issue, bases)
	if err != nil || !slices.Equal(inventory[block], []string{"//checks:a_test"}) {
		t.Fatalf("declarations = %v, %v; want the pull request declaration, not the old repository's empty inventory", inventory, err)
	}
	empty := atBlob(report(merge, "main", 30, 1), "tree-2", "blob-2")
	empty.RepositoryID = repinnedRepositoryID
	insert(t, db, empty)
	inventory, err = SelectDeclarations(t.Context(), db.Pool, issue, bases)
	if err != nil || inventory == nil || len(inventory) != 0 {
		t.Fatalf("declarations = %v, %v; want the current repository's accepted empty inventory", inventory, err)
	}
}

// A second complete list that holds the declaring file at the same blob and omits a declaration
// the first held is a conflict, not a removal: the check stays declared and neither report passes
// it there. At a pull request head, whose runs test different merge commits, a list whose tree
// changed the declaring file and omits the declaration returns the check to agent evidence.
func TestAnOmissionAtTheSameTreeIsAConflict(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	withInventory := func(r Report, tree, blob string, declares bool) Report {
		declarations := `[]`
		if declares {
			declarations = fmt.Sprintf(`[{"test_id": %q, "file": "checks/BUILD.bazel", "checks": [{"issue": %q, "block": %q, "revision": %d}]}]`, testA, issue, block, revision)
		}
		r.Payload = []byte(fmt.Sprintf(`{"inventory": {"tree": %q, "files": [{"path": "checks/BUILD.bazel", "blob": %q}], "declarations": %s}}`, tree, blob, declarations))
		return r
	}
	declared := func(candidates []Basis, want ...string) {
		t.Helper()
		declarations, err := SelectDeclarations(t.Context(), db.Pool, issue, candidates)
		if err != nil || !slices.Equal(declarations[block], want) {
			t.Fatalf("declarations at %s = %v, %v; want check %s with %v", candidates[0].commit, declarations, err, block, want)
		}
	}
	insert(t, db, withInventory(report(merge, "main", 50, 1), "tree-1", "blob-1", true), binding(testA, "pass", revision))
	wantState(t, db, MainAt(repo, merge), "pass")
	insert(t, db, withInventory(report(merge, "main", 50, 2), "tree-1", "blob-1", false))
	declared([]Basis{MainAt(repo, merge)}, testA)
	if answer := wantState(t, db, MainAt(repo, merge), "unknown"); answer.Reason == "" {
		t.Fatalf("the conflict gives no reason: %+v", answer)
	}

	insert(t, db, withInventory(report(head, "pull_request", 60, 1), "tree-1", "blob-1", true), binding(testA, "pass", revision))
	insert(t, db, withInventory(report(head, "pull_request", 61, 1), "tree-3", "blob-1", false))
	declared([]Basis{PullRequestHead(repo, pullRequest, head)}, testA)
	wantState(t, db, PullRequestHead(repo, pullRequest, head), "unknown")
	insert(t, db, withInventory(report(head, "pull_request", 62, 1), "tree-2", "blob-2", false))
	declared([]Basis{PullRequestHead(repo, pullRequest, head)})
}

// A later complete list that holds one of a check's two declaring tests is a conflict on the other,
// not its removal: the check keeps both, and neither list passes it, even the earlier one whose
// own tests all passed. A list that cannot show the declaring file changed counts as the same.
func TestALaterListThatOmitsOneTestOfTheCheckWithholdsThePass(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	insert(t, db, report(merge, "main", 50, 1), binding(testA, "pass", revision), binding(testB, "pass", revision))
	wantState(t, db, MainAt(repo, merge), "pass")
	insert(t, db, report(merge, "main", 50, 2), binding(testA, "pass", revision))
	if answer := wantState(t, db, MainAt(repo, merge), "unknown"); answer.Reason == "" {
		t.Fatalf("the conflict gives no reason: %+v", answer)
	}
	declarations, err := SelectDeclarations(t.Context(), db.Pool, issue, []Basis{MainAt(repo, merge)})
	if err != nil || !slices.Equal(declarations[block], []string{testA, testB}) {
		t.Fatalf("declarations = %v, %v; want check %s with both tests", declarations, err, block)
	}
}

// Two pull requests with one head and different bases have different merge commits, and so
// different runs: a report of one counts for nothing in the other, neither as a pass nor as its
// declaration list.
func TestAReportCountsOnlyForItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	other := report(head, "pull_request", 70, 1)
	other.PullRequest, other.Ref = pullRequest+1, fmt.Sprintf("refs/pull/%d/merge", pullRequest+1)
	insert(t, db, other, binding(testA, "pass", revision))
	wantState(t, db, PullRequestHead(repo, pullRequest+1, head), "pass")
	if answer := wantState(t, db, PullRequestHead(repo, pullRequest, head), "none"); len(answer.Observations) != 0 {
		t.Fatalf("pull request %d's answer = %+v; want no observation of pull request %d's report", pullRequest, answer, other.PullRequest)
	}
	declarations, err := SelectDeclarations(t.Context(), db.Pool, issue, []Basis{PullRequestHead(repo, pullRequest, head)})
	if err != nil || declarations != nil {
		t.Fatalf("pull request %d's declarations = %v, %v; want none from pull request %d's report", pullRequest, declarations, err, other.PullRequest)
	}
}

const declaringFile = "checks/BUILD.bazel"

func withList(r Report, tree string, files map[string]string, declares map[string]string) Report {
	var fs, ds []string
	for path, blob := range files {
		fs = append(fs, fmt.Sprintf(`{"path": %q, "blob": %q}`, path, blob))
	}
	for id, file := range declares {
		ds = append(ds, fmt.Sprintf(`{"test_id": %q, "file": %q, "checks": []}`, id, file))
	}
	r.Payload = []byte(fmt.Sprintf(`{"inventory": {"tree": %q, "files": [%s], "declarations": [%s]}}`, tree, strings.Join(fs, ","), strings.Join(ds, ",")))
	return r
}

func atBlob(r Report, tree, blob string, declares ...string) Report {
	files := map[string]string{}
	for _, id := range declares {
		files[id] = declaringFile
	}
	return withList(r, tree, map[string]string{declaringFile: blob}, files)
}

// Two reports at one commit whose lists differ conflict on each check where they differ, and
// neither gives that check a pass there: here the later list adds a test at the same tree.
func TestALaterListThatAddsADeclarationAtTheSameTreeGivesNoPass(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	insert(t, db, atBlob(report(merge, "main", 50, 1), "tree-1", "blob-1", testA), binding(testA, "pass", revision))
	insert(t, db, atBlob(report(merge, "main", 50, 2), "tree-1", "blob-1", testA, testB), binding(testA, "pass", revision), binding(testB, "pass", revision))
	answer, err := Decide(t.Context(), db.Pool, issue, block, revision, MainAt(repo, merge))
	if err != nil || answer.State == "pass" {
		t.Fatalf("state = %q reason %q run %d/%d, %v; want no pass: the two lists of one tree differ on the check", answer.State, answer.Reason, answer.RunID, answer.RunAttempt, err)
	}
}

// The first list does not declare the check at all; the second, of the same tree, does.
func TestALaterListThatFirstDeclaresTheCheckAtTheSameTreeGivesNoPass(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	insert(t, db, atBlob(report(merge, "main", 50, 1), "tree-1", "blob-1"))
	insert(t, db, atBlob(report(merge, "main", 50, 2), "tree-1", "blob-1", testA), binding(testA, "pass", revision))
	answer, err := Decide(t.Context(), db.Pool, issue, block, revision, MainAt(repo, merge))
	if err != nil || answer.State == "pass" {
		t.Fatalf("state = %q, %v; want no pass: the two lists of one tree differ on the check", answer.State, err)
	}
}

// A newer head's list that leaves a declaration out, at a tree that kept the declaring file as it
// was, does not return the check to agent evidence.
func TestANewerHeadsListThatOmitsAtTheSameBlobKeepsTheCheckDeclared(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	insert(t, db, atBlob(report(oldHead, "pull_request", 10, 1), "tree-1", "blob-1", testA), binding(testA, "pass", revision))
	insert(t, db, atBlob(report(head, "pull_request", 20, 1), "tree-2", "blob-1"))
	declarations, err := SelectDeclarations(t.Context(), db.Pool, issue, []Basis{PullRequestHead(repo, pullRequest, head), PullRequestHead(repo, pullRequest, oldHead)})
	if err != nil || !slices.Equal(declarations[block], []string{testA}) {
		t.Fatalf("declarations = %v, %v; want check %s still declared: the newer tree did not change %s", declarations, err, block, declaringFile)
	}
}

// Where the newer tree changed the declaring file, the check leaves the list.
func TestANewerHeadsListThatOmitsAtAnotherBlobRemovesTheCheck(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	insert(t, db, atBlob(report(oldHead, "pull_request", 10, 1), "tree-1", "blob-1", testA), binding(testA, "pass", revision))
	insert(t, db, atBlob(report(head, "pull_request", 20, 1), "tree-2", "blob-2"))
	declarations, err := SelectDeclarations(t.Context(), db.Pool, issue, []Basis{PullRequestHead(repo, pullRequest, head), PullRequestHead(repo, pullRequest, oldHead)})
	if err != nil || declarations == nil || len(declarations[block]) != 0 {
		t.Fatalf("declarations = %v, %v; want an accepted list without the check", declarations, err)
	}
}

// Two checks of one issue: a conflict on one check does not touch the other.
func TestAConflictOnOneCheckLeavesTheOther(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	other := binding(testB, "pass", revision)
	other.Block = "k2"
	insert(t, db, atBlob(report(merge, "main", 50, 1), "tree-1", "blob-1", testA, testB), binding(testA, "pass", revision), other)
	insert(t, db, atBlob(report(merge, "main", 50, 2), "tree-1", "blob-1", testB), other)
	wantState(t, db, MainAt(repo, merge), "unknown")
	answer, err := Decide(t.Context(), db.Pool, issue, "k2", revision, MainAt(repo, merge))
	if err != nil || answer.State != "pass" {
		t.Fatalf("k2 = %q %q, %v; want pass", answer.State, answer.Reason, err)
	}
}

// A pull request's base moves: run 61 tests a tree that renamed the declaring test, so its list
// holds the file at another blob. Nothing conflicts, and each test of run 61's list passed.
func TestARealRenameOfTheDeclaringTestStillPasses(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	basis := PullRequestHead(repo, pullRequest, head)
	insert(t, db, atBlob(report(head, "pull_request", 60, 1), "tree-1", "blob-1", testA), binding(testA, "pass", revision))
	wantState(t, db, basis, "pass")
	insert(t, db, atBlob(report(head, "pull_request", 61, 1), "tree-2", "blob-2", testB), binding(testB, "pass", revision))
	declarations, err := SelectDeclarations(t.Context(), db.Pool, issue, []Basis{basis})
	if err != nil || !slices.Equal(declarations[block], []string{testB}) {
		t.Fatalf("declarations = %v, %v; want check %s with only the renamed test", declarations, err, block)
	}
	if answer := wantState(t, db, basis, "pass"); answer.RunID != 61 || len(answer.MissingTests) != 0 {
		t.Fatalf("answer = %+v; want run 61's pass", answer)
	}
}
