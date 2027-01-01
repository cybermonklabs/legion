//go:build testhooks

package issuestate_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func countVerifiedCloseConfirmations(rig testserver.CloseRig, before func()) *atomic.Int64 {
	var confirmations atomic.Int64
	(*api.ServerCloseConfirmingForTest(rig.Served)) = func(context.Context, string) func() {
		if confirmations.Add(1) == 1 && before != nil {
			before()
		}
		return nil
	}
	return &confirmations
}

func newDocumentCloseRig(t *testing.T, project string, routes ...apitest.GitHubRoute) testserver.CloseRig {
	t.Helper()
	rig := testserver.NewCloseRig(t, project, routes...)
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
	rig.ApproveVerification(t, apitest.CloseDocumentCheck)
	return rig
}

func storedCarries(t *testing.T, rig testserver.CloseRig, sha string) int64 {
	t.Helper()
	return apitest.CountRows(t, rig.Database, `select count(*) from branch_commits where repo = lower($1) and sha = $2 and on_branch`, apitest.CloseRepo, sha)
}

func TestAVerifiedCloseIsConfirmedOverTheFactsItsReadStored(t *testing.T) {
	t.Parallel()
	rig := newDocumentCloseRig(t, "VCSA")
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	if got := storedCarries(t, rig, apitest.MergeCommit); got != 0 {
		t.Fatalf("premise: storage holds %d answers that main carries %s before the close, want the close's read to learn it", got, apitest.MergeCommit)
	}
	confirmations := countVerifiedCloseConfirmations(rig, nil)
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	if got := confirmations.Load(); got != 1 {
		t.Errorf("the verified close confirmed %d reads, want its first", got)
	}
	if got := storedCarries(t, rig, apitest.MergeCommit); got != 1 {
		t.Errorf("the verified close's read stored %d answers that main carries %s, want GitHub's one", got, apitest.MergeCommit)
	}
	if rig.Status(t) != "done" || rig.Events(t, "issue.closed") != 1 {
		t.Fatalf("after the verified close %s is %s, want done once", rig.Issue, rig.Status(t))
	}
}

func TestAVerifiedCloseDoesNotCommitOnABranchAnswerStorageLacks(t *testing.T) {
	t.Parallel()
	rig := newDocumentCloseRig(t, "VCSB")
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	if got := storedCarries(t, rig, apitest.MergeCommit); got != 0 {
		t.Fatalf("premise: storage holds %d answers that main carries %s before the close, want none", got, apitest.MergeCommit)
	}
	closeCheckRefuseWrites(t, rig.Database, "branch_commits", "true")
	confirmations := countVerifiedCloseConfirmations(rig, nil)
	testserver.WantCloseError(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.IssueChecksChanged)
	if got := confirmations.Load(); got != issuekit.CloseCheckAttempts {
		t.Errorf("the verified close confirmed %d reads, want %d", got, issuekit.CloseCheckAttempts)
	}
	if rig.Status(t) == "done" || rig.Events(t, "issue.closed") != 0 || rig.CloseRecords(t) != 0 {
		t.Fatalf("the unconfirmed close left %s %s with %d close records", rig.Issue, rig.Status(t), rig.CloseRecords(t))
	}
}

func TestAVerifiedCloseAsksAgainForALookupThatFailedInAStaleAttempt(t *testing.T) {
	t.Parallel()
	for project, lookup := range map[string]string{"VCFA": "repository", "VCFB": "comparison"} {
		t.Run(lookup, func(t *testing.T) {
			t.Parallel()
			var stale atomic.Pointer[func()]
			fails := func(name string, w http.ResponseWriter, status int) bool {
				if name != lookup {
					return false
				}
				moves := stale.Swap(nil)
				if moves == nil {
					return false
				}
				(*moves)()
				w.WriteHeader(status)
				fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
				return true
			}
			rig := newDocumentCloseRig(t, project,
				apitest.GitHubRoute{Pattern: "GET /repos/" + apitest.CloseRepo, Handler: func(w http.ResponseWriter, _ *http.Request) {
					if !fails("repository", w, http.StatusNotFound) {
						fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, apitest.TestRepositoryIDOf(apitest.CloseRepo), apitest.CloseRepo)
					}
				}},
				apitest.GitHubRoute{Pattern: "GET /repos/" + apitest.CloseRepo + "/compare/{basehead}", Handler: func(w http.ResponseWriter, _ *http.Request) {
					if !fails("comparison", w, http.StatusBadGateway) {
						fmt.Fprint(w, `{"status":"behind"}`)
					}
				}})
			rig.Record(t, "d1", "pass", apitest.MergeCommit)
			rig.Record(t, "d1", "pass", apitest.MergeCommit)
			(*api.ServerBranchesForTest(rig.Served)) = delivery.Branches{}
			moves := func() {
				apitest.SeedExec(t, rig.Database, "another request retracts the older pass", `
					insert into check_result_retractions (result_id, reason, actor)
					select id, 'Another request retracts it.', '{"kind":"user","id":"alice"}'
					from check_results where issue_key = $1 order by created_at, id limit 1
				`, rig.Issue)
			}
			stale.Store(&moves)
			testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
			if stale.Load() != nil {
				t.Fatalf("premise: the close asked GitHub for no %s", lookup)
			}
		})
	}
}

