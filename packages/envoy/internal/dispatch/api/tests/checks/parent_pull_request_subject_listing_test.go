//go:build testhooks

package checks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// TestAResultsReadListsOnlyTheSubjectsRepository: the fork's own pull request acme/widgets#70 is
// open at H1, and the parent's pull request acme-upstream/widgets#70, keyed under the parent with
// the fork as its head's repository, is merged at the same commit; both are credited to the issue.
// The results read's subject is the open head alone, so it lists the fork's check runs once and
// the parent's never, as main lists only the subject heads. The merged parent row reads its stored
// record.
//
// Mutant: every ordinary record lists GitHub, so the read also lists the parent's check runs.
func TestAResultsReadListsOnlyTheSubjectsRepository(t *testing.T) {
	t.Parallel()
	check := apitest.CheckStatesBlock("un", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit job runs where GitHub runs it.")
	r, github := newPreSwitchParentRig(t, check, true, map[string][]map[string]any{
		matrixFork:   {apitest.CompletedRun(902, apitest.CheckStatesJob, "success")},
		matrixParent: {apitest.CompletedRun(901, apitest.CheckStatesJob, "success")},
	})
	testserver.SetDefaultRepository(t, r.Handler, apitest.CiJobProject, matrixFork)
	apitest.WriteHead(t, r.Database, matrixFork, 70, apitest.EachHeadH1, "open", r.Issue)
	apitest.WriteHead(t, r.Database, matrixParent, 70, apitest.EachHeadH1, "merged", r.Issue)
	r.Exec(t, `update pull_request_heads set head_repo = $2, head_repo_id = $3, issue_key = $4 where repo = $1 and number = 70`,
		matrixParent, matrixFork, apitest.TestRepositoryIDOf(matrixFork), r.Issue)
	r.Listener.Webhook("acme", "widgets", 70, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "success", apitest.CiRunCompletedAt)
	r.Listener.Webhook("acme-upstream", "widgets", 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	var credited int
	if err := r.Database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_heads where number = 70 and issue_key = $1 and head_sha = $2`,
		r.Issue, apitest.EachHeadH1).Scan(&credited); err != nil || credited != 2 {
		t.Fatalf("control: %d rows of #70 at H1 are credited to %s (%v), want the fork's and the parent's", credited, r.Issue, err)
	}

	_, made := preSwitchRouteRead(t, r, github)

	assertPreSwitchListing(t, made, matrixFork)
}

// TestAResultsReadListsTheOpenParentsRepositoryNotAMergedForksAtItsCommit: the parent's pull
// request acme-upstream/widgets#70, keyed under the installed parent with the fork as its head's
// repository, is open at H1, and the fork's own pull request acme/widgets#71 is merged at the same
// commit; both are credited to the issue. The results read's subject is the open parent row, whose
// ordinary CI repository is the parent, so it lists the parent's check runs once and the fork's
// never, as main lists only the open subject's repository. The merged fork row reads its stored
// record.
//
// Mutant: a subject commit lists its commit repository's record where that record is ordinary, so
// the read lists the fork's check runs and not the parent's.
func TestAResultsReadListsTheOpenParentsRepositoryNotAMergedForksAtItsCommit(t *testing.T) {
	t.Parallel()
	check := apitest.CheckStatesBlock("un", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit job runs where GitHub runs it.")
	r, github := newPreSwitchParentRig(t, check, true, map[string][]map[string]any{
		matrixFork:   {apitest.CompletedRun(902, apitest.CheckStatesJob, "success")},
		matrixParent: {apitest.CompletedRun(901, apitest.CheckStatesJob, "success")},
	})
	testserver.SetDefaultRepository(t, r.Handler, apitest.CiJobProject, matrixFork)
	apitest.WriteHead(t, r.Database, matrixParent, 70, apitest.EachHeadH1, "open", r.Issue)
	apitest.WriteHead(t, r.Database, matrixFork, 71, apitest.EachHeadH1, "merged", r.Issue)
	r.Exec(t, `update pull_request_heads set head_repo = $2, head_repo_id = $3, issue_key = $4 where repo = $1 and number = 70`,
		matrixParent, matrixFork, apitest.TestRepositoryIDOf(matrixFork), r.Issue)
	r.Listener.Webhook("acme", "widgets", 71, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "success", apitest.CiRunCompletedAt)
	r.Listener.Webhook("acme-upstream", "widgets", 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	assertCreditedAtH1(t, r, 2)

	_, made := preSwitchRouteRead(t, r, github)

	assertPreSwitchListing(t, made, matrixParent)
}

// TestAResultsReadListsBothRepositoriesOfTwoOpenPullRequestsAtOneCommit: the parent's pull request
// acme-upstream/widgets#70, keyed under the installed parent with the fork as its head's
// repository, and the fork's own pull request acme/widgets#71 are both open at H1 and credited to
// the issue. Main decides the check at each open row and lists each row's repository, so the read
// lists the parent's check runs once and the fork's once, though the two rows share one subject
// head at the fork's commit.
//
// Mutant: one listing per subject commit, so the read lists only one of the two repositories.
func TestAResultsReadListsBothRepositoriesOfTwoOpenPullRequestsAtOneCommit(t *testing.T) {
	t.Parallel()
	check := apitest.CheckStatesBlock("un", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit job runs where GitHub runs it.")
	r, github := newPreSwitchParentRig(t, check, true, map[string][]map[string]any{
		matrixFork:   {apitest.CompletedRun(902, apitest.CheckStatesJob, "success")},
		matrixParent: {apitest.CompletedRun(901, apitest.CheckStatesJob, "success")},
	})
	testserver.SetDefaultRepository(t, r.Handler, apitest.CiJobProject, matrixFork)
	apitest.WriteHead(t, r.Database, matrixParent, 70, apitest.EachHeadH1, "open", r.Issue)
	apitest.WriteHead(t, r.Database, matrixFork, 71, apitest.EachHeadH1, "open", r.Issue)
	r.Exec(t, `update pull_request_heads set head_repo = $2, head_repo_id = $3, issue_key = $4 where repo = $1 and number = 70`,
		matrixParent, matrixFork, apitest.TestRepositoryIDOf(matrixFork), r.Issue)
	r.Listener.Webhook("acme", "widgets", 71, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "success", apitest.CiRunCompletedAt)
	r.Listener.Webhook("acme-upstream", "widgets", 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	assertCreditedAtH1(t, r, 2)

	_, made := preSwitchRouteRead(t, r, github)

	for _, repo := range []string{matrixFork, matrixParent} {
		if got := githubRequestsTo(made, "/repos/"+repo+"/commits/"+apitest.EachHeadH1+"/check-runs"); got != 1 {
			t.Errorf("the results read listed %s's check runs in %d requests, want 1, as main lists each open row's repository", repo, got)
		}
	}
}

// assertCreditedAtH1 is a control: want rows at H1 are credited to r's issue.
func assertCreditedAtH1(t *testing.T, r *parentMatrixRig, want int) {
	t.Helper()
	var credited int
	if err := r.Database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_heads where issue_key = $1 and head_sha = $2`,
		r.Issue, apitest.EachHeadH1).Scan(&credited); err != nil || credited != want {
		t.Fatalf("control: %d rows at H1 are credited to %s (%v), want %d", credited, r.Issue, err, want)
	}
}

// TestAForkScopedReadListsTheForkWhereTheListenerHoldsNoRecordBesideAnOpenParent: a check whose
// ci_repo names the fork, at H1, where the parent's pull request acme-upstream/widgets#70, keyed
// under the installed parent with the fork as its head's repository, is open, and the fork's own
// pull request acme/widgets#71 is merged. Main matched the scope by a row's own repository, so it
// decided the check at #71 and listed the fork's check runs once. This branch also matches #70 by
// its head's repository, decides the check at the open #70, and reads the listener's record of the
// fork: where the listener holds it, the issue's results read asks GitHub nothing (fewer requests
// than main, the same answer); where it holds none, the read lists the fork's check runs once and
// answers as main. The read at the named commit H1 (results?at=), which takes its heads apart
// (issueCIHeads), lists every row at H1 as main did (withNamedCommit), the merged #71 among them, so
// it lists the fork once with or without the record, as main did. The control is the same read
// without #70, main's rows: it lists the fork once in every case.
//
// Mutant: no fallback (mainScopedListings returns nil), so the issue's results read with no record
// lists nothing and answers from the absent record, not from GitHub's runs. The read at H1 still
// lists the fork, as a row at the named commit (withNamedCommit), so only that one case fails.
func TestAForkScopedReadListsTheForkWhereTheListenerHoldsNoRecordBesideAnOpenParent(t *testing.T) {
	t.Parallel()
	check := apitest.CheckStatesBlock("unit", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`" ci_repo="`+matrixFork+`"`, "The fork runs the unit job.")
	read := func(t *testing.T, parentRow, recorded bool, query string) (line string, fork, parent int) {
		t.Helper()
		r, github := newPreSwitchParentRig(t, check, true, map[string][]map[string]any{
			matrixFork:   {apitest.CompletedRun(902, apitest.CheckStatesJob, "failure")},
			matrixParent: {apitest.CompletedRun(901, apitest.CheckStatesJob, "success")},
		})
		testserver.SetDefaultRepository(t, r.Handler, apitest.CiJobProject, matrixFork)
		apitest.WriteHead(t, r.Database, matrixFork, 71, apitest.EachHeadH1, "merged", r.Issue)
		credited := 1
		if parentRow {
			apitest.WriteHead(t, r.Database, matrixParent, 70, apitest.EachHeadH1, "open", r.Issue)
			r.Exec(t, `update pull_request_heads set head_repo = $2, head_repo_id = $3, issue_key = $4 where repo = $1 and number = 70`,
				matrixParent, matrixFork, apitest.TestRepositoryIDOf(matrixFork), r.Issue)
			credited = 2
		}
		if recorded {
			r.Listener.Webhook("acme", "widgets", 71, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "failure", apitest.CiRunCompletedAt)
		}
		assertCreditedAtH1(t, r, credited)
		line, made := subjectLineAtH1(t, r, github, "unit", query)
		return line, githubRequestsTo(made, "/repos/"+matrixFork+"/commits/"+apitest.EachHeadH1+"/check-runs"),
			githubRequestsTo(made, "/repos/"+matrixParent+"/commits/"+apitest.EachHeadH1+"/check-runs")
	}
	for _, at := range []string{"", "?at=" + apitest.EachHeadH1} {
		for _, recorded := range []bool{true, false} {
			name := "the listener holds no record"
			if recorded {
				name = "the listener holds the fork's record"
			}
			if at != "" {
				name += ", read at H1"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				mainLine, mainFork, mainParent := read(t, false, recorded, at)
				if mainFork != 1 || mainParent != 0 {
					t.Fatalf("control: main's rows listed the fork %d times and the parent %d times, want 1 and 0", mainFork, mainParent)
				}
				line, fork, parent := read(t, true, recorded, at)
				want := 1
				if recorded && at == "" {
					want = 0
				}
				if fork != want || parent != 0 {
					t.Errorf("the read listed the fork's check runs %d times and the parent's %d times, want %d and 0", fork, parent, want)
				}
				if line != mainLine {
					t.Errorf("the check reads %q, main's rows read %q", line, mainLine)
				}
			})
		}
	}
}

