//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestANoAppReadOfABranchCheckNamesTheStampOfAnUnprovenMerge: d1, a default_branch check, m1, an
// after_merge check, and d2 and m2, the same checks scoped by ci_repo to the issue's own repository
// acme/widgets, each hold a pass at a commit of main. Dispatch holds no GitHub App, so no read names
// acme/widgets' default branch, and no read reads again pull request 62, merged, credited to the
// issue by a commit trailer no whole read proved, and stamped with the read that left it so. Where
// 62 is the issue's only merge, whether the issue merged at all is not known; where 62 merged beside
// a proven merge, which of the two is the newest is not known. In either case each check reads not
// known, and one cause line of 62's history names that read (its id, its moment and its error) and
// all four checks. Control: a merge read that meets an unproven credit only once it compares merges
// on a named default branch (the line names no check, or names neither m1 nor m2).
func TestANoAppReadOfABranchCheckNamesTheStampOfAnUnprovenMerge(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	const (
		by, cause  = "the read that left #62 unproven", "the history read stopped"
		provenHead = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
	)
	checks := []string{"d1", "d2", "m1", "m2"}
	verification := parityDefaultBranchCheck + "\n" + parityAfterMergeCheck + "\n" +
		apitest.CiCheckBlock("d2", `when="default_branch" ci_repo="`+parityRepo+`"`) + "\n" +
		apitest.CiCheckBlock("m2", `when="after_merge" ci_repo="`+parityRepo+`"`)
	row := map[string]any{"repo": parityRepo, "number": float64(62)}
	for _, test := range []struct {
		name   string
		proven bool
	}{
		{"62 alone", false},
		{"62 beside a proven merge", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newDiagnosticsRig(t, appKey, "UMD", func(options *testserver.TestServerOptions) { options.App = nil })
				rig.Upload(t, verification)
				for _, check := range checks {
					rig.Record(t, check+"'s pass on main", check, "pass", diagnosticsOnMain)
				}
				database := rig.stack.rig.Database
				if test.proven {
					apitest.WriteHeadOnBase(t, database, parityRepo, 61, provenHead, "merged", rig.issue, "main")
				}
				storeUnprovenHead(t, database, parityRepo, 62, "merged", unheadedCommit, rig.issue)
				at := rig.clock.Now().Add(-10 * time.Minute).Truncate(time.Microsecond)
				if _, err := database.Pool.Exec(t.Context(), `
					update pull_request_heads set attribution_incomplete_by = $3, attribution_incomplete_cause = $4,
						attribution_incomplete_at = $5
					where repo = $1 and number = $2`, parityRepo, 62, by, cause, at); err != nil {
					t.Fatalf("stamp #62 with the read that left it unproven: %v", err)
				}
				read, id, lines := rig.readLogged(t, caller, "the read of the branch checks")
				for _, check := range checks {
					wantNotKnown(t, read, check)
				}
				want := causeWant{dependencyHistory, row, stillUnprovenCause}
				wantEarlier(t, lines, id, want, earlierAt(by, at, cause))
				wantCauseOnceFor(t, lines, id, want, slices.Clone(checks)...)
			})
		})
	}
}

func TestAnIndependentlyValidMiddleMergePreventsKnownDefaultBranchAbsence(t *testing.T) {
	t.Parallel()
	readUnprovenMergeRows(t, []unprovenMergeRow{
		{"only the middle credit could select main",
			[]issueMerge{
				{69, unprovenOlderHead, "work/69", "side-a", apitest.AfterMergeC0, true, false, 9 * time.Hour},
				{70, afterMergeH1, "work/70", "main", apitest.AfterMergeM, true, true, 10 * time.Hour},
				{71, unprovenSideHead, "work/71", "side-b", unprovenSideMerge, true, true, 11 * time.Hour},
			}, comparedWithNothing, comparedWithMainAlone},
	})
}