func TestAVerifiedCloseReadsTheDefaultBranchAgainAfterAStaleAttempt(t *testing.T) {
	t.Parallel()
	var renamed atomic.Bool
	rig := newDocumentCloseRig(t, "VCFX", apitest.GitHubRoute{Pattern: "GET /repos/" + apitest.CloseRepo, Handler: func(w http.ResponseWriter, _ *http.Request) {
		branch := "main"
		if renamed.Load() {
			branch = "trunk"
		}
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":%q}`, apitest.TestRepositoryIDOf(apitest.CloseRepo), apitest.CloseRepo, branch)
	}})
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	(*api.ServerBranchesForTest(rig.Served)) = delivery.Branches{}
	confirmations := countVerifiedCloseConfirmations(rig, func() {
		renamed.Store(true)
		apitest.SeedExec(t, rig.Database, "another request retracts the older pass", `
			insert into check_result_retractions (result_id, reason, actor)
			select id, 'Another request retracts it.', '{"kind":"user","id":"alice"}'
			from check_results where issue_key = $1 order by created_at, id limit 1
		`, rig.Issue)
	})
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckPending, "d1")
	if confirmations.Load() == 0 {
		t.Fatal("premise: the close confirmed no read, so no attempt went stale")
	}
	if rig.Status(t) == "done" {
		t.Errorf("the close closed %s on a check of a branch that is the default one no more", rig.Issue)
	}
}

func TestAVerifiedCloseTakesTheDefaultBranchThatDispatchLearnedDuringIt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		project                   string
		before, holdsMain, closes bool
		elsewhere, saves          bool
		asked                     time.Duration
		confirmations             int64
	}{
		"this process asked before the close did":             {project: "VCFL", asked: time.Minute, confirmations: 1},
		"another server stores the name":                      {project: "VCFM", elsewhere: true, saves: true, confirmations: 1},
		"another server, and this process holds the old name": {project: "VCFN", elsewhere: true, saves: true, holdsMain: true, closes: true, confirmations: 2},
		"the name held is older than the close's own read":    {project: "VCFO", before: true, saves: true, asked: 2 * delivery.BranchCommitStaleAfter, closes: true, confirmations: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var renamed atomic.Bool
			rig := newDocumentCloseRig(t, c.project, apitest.GitHubRoute{Pattern: "GET /repos/" + apitest.CloseRepo, Handler: func(w http.ResponseWriter, _ *http.Request) {
				branch := "main"
				if renamed.Load() {
					branch = "trunk"
				}
				fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":%q}`, apitest.TestRepositoryIDOf(apitest.CloseRepo), apitest.CloseRepo, branch)
			}})
			rig.Record(t, "d1", "pass", apitest.MergeCommit)
			(*api.ServerBranchesForTest(rig.Served)) = delivery.Branches{}
			learn := func(branches *delivery.Branches, write *delivery.BranchWrite, want string) {
				branch, read, _ := branches.DefaultBranchOf(context.Background(), api.ServerDepsForTest(rig.Served).ResultsGitHubForAPI(), write,
					apitest.CloseRepo, api.ServerResultsNowForTest(rig.Served).Add(-c.asked))
				if branch != want || read != delivery.RepositoryReadable {
					t.Errorf("premise: Dispatch learned %q (%v), want %s", branch, read, want)
				}
			}
			learnTrunk := func() {
				branches, write := api.ServerBranchesForTest(rig.Served), (*delivery.BranchWrite)(nil)
				if c.elsewhere {
					branches = &delivery.Branches{}
				}
				if c.saves {
					write = &delivery.BranchWrite{Pool: rig.Database.Pool, Broker: api.ServerDepsForTest(rig.Served).Events}
				}
				renamed.Store(true)
				learn(branches, write, "trunk")
				renamed.Store(!c.before)
			}
			during := learnTrunk
			if c.before {
				learnTrunk()
				during = nil
			}
			if c.holdsMain {
				learn(api.ServerBranchesForTest(rig.Served), nil, "main")
			}
			confirmations := countVerifiedCloseConfirmations(rig, during)
			answer := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
			if c.closes {
				testserver.WantClosed(t, answer, core.CloseOutcomeClosedForTest)
			} else {
				testserver.WantCloseRefused(t, answer, apicode.CloseCheckPending, "d1")
			}
			if closed := rig.Status(t) == "done"; closed != c.closes {
				t.Errorf("the issue is closed: %t, want %t", closed, c.closes)
			}
			if got := confirmations.Load(); got != c.confirmations {
				t.Errorf("the close confirmed a read that passes %d times, want %d", got, c.confirmations)
			}
		})
	}
}