// TestAReadAtANamedCommitListsNoMergedForkRowMainCouldNotOrder: a check whose ci_repo names the
// fork, read at the named commit H1 (results?at=), where the parent's pull request
// acme-upstream/widgets#70, keyed under the installed parent with the fork as its head's repository,
// is open at H1, and the fork's own pull requests acme/widgets#71 (at H1) and #72 (at another
// commit) are merged with no merge time the read may refresh. Main matched the scope by a row's own
// repository, could not order #71 and #72, took no row at H1, and listed nothing. This branch
// decides the check at the open #70 and takes #71 at H1 as a subject head, and lists a row main
// matched only where main listed it (withNamedCommit): it lists the fork's check runs no more than
// main, none. The control is the same read without #70, main's rows.
//
// Mutant: the read at the named commit lists every row at that commit (withNamedCommit without its
// mainListings guard, 2ed2ee7c), which lists the fork once.
func TestAReadAtANamedCommitListsNoMergedForkRowMainCouldNotOrder(t *testing.T) {
	t.Parallel()
	const forkH0 = "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0"
	check := apitest.CheckStatesBlock("unit", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`" ci_repo="`+matrixFork+`"`, "The fork runs the unit job.")
	read := func(t *testing.T, parentRow bool) (fork, parent int) {
		t.Helper()
		r, github := newPreSwitchParentRig(t, check, true, map[string][]map[string]any{
			matrixFork:   {apitest.CompletedRun(902, apitest.CheckStatesJob, "failure")},
			matrixParent: {apitest.CompletedRun(901, apitest.CheckStatesJob, "success")},
		})
		testserver.SetDefaultRepository(t, r.Handler, apitest.CiJobProject, matrixFork)
		apitest.WriteHead(t, r.Database, matrixFork, 71, apitest.EachHeadH1, "merged", r.Issue)
		apitest.WriteHead(t, r.Database, matrixFork, 72, forkH0, "merged", r.Issue)
		// Both rows hold the current attribution rule and no merge time, so no read refreshes them
		// (fillMergeTimes) and neither main nor this read can order them.
		r.Exec(t, `update pull_request_heads set merged_at = null where repo = $1 and number in (71, 72)`, matrixFork)
		credited := 1
		if parentRow {
			apitest.WriteHead(t, r.Database, matrixParent, 70, apitest.EachHeadH1, "open", r.Issue)
			r.Exec(t, `update pull_request_heads set head_repo = $2, head_repo_id = $3, issue_key = $4 where repo = $1 and number = 70`,
				matrixParent, matrixFork, apitest.TestRepositoryIDOf(matrixFork), r.Issue)
			credited = 2
		}
		assertCreditedAtH1(t, r, credited)
		_, made := subjectLineAtH1(t, r, github, "unit", "?at="+apitest.EachHeadH1)
		return githubRequestsTo(made, "/repos/"+matrixFork+"/commits/"+apitest.EachHeadH1+"/check-runs"),
			githubRequestsTo(made, "/repos/"+matrixParent+"/commits/"+apitest.EachHeadH1+"/check-runs")
	}
	mainFork, mainParent := read(t, false)
	if mainFork != 0 || mainParent != 0 {
		t.Fatalf("control: main's rows listed the fork %d times and the parent %d times, want 0 and 0", mainFork, mainParent)
	}
	if fork, parent := read(t, true); fork > mainFork || parent > mainParent {
		t.Errorf("the read at H1 listed the fork's check runs %d times and the parent's %d times, main's rows %d and %d",
			fork, parent, mainFork, mainParent)
	}
}