func TestALinkedPassCannotHideAFailureAtAnIndependentlyValidMiddleMerge(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/tools"
	const linkedMerge = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
	const linkedHead = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
	handler, database, deps := testserver.LinkedRepositoriesGitHubWith(t, &apitest.LinkedGitHub{
		Held:     map[string][]string{own: {apitest.AfterMergeM}, linked: {linkedMerge, linkedHead}},
		Pulls:    map[string]string{linked + "#9": "merged"},
		Branches: map[string][]string{own + ":main": {apitest.AfterMergeM}, linked + ":main": {linkedMerge}},
		Erroring: []string{own},
	}, testserver.TestServerOptions{})
	issue := testserver.IssueInRepository(t, handler, "MID", own, "The middle uncertain credit could select a failure").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k6", `when="default_branch"`))
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
	apitest.WriteKnownMergeOnBase(t, database, linked, 9, linkedHead, "", "main", linkedMerge)
	// The fixture serves no branch ref, so no writer could read what either main holds.
	apitest.SeedAfterMergeMain(t, database, own, apitest.AfterMergeM)
	apitest.SeedAfterMergeMain(t, database, linked, linkedMerge)
	// k6's answer rests on what the middle credit holds, so the results are written before the
	// merges reach the store.
	testserver.RecordAfterMerge(t, handler, issue, "k6", "tester", "pass", linkedMerge)
	fail := testserver.RecordAfterMerge(t, handler, issue, "k6", "tester", "fail", apitest.AfterMergeM)
	merges := []issueMerge{
		{69, unprovenOlderHead, "work/69", "side-a", apitest.AfterMergeC0, true, false, 9 * time.Hour},
		{70, afterMergeH1, "work/70", "main", apitest.AfterMergeM, true, true, 10 * time.Hour},
		{71, unprovenSideHead, "work/71", "side-b", unprovenSideMerge, true, true, 11 * time.Hour},
	}
	for _, merged := range merges {
		storeIssueMerge(t, database, own, issue, merged)
	}
	stampUnproven(t, database, own, merges, "GitHub answered 500")
	settleResultsFacts(t, deps, issue)
	read := apitest.ReadAfterMerge(t, handler, issue)["k6"]
	if read.PassStands.Answer != "unknown" {
		t.Errorf("k6 stands %+v, want unknown: the middle credit could make the newer failure relevant", read.PassStands)
	}
	if result := read.Result(t, fail); result.CommitStands.Answer != "unknown" {
		t.Errorf("the failure at M stands %+v, want unknown rather than known absence", result.CommitStands)
	}
	response := closeCheckPatch(t, handler, issue, "done")
	if response.Code != http.StatusConflict && response.Code != http.StatusServiceUnavailable {
		t.Fatalf("close answered %d %s, want a refusal while the middle credit is unresolved", response.Code, response.Body.String())
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}

// wantWriteRefusedOnCredit writes k5's pass at commit and wants it refused for GitHub's failed read
// of the unproven credit number: GitHub asked for it, a 502 GITHUB_UNREADABLE answer, and no result
// stored.
func wantWriteRefusedOnCredit(t *testing.T, rig *testserver.AfterMergeRig, issue string, number int, commit string) {
	t.Helper()
	before := rig.Github.PullReadsOf(number)
	response := testserver.RecordResult(t, rig.Handler, issue, apitest.ResultBody("k5", "pass", commit, map[string]any{"role": "tester"}))
	if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), `"GITHUB_UNREADABLE"`) {
		t.Errorf("k5's pass write answered %d %s, want 502 GITHUB_UNREADABLE: its answer rests on #%d, which GitHub answers 502",
			response.Code, response.Body.String(), number)
	}
	if rig.Github.PullReadsOf(number) == before {
		t.Errorf("k5's pass write asked GitHub nothing about #%d, want its credit read: k5's answer rests on it", number)
	}
	if results := rig.Read(t, issue)["k5"].Results; len(results) != 0 {
		t.Errorf("k5 holds %+v after the refused write, want no result", results)
	}
}