func TestAVerifiedCloseAsksAgainForACommitListThatFailedInAStaleAttempt(t *testing.T) {
	t.Parallel()
	const elsewhere = "5d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d"
	var armed atomic.Bool
	var lists atomic.Int64
	var other string
	var moves func()
	rig := testserver.NewCloseRig(t, "VCFW", apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", Handler: func(w http.ResponseWriter, r *http.Request) {
		if armed.Load() && r.PathValue("sha") == elsewhere {
			fmt.Fprint(w, apitest.OpenPullAt(91, "")(apitest.CloseRepo, elsewhere))
			return
		}
		fmt.Fprint(w, `[]`)
	}}, apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", Handler: func(w http.ResponseWriter, _ *http.Request) {
		if armed.Load() && lists.Add(1) == 1 {
			moves()
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Internal Server Error"}`)
			return
		}
		fmt.Fprintf(w, `[{"sha":%q,"commit":{"message":%q}}]`, elsewhere, "The work\n\nDispatch: "+other)
	}})
	rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
	rig.ProtectedMerge(t, 70)
	other = apitest.CreateOutcomeIssue(t, rig.Handler, rig.Project, "Another issue owns the pull request at the newer failure, by a commit alone")
	rig.Record(t, "k1", "pass", apitest.HeadCommit)
	rig.Record(t, "k1", "pass", apitest.HeadCommit)
	rig.Record(t, "k1", "fail", elsewhere)
	testserver.ForgetCommitPullReads(t, rig.Served)
	closeUnstoredPredicate(t, rig.Database, apitest.CloseRepo, elsewhere, rig.Issue)
	moves = func() {
		apitest.SeedExec(t, rig.Database, "another request retracts the older pass", `
			insert into check_result_retractions (result_id, reason, actor)
			select id, 'Another request retracts it.', '{"kind":"user","id":"alice"}'
			from check_results where issue_key = $1 order by created_at, id limit 1
		`, rig.Issue)
	}
	armed.Store(true)
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	if got := lists.Load(); got != 2 {
		t.Errorf("the close asked GitHub for the commits of pull request 91 %d times, want the failed lookup and the one after it", got)
	}
}

func newUnreadMergeCloseRig(t *testing.T, project, mode string) (testserver.CloseRig, *apitest.AfterMergeGitHub) {
	t.Helper()
	github := &apitest.AfterMergeGitHub{Pulls: map[int]map[string]any{}, PullStatus: map[int]int{}, PullReads: map[int]int{}}
	rig := newDocumentCloseRig(t, project, apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}", Handler: github.Pull}, closeCommitList)
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	rig.ProtectedMerge(t, 70)
	github.SetPull(70, apitest.AfterMergePull(rig.Issue, 70, apitest.HeadCommit, "legion/"+strings.ToLower(rig.Issue), "main", apitest.MergeCommit, "2026-11-21T12:00:00Z"), 0)
	apitest.SeedExec(t, rig.Database, "leave the merge commit of the issue's pull request unread, under a newer event where GitHub's answer is older", `
		update pull_request_heads set merge_commit_sha = '', merged_at = null, attribution_rule = 0,
			event_at = case when $2 then now() + interval '1 day' end
		where repo = $1 and number = 70
	`, apitest.CloseRepo, mode == "rejected")
	if mode == "store_fails" {
		apitest.RefuseHeadWrites(t, rig.Database, 70)
	}
	(*api.ServerBranchesForTest(rig.Served)) = delivery.Branches{}
	return rig, github
}