// readThroughFork keys the parent's pull request acme-upstream/widgets#number as read through the
// fork (read_via acme/widgets), with the fork as its head's repository, and credits it to r's issue.
// Main named such a row by its read_via (HeadsAttributedTo's coalesce(read_via, repo)).
func readThroughFork(t *testing.T, r *parentMatrixRig, number int) {
	t.Helper()
	r.Exec(t, `update pull_request_heads set head_repo = $2, head_repo_id = $3, read_via = $2, issue_key = $4 where repo = $1 and number = $5`,
		matrixParent, matrixFork, apitest.TestRepositoryIDOf(matrixFork), r.Issue, number)
}

// TestAReadAtANamedCommitListsNoMergedRowMainNamedByItsReadVia: as
// TestAReadAtANamedCommitListsNoMergedForkRowMainCouldNotOrder, but the second merged pull request
// is the parent's acme-upstream/widgets#72, read through the fork. Main named #72 by its read_via,
// so it matched #71 and #72 under the fork's scope, could not order them, took no row at H1, and
// listed nothing. This branch keeps #72 under the parent and takes main's rows by the repository
// main named them by (mainMatches): it lists the fork's check runs no more than main, none. The
// control is main's rows: #71 and #72 under the fork, without #70.
//
// Mutant: main's rows are the rows whose own repository is the scope (f63ed7f7), so #71 alone is
// main's, is in order, and the read at H1 lists the fork once.
func TestAReadAtANamedCommitListsNoMergedRowMainNamedByItsReadVia(t *testing.T) {
	t.Parallel()
	const forkH0 = "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0"
	check := apitest.CheckStatesBlock("unit", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`" ci_repo="`+matrixFork+`"`, "The fork runs the unit job.")
	read := func(t *testing.T, branchRows bool) (fork, parent int) {
		t.Helper()
		r, github := newPreSwitchParentRig(t, check, true, map[string][]map[string]any{
			matrixFork:   {apitest.CompletedRun(902, apitest.CheckStatesJob, "failure")},
			matrixParent: {apitest.CompletedRun(901, apitest.CheckStatesJob, "success")},
		})
		testserver.SetDefaultRepository(t, r.Handler, apitest.CiJobProject, matrixFork)
		apitest.WriteHead(t, r.Database, matrixFork, 71, apitest.EachHeadH1, "merged", r.Issue)
		second := matrixFork
		if branchRows {
			second = matrixParent
		}
		apitest.WriteHead(t, r.Database, second, 72, forkH0, "merged", r.Issue)
		// Both rows hold the current attribution rule and no merge time, so no read refreshes them
		// (fillMergeTimes) and neither main nor this read can order them.
		r.Exec(t, `update pull_request_heads set merged_at = null where number in (71, 72)`)
		credited := 1
		if branchRows {
			readThroughFork(t, r, 72)
			apitest.WriteHead(t, r.Database, matrixParent, 70, apitest.EachHeadH1, "open", r.Issue)
			r.Exec(t, `update pull_request_heads set head_repo = $2, head_repo_id = $3, issue_key = $4 where repo = $1 and number = 70`,
				matrixParent, matrixFork, apitest.TestRepositoryIDOf(matrixFork), r.Issue)
			credited = 2
		}
		assertCreditedAtH1(t, r, credited)
		_, made := subjectLineAtH1(t, r, github, "unit", "?at="+apitest.EachHeadH1)
		return githubRequestsTo(made, "/repos/"+matrixFork+"/commits/"+apitest.EachHeadH1+"/check-runs"),
			githubRequestsTo(made, "/repos/"+matrixParent+"/commits/"+apitest.EachHeadH1+"/check-runs")
	}
	mainFork, mainParent := read(t, false)
	if mainFork != 0 || mainParent != 0 {
		t.Fatalf("control: main's rows listed the fork %d times and the parent %d times, want 0 and 0", mainFork, mainParent)
	}
	if fork, parent := read(t, true); fork > mainFork || parent > mainParent {
		t.Errorf("the read at H1 listed the fork's check runs %d times and the parent's %d times, main's rows %d and %d",
			fork, parent, mainFork, mainParent)
	}
}