// TestAResultWriteReadsAnUnprovenCreditItsAnswerRestsOn: acme/widgets' default branch main, and the
// commits of main below, are stored, and the issue's merges carry their commits, times and credits,
// as in TestAnUnprovenMergeIntoMainOlderThanTheProvenOneLeavesEveryBranchPassStanding. Where the
// unproven merge #70 could be the newest, or is the issue's only merge, k5's answer rests on #70's
// credit, so k5's pass write asks GitHub for #70, and where GitHub answers 502 the write is refused
// with 502 GITHUB_UNREADABLE and stores no result. Control: a reader that lists no unproven credit
// (the write asks GitHub nothing about #70 and stores the pass).
func TestAResultWriteReadsAnUnprovenCreditItsAnswerRestsOn(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, row := range []struct {
		name   string
		merges []issueMerge
	}{
		{"an unproven merge newer than the proven one", []issueMerge{olderMainMerge(false), newerMainMerge(true)}},
		{"an unproven merge alone", []issueMerge{newerMainMerge(true)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := testserver.NewAfterMergeRig(t)
			issue := rig.Issue(t, "A write whose answer rests on an unproven credit", apitest.AfterMergeChecks)
			rig.Github.Carry("main", unprovenOlderMerge, apitest.AfterMergeM, unprovenOnMain)
			rig.Github.Hold(unprovenOlderMerge, apitest.AfterMergeM, unprovenOnMain)
			rig.Github.Hold(apitest.AfterMergeM, unprovenOnMain)
			apitest.SeedAfterMergeMain(t, rig.Database, repo, unprovenOlderMerge, apitest.AfterMergeM, unprovenOnMain)
			for _, merged := range row.merges {
				storeIssueMerge(t, rig.Database, repo, issue, merged)
			}
			rig.Github.SetPull(70, nil, http.StatusBadGateway)
			wantWriteRefusedOnCredit(t, rig, issue, 70, unprovenOnMain)
		})
	}
}

// TestAnUnprovenMergeAloneIsReadWhileTheDefaultBranchIsUnread: k5, an after_merge check, holds no
// result, and the issue's only merge, #70 into main, is credited by a commit trailer no whole read
// proved. A writer stored that GitHub refused the read of acme/widgets, so no default branch is
// named. Whether the issue merged at all then rests on #70's credit, so k5's pass write asks GitHub
// for #70. Where GitHub answers 502, the write is refused with 502 GITHUB_UNREADABLE and stores no
// result. Where #70's whole history credits no issue, the write stores the pass and k5 compares with
// nothing for not_merged, not for the unread repository. Control: a reader that names #70 without
// listing it while no default branch is named (the write asks GitHub nothing about #70 and stores
// its pass, and k5 compares with nothing for repository_unreadable).
func TestAnUnprovenMergeAloneIsReadWhileTheDefaultBranchIsUnread(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	setUp := func(t *testing.T) (*testserver.AfterMergeRig, string) {
		t.Helper()
		rig := testserver.NewAfterMergeRig(t)
		issue := rig.Issue(t, "An unproven merge alone beside an unread repository", apitest.CiCheckBlock("k5", `when="after_merge"`))
		if err := delivery.RecordRepositoryRefused(t.Context(), rig.Database.Pool, repo, "Not Found", "repository_read"); err != nil {
			t.Fatal(err)
		}
		storeIssueMerge(t, rig.Database, repo, issue, newerMainMerge(true))
		return rig, issue
	}
	t.Run("GitHub answers 502", func(t *testing.T) {
		t.Parallel()
		rig, issue := setUp(t)
		rig.Github.SetPull(70, nil, http.StatusBadGateway)
		wantWriteRefusedOnCredit(t, rig, issue, 70, apitest.AfterMergeC1)
	})
	t.Run("the whole history credits no issue", func(t *testing.T) {
		t.Parallel()
		rig, issue := setUp(t)
		pull := apitest.AfterMergePull("", 70, afterMergeH1, "work/70", "main", apitest.AfterMergeM, afterMergeT)
		pull["title"] = "Tidy the build"
		rig.Github.SetPull(70, pull, 0)
		rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
		if rig.Github.PullReadsOf(70) == 0 {
			t.Errorf("k5's pass write asked GitHub nothing about #70, want its credit read: whether the issue merged rests on it")
		}
		k5 := rig.Read(t, issue)["k5"]
		if k5.ComparedNothing != model.ReasonNotMerged || len(k5.ComparedWith) != 0 {
			t.Errorf("k5 compares with %+v (compared_nothing %q), want nothing for %s: #70's whole history credits no issue",
				k5.ComparedWith, k5.ComparedNothing, model.ReasonNotMerged)
		}
	})
}