func TestAVerifiedCloseKeepsMainRefusalForAnUnreadOwnMerge(t *testing.T) {
	t.Parallel()
	for project, mode := range map[string]string{"VCSG": "stored", "VCSH": "store_fails", "VCSJ": "rejected"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			rig, _ := newUnreadMergeCloseRig(t, project, mode)
			expected := rig.Revision(t)
			status := rig.Status(t)
			events := apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1`, rig.Issue)
			var before string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select to_jsonb(h)::text from pull_request_heads h
				where repo = $1 and number = 70`, apitest.CloseRepo).Scan(&before); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), expected),
					apicode.CloseDeliveryMissing, apitest.CloseRepo+"#70")
				if rig.Status(t) != status || rig.Revision(t) != expected {
					t.Fatalf("the refused close moved %s from %s revision %d to %s revision %d",
						rig.Issue, status, expected, rig.Status(t), rig.Revision(t))
				}
				if got := apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1`, rig.Issue); got != events {
					t.Errorf("the refused close changed the event count from %d to %d", events, got)
				}
				var after string
				if err := rig.Database.Pool.QueryRow(t.Context(), `select to_jsonb(h)::text from pull_request_heads h
					where repo = $1 and number = 70`, apitest.CloseRepo).Scan(&after); err != nil {
					t.Fatal(err)
				}
				if after != before {
					t.Errorf("the refused close changed its unread own merge:\nbefore %s\nafter %s", before, after)
				}
				if rig.Events(t, "issue.closed") != 0 {
					t.Fatal("the refused close appended an issue.closed event")
				}
			}
		})
	}
}

func TestAVerifiedCloseLeavesAnIrrelevantDiscoveryUnstored(t *testing.T) {
	t.Parallel()
	const elsewhere = "5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d"
	var armed atomic.Bool
	var other string
	rig := testserver.NewCloseRig(t, "VCSI", apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", Handler: func(w http.ResponseWriter, r *http.Request) {
		if armed.Load() && r.PathValue("sha") == elsewhere {
			fmt.Fprint(w, apitest.OpenPullAt(91, other)(apitest.CloseRepo, elsewhere))
			return
		}
		fmt.Fprint(w, `[]`)
	}})
	rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
	rig.ProtectedMerge(t, 70)
	other = apitest.CreateOutcomeIssue(t, rig.Handler, rig.Project, "Another issue owns the pull request at the newer failure")
	rig.Record(t, "k1", "pass", apitest.HeadCommit)
	rig.Record(t, "k1", "fail", elsewhere)
	testserver.ForgetCommitPullReads(t, rig.Served)
	armed.Store(true)
	closeUnstoredPredicate(t, rig.Database, apitest.CloseRepo, elsewhere, rig.Issue)
	discovery := "/repos/" + apitest.CloseRepo + "/commits/" + elsewhere + "/pulls"
	before := closeRequestGets(rig.Github, discovery)
	expected := rig.Revision(t)
	otherRevision := apitest.ReadMarkedIssueState(t, rig.Database, other).LastSeq
	record := testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), expected), core.CloseOutcomeClosedForTest)
	if record.ExpectedRevision != int64(expected) {
		t.Errorf("the close used revision %d, want the caller's revision %d", record.ExpectedRevision, expected)
	}
	if got := closeRequestGets(rig.Github, discovery) - before; got != 1 {
		t.Errorf("the verified close asked GitHub for the pull requests of %s %d times, want once", elsewhere, got)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads where repo = $1 and number = 91`,
		apitest.CloseRepo); got != 0 {
		t.Errorf("the verified close stored %d rows of the irrelevant discovered pull request, want none", got)
	}
	if got := rig.EventCount(t, rig.Issue, model.IssuePullRequestAttributionChanged.Type()); got != 0 {
		t.Errorf("the verified close's discovery appended %d attribution events to %s, want none", got, rig.Issue)
	}
	if got := rig.EventCount(t, other, model.IssuePullRequestAttributionChanged.Type()); got != 0 {
		t.Errorf("the verified close's discovery appended %d attribution events to %s, want none", got, other)
	}
	if got := apitest.ReadMarkedIssueState(t, rig.Database, other).LastSeq; got != otherRevision {
		t.Errorf("the irrelevant discovery moved %s from revision %d to %d", other, otherRevision, got)
	}
	if rig.Status(t) != "done" || rig.Events(t, "issue.closed") != 1 {
		t.Fatalf("after the verified close %s is %s, want done once", rig.Issue, rig.Status(t))
	}
}

