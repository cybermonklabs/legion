//go:build testhooks

package issuestate_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	closeLinkedOwnHead    = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
	closeLinkedOwnMerge   = "c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6"
	closeLinkedToolsHead  = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"
	closeLinkedToolsMerge = "c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8"
	closeLinkedShared     = "c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9"
)

type closeLinkedResults int

const (
	closeOwnPassNewest closeLinkedResults = iota
	closeLinkedFailNewest
	closeLinkedPassAlone
)

func closeLinkedSharedRig(t *testing.T, title string, results closeLinkedResults, answer func(base, head string) (int, string), routes ...apitest.GitHubRoute) (closeRig, func() int) {
	t.Helper()
	options, counter := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true, closeTools: true}, nil, "main", answer, routes...)
	rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
	askedHold := func() int {
		asked := 0
		for _, request := range counter.Requests() {
			if strings.HasSuffix(request.Path, "/compare/"+closeLinkedShared+"..."+closeLinkedToolsMerge) {
				asked++
			}
		}
		return asked
	}
	rig.open(t, title, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 12, closeLinkedOwnHead, rig.issue, "main", closeLinkedOwnMerge)
	apitest.WriteKnownMergeOnBase(t, rig.database, closeTools, 70, closeLinkedToolsHead, "", "main", closeLinkedToolsMerge)
	apitest.LinkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70")
	switch results {
	case closeOwnPassNewest:
		rig.record(t, "k1", "fail", closeLinkedShared, closeTools)
		rig.record(t, "k1", "pass", closeLinkedShared, apitest.CloseCheckRepo)
	case closeLinkedFailNewest:
		rig.record(t, "k1", "pass", closeLinkedShared, apitest.CloseCheckRepo)
		rig.record(t, "k1", "fail", closeLinkedShared, closeTools)
	case closeLinkedPassAlone:
		rig.record(t, "k1", "pass", closeLinkedShared, closeTools)
	}
	apitest.WriteBranchAnswer(t, rig.database, apitest.CloseCheckRepo, "main", closeLinkedShared, true)
	closeHolds(t, rig.database, apitest.CloseCheckRepo, closeLinkedShared, closeLinkedOwnMerge, true)
	return rig, askedHold
}

func closeCompareAnswers(answers map[[2]string]int) func(base, head string) (int, string) {
	return func(base, head string) (int, string) {
		switch status := answers[[2]string{base, head}]; status {
		case 0:
			return http.StatusOK, "diverged"
		case http.StatusOK:
			return http.StatusOK, "behind"
		default:
			return status, ""
		}
	}
}

func (rig closeRig) ageLinkedNegativeBranchAnswer(t *testing.T) {
	t.Helper()
	tag, err := rig.database.Pool.Exec(context.Background(), `
		update branch_commits set checked_at = now() - interval '6 minutes'
		where repo = lower($1) and branch = 'main' and sha = $2 and not on_branch
	`, closeTools, closeLinkedShared)
	if err != nil || tag.RowsAffected() != 1 {
		t.Errorf("age the linked repository's negative branch answer: %v, %d rows", err, tag.RowsAffected())
	}
}

func (rig closeRig) readsYesAfterATakenClose() closeRig {
	rig.check = func(t *testing.T, path closePath, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusOK || path == closeByDryRun {
			return
		}
		for _, check := range apitest.ReadResults(t, rig.handler, rig.issue).Checks {
			if check.PassStands.Answer != model.PassStandsYes {
				t.Errorf("the close on the %s answered 200, and a read right after answers %s %s/%s",
					path, check.BlockID, check.PassStands.Answer, check.PassStands.Reason)
			}
		}
	}
	return rig
}

func closeExpiredBranchRowRig(storedHold, aged bool, answer func(base, head string) (int, string), results closeLinkedResults) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		rig, _ := closeLinkedSharedRig(t, "A linked repository's negative branch answer expires after the read", results, answer)
		apitest.WriteBranchAnswer(t, rig.database, closeTools, "main", closeLinkedShared, false)
		if storedHold {
			closeHolds(t, rig.database, closeTools, closeLinkedShared, closeLinkedToolsMerge, true)
		}
		rig.expectEvery(t, model.PassStandsYes)
		if aged {
			rig.atFirstConfirmation(func() { rig.ageLinkedNegativeBranchAnswer(t) })
		}
		return rig.readsYesAfterATakenClose()
	}
}

func runCloseCases(t *testing.T, cases []closeCase) {
	t.Helper()
	for _, c := range cases {
		for _, path := range closePaths {
			want, held := c.want[path]
			if !held {
				continue
			}
			t.Run(c.name+"/"+string(path), func(t *testing.T) {
				t.Parallel()
				runCloseCase(t, c, path, want)
			})
		}
	}
}

func TestACloseFillsABranchAnswerThatExpiredAfterItsRead(t *testing.T) {
	t.Parallel()
	behind := func(storedHold bool) func(base, head string) (int, string) {
		answers := map[[2]string]int{{"main", closeLinkedShared}: http.StatusOK}
		if !storedHold {
			answers[[2]string{closeLinkedShared, closeLinkedToolsMerge}] = http.StatusOK
		}
		return closeCompareAnswers(answers)
	}
	refused := closeNotPassing("k1 (unknown, pass_and_fail)").confirmedIn(2)
	var cases []closeCase
	for _, storedHold := range []bool{true, false} {
		name := "hold_stored"
		if !storedHold {
			name = "hold_unstored"
		}
		cases = append(cases,
			closeCase{name: name + "/aged", want: byPath(refused, refused, closeTaken),
				build: closeExpiredBranchRowRig(storedHold, true, behind(storedHold), closeOwnPassNewest)},
			closeCase{name: name + "/fresh", want: onEveryPath(closeTaken.atOnce()),
				build: closeExpiredBranchRowRig(storedHold, false, behind(storedHold), closeOwnPassNewest)})
	}
	runCloseCases(t, cases)
}