func TestAnUnlandedSideMergeCauseOnlyTiesToDefaultBranchChecks(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "SIDECH", nil)
		rig.Upload(t, scopedBranchChecks)
		database := rig.stack.rig.Database
		for _, check := range []string{"k5", "k6", "k7", "k8"} {
			recordDiagnosticKeyless(t, rig, check+"'s pass at the middle merge", check, apitest.AfterMergeM)
		}
		apitest.SeedAfterMergeMain(t, database, parityRepo, apitest.AfterMergeM)
		for _, merged := range []issueMerge{
			{69, unprovenOlderHead, "work/69", "side-a", apitest.AfterMergeC0, true, false, 9 * time.Hour},
			{70, afterMergeH1, "work/70", "main", apitest.AfterMergeM, true, true, 10 * time.Hour},
			{71, unprovenSideHead, "work/71", "side-b", unprovenSideMerge, true, true, 11 * time.Hour},
		} {
			storeIssueMerge(t, database, parityRepo, rig.issue, merged)
		}
		at := rig.clock.Now().Truncate(time.Microsecond)
		const writer, failure = "the history writer", "GitHub answered 502"
		for _, number := range []int{70, 71} {
			stampStoredHead(t, database, parityRepo, number, writer, failure, at)
		}
		read, id, lines := readLoggedWithoutGitHub(t, rig, caller, "the read of an unlanded unproven side merge beside a main merge")
		for _, check := range []string{"k5", "k6", "k7", "k8"} {
			wantNotKnown(t, read, check)
		}
		middle := causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(70)}, stillUnprovenCause}
		side := causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(71)}, stillUnprovenCause}
		wantEarlier(t, lines, id, middle, earlierAt(writer, at, failure))
		wantEarlier(t, lines, id, side, earlierAt(writer, at, failure))
		wantCauseOnceFor(t, lines, id, middle, "k5", "k6", "k7", "k8")
		wantCauseOnceFor(t, lines, id, side, "k6", "k8")
	})
}

func TestMergeDisagreementRecordsUnprovenCausesThroughTheFirstProvenBoundary(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	const (
		commitN       = "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1"
		commitO       = "f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2"
		headN         = "f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3"
		headO         = "f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4"
		refusedBy     = "the writer whose refusal stamped #70"
		refusedReason = "pull request 70 was refused"
		failedBy      = "the writer whose history read failed"
		failure       = "GitHub answered 502"
	)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "BOUNDARY", nil)
		rig.Upload(t, parityDefaultBranchCheck)
		database := rig.stack.rig.Database
		recordDiagnosticKeyless(t, rig, "pass at the stamped middle merge", "d1", apitest.AfterMergeM)
		apitest.SeedAfterMergeMain(t, database, parityRepo, apitest.AfterMergeM, commitN, commitO)
		for _, merged := range []issueMerge{
			{68, unprovenLandingHead, "work/68", "main", unprovenOlderMerge, true, true, 8 * time.Hour},
			{69, unprovenOlderHead, "work/69", "side-a", apitest.AfterMergeC0, true, false, 9 * time.Hour},
			{70, afterMergeH1, "work/70", "main", apitest.AfterMergeM, true, true, 10 * time.Hour},
			{71, headN, "work/71", "main", commitN, true, true, 11 * time.Hour},
			{72, headO, "work/72", "main", commitO, true, true, 12 * time.Hour},
		} {
			storeIssueMerge(t, database, parityRepo, rig.issue, merged)
		}
		stampedAt := rig.clock.Now().Add(-10 * time.Minute).Truncate(time.Microsecond)
		failedAt := stampedAt.Add(time.Minute)
		stampStoredHead(t, database, parityRepo, 70, refusedBy, refusedReason, stampedAt)
		for _, number := range []int{71, 72} {
			stampStoredHead(t, database, parityRepo, number, failedBy, failure, failedAt)
		}
		read, id, lines := readLoggedWithoutGitHub(t, rig, caller, "the read of three unproven merges before the proven boundary")
		wantNotKnown(t, read, "d1")
		wantStamped := causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(70)}, stillUnprovenCause}
		wantEarlier(t, lines, id, wantStamped, earlierAt(refusedBy, stampedAt, refusedReason))
		wantCauseOnceFor(t, lines, id, wantStamped, "d1")
		for _, number := range []int{71, 72} {
			wantFailed := causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(number)}, stillUnprovenCause}
			wantEarlier(t, lines, id, wantFailed, earlierAt(failedBy, failedAt, failure))
			wantCauseOnceFor(t, lines, id, wantFailed, "d1")
		}
		if causes := causeLines(lines, id, causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(68)}, ""}); len(causes) != 0 {
			t.Errorf("the merge older than the first proven boundary caused uncertainty: %v", causes)
		}
	})
}