func TestAVerifiedCloseReadsAgainABranchAnswerThatExpiredAfterItsRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		sameSHA bool
	}{
		{name: "newest_failure_other_sha"},
		{name: "older_linked_failure_same_sha", sameSHA: true},
	} {
		for _, aged := range []bool{true, false} {
			name := "fresh"
			if aged {
				name = "aged"
			}
			t.Run(row.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				var rig testserver.CloseRig
				var age func()
				var compared func() int
				var comparedBefore atomic.Int64
				repo, sha, check := apitest.CloseRepo, apitest.MergeCommit, "d1"
				refusal, refused := apicode.CloseCheckFailed, "d1 (no, fail)"
				if row.sameSHA {
					var comparisons atomic.Int64
					answers := closeCompareAnswers(map[[2]string]int{{"main", closeLinkedShared}: http.StatusOK})
					linked, _ := closeLinkedSharedRig(t, "An older linked failure at the newer own pass's commit", closeOwnPassNewest,
						func(base, head string) (int, string) {
							if base == "main" && head == closeLinkedShared {
								comparisons.Add(1)
							}
							return answers(base, head)
						})
					compared = func() int { return int(comparisons.Load()) }
					rig = testserver.CloseRig{RouteTour: &testserver.RouteTour{Handler: linked.handler, Database: linked.database, Served: linked.served},
						Project: "CLOSE", Issue: linked.issue}
					apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseCheckRepo, 12)
					apitest.VerifyFixturePullRepository(t, rig.Database, closeTools, 70)
					apitest.SeedExec(t, rig.Database, "the default branches of the linked merges", `
						insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
						values ($1, 'main', 'base', '{}', now()), ($2, 'main', 'base', '{}', now())
						on conflict (repo) do nothing
					`, apitest.CloseCheckRepo, closeTools)
					apitest.WriteBranchAnswer(t, rig.Database, closeTools, "main", closeLinkedShared, false)
					closeHolds(t, rig.Database, closeTools, closeLinkedShared, closeLinkedToolsMerge, true)
					apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
					apitest.ApproveVersion(t, rig.Handler, apitest.ReadResults(t, rig.Handler, rig.Issue).VerificationArtifactID, "alice", 1)
					age = func() { linked.ageLinkedNegativeBranchAnswer(t) }
					repo, sha, check = closeTools, closeLinkedShared, "k1"
					refusal, refused = apicode.CloseCheckPending, "k1 (unknown, pass_and_fail)"
				} else {
					rig = newDocumentCloseRig(t, map[bool]string{true: "VCSC", false: "VCSD"}[aged])
					compared = func() int {
						return closeRequestGets(rig.Github, "/repos/"+apitest.CloseRepo+"/compare/main..."+apitest.MergeCommit)
					}
					rig.Record(t, "d1", "pass", apitest.HeadCommit)
					rig.Record(t, "d1", "fail", apitest.MergeCommit)
					apitest.WriteBranchAnswer(t, rig.Database, apitest.CloseRepo, "main", apitest.HeadCommit, true)
					apitest.WriteBranchAnswer(t, rig.Database, apitest.CloseRepo, "main", apitest.MergeCommit, false)
					age = func() {
						apitest.SeedExec(t, rig.Database, "the negative branch answer expires after the read", `
							update branch_commits set checked_at = checked_at - interval '6 minutes'
							where repo = lower($1) and branch = 'main' and sha = $2 and not on_branch
						`, apitest.CloseRepo, apitest.MergeCommit)
					}
				}
				if row.sameSHA {
					before := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue), check)
					if len(before.Results) != 2 {
						t.Fatalf("before the close k1 holds %+v, want the own pass and older linked failure", before.Results)
					}
					pass, fail := before.Results[0], before.Results[1]
					if pass.Verdict != "pass" || fail.Verdict != "fail" || pass.CommitSHA != closeLinkedShared || fail.CommitSHA != closeLinkedShared ||
						!pass.OrderTime().After(fail.OrderTime()) || pass.CommitStands == nil || pass.CommitStands.Answer != model.CommitAtBasis ||
						fail.CommitStands == nil || fail.CommitStands.Answer != model.CommitOtherCommit || before.PassStands.Answer != model.PassStandsYes {
						t.Fatalf("before the close k1 stands %+v with results %+v, want a newer own pass beside an off-branch older linked failure at the same SHA",
							before.PassStands, before.Results)
					}
				} else {
					rig.PassStands(t, check, model.PassStandsYes)
				}
				if !aged {
					age = nil
				} else {
					expire := age
					age = func() {
						expire()
						comparedBefore.Store(int64(compared()))
					}
				}
				confirmations := countVerifiedCloseConfirmations(rig, age)
				caller := rig.Daemon
				if row.sameSHA {
					caller = testserver.TourPerson("alice")
				}
				answer := rig.Close(t, caller, uuid.NewString(), rig.Revision(t))
				if !aged {
					testserver.WantClosed(t, answer, core.CloseOutcomeClosedForTest)
					if got := confirmations.Load(); got != 1 {
						t.Errorf("the verified close confirmed %d reads, want its first", got)
					}
					if rig.Status(t) != "done" || rig.CloseRecords(t) != 1 || rig.Events(t, "issue.closed") != 1 {
						t.Fatalf("the verified close left %s %s with %d close records, want done once", rig.Issue, rig.Status(t), rig.CloseRecords(t))
					}
					return
				}
				testserver.WantCloseRefused(t, answer, refusal, refused)
				if got := confirmations.Load(); got != 1 {
					t.Errorf("the verified close confirmed %d reads, want 1 before main refused", got)
				}
				if got := compared() - int(comparedBefore.Load()); got != 1 {
					t.Errorf("the read again compared main...%s %d times after the branch answer expired, want once", sha, got)
				}
				if rig.Status(t) == "done" || rig.CloseRecords(t) != 1 || rig.Events(t, "issue.closed") != 0 {
					t.Fatalf("the refused close left %s %s with %d close records, want it open with the refusal's", rig.Issue, rig.Status(t), rig.CloseRecords(t))
				}
				if got := apitest.CountRows(t, rig.Database, `select count(*) from branch_commits where repo = lower($1) and branch = 'main' and sha = $2 and on_branch`, repo, sha); got != 0 {
					t.Errorf("the refused close stored %d answers that main carries %s@%s, want none", got, repo, sha)
				}
			})
		}
	}
}