func TestACloseWhoseFillFailsTakesTheFailedAnswerAsItsRead(t *testing.T) {
	t.Parallel()
	failing := closeCompareAnswers(map[[2]string]int{{"main", closeLinkedShared}: http.StatusBadGateway})
	unreadable := closeUnreadable("k1 (unknown, read_failed)").confirmedIn(2)
	runCloseCases(t, []closeCase{
		{name: "the_verdict_skips_it", want: byPath(closeTaken.confirmedIn(2), closeTaken.confirmedIn(3), closeTaken),
			build: closeExpiredBranchRowRig(true, true, failing, closeOwnPassNewest)},
		{name: "the_verdict_uses_it", want: byPath(unreadable, unreadable, closeTaken),
			build: closeExpiredBranchRowRig(true, true, failing, closeLinkedFailNewest)},
	})
}

func closeUnreadLinkedMergeRig(mode string, results closeLinkedResults) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		var reads atomic.Int64
		pull := strings.TrimSuffix(strings.TrimPrefix(closeMergedPull(closeTools, 70, "Tools work", "legion/tools",
			closeLinkedToolsHead, closeLinkedToolsMerge, "2026-11-20T12:00:00Z"), "["), "]")
		rig, _ := closeLinkedSharedRig(t, "A linked result whose merge commit storage lacks", results,
			closeCompareAnswers(map[[2]string]int{{"main", closeLinkedShared}: http.StatusOK}),
			apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}", Handler: func(w http.ResponseWriter, r *http.Request) {
				if r.PathValue("owner")+"/"+r.PathValue("repo") != closeTools || r.PathValue("number") != "70" {
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"message":"Not Found"}`)
					return
				}
				reads.Add(1)
				fmt.Fprint(w, pull)
			}},
			closeCommitList)
		apitest.WriteBranchAnswer(t, rig.database, closeTools, "main", closeLinkedShared, results == closeLinkedPassAlone)
		closeHolds(t, rig.database, closeTools, closeLinkedShared, closeLinkedToolsMerge, true)
		rig.expectEvery(t, model.PassStandsYes)
		apitest.SeedExec(t, rig.database, "the linked merge's commit is unread in storage", `
			update pull_request_heads set merge_commit_sha = default, event_at = null
			where repo = $1 and number = 70
		`, closeTools)
		if mode == "store_fails" {
			apitest.RefuseHeadWrites(t, rig.database, 70)
		} else if mode == "rejected" {
			apitest.SeedExec(t, rig.database, "reject the linked merge write without a database error", `
				create function reject_close_linked_merge() returns trigger language plpgsql as $$
				begin
					return null;
				end $$`)
			apitest.SeedExec(t, rig.database, "install the non-applying linked merge write", `
				create trigger reject_close_linked_merge before insert or update on pull_request_heads
				for each row when (new.number = 70) execute function reject_close_linked_merge()`)
		}
		if results == closeLinkedPassAlone {
			ctx := store.WithoutBeforeCommit(checkkit.WithCloseRequest(t.Context(), rig.issue))
			live, reader, err := checkkit.ServerDiscoverIssueChecksForTest(rig.served.Server, ctx, rig.issue, checkkit.NoCommitNamedForTest, true, nil, nil, *checkkit.NewResultsViewForTest(core.ResultsViewFieldsForTest{CloseChecks: true}), nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := apitest.CheckOf(t, apitest.IssueResults{Checks: live.Checks}, "k1").PassStands.Answer; got != model.PassStandsYes {
				t.Fatalf("the live linked merge premise answers %s, want yes", got)
			}
			read := checkkit.NewCloseCheckReadForTest(checkkit.CloseCheckReadFieldsForTest{Copies: checkkit.CloseCopiesOfForTest(reader)})
			(*checkkit.CloseCheckReadRunForTest(read)), err = issuekit.ServerCloseRunOfForTest(rig.served.Server, ctx, reader)
			if err != nil {
				t.Fatal(err)
			}
			view, err := issuekit.ServerCaptureCloseViewForTest(rig.served.Server, ctx, rig.database.Pool, rig.issue, read, checkkit.CloseRunQueriesForTest((*checkkit.CloseCheckReadRunForTest(read)), nil, checkkit.CloseCheckReadCopiesForTest(read)))
			if err != nil {
				t.Fatal(err)
			}
			stored, err := issuekit.ServerDecideFromStorageForTest(rig.served.Server, ctx, rig.issue, read, view, false, checkkit.CloseCheckReadRemoteForTest(read, ctx), nil)
			if err != nil {
				t.Fatal(err)
			}
			if checkkit.StoredDecisionPassesForTest(stored) && !checkkit.CloseMissesAnyForTest((*checkkit.StoredDecisionMissesForTest(&stored))) {
				t.Fatalf("storage already passes the linked-only check before its merge fill: %+v", stored)
			}
		}
		before := reads.Load()
		rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
			if mode != "stored" {
				if got := apitest.CountRows(t, rig.database, `
					select count(*) from pull_request_heads
					where repo = $1 and number = 70 and coalesce(merge_commit_sha, '') = ''
				`, closeTools); got != 1 {
					t.Errorf("the close on the %s replaced the unread merge of %s#70", path, closeTools)
				}
			}
			if path == closeByDryRun {
				return
			}
			if mode == "stored" {
				if got := apitest.CountRows(t, rig.database, `
					select count(*) from pull_request_heads
					where repo = $1 and number = 70 and merge_commit_sha = $2
				`, closeTools, closeLinkedToolsMerge); got != 1 {
					t.Errorf("the close on the %s left %d stored merges for %s#70 at %s, want one", path, got, closeTools, closeLinkedToolsMerge)
				}
			}
			wantReads := int64(1)
			if path == closeByVerifiedPost && mode != "stored" && results == closeLinkedPassAlone {
				wantReads = closeAttempts(path)
			}
			if got := reads.Load() - before; got != wantReads {
				t.Errorf("the close on the %s read %s#70 from GitHub %d times, want %d, one in each attempt", path, closeTools, got, wantReads)
			}
		}
		return rig
	}
}

func TestACloseWhoseMergeRefreshFailsToStoreKeepsTheMergeMissing(t *testing.T) {
	t.Parallel()
	runCloseCases(t, []closeCase{
		{name: "store_fails_unused", want: onEveryPath(closeTaken.atOnce()),
			build: closeUnreadLinkedMergeRig("store_fails", closeOwnPassNewest)},
		{name: "rejected_unused", want: onEveryPath(closeTaken.atOnce()),
			build: closeUnreadLinkedMergeRig("rejected", closeOwnPassNewest)},
		{name: "store_fails_needed", want: byPath(closeUnreadable("k1 (unknown, read_failed)").confirmedIn(1), closeUnreadable("k1 (unknown, read_failed)").confirmedIn(1), closeTaken),
			build: closeUnreadLinkedMergeRig("store_fails", closeLinkedPassAlone)},
		{name: "rejected_needed", want: byPath(closeUnreadable("k1 (unknown, read_failed)").confirmedIn(1), closeUnreadable("k1 (unknown, read_failed)").confirmedIn(1), closeTaken),
			build: closeUnreadLinkedMergeRig("rejected", closeLinkedPassAlone)},
		{name: "stored_unused", want: byPath(closeTaken.confirmedIn(2), closeTaken.confirmedIn(3), closeTaken), build: closeUnreadLinkedMergeRig("stored", closeOwnPassNewest)},
		{name: "stored_needed", want: byPath(closeTaken.confirmedIn(2), closeTaken.confirmedIn(3), closeTaken), build: closeUnreadLinkedMergeRig("stored", closeLinkedPassAlone)},
	})
}

func closeStoredAncestryRig(results closeLinkedResults) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		rig, askedHold := closeLinkedSharedRig(t, "Another reader stores the ancestry GitHub failed to answer", results, closeCompareAnswers(map[[2]string]int{
			{"main", closeLinkedShared}:                http.StatusOK,
			{closeLinkedShared, closeLinkedToolsMerge}: http.StatusBadGateway,
		}))
		apitest.WriteBranchAnswer(t, rig.database, closeTools, "main", closeLinkedShared, true)
		before := map[string]string{"k1": model.PassStandsYes}
		if results == closeLinkedPassAlone {
			before["k1"] = model.PassStandsUnknown
		}
		rig.expect(t, before)
		asked := askedHold()
		rig.atFirstConfirmation(func() { closeHolds(t, rig.database, closeTools, closeLinkedShared, closeLinkedToolsMerge, true) })
		taken := rig.readsYesAfterATakenClose().check
		rig.check = func(t *testing.T, path closePath, answer *httptest.ResponseRecorder) {
			if got := askedHold() - asked; got != 1 {
				t.Errorf("the close on the %s asked GitHub whether %s holds %s %d times, want once", path, closeLinkedShared, closeLinkedToolsMerge, got)
			}
			taken(t, path, answer)
		}
		return rig
	}
}

func TestAStoredAncestryAnswerDecidesBeforeAFailedAskOfTheSameRequest(t *testing.T) {
	t.Parallel()
	refused := closeNotPassing("k1 (unknown, pass_and_fail)").confirmedIn(2)
	runCloseCases(t, []closeCase{
		{name: "a_linked_failure", want: byPath(refused, refused, closeTaken), build: closeStoredAncestryRig(closeOwnPassNewest)},
		{name: "a_linked_pass_alone", want: byPath(closeTaken.confirmedIn(2), closeTaken.confirmedIn(4), closeUnreadable("k1 (unknown, read_failed)")),
			build: closeStoredAncestryRig(closeLinkedPassAlone)},
	})
}

type closeLookupOutsideScope int

const (
	closeLookupFindsNone closeLookupOutsideScope = iota
	closeLookupFails
	closeLookupFindsNewerMerge
)

func closeLookupOutsideScopeRig(lookup closeLookupOutsideScope) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			elsewhere  = "cacacacacacacacacacacacacacacacacacacaca"
			newerMerge = "cececececececececececececececececececece"
		)
		newer := closeMergedPull(closeTools, 71, "The next tools work", "legion/next", elsewhere, newerMerge, "2026-11-25T12:00:00Z")
		var asked atomic.Int64
		options, counter := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true, closeTools: true}, nil, "main",
			closeBehind([2]string{"main", closeLinkedOwnMerge}, [2]string{"main", closeLinkedToolsMerge}, [2]string{"main", newerMerge},
				[2]string{newerMerge, closeLinkedToolsMerge}),
			apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", Handler: func(w http.ResponseWriter, r *http.Request) {
				if r.PathValue("owner")+"/"+r.PathValue("repo") != closeTools || r.PathValue("sha") != elsewhere {
					fmt.Fprint(w, `[]`)
					return
				}
				asked.Add(1)
				switch lookup {
				case closeLookupFails:
					w.WriteHeader(http.StatusBadGateway)
					fmt.Fprint(w, `{"message":"bad gateway"}`)
				case closeLookupFindsNewerMerge:
					fmt.Fprint(w, newer)
				default:
					fmt.Fprint(w, `[]`)
				}
			}},
			apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}", Handler: func(w http.ResponseWriter, r *http.Request) {
				if lookup != closeLookupFindsNewerMerge || r.PathValue("number") != "71" {
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"message":"Not Found"}`)
					return
				}
				fmt.Fprint(w, strings.TrimSuffix(strings.TrimPrefix(newer, "["), "]"))
			}},
			closeCommitList)
		rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
		rig.open(t, "A default-branch check rests on a repository no before-merge check covers",
			apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` ci_repo="`+apitest.CloseCheckRepo+`"`)+"\n"+
				apitest.CiCheckBlock("d1", apitest.CiCheckOrdinary+` when="default_branch" ci_repo="`+closeTools+`"`))
		apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 12, closeLinkedOwnHead, rig.issue, "main", closeLinkedOwnMerge)
		apitest.WriteKnownMergeOnBase(t, rig.database, closeTools, 70, closeLinkedToolsHead, "", "main", closeLinkedToolsMerge)
		links := []string{"https://github.com/acme/tools/pull/70"}
		if lookup == closeLookupFindsNewerMerge {
			links = append(links, "https://github.com/acme/tools/pull/71")
		}
		apitest.LinkPullRequests(t, rig.handler, rig.issue, links...)
		rig.record(t, "k1", "pass", closeLinkedOwnHead, apitest.CloseCheckRepo)
		rig.record(t, "k1", "pass", elsewhere, closeTools)
		rig.record(t, "d1", "pass", closeLinkedToolsMerge, closeTools)
		testserver.ForgetCommitPullReads(t, rig.served)
		rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
			if asked.Load() == 0 {
				t.Errorf("the close on the %s asked GitHub nothing about the pull requests of %s@%s", path, closeTools, elsewhere)
			}
		}
		return rig
	}
}