// TestAForkScopedReadListsTheForkWhereMainNamedTheMergedRowByItsReadVia: a check whose ci_repo
// names the fork, at H1, where the parent's pull request acme-upstream/widgets#70, with the fork as
// its head's repository, is open, the parent's acme-upstream/widgets#71, read through the fork, is
// merged at H1, and the listener holds no record. Main named #71 by its read_via, so it matched #71
// alone under the fork's scope, decided the check at it, and listed the fork's check runs once. This
// branch decides the check at the open #70, takes #71 as main's row (mainMatches), and lists the
// fork once, as main did (mainScopedListings), in the issue's read and in the read at H1, with
// main's answer. The fork's record at H1 names #70 first and #71 as a sibling, and is ordinary by
// #71's ordinary CI repository, the fork. The control is main's rows: #71 under the fork, without
// #70.
//
// Mutants: main's rows are the rows whose own repository is the scope (f63ed7f7), so the issue's
// read finds no row of main's, lists nothing, and answers from the absent record; a record is
// ordinary by its rows alone, not its siblings (a069e35c), so neither read lists the fork.
func TestAForkScopedReadListsTheForkWhereMainNamedTheMergedRowByItsReadVia(t *testing.T) {
	t.Parallel()
	check := apitest.CheckStatesBlock("unit", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`" ci_repo="`+matrixFork+`"`, "The fork runs the unit job.")
	read := func(t *testing.T, branchRows bool, query string) (line string, fork, parent int) {
		t.Helper()
		r, github := newPreSwitchParentRig(t, check, true, map[string][]map[string]any{
			matrixFork:   {apitest.CompletedRun(902, apitest.CheckStatesJob, "failure")},
			matrixParent: {apitest.CompletedRun(901, apitest.CheckStatesJob, "success")},
		})
		testserver.SetDefaultRepository(t, r.Handler, apitest.CiJobProject, matrixFork)
		credited := 1
		if branchRows {
			apitest.WriteHead(t, r.Database, matrixParent, 71, apitest.EachHeadH1, "merged", r.Issue)
			readThroughFork(t, r, 71)
			apitest.WriteHead(t, r.Database, matrixParent, 70, apitest.EachHeadH1, "open", r.Issue)
			r.Exec(t, `update pull_request_heads set head_repo = $2, head_repo_id = $3, issue_key = $4 where repo = $1 and number = 70`,
				matrixParent, matrixFork, apitest.TestRepositoryIDOf(matrixFork), r.Issue)
			credited = 2
		} else {
			apitest.WriteHead(t, r.Database, matrixFork, 71, apitest.EachHeadH1, "merged", r.Issue)
		}
		assertCreditedAtH1(t, r, credited)
		line, made := subjectLineAtH1(t, r, github, "unit", query)
		return line, githubRequestsTo(made, "/repos/"+matrixFork+"/commits/"+apitest.EachHeadH1+"/check-runs"),
			githubRequestsTo(made, "/repos/"+matrixParent+"/commits/"+apitest.EachHeadH1+"/check-runs")
	}
	for _, at := range []string{"", "?at=" + apitest.EachHeadH1} {
		name := "the issue's read"
		if at != "" {
			name = "the read at H1"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mainLine, mainFork, mainParent := read(t, false, at)
			if mainFork != 1 || mainParent != 0 {
				t.Fatalf("control: main's rows listed the fork %d times and the parent %d times, want 1 and 0", mainFork, mainParent)
			}
			line, fork, parent := read(t, true, at)
			if fork != mainFork || parent != mainParent {
				t.Errorf("the read listed the fork's check runs %d times and the parent's %d times, main's rows %d and %d",
					fork, parent, mainFork, mainParent)
			}
			if line != mainLine {
				t.Errorf("the check reads %q, main's rows read %q", line, mainLine)
			}
		})
	}
}