func TestTheVerifiedCloseStateReadsAgainABranchRowThatChangesDuringTheRead(t *testing.T) {
	t.Parallel()
	for _, every := range []bool{true, false} {
		name := "once"
		if every {
			name = "every_attempt"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newDocumentCloseRig(t, map[bool]string{true: "VCSE", false: "VCSF"}[every])
			rig.Record(t, "d1", "pass", apitest.MergeCommit)
			apitest.WriteBranchAnswer(t, rig.Database, apitest.CloseRepo, "main", apitest.MergeCommit, true)
			var attempts atomic.Int64
			(*api.ServerCloseConfirmingForTest(rig.Served)) = func(context.Context, string) func() {
				attempt := attempts.Add(1)
				switch {
				case attempt > 1 && !every:
				case attempt%2 == 1:
					apitest.SeedExec(t, rig.Database, "the branch row goes after the read", `
						delete from branch_commits where repo = lower($1) and branch = 'main' and sha = $2
					`, apitest.CloseRepo, apitest.MergeCommit)
				default:
					apitest.WriteBranchAnswer(t, rig.Database, apitest.CloseRepo, "main", apitest.MergeCommit, true)
				}
				return nil
			}
			route := core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/issues/" + rig.Issue + "/close"}}
			response := rig.Serve(rig.Request(t, route, testserver.TourRequest{As: rig.Daemon}, ""))
			if every {
				testserver.WantCloseError(t, response, apicode.IssueChecksChanged)
				if got := attempts.Load(); got != issuekit.CloseCheckAttempts {
					t.Errorf("the close state confirmed %d reads, want %d", got, issuekit.CloseCheckAttempts)
				}
				return
			}
			state := apitest.DecodeBody[issues.IssueCloseStateForTest](t, apitest.WantStatus(t, "read the close state", response, http.StatusOK))
			if state.State != "open" || len(state.Blockers) != 0 {
				t.Errorf("the close state read again is %s with blockers %+v, want open with none", state.State, state.Blockers)
			}
			if got := attempts.Load(); got != 2 {
				t.Errorf("the close state confirmed %d reads, want 2", got)
			}
		})
	}
}

func newParentedDocumentCloseRig(t *testing.T, project string) (testserver.CloseRig, string) {
	t.Helper()
	rig := newDocumentCloseRig(t, project)
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	parent := apitest.CreateOutcomeIssue(t, rig.Handler, rig.Project, "The parent of a verified close")
	apitest.WantStatus(t, "put the issue under its parent", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch,
		"/api/v1/issues/"+rig.Issue, map[string]any{"parent": parent}, "alice"), http.StatusOK)
	return rig, parent
}

func waitsOnALock(t testing.TB, rig testserver.CloseRig, queries ...string) bool {
	var waiting bool
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select exists (select from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and query like any($1::text[]))
	`, queries).Scan(&waiting); err != nil {
		t.Errorf("read the lock waits of the close's database: %v", err)
	}
	return waiting
}

func writeBesideAClose(t *testing.T, rig testserver.CloseRig, write func(context.Context) error, locks ...string) (written chan error, waited bool) {
	t.Helper()
	written = make(chan error, 1)
	go func() { written <- write(context.WithoutCancel(t.Context())) }()
	waited = testwait.Until(t, "the write to land or to wait on a lock of the close", func() (bool, bool) {
		select {
		case err := <-written:
			written <- err
			return false, true
		default:
		}
		return true, waitsOnALock(t, rig, locks...)
	})
	return written, waited
}

func writeDuringTheConfirmation(t *testing.T, rig testserver.CloseRig, write func(context.Context) error) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	var written chan error
	var started, waited atomic.Bool
	(*api.ServerCloseConfirmingForTest(rig.Served)) = func(context.Context, string) func() {
		if !started.Swap(true) {
			var waits bool
			written, waits = writeBesideAClose(t, rig, write, "%pg_advisory_xact_lock($1, pg_catalog.hashtext($2))%", "%owner_lock(%")
			waited.Store(waits)
		}
		return nil
	}
	response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
	if !started.Load() {
		t.Fatalf("the close answered %d %s without confirming its read", response.Code, response.Body.String())
	}
	if err := testwait.Receive(t, "the write started during the close", written); err != nil {
		t.Fatalf("the write started during the close: %v", err)
	}
	return response, waited.Load()
}

func TestTheWritersOfWhatACloseConfirmsWaitUntilItCommits(t *testing.T) {
	t.Parallel()
	const (
		parentHead = "7171717171717171717171717171717171717171"
		finalMerge = "7474747474747474747474747474747474747474"
	)
	headWrite := func(rig testserver.CloseRig, head delivery.PullRequestHead) func(context.Context) error {
		head.PullRepositoryID, head.PullRequestID = apitest.TestPullIDs(head.Repo, head.Number)
		head.URL = "https://github.com/" + head.Repo + "/pull/" + strconv.Itoa(head.Number)
		return func(ctx context.Context) error {
			return delivery.UpsertPullRequestHead(ctx, rig.Database.Pool, (*api.ServerDepsForTest(rig.Served)).Events, head)
		}
	}
	t.Run("finalization", func(t *testing.T) {
		t.Parallel()
		rig, parent := newParentedDocumentCloseRig(t, "VCWB")
		response, waited := writeDuringTheConfirmation(t, rig, headWrite(rig, delivery.PullRequestHead{
			Repo: apitest.CloseRepo, Number: 74, HeadSHA: parentHead, HeadRef: "legion/" + parent, BaseRef: "main",
			State: "merged", MergeCommitSHA: finalMerge, IssueKey: &parent, AttributionComplete: true, AttributionSource: "title",
		}))
		testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
		if !waited {
			t.Error("the finalization of the parent's pull request landed between the close's reads")
		}
		if got := rig.EventCount(t, parent, delivery.FinalizedEventType); got != 1 {
			t.Errorf("the parent holds %d finalizations after the close, want the write's one", got)
		}
	})
	t.Run("cancellation", func(t *testing.T) {
		t.Parallel()
		rig, _ := newParentedDocumentCloseRig(t, "VCWC")
		apitest.WantStatus(t, "select two tasks", rig.PutPlan(t, uuid.NewString(), map[string]any{
			"tasks": []any{apitest.CloseTask("keep", nil), apitest.CloseTask("drop", nil)},
		}), http.StatusOK)
		for number, task := range map[int]string{70: "keep", 71: "drop"} {
			rig.SeedAttempt(t, task, uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":%d}`, apitest.CloseRepo, number))
			rig.ProtectedMerge(t, number)
		}
		plan := uuid.NewString()
		var cancelled atomic.Int64
		response, waited := writeDuringTheConfirmation(t, rig, func(context.Context) error {
			cancelled.Store(int64(rig.PutPlan(t, plan, map[string]any{
				"tasks":         []any{apitest.CloseTask("keep", nil)},
				"cancellations": []report.PlanTaskCancellation{{Task: "drop", Reason: "The close delivers the change without it."}},
			}).Code))
			return nil
		})
		testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
		if !waited {
			t.Errorf("the cancellation of the closing issue's task (answered %d) landed between the close's reads", cancelled.Load())
		}
	})
}