func TestAnOlderUnprovenMergeBelowAProvenLandingDoesNotCauseAfterMergeUncertainty(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "OLDERCAUSE", nil)
		rig.Upload(t, scopedBranchChecks)
		database := rig.stack.rig.Database
		for _, check := range []string{"k5", "k6", "k7", "k8"} {
			recordDiagnosticKeyless(t, rig, check+"'s pass at the middle merge", check, apitest.AfterMergeM)
		}
		apitest.SeedAfterMergeMain(t, database, parityRepo, apitest.AfterMergeM)
		for _, merged := range []issueMerge{
			{69, unprovenOlderHead, "work/69", "main", apitest.AfterMergeC0, true, false, 9*time.Hour + 30*time.Minute},
			{70, unprovenLandingHead, "work/70", "main", unprovenOlderMerge, true, true, 9 * time.Hour},
			{71, afterMergeH1, "work/71", "main", apitest.AfterMergeM, true, true, 10 * time.Hour},
		} {
			storeIssueMerge(t, database, parityRepo, rig.issue, merged)
		}
		at := rig.clock.Now().Truncate(time.Microsecond)
		const writer, failure = "the history writer", "GitHub answered 502"
		for _, number := range []int{70, 71} {
			stampStoredHead(t, database, parityRepo, number, writer, failure, at)
		}
		read, id, lines := readLoggedWithoutGitHub(t, rig, caller, "the read of an uncertain main merge older than a proven one")
		for _, check := range []string{"k5", "k6", "k7", "k8"} {
			wantNotKnown(t, read, check)
		}
		if causes := causeLines(lines, id, causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(70)}, ""}); len(causes) != 0 {
			t.Errorf("the dominated merge #70 caused uncertainty: %v", causes)
		}
		newest := causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(71)}, stillUnprovenCause}
		wantEarlier(t, lines, id, newest, earlierAt(writer, at, failure))
		wantCauseOnceFor(t, lines, id, newest, "k5", "k6", "k7", "k8")
	})
}