// TestAParentScopedReadRefreshesNoMergeTimeOfRowsMainNamedByTheirReadVia: a check whose ci_repo
// names the parent, where the parent's pull requests acme-upstream/widgets#71 and #72, read through
// the fork, are merged with no merge time and judged by an older attribution rule, so a read that
// orders them refreshes them from GitHub (fillMergeTimes). Main named both rows by their read_via,
// matched neither under the parent's scope, and refreshed nothing. This branch matches both by their
// own repository, and refreshes merge times only where main matched two or more rows
// (mergedInOrderAsMain, by mainMatches): it asks GitHub for no pull request main did not. The
// control is main's rows: #71 and #72 under the fork.
//
// Mutant: main's rows are the rows whose own repository is the scope (f63ed7f7), so both are main's
// and the read refreshes them.
func TestAParentScopedReadRefreshesNoMergeTimeOfRowsMainNamedByTheirReadVia(t *testing.T) {
	t.Parallel()
	const forkH0 = "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0"
	check := apitest.CheckStatesBlock("unit", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`" ci_repo="`+matrixParent+`"`, "The parent runs the unit job.")
	read := func(t *testing.T, branchRows bool) (refreshes int) {
		t.Helper()
		r, github := newPreSwitchParentRig(t, check, true, map[string][]map[string]any{
			matrixFork:   {apitest.CompletedRun(902, apitest.CheckStatesJob, "failure")},
			matrixParent: {apitest.CompletedRun(901, apitest.CheckStatesJob, "success")},
		})
		testserver.SetDefaultRepository(t, r.Handler, apitest.CiJobProject, matrixFork)
		repo := matrixFork
		if branchRows {
			repo = matrixParent
		}
		apitest.WriteHead(t, r.Database, repo, 71, apitest.EachHeadH1, "merged", r.Issue)
		apitest.WriteHead(t, r.Database, repo, 72, forkH0, "merged", r.Issue)
		r.Exec(t, `update pull_request_heads set merged_at = null, attribution_rule = 0 where number in (71, 72)`)
		if branchRows {
			readThroughFork(t, r, 71)
			readThroughFork(t, r, 72)
		}
		assertCreditedAtH1(t, r, 1)
		_, made := subjectLineAtH1(t, r, github, "unit", "")
		for _, request := range made {
			if strings.Contains(request.Path, "/pulls/7") {
				refreshes++
			}
		}
		return refreshes
	}
	mainRefreshes := read(t, false)
	if mainRefreshes != 0 {
		t.Fatalf("control: main's rows asked GitHub for the merged pull requests in %d requests, want 0", mainRefreshes)
	}
	if refreshes := read(t, true); refreshes > mainRefreshes {
		t.Errorf("the read asked GitHub for the merged pull requests in %d requests, main's rows in %d", refreshes, mainRefreshes)
	}
}