type statementHook struct {
	text, without string
	until         atomic.Int64
	then          func()
	fired         atomic.Bool
}

func (hook *statementHook) starts(sql string) bool {
	return hook.until.Load() > 0 && strings.Contains(sql, hook.text) && (hook.without == "" || !strings.Contains(sql, hook.without)) &&
		hook.until.Add(-1) == 0
}

type statementHooks []*statementHook

func (hooks statementHooks) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	for _, hook := range hooks {
		if hook.starts(data.SQL) {
			hook.then()
			hook.fired.Store(true)
		}
	}
	return ctx
}

func (statementHooks) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

const (
	closeFactsStatement  = "close_candidates as ("
	containingStatement  = "select coalesce(parent_key, '') from issues where key = $1"
	ownMergesStatement   = "where h.issue_key = $1 and h.state = 'merged' and h.read_via is null"
	containedJoinerPull  = 73
	containedJoinerMerge = "7373737373737373737373737373737373737373"
	containedOwnMerge    = "7575757575757575757575757575757575757575"
	containedLaterCommit = "7676767676767676767676767676767676767676"
)

func newPassingContainedClose(t *testing.T, terminalMerge string, hooks ...*statementHook) containedClose {
	t.Helper()
	child := newContainedClose(t, "VCCM", statementHooks(hooks))
	child.observe(t, child.terminalIssue, containedTerminalPull, apitest.IntegrationCommit, terminalMerge)
	child.observe(t, child.parent, containedIntermediatePull, apitest.HeadCommit, apitest.IntegrationCommit)
	child.holds(t, apitest.MergeCommit, child.commit)
	child.holds(t, containedJoinerMerge, child.commit)
	child.holds(t, containedLaterCommit, apitest.MergeCommit, containedJoinerMerge, containedOwnMerge)
	for _, commit := range []string{containedJoinerMerge, containedOwnMerge, containedLaterCommit} {
		apitest.WriteBranchAnswer(t, child.Database, apitest.CloseRepo, "main", commit, true)
	}
	child.pass(t, containedLaterCommit)
	return child
}

func (c containedClose) confirmations(t *testing.T, first func() (after func())) *atomic.Int64 {
	t.Helper()
	var confirmations atomic.Int64
	(*api.ServerCloseConfirmingForTest(c.Served)) = func(context.Context, string) func() {
		if confirmations.Add(1) != 1 {
			return nil
		}
		return first()
	}
	return &confirmations
}

func (c containedClose) lands(t *testing.T, write func(context.Context) error) (then func(), landed *atomic.Bool) {
	t.Helper()
	landed = &atomic.Bool{}
	return func() {
		written := make(chan error, 1)
		go func() { written <- write(context.WithoutCancel(t.Context())) }()
		if err := testwait.Receive(t, "the write beside the close, which waits for no lock the close holds", written); err != nil {
			t.Errorf("the write beside the close: %v", err)
			return
		}
		landed.Store(true)
	}, landed
}