func TestACloseAsksForTheHeadsOfARepositoryOnlyADefaultBranchCheckReads(t *testing.T) {
	t.Parallel()
	runCloseCases(t, []closeCase{
		{name: "lookup_fails", want: onEveryPath(closeUnreadable("d1 (unknown, read_failed)")), build: closeLookupOutsideScopeRig(closeLookupFails)},
		{name: "lookup_finds_none", want: onEveryPath(closeTaken), build: closeLookupOutsideScopeRig(closeLookupFindsNone)},
		{name: "lookup_finds_a_newer_merge", want: onEveryPath(closeNotPassing("d1 (no")), build: closeLookupOutsideScopeRig(closeLookupFindsNewerMerge)},
	})
}

func TestAResultsReadAsksForTheHeadsOfARepositoryOnlyADefaultBranchCheckReads(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		lookup closeLookupOutsideScope
		want   string
	}{
		"lookup_fails":               {closeLookupFails, model.PassStandsUnknown},
		"lookup_finds_none":          {closeLookupFindsNone, model.PassStandsYes},
		"lookup_finds_a_newer_merge": {closeLookupFindsNewerMerge, model.PassStandsNo},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			closeLookupOutsideScopeRig(c.lookup)(t, closeByPatch).expect(t, map[string]string{"k1": model.PassStandsYes, "d1": c.want})
		})
	}
}