func TestALinkedPassAtTheDecidingCommitKeepsAnUncertainOwnFailure(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/tools"
	for _, when := range []string{"after_merge", "default_branch"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.LinkedRepositoriesGitHub(t, &apitest.LinkedGitHub{
				Held:     map[string][]string{own: {apitest.AfterMergeM}, linked: {apitest.AfterMergeM, afterMergeH1}},
				Pulls:    map[string]string{linked + "#9": "merged"},
				Branches: map[string][]string{own + ":main": {apitest.AfterMergeM}, linked + ":main": {apitest.AfterMergeM}},
				Erroring: []string{own},
			})
			issue := testserver.IssueInRepository(t, handler, "SAME", own, "An uncertain failure beside a linked pass").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k6", `when="`+when+`"`))
			apitest.LinkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
			apitest.WriteKnownMergeOnBase(t, database, linked, 9, afterMergeH1, "", "main", apitest.AfterMergeM)
			for _, repo := range []string{own, linked} {
				apitest.WriteResultsDefaultBranch(t, database, repo, "main")
				apitest.WriteResultsBranchMembership(t, database, repo, "main", apitest.AfterMergeM, []string{apitest.AfterMergeM}, nil)
			}
			fail := testserver.RecordAfterMerge(t, handler, issue, "k6", "tester", "fail", apitest.AfterMergeM)
			pass := testserver.RecordAfterMerge(t, handler, issue, "k6", "tester", "pass", apitest.AfterMergeM)
			if _, err := database.Pool.Exec(t.Context(), `update check_results set commit_repo = $2 where id = $1::uuid`, pass, linked); err != nil {
				t.Fatal(err)
			}
			storeIssueMerge(t, database, own, issue, issueMerge{70, afterMergeH1, "work/70", "main", apitest.AfterMergeM, true, true, 10 * time.Hour})
			stampStoredHead(t, database, own, 70, "merge-reconcile", "GitHub answered 500", time.Now())
			read := apitest.ReadAfterMerge(t, handler, issue)["k6"]
			if result := read.Result(t, fail); result.CommitStands.Answer != "unknown" {
				t.Fatalf("own failure stands %+v, want unknown before judging the aggregate", result.CommitStands)
			}
			if result := read.Result(t, pass); result.CommitStands.Answer != "at_basis" {
				t.Fatalf("linked pass stands %+v, want at_basis at the same deciding commit", result.CommitStands)
			}
			if read.PassStands.Answer != "unknown" {
				t.Errorf("k6 stands %+v, want unknown while the failure at its deciding commit is unresolved", read.PassStands)
			}
			response := closeCheckPatch(t, handler, issue, "done")
			if response.Code != http.StatusConflict && response.Code != http.StatusServiceUnavailable {
				t.Errorf("close answered %d %s, want refusal", response.Code, response.Body.String())
			}
			apitest.CloseCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func TestACloseRevalidatesAStoredHeadItExcluded(t *testing.T) {
	t.Parallel()
	for _, loseProof := range []bool{false, true} {
		name := "stable exclusion"
		if loseProof {
			name = "exclusion loses proof"
		}
		t.Run(name, func(t *testing.T) {
			options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			settlement := &afterCloseSettlementDocs{API: api.ServerDepsForTest(served).Docs}
			api.ServerDepsForTest(served).Docs = settlement
			issue := testserver.IssueInRepository(t, handler, "EXCLUDE", apitest.CloseCheckRepo, name).Key
			other := testserver.IssueInRepository(t, handler, "ELSE", apitest.CloseCheckRepo, "A separate proven credit").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
			apitest.CloseCheckStoredMerge(t, database, issue)
			apitest.WriteHead(t, database, apitest.CloseCheckRepo, 62, apitest.HeadCommit, "open", issue)
			apitest.WriteHead(t, database, apitest.CloseCheckRepo, 63, unheadedCommit, "open", other)
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.HeadCommit)
			testserver.CloseCheckResult(t, handler, issue, "k1", "fail", unheadedCommit)
			if stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k1").PassStands; stands.Answer != "yes" {
				t.Fatalf("initial comparison stands %+v, want yes after excluding the other issue's head", stands)
			}
			reached := false
			settlement.after = func() {
				reached = true
				if loseProof {
					if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads
						set attribution_complete = false, attribution_whole_read_at = null
						where repo = $1 and number = 63`, apitest.CloseCheckRepo); err != nil {
						t.Fatal(err)
					}
					stampStoredHead(t, database, apitest.CloseCheckRepo, 63, "head-reconcile", "discovery unavailable", time.Now())
				}
			}
			response := closeCheckPatch(t, handler, issue, "done")
			if !reached {
				t.Fatal("close did not reach the settlement boundary")
			}
			if !loseProof {
				apitest.RequireTaken(t, "close with stable exclusion proof", response, http.StatusOK)
				apitest.CloseCheckStatus(t, database, issue, "done", true)
				return
			}
			apitest.CloseCheckRefusal(t, response, http.StatusServiceUnavailable, apitest.CloseCheckUnreadable, "k1")
			apitest.CloseCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func closeCheckPatch(t *testing.T, handler http.Handler, issue, status string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": status}, "alice")
}

type afterCloseSettlementDocs struct {
	docs.API
	after func()
	once  sync.Once
}

func (d *afterCloseSettlementDocs) SettleIssueDocuments(ctx context.Context, issueKey string) error {
	err := d.API.SettleIssueDocuments(ctx, issueKey)
	if d.after != nil {
		d.once.Do(d.after)
	}
	return err
}