// linkThroughFork links the parent's pull request acme-upstream/widgets#number from r's issue, with
// the fork as its head's repository, read through the fork (read_via acme/widgets) where readVia is
// true. Main's linked arm asked read_via is null, so main held the row by the link only where
// readVia is false.
func linkThroughFork(t *testing.T, r *parentMatrixRig, number int, readVia bool) {
	t.Helper()
	r.Exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		r.Issue, fmt.Sprintf("https://github.com/%s/pull/%d", matrixParent, number))
	r.Exec(t, `update pull_request_heads set head_repo = $2, head_repo_id = $3, read_via = case when $4::boolean then $2 end
		where repo = $1 and number = $5`, matrixParent, matrixFork, apitest.TestRepositoryIDOf(matrixFork), readVia, number)
}

// onlyForkRepair marks acme-upstream/widgets#number as a row known only from the fork's commit
// read-through: its matched CI repair names the fork alone (only_fork). Main kept such a row under
// the fork, so the issue's link to the parent's pull request did not hold it.
func onlyForkRepair(t *testing.T, r *parentMatrixRig, number int) {
	t.Helper()
	r.Exec(t, `update pull_request_heads set pull_request_id = $3, ci_fork_repair = jsonb_build_object('repo', lower($2::text),
		'spelling', $2::text, 'sha', head_sha, 'pull_id', $3::bigint, 'only_fork', true) where repo = $1 and number = $4`,
		matrixParent, matrixFork, 9000+number, number)
}

// TestAResultsReadListsNoCheckRunsOfAParentPullRequestReadThroughTheForkThatTheIssueOnlyLinks: the
// issue, in a third repository, links the parent's open pull request acme-upstream/widgets#71 at
// H1, read through the fork (read_via) or known only from the fork's commit read-through (only_fork),
// and the listener holds no record. Main held neither row by the link (its linked arm asked
// read_via is null, and kept an only_fork row under the fork), so it listed nothing. This branch
// holds the row from what Dispatch stored (AttributedHead.OutsideMain) and lists nothing, for a
// check naming no ci_repo, one naming the fork and one naming the parent, in the issue's read and in
// the read at H1. The control is the same link to a row main held (read_via null, no CI repair):
// the read lists a check run listing there, so the count sees a linked row's listing.
//
// Mutants: a linked row is main's whatever its read_via (no OutsideMain), or whatever its CI repair
// (linkedOutsideMain without onlyCIForkRepair), so the read lists GitHub.
func TestAResultsReadListsNoCheckRunsOfAParentPullRequestReadThroughTheForkThatTheIssueOnlyLinks(t *testing.T) {
	t.Parallel()
	checks := apitest.CheckStatesBlock("un", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit job runs.") + "\n" + preSwitchParentChecks
	read := func(t *testing.T, shape, query string) (fork, parent int) {
		t.Helper()
		r, github := newPreSwitchParentRig(t, checks, true, map[string][]map[string]any{
			matrixFork:   {apitest.CompletedRun(902, apitest.CheckStatesJob, "success")},
			matrixParent: {apitest.CompletedRun(901, apitest.CheckStatesJob, "success")},
		})
		testserver.SetDefaultRepository(t, r.Handler, apitest.CiJobProject, matrixThird)
		apitest.WriteHead(t, r.Database, matrixParent, 71, apitest.EachHeadH1, "open", "")
		linkThroughFork(t, r, 71, shape == "read_via")
		if shape == "only_fork" {
			onlyForkRepair(t, r, 71)
		}
		assertCreditedAtH1(t, r, 0)
		_, made := subjectLineAtH1(t, r, github, "un", query)
		return githubRequestsTo(made, "/repos/"+matrixFork+"/commits/"+apitest.EachHeadH1+"/check-runs"),
			githubRequestsTo(made, "/repos/"+matrixParent+"/commits/"+apitest.EachHeadH1+"/check-runs")
	}
	for _, at := range []string{"", "?at=" + apitest.EachHeadH1} {
		name := "the issue's read"
		if at != "" {
			name = "the read at H1"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if fork, parent := read(t, "", at); fork+parent == 0 {
				t.Fatalf("control: the read listed no check runs of a linked row main held (fork %d, parent %d)", fork, parent)
			}
			for _, shape := range []string{"read_via", "only_fork"} {
				if fork, parent := read(t, shape, at); fork != 0 || parent != 0 {
					t.Errorf("%s: the read listed the fork's check runs %d times and the parent's %d times, where main held no row and listed none", shape, fork, parent)
				}
			}
		})
	}
}