func TestAResultsReadWhoseMergeRefreshFailsToStoreKnowsNoMerge(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]string{"store_fails": model.PassStandsUnknown, "stored": model.PassStandsYes} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			closeUnreadLinkedMergeRig(mode, closeLinkedPassAlone)(t, closeByPatch).expect(t, map[string]string{"k1": want})
		})
	}
}

func closeRowExpiredBeforeRig(t *testing.T, _ closePath) closeRig {
	rig, _ := closeLinkedSharedRig(t, "A linked repository's negative branch answer expired before the close", closeOwnPassNewest, closeCompareAnswers(nil))
	apitest.WriteBranchAnswer(t, rig.database, closeTools, "main", closeLinkedShared, false)
	closeHolds(t, rig.database, closeTools, closeLinkedShared, closeLinkedToolsMerge, true)
	rig.ageLinkedNegativeBranchAnswer(t)
	closeCheckRefuseWrites(t, rig.database, "branch_commits", "true")
	rig.expectEvery(t, model.PassStandsYes)
	return rig
}

func closeUnstoredBranchRefusalRig(verdict string, onBranch bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			head   = "cbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcb"
			merge  = "cccccccccccccccccccccccccccccccccccccccc"
			placed = "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"
		)
		pairs := [][2]string{{"main", merge}}
		if onBranch {
			pairs = append(pairs, [2]string{"main", placed})
		}
		rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true}, closeBehind(pairs...))
		rig.open(t, "A refusal rests on a branch answer storage refuses", apitest.CiCheckBlock("k9", `when="after_merge"`))
		apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 12, head, rig.issue, "main", merge)
		closeHolds(t, rig.database, apitest.CloseCheckRepo, placed, merge, true)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k9", verdict, placed)
		closeCheckRefuseWrites(t, rig.database, "branch_commits", "true")
		return rig
	}
}