func TestAVerifiedCloseReadsItsContainingMergesLast(t *testing.T) {
	t.Parallel()
	const fork = "acme/fork"
	for _, tc := range []struct {
		name          string
		store         func(*testing.T, containedClose)
		write         func(context.Context, containedClose) error
		closes        bool
		confirmations int64
	}{
		{name: "a joiner merges the parent's merge", closes: true, confirmations: 2, write: func(ctx context.Context, child containedClose) error {
			return child.store(ctx, child.terminalIssue, containedJoinerPull, apitest.MergeCommit, containedJoinerMerge)
		}},
		{name: "a joiner's row moves from the fork to the parent", confirmations: 1, store: func(t *testing.T, child containedClose) {
			child.observe(t, child.terminalIssue, containedJoinerPull, apitest.MergeCommit, containedJoinerMerge)
			apitest.SeedExec(t, child.Database, "keep the joiner's row and its finalization under the fork", `with kept as (
				update pull_request_heads set repo = $3 where repo = $1 and number = $2 returning number)
				update events set payload = jsonb_set(payload, '{repository}', to_jsonb($3::text))
				from kept where type = 'pull_request.finalized' and payload->>'repository' = $1 and (payload->>'number')::int = kept.number`,
				apitest.CloseRepo, containedJoinerPull, fork)
		}, write: func(ctx context.Context, child containedClose) error {
			_, err := child.Database.Pool.Exec(ctx, `update pull_request_heads set repo = $3, read_via = $1 where repo = $1 and number = $2`,
				fork, containedJoinerPull, apitest.CloseRepo)
			return err
		}},
	} {
		for _, late := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, after the last read %t", tc.name, late), func(t *testing.T) {
				t.Parallel()
				between := &statementHook{text: containingStatement}
				child := newPassingContainedClose(t, apitest.MergeCommit, between)
				if tc.store != nil {
					tc.store(t, child)
				}
				write, landed := child.lands(t, func(ctx context.Context) error { return tc.write(ctx, child) })
				confirmations := child.confirmations(t, func() func() {
					if late {
						return write
					}
					between.then = write
					between.until.Store(2)
					return nil
				})
				response := child.Close(t, child.Daemon, uuid.NewString(), child.Revision(t))
				if !landed.Load() {
					t.Fatalf("the close answered %d %s before the write", response.Code, response.Body.String())
				}
				closes, want := tc.closes, tc.confirmations
				if late {
					closes, want = true, 1
				}
				if closes {
					testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
				} else {
					testserver.WantCloseRefused(t, response, apicode.CloseCheckPending, "d1")
				}
				if got := confirmations.Load(); got != want {
					t.Errorf("the close confirmed %d reads, want %d", got, want)
				}
			})
		}
	}
}

func TestACloseComparesTheContainingMergesItsStoredRunRead(t *testing.T) {
	t.Parallel()
	for _, moves := range []bool{false, true} {
		t.Run(fmt.Sprintf("a joiner merges before the close's last read %t", moves), func(t *testing.T) {
			t.Parallel()
			own, run, statement := &statementHook{text: ownMergesStatement, without: closeFactsStatement}, &statementHook{text: closeFactsStatement}, &statementHook{text: containingStatement}
			child := newPassingContainedClose(t, apitest.MergeCommit, own, run, statement)
			const ownPull = 71
			own.then = func() {
				apitest.WriteKnownMergeOnBase(t, child.Database, apitest.CloseRepo, ownPull, apitest.NewHeadCommit, child.Issue, "main", containedOwnMerge)
			}
			run.then = func() {
				apitest.SeedExec(t, child.Database, "the child's own merge leaves storage after the live read",
					`delete from pull_request_heads where repo = $1 and number = $2`, apitest.CloseRepo, ownPull)
			}
			joined, landed := child.lands(t, func(ctx context.Context) error {
				return child.store(ctx, child.terminalIssue, containedJoinerPull, apitest.MergeCommit, containedJoinerMerge)
			})
			statement.then = joined
			confirmations := child.confirmations(t, func() func() {
				if moves {
					statement.until.Store(2)
				}
				return nil
			})
			revision := child.Revision(t)
			own.until.Store(1)
			run.until.Store(2)
			testserver.WantClosed(t, child.Close(t, child.Daemon, uuid.NewString(), revision), core.CloseOutcomeClosedForTest)
			if !own.fired.Load() || !run.fired.Load() || landed.Load() != moves {
				t.Fatalf("the own merge came %t and left %t, and the joiner merged %t, want true, true and %t", own.fired.Load(), run.fired.Load(), landed.Load(), moves)
			}
			want := int64(1)
			if moves {
				want = 2
			}
			if got := confirmations.Load(); got != want {
				t.Errorf("the close confirmed %d reads, want %d", got, want)
			}
		})
	}
}

func TestAVerifiedCloseReadsItsBlockersLast(t *testing.T) {
	t.Parallel()
	const number = 70
	rig := newDocumentCloseRig(t, "VCBL")
	apitest.WantStatus(t, "select the delivering task", rig.PutPlan(t, uuid.NewString(), map[string]any{
		"tasks": []any{apitest.CloseTask("work", map[string]any{"merges": true})},
	}), http.StatusOK)
	rig.SeedAttempt(t, "work", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":%d}`, apitest.CloseRepo, number))
	rig.ProtectedMerge(t, number)
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	var confirmations atomic.Int64
	(*api.ServerCloseConfirmingForTest(rig.Served)) = func(context.Context, string) func() {
		if confirmations.Add(1) != 1 {
			return nil
		}
		return func() {
			apitest.SeedExec(t, rig.Database, "the delivery's pull request leaves the default branch",
				`update pull_request_heads set base_ref = 'release' where repo = $1 and number = $2`, apitest.CloseRepo, number)
		}
	}
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseDeliveryMissing, "work")
	if got := confirmations.Load(); got != 1 {
		t.Errorf("the close confirmed %d reads before it named the blocker, want 1", got)
	}
}