// TestAResultsReadAsksNoWholeReadOfAnOpenParentPullRequestTheIssueOnlyLinksAtAListedCommit: the
// issue, in a third repository, holds the fork's merged pull request acme/widgets#70 at H1 by
// attribution, and links the parent's open pull request acme-upstream/widgets#71 at the same
// commit, read through the fork. The read at H1 lists the fork's check runs for #70, and GitHub
// lists a suite the listener holds no record of, so a read that holds an open row at that commit
// asks the CI reconcile for a whole read of it (readCIAtHeads). Main held no row #71, so no open row
// at H1, and asked none; this branch asks none of #71 (OutsideMain). The control is #71 attributed to
// the issue, a row main held: the read asks #71's whole read at H1.
//
// Mutant: a row main did not hold opens the listed commit's CI (no OutsideMain in readCIAtHeads),
// so the read asks #71's whole read.
func TestAResultsReadAsksNoWholeReadOfAnOpenParentPullRequestTheIssueOnlyLinksAtAListedCommit(t *testing.T) {
	t.Parallel()
	read := func(t *testing.T, attributed bool) (whole string, forkListings int) {
		t.Helper()
		r, github := newPreSwitchParentRig(t, preSwitchParentChecks, true, map[string][]map[string]any{
			matrixFork: {apitest.CompletedRun(902, apitest.CheckStatesJob, "success")},
		})
		testserver.SetDefaultRepository(t, r.Handler, apitest.CiJobProject, matrixThird)
		apitest.WriteHead(t, r.Database, matrixFork, 70, apitest.EachHeadH1, "merged", r.Issue)
		issue := ""
		if attributed {
			issue = r.Issue
		}
		apitest.WriteHead(t, r.Database, matrixParent, 71, apitest.EachHeadH1, "open", issue)
		linkThroughFork(t, r, 71, true)
		_, made := subjectLineAtH1(t, r, github, "fork", "?at="+apitest.EachHeadH1)
		return apitest.CiReadWholeSHA(t, r.Database, matrixParent, 71),
			githubRequestsTo(made, "/repos/"+matrixFork+"/commits/"+apitest.EachHeadH1+"/check-runs")
	}
	if whole, listed := read(t, true); whole != apitest.EachHeadH1 {
		t.Fatalf("control: the read asked %q of #71, a row main held, want its whole read at H1 (fork listings %d)", whole, listed)
	}
	whole, listed := read(t, false)
	if listed == 0 {
		t.Fatalf("control: the read at H1 listed no check runs of the fork for #70")
	}
	if whole != "" {
		t.Errorf("the read asked a whole read of %s#71 at %q, which the issue only links through the fork, where main asked none", matrixParent, whole)
	}
}