func TestACloseWhoseBranchAnswersAreNotStoredKeepsItsAnswer(t *testing.T) {
	t.Parallel()
	runCloseCases(t, []closeCase{
		{name: "expired_before_the_close", want: onEveryPath(closeTaken.atOnce()), build: closeRowExpiredBeforeRig},
		{name: "refused_pass_off_the_branch", want: onEveryPath(closeNotPassing("k9 (no, no_result)").confirmedIn(1)), build: closeUnstoredBranchRefusalRig("pass", false)},
		{name: "refused_fail_on_the_branch", want: onEveryPath(closeNotPassing("k9 (no, fail)").confirmedIn(1)), build: closeUnstoredBranchRefusalRig("fail", true)},
	})
}

type closeFailingRecords struct {
	delivery.CIRecords
	number string
	armed  atomic.Bool
}

func (r *closeFailingRecords) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	if number == r.number && r.armed.CompareAndSwap(true, false) {
		return cistore.State{}, false, errors.New("the listener's bucket did not answer")
	}
	return r.CIRecords.Head(ctx, owner, repo, number, sha)
}

func TestAnEarlierListenerRecordErrorHidesNoLaterMiss(t *testing.T) {
	t.Parallel()
	const head = "4b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
	for _, row := range []struct {
		name      string
		otherPass bool
	}{
		{name: "actions_only"},
		{name: "another_app_passes", otherPass: true},
	} {
		for _, path := range closeRequestPaths {
			if path.projects {
				continue
			}
			t.Run(row.name+"/"+path.name, func(t *testing.T) {
				t.Parallel()
				runs := apitest.NewCheckRunsFake()
				runs.Record = apitest.NewListenerCIRig(t)
				handler, database, served := closeCheckRunsServed(t, runs.Serve, runs.Record)
				issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "An earlier record error beside a later miss").Key
				other := apitest.CreateOutcomeIssue(t, handler, "CLOSE", "The issue #12 belongs to while the close reads")
				apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
				apitest.WriteHead(t, database, apitest.CloseCheckRepo, 11, head, "merged", issue)
				apitest.WriteHead(t, database, apitest.CloseCheckRepo, 12, head, "merged", issue)
				apitest.SeedExec(t, database, "#11 comes first at the head", `
					update pull_request_heads set checked_at = now() - interval '1 hour', event_at = now() - interval '1 hour'
					where repo = $1 and number = 12
				`, apitest.CloseCheckRepo)
				listed := []map[string]any{apitest.CompletedRun(20, apitest.CiCheckRun, "success")}
				if row.otherPass {
					otherRun := apitest.CompletedRun(21, apitest.CiCheckRun, "success")
					otherRun["app"] = map[string]any{"id": 57789, "slug": "another-app"}
					listed = append(listed, otherRun)
					apitest.RecordListenerCIRuns(t, runs.Record, apitest.CloseCheckRepo, 12, head, listed)
					apitest.StoreCIChecksMap(t, database, apitest.CloseCheckRepo, apitest.CiMapCommit, nil, map[string]int64{apitest.CiCheckRun: 57789}, nil)
				}
				runs.Set(head, listed...)
				apitest.FoldListenerCIWorkflowRun(t, runs.Record, apitest.CloseCheckRepo, 12, head, apitest.CiWorkflowRun{
					Suite: 20, Path: apitest.CiWorkflowPath, Event: "workflow_dispatch", RunID: 20, Attempt: 1, StartedAt: apitest.CiSuiteStartedAt,
				})
				read := apitest.ReadResults(t, handler, issue)
				stands := apitest.CheckOf(t, read, "k1").PassStands
				if row.otherPass {
					if stands.Answer != model.PassStandsYes {
						t.Fatalf("before the close k1 stands %+v, want App 57789's pass beside Actions", stands)
					}
				} else if stands.Answer == model.PassStandsYes {
					t.Fatalf("before the close k1 stands %+v, want no pass from a workflow_dispatch run", stands)
				}
				if row.otherPass {
					check := apitest.CheckOf(t, read, "k1")
					if check.CI == nil || check.CI.Result != "ci-run:21" || len(check.Results) != 1 ||
						check.Results[0].Actor.ID != "another-app" {
						t.Fatalf("before the close k1 reads CI %+v with results %+v, want App 57789's run 21", check.CI, check.Results)
					}
				}
				records := &closeFailingRecords{CIRecords: (*api.ServerDepsForTest(served)).CIRecords, number: "11"}
				records.armed.Store(true)
				(*api.ServerDepsForTest(served)).CIRecords = records
				move := func(to string) {
					apitest.SeedExec(t, database, "credit #12 to "+to, `update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`,
						apitest.CloseCheckRepo, 12, to)
				}
				var reads, confirmations atomic.Int64
				(*api.ServerDepsForTest(served)).Docs = closeRequestDocs{API: (*api.ServerDepsForTest(served)).Docs, read: func(artifact string) {
					if artifact == read.VerificationArtifactID && reads.Add(1) == 1 {
						move(other)
					}
				}}
				(*api.ServerCloseConfirmingForTest(served)) = func(context.Context, string) func() {
					if confirmations.Add(1) == 1 {
						move(issue)
					}
					return nil
				}

				before := runs.Reads(head)
				answer := closeRequestClose(t, handler, issue, path)
				if row.otherPass {
					apitest.RequireTaken(t, "close with App 57789's passing alternative", answer, http.StatusOK)
					apitest.CloseCheckStatus(t, database, issue, "done", true)
				} else {
					apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no")
				}
				if records.armed.Load() {
					t.Error("#11's record never failed to read")
				}
				if got := reads.Load(); got < 2 || confirmations.Load() < 2 {
					t.Errorf("the close read %d times and confirmed %d times, want a read again after the stored run missed #12's record", got, confirmations.Load())
				}
				if got := runs.Reads(head) - before; got != 2 {
					t.Errorf("the close listed %s@%s %d times, want once in each of its two attempts", apitest.CloseCheckRepo, head, got)
				}
			})
		}
	}
}

func closeLinkedLandingsRig(landings int, stored bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			ownHead  = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
			ownMerge = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
			side     = "side/work"
		)
		linked := []string{closeTools, closeGadgets, closeHidden}
		sideHead := func(n int) string { return fmt.Sprintf("b3%038x", n) }
		sideMerge := func(n int) string { return fmt.Sprintf("b4%038x", n) }
		landingMerge := func(n int) string { return fmt.Sprintf("b5%038x", n) }
		repos := map[string]bool{apitest.CloseCheckRepo: true}
		for _, repo := range linked {
			repos[repo] = true
		}
		rig := closeCompareRig(t, repos, func(base, head string) (int, string) {
			if base == "main" && (head == ownMerge || strings.HasPrefix(head, "b4")) {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
		rig.open(t, "Linked side merges land on main while the close confirms", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` when="after_merge"`))
		apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 12, ownHead, rig.issue, "main", ownMerge)
		rig.record(t, "k1", "pass", ownMerge, apitest.CloseCheckRepo)
		var urls []string
		for n, repo := range linked {
			apitest.WriteKnownMergeOnBase(t, rig.database, repo, 70+n, sideHead(n), "", side, sideMerge(n))
			urls = append(urls, fmt.Sprintf("https://github.com/%s/pull/%d", repo, 70+n))
		}
		apitest.LinkPullRequests(t, rig.handler, rig.issue, urls...)
		for n, repo := range linked {
			rig.record(t, "k1", "pass", sideMerge(n), repo)
		}
		rig.expectEvery(t, model.PassStandsYes)
		var landed atomic.Int32
		rig.eachConfirmation(func(int) {
			if int(landed.Load()) >= landings {
				return
			}
			n := int(landed.Add(1)) - 1
			apitest.WriteKnownMergeOnBase(t, rig.database, linked[n], 200+n, sideMerge(n), "", "main", landingMerge(n))
			apitest.SeedExec(t, rig.database, "the landing comes from the side branch", `
				update pull_request_heads set head_ref = $3 where repo = $1 and number = $2
			`, linked[n], 200+n, side)
			if stored {
				apitest.WriteBranchAnswer(t, rig.database, linked[n], "main", sideMerge(n), true)
				apitest.WriteBranchAnswer(t, rig.database, linked[n], "main", landingMerge(n), true)
				closeHolds(t, rig.database, linked[n], sideMerge(n), landingMerge(n), true)
			}
		})
		taken := rig.readsYesAfterATakenClose().check
		rig.check = func(t *testing.T, path closePath, answer *httptest.ResponseRecorder) {
			taken(t, path, answer)
			if !stored && path != closeByDryRun && int(landed.Load()) != landings {
				t.Errorf("the close on the %s reached %d landings, want %d", path, landed.Load(), landings)
			}
		}
		return rig
	}
}

func TestLinkedLandingsAtEachConfirmationEndInARetryOnlyWhileTheyRace(t *testing.T) {
	t.Parallel()
	runCloseCases(t, []closeCase{
		{name: "three_landings", want: byPath(closeRetried.confirmedIn(4), closeTaken.confirmedIn(5), closeTaken), build: closeLinkedLandingsRig(3, false)},
		{name: "one_landing", want: byPath(closeTaken.confirmedIn(2), closeTaken.confirmedIn(3), closeTaken), build: closeLinkedLandingsRig(1, false)},
	})
}