// TestAResultsReadRefreshesNoMergeTimeOfParentPullRequestsReadThroughTheForkThatTheIssueOnlyLinks:
// the issue, in a third repository, links the parent's merged pull requests acme-upstream/widgets#71
// and #72, read through the fork, with no merge time and an older attribution rule, so a read that
// orders them refreshes them from GitHub (fillMergeTimes). Main held neither and refreshed nothing;
// this branch refreshes no row main did not hold (mergedInOrderAsMain). The control is the same
// links to rows main held (read_via null): the read refreshes both.
//
// Mutant: a linked row is main's whatever its read_via (no OutsideMain), so the read refreshes both.
func TestAResultsReadRefreshesNoMergeTimeOfParentPullRequestsReadThroughTheForkThatTheIssueOnlyLinks(t *testing.T) {
	t.Parallel()
	const forkH0 = "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0"
	check := apitest.CheckStatesBlock("un", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit job runs.")
	read := func(t *testing.T, readVia bool) (refreshes int) {
		t.Helper()
		r, github := newPreSwitchParentRig(t, check, true, map[string][]map[string]any{
			matrixFork:   {apitest.CompletedRun(902, apitest.CheckStatesJob, "success")},
			matrixParent: {apitest.CompletedRun(901, apitest.CheckStatesJob, "success")},
		})
		testserver.SetDefaultRepository(t, r.Handler, apitest.CiJobProject, matrixThird)
		apitest.WriteHead(t, r.Database, matrixParent, 71, apitest.EachHeadH1, "merged", "")
		apitest.WriteHead(t, r.Database, matrixParent, 72, forkH0, "merged", "")
		r.Exec(t, `update pull_request_heads set merged_at = null, attribution_rule = 0 where number in (71, 72)`)
		linkThroughFork(t, r, 71, readVia)
		linkThroughFork(t, r, 72, readVia)
		_, made := subjectLineAtH1(t, r, github, "un", "")
		for _, request := range made {
			if strings.Contains(request.Path, "/pulls/7") {
				refreshes++
			}
		}
		return refreshes
	}
	if refreshes := read(t, false); refreshes == 0 {
		t.Fatalf("control: the read asked GitHub for no merged pull request main held by the issue's links")
	}
	if refreshes := read(t, true); refreshes != 0 {
		t.Errorf("the read asked GitHub for the merged pull requests in %d requests, where main held no row and asked none", refreshes)
	}
}

// TestTheSettlerAsksNoWholeReadOfAParentPullRequestReadThroughTheForkThatTheIssueOnlyLinks: the
// issue, in the fork, links the parent's open pull request acme-upstream/widgets#70, read through
// the fork, whose head is the fork's commit H1. The listener's record of the fork's #70 at H1 is a
// webhook's partial record (RunsWhole false, as newScopedWholeReadRig stores it), so a settle that
// holds the row asks a whole read of it, which the CI reconcile answers from GitHub
// (askWholeReads). Main's settle held no row the issue only links through the fork, and asked
// nothing; this branch asks nothing of it (OutsideMain). The control is the same row attributed to
// the issue, main's by its attributed arm: the settle asks a whole read.
//
// Mutant: the settle asks, keeps and clears whole reads of OutsideMain rows (no OutsideMain skip).
func TestTheSettlerAsksNoWholeReadOfAParentPullRequestReadThroughTheForkThatTheIssueOnlyLinks(t *testing.T) {
	t.Parallel()
	check := apitest.CiCheckOrdinary + ` ci_check="` + apitest.CheckStatesJob + `" ci_repo="` + matrixFork + `"`
	asked := func(t *testing.T, attributed bool) bool {
		t.Helper()
		rig := newCheckStatesRigWith(t, apitest.CheckStatesBlock("fork-unit", check, "CI runs the fork's unit job."), apitest.CheckStatesRigOptions{})
		r := &parentMatrixRig{CheckStatesRig: rig}
		r.seedParentHead(t, matrixShape{headRepo: matrixFork, readVia: matrixFork}, matrixHolder{issueRepo: matrixFork, attributed: attributed})
		record := partialParentState(matrixFork, false)
		record.Webhook, record.WebhookAt = true, time.Now().UnixMilli()
		body, err := json.Marshal(record)
		if err != nil {
			t.Fatalf("encode the partial record of %s: %v", matrixFork, err)
		}
		rig.Listener.Put(record.Owner, record.Repo, 70, apitest.EachHeadH1, string(body))
		r.settle(t)
		var whole bool
		if err := r.Database.Pool.QueryRow(t.Context(), `select ci_read_whole_sha is not distinct from head_sha
			or coalesce(ci_read_whole_scoped, '{}'::jsonb) <> '{}'::jsonb from pull_request_heads where repo = $1 and number = 70`,
			matrixParent).Scan(&whole); err != nil {
			t.Fatalf("read the whole-read requests of %s#70: %v", matrixParent, err)
		}
		return whole
	}
	if !asked(t, true) {
		t.Fatalf("control: the settle asked no whole read of a row main held by attribution")
	}
	if asked(t, false) {
		t.Errorf("the settle asked a whole read of %s#70, which the issue only links through the fork, where main asked none", matrixParent)
	}
}

// subjectLineAtH1 reads r's results once, with query appended to the path ("" for none), and gives
// check blockID's answer at its subject at H1, whichever row that is, and the requests GitHub took
// during the read.
func subjectLineAtH1(t *testing.T, r *parentMatrixRig, github *githubtest.Counter, blockID, query string) (string, []githubtest.Request) {
	t.Helper()
	before := len(github.Requests())
	response := apitest.DispatchRequest(t, r.route, http.MethodGet, "/api/v1/issues/"+r.Issue+"/results"+query, nil, "alice")
	made := github.Requests()[before:]
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", r.Issue, response.Code, response.Body.String())
	}
	var read parentEachHeadAnswer
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", r.Issue, err)
	}
	for _, check := range read.Checks {
		if check.BlockID != blockID {
			continue
		}
		for index := range check.PassStands.Subjects {
			if subject := &check.PassStands.Subjects[index]; subject.Basis.Commit == apitest.EachHeadH1 {
				return routeLine(subject, check.PassStands.Answer, check.PassStands.Reason), made
			}
		}
		return routeLine(nil, check.PassStands.Answer, check.PassStands.Reason), made
	}
	t.Fatalf("the results of %s hold no check %s", r.Issue, blockID)
	return "", nil
}