func TestAStoredDecisionTakesWhatItsRequestLearnedAndMissesTheRest(t *testing.T) {
	t.Parallel()
	const issue, branch, merge = "CLOSE-1", "main", "m1"
	now := time.Now()
	expired := now.Add(-2 * delivery.BranchCommitStaleAfter)
	holds, off := true, false
	repo := strings.ToLower(apitest.CloseCheckRepo)
	facts := delivery.CloseFacts{
		Branches: []delivery.CloseBranchFact{
			{Repo: apitest.CloseCheckRepo, Branch: branch, Commit: "expired", OnBranch: &off, CheckedAt: &expired},
			{Repo: apitest.CloseCheckRepo, Branch: branch, Commit: "fresh", OnBranch: &off, CheckedAt: &now},
		},
		Holds: []delivery.CloseHoldFact{
			{Repo: apitest.CloseCheckRepo, Commit: "stored", Merge: merge, Holds: &holds},
			{Repo: apitest.CloseCheckRepo, Commit: "lacking", Merge: merge},
		},
		Merged: []delivery.MergedPullRequest{
			{Repo: apitest.CloseCheckRepo, Number: 1, BaseRef: branch},
			{Repo: apitest.CloseCheckRepo, Number: 2, BaseRef: branch, MergeCommitSHA: merge, MergedAt: &now},
		},
	}
	var asked checkkit.CloseKeySetForTest
	checkkit.CloseKeySetMergeForTest(&asked, apitest.CloseCheckRepo, 1)
	checkkit.CloseKeySetMergeForTest(&asked, apitest.CloseCheckRepo, 2)
	stored := func(remote checkkit.CloseRemoteForTest) *checkkit.ViewFactsForTest {
		view := issuekit.NewCloseViewForTest(issuekit.CloseViewFieldsForTest{CloseStatement: *issuekit.NewCloseStatementForTest(core.CloseStatementFieldsForTest{Snapshot: delivery.CloseSnapshot{Stored: facts}}), Asked: asked})
		return issuekit.CloseViewFactsOfForTest(view, issue, false, false, &remote, nil, now)
	}
	refreshed := func(outcome checkkit.MergeOutcomeForTest) checkkit.CloseRemoteForTest {
		request := checkkit.NewCloseRequestForTest(checkkit.CloseRequestFieldsForTest{CloseAnswers: checkkit.NewCloseAnswersForTest(checkkit.CloseAnswersFieldsForTest{Merges: map[checkkit.MergeRowForTest]checkkit.MergeRefreshForTest{
			checkkit.MergeRowOfForTest(apitest.CloseCheckRepo, 1): *checkkit.NewMergeRefreshForTest(checkkit.MergeRefreshFieldsForTest{Outcome: outcome}),
		}})})
		settled, unstored := checkkit.CloseRequestMergeOutcomesForTest(request)
		return *checkkit.NewCloseRemoteForTest(checkkit.CloseRemoteFieldsForTest{Refreshed: settled, UnstoredMerges: unstored})
	}
	ctx := t.Context()
	for _, row := range []struct {
		name     string
		remote   checkkit.CloseRemoteForTest
		answer   func(f *checkkit.ViewFactsForTest) string
		want     string
		misses   int
		unstored int
	}{
		{"an expired branch answer the request learned nothing of", checkkit.CloseRemoteForTest{},
			func(f *checkkit.ViewFactsForTest) string {
				return f.OnBranch(ctx, apitest.CloseCheckRepo, branch, "expired").String()
			}, delivery.BranchUnknown.String(), 1, 0},
		{"an expired branch answer whose fill failed", *checkkit.NewCloseRemoteForTest(checkkit.CloseRemoteFieldsForTest{UnstoredBranches: map[[3]string]delivery.BranchAnswer{{repo, branch, "expired"}: delivery.BranchUnknown}}),
			func(f *checkkit.ViewFactsForTest) string {
				return f.OnBranch(ctx, apitest.CloseCheckRepo, branch, "expired").String()
			}, delivery.BranchUnknown.String(), 0, 0},
		{"a fresh branch answer beside a failed lookup", *checkkit.NewCloseRemoteForTest(checkkit.CloseRemoteFieldsForTest{UnstoredBranches: map[[3]string]delivery.BranchAnswer{{repo, branch, "fresh"}: delivery.BranchUnknown}}),
			func(f *checkkit.ViewFactsForTest) string {
				return f.OnBranch(ctx, apitest.CloseCheckRepo, branch, "fresh").String()
			}, delivery.BranchDoesNotCarry.String(), 0, 0},
		{"a stored ancestry answer beside a failed ask", *checkkit.NewCloseRemoteForTest(checkkit.CloseRemoteFieldsForTest{Holds: map[[3]string]delivery.HoldAnswer{{repo, "stored", merge}: delivery.HoldUnknown}}),
			func(f *checkkit.ViewFactsForTest) string {
				return core.HoldReadAnswerForTest(f.Holds(ctx, apitest.CloseCheckRepo, "stored", merge)).String()
			}, delivery.Holds.String(), 0, 0},
		{"a lacking ancestry answer the request failed to ask", *checkkit.NewCloseRemoteForTest(checkkit.CloseRemoteFieldsForTest{Holds: map[[3]string]delivery.HoldAnswer{{repo, "lacking", merge}: delivery.HoldUnknown}}),
			func(f *checkkit.ViewFactsForTest) string {
				return core.HoldReadAnswerForTest(f.Holds(ctx, apitest.CloseCheckRepo, "lacking", merge)).String()
			}, delivery.HoldUnknown.String(), 0, 0},
		{"a lacking ancestry answer the request never asked", checkkit.CloseRemoteForTest{},
			func(f *checkkit.ViewFactsForTest) string {
				return core.HoldReadAnswerForTest(f.Holds(ctx, apitest.CloseCheckRepo, "lacking", merge)).String()
			}, delivery.HoldUnknown.String(), 1, 0},
		{"a fixed ancestry answer held by the storage-only decision", *checkkit.NewCloseRemoteForTest(checkkit.CloseRemoteFieldsForTest{StorageOnly: true,
			Holds: map[[3]string]delivery.HoldAnswer{{repo, "lacking", merge}: delivery.Holds}}),
			func(f *checkkit.ViewFactsForTest) string {
				return core.HoldReadAnswerForTest(f.Holds(ctx, apitest.CloseCheckRepo, "lacking", merge)).String()
			}, delivery.Holds.String(), 0, 0},
		{"a stored ancestry answer beside a contrary held answer", *checkkit.NewCloseRemoteForTest(checkkit.CloseRemoteFieldsForTest{StorageOnly: true,
			Holds: map[[3]string]delivery.HoldAnswer{{repo, "stored", merge}: delivery.DoesNotHold}}),
			func(f *checkkit.ViewFactsForTest) string {
				return core.HoldReadAnswerForTest(f.Holds(ctx, apitest.CloseCheckRepo, "stored", merge)).String()
			}, delivery.Holds.String(), 0, 0},
		{"an observed ancestry row vanished", *checkkit.NewCloseRemoteForTest(checkkit.CloseRemoteFieldsForTest{StorageOnly: true,
			HoldRows: map[[3]string]delivery.HoldAnswer{{repo, "lacking", merge}: delivery.Holds},
			Holds:    map[[3]string]delivery.HoldAnswer{{repo, "lacking", merge}: delivery.Holds}}),
			func(f *checkkit.ViewFactsForTest) string {
				return core.HoldReadAnswerForTest(f.Holds(ctx, apitest.CloseCheckRepo, "lacking", merge)).String()
			}, delivery.HoldUnknown.String(), 1, 0},
		{"an observed ancestry row changed", *checkkit.NewCloseRemoteForTest(checkkit.CloseRemoteFieldsForTest{StorageOnly: true,
			HoldRows: map[[3]string]delivery.HoldAnswer{{repo, "stored", merge}: delivery.DoesNotHold},
			Holds:    map[[3]string]delivery.HoldAnswer{{repo, "stored", merge}: delivery.Holds}}),
			func(f *checkkit.ViewFactsForTest) string {
				return core.HoldReadAnswerForTest(f.Holds(ctx, apitest.CloseCheckRepo, "stored", merge)).String()
			}, delivery.HoldUnknown.String(), 1, 0},
		{"a merged row with no merge commit the request never refreshed", checkkit.CloseRemoteForTest{},
			func(f *checkkit.ViewFactsForTest) string {
				learned, _ := f.MergedPull(ctx, apitest.CloseCheckRepo, 1)
				return checkkit.RefreshedMergePullForTest(&learned).MergeCommitSHA
			}, "", 1, 0},
		{"a merged row whose lookup failed", refreshed(checkkit.MergeLookupFailedForTest),
			func(f *checkkit.ViewFactsForTest) string {
				learned, _ := f.MergedPull(ctx, apitest.CloseCheckRepo, 1)
				return checkkit.RefreshedMergePullForTest(&learned).MergeCommitSHA
			}, "", 0, 0},
		{"a merged row whose answer failed to store", refreshed(checkkit.MergeUnstoredForTest),
			func(f *checkkit.ViewFactsForTest) string {
				learned, _ := f.MergedPull(ctx, apitest.CloseCheckRepo, 1)
				return checkkit.RefreshedMergePullForTest(&learned).MergeCommitSHA
			}, "", 0, 1},
		{"a merged row whose refresh applied", refreshed(checkkit.MergeStoredForTest),
			func(f *checkkit.ViewFactsForTest) string {
				learned, _ := f.MergedPull(ctx, apitest.CloseCheckRepo, 1)
				return checkkit.RefreshedMergePullForTest(&learned).MergeCommitSHA
			}, "", 0, 0},
		{"a whole merged row", checkkit.CloseRemoteForTest{},
			func(f *checkkit.ViewFactsForTest) string {
				learned, _ := f.MergedPull(ctx, apitest.CloseCheckRepo, 2)
				return checkkit.RefreshedMergePullForTest(&learned).MergeCommitSHA
			}, merge, 0, 0},
		{"a merged row with no merge commit in the view a write proposes", checkkit.CloseRemoteForTest{},
			func(f *checkkit.ViewFactsForTest) string {
				(*checkkit.ViewFactsProposedForTest(f)) = true
				learned, _ := f.MergedPull(ctx, apitest.CloseCheckRepo, 1)
				return checkkit.RefreshedMergePullForTest(&learned).MergeCommitSHA
			}, "", 1, 0},
	} {
		f := stored(row.remote)
		got := row.answer(f)
		missed := len(checkkit.CloseMissesBranchesForTest(checkkit.ViewFactsMissesForTest(f))) + len(checkkit.CloseMissesHoldsForTest(checkkit.ViewFactsMissesForTest(f))) + len(checkkit.CloseMissesMergedForTest(checkkit.ViewFactsMissesForTest(f))) + checkkit.CloseKeySetSizeForTest((*checkkit.CloseMissesKeysForTest(checkkit.ViewFactsMissesForTest(f))))
		unstored := len(checkkit.CloseMissesBranchesForTest(checkkit.ViewFactsUnstoredForTest(f))) + len(checkkit.CloseMissesHoldsForTest(checkkit.ViewFactsUnstoredForTest(f))) + len(checkkit.CloseMissesMergedForTest(checkkit.ViewFactsUnstoredForTest(f))) + checkkit.CloseKeySetSizeForTest((*checkkit.CloseMissesKeysForTest(checkkit.ViewFactsUnstoredForTest(f))))
		if got != row.want || missed != row.misses || unstored != row.unstored {
			t.Errorf("%s: answered %q with %d strict misses (%+v) and %d unstored misses (%+v), want %q with %d strict and %d unstored",
				row.name, got, missed, (*checkkit.ViewFactsMissesForTest(f)), unstored, (*checkkit.ViewFactsUnstoredForTest(f)), row.want, row.misses, row.unstored)
		}
	}
}
