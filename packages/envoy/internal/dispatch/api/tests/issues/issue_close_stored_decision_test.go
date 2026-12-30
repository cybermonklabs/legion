//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func countVerifiedCloseConfirmations(rig testserver.VerifiedCloseRig, before func()) *atomic.Int64 {
	var confirmations atomic.Int64
	(*api.ServerCloseConfirmingForTest(rig.Served)) = func(context.Context, string) func() {
		if confirmations.Add(1) == 1 && before != nil {
			before()
		}
		return nil
	}
	return &confirmations
}

func newDocumentCloseRig(t *testing.T, project string, routes ...apitest.GitHubRoute) testserver.VerifiedCloseRig {
	t.Helper()
	rig := testserver.NewCloseRig(t, project, routes...)
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
	rig.ApproveVerification(t, apitest.CloseDocumentCheck)
	return rig
}

func storedCarries(t *testing.T, rig testserver.VerifiedCloseRig, sha string) int64 {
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
	if got := confirmations.Load(); got != core.CloseCheckAttempts {
		t.Errorf("the verified close confirmed %d reads, want %d", got, core.CloseCheckAttempts)
	}
	if rig.Status(t) == "done" || rig.Events(t, "issue.closed") != 0 || rig.CloseRecords(t) != 0 {
		t.Fatalf("the unconfirmed close left %s %s with %d close records", rig.Issue, rig.Status(t), rig.CloseRecords(t))
	}
}

func newUnreadMergeCloseRig(t *testing.T, project, mode string) (testserver.VerifiedCloseRig, *apitest.AfterMergeGitHub) {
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
	if got := rig.EventCount(t, rig.Issue, delivery.AttributionEventType); got != 0 {
		t.Errorf("the verified close's discovery appended %d attribution events to %s, want none", got, rig.Issue)
	}
	if got := rig.EventCount(t, other, delivery.AttributionEventType); got != 0 {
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
				var rig testserver.VerifiedCloseRig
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
					rig = testserver.VerifiedCloseRig{RouteTour: &testserver.RouteTour{Handler: linked.handler, Database: linked.database, Served: linked.served},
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
				if got := attempts.Load(); got != core.CloseCheckAttempts {
					t.Errorf("the close state confirmed %d reads, want %d", got, core.CloseCheckAttempts)
				}
				return
			}
			state := apitest.DecodeBody[api.IssueCloseStateForTest](t, apitest.WantStatus(t, "read the close state", response, http.StatusOK))
			if state.State != "open" || len(state.Blockers) != 0 {
				t.Errorf("the close state read again is %s with blockers %+v, want open with none", state.State, state.Blockers)
			}
			if got := attempts.Load(); got != 2 {
				t.Errorf("the close state confirmed %d reads, want 2", got)
			}
		})
	}
}

func newParentedDocumentCloseRig(t *testing.T, project string) (testserver.VerifiedCloseRig, string) {
	t.Helper()
	rig := newDocumentCloseRig(t, project)
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	parent := apitest.CreateOutcomeIssue(t, rig.Handler, rig.Project, "The parent of a verified close")
	apitest.WantStatus(t, "put the issue under its parent", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch,
		"/api/v1/issues/"+rig.Issue, map[string]any{"parent": parent}, "alice"), http.StatusOK)
	return rig, parent
}

func waitsOnACloseLock(t testing.TB, rig testserver.VerifiedCloseRig) bool {
	var waiting bool
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select exists (select from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock'
			  and (query like '%dispatch-delivery-evidence-deployment%' or query like '%dispatch-issue-dependencies%'
			       or query like '%owner_lock(%'))
	`).Scan(&waiting); err != nil {
		t.Errorf("read the lock waits of the close's database: %v", err)
	}
	return waiting
}

func writeDuringTheConfirmation(t *testing.T, rig testserver.VerifiedCloseRig, write func(context.Context) error) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	written := make(chan error, 1)
	var started, waited atomic.Bool
	(*api.ServerCloseConfirmingForTest(rig.Served)) = func(context.Context, string) func() {
		if started.Swap(true) {
			return nil
		}
		go func() { written <- write(context.WithoutCancel(t.Context())) }()
		waited.Store(testwait.Until(t, "the write to land or to wait on a lock of the close", func() (bool, bool) {
			select {
			case err := <-written:
				written <- err
				return false, true
			default:
			}
			return true, waitsOnACloseLock(t, rig)
		}))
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
		parentHead  = "7171717171717171717171717171717171717171"
		parentMerge = "7272727272727272727272727272727272727272"
		joinerMerge = "7373737373737373737373737373737373737373"
		finalMerge  = "7474747474747474747474747474747474747474"
	)
	headWrite := func(rig testserver.VerifiedCloseRig, head delivery.PullRequestHead) func(context.Context) error {
		head.PullRepositoryID, head.PullRequestID = apitest.TestPullIDs(head.Repo, head.Number)
		head.URL = "https://github.com/" + head.Repo + "/pull/" + strconv.Itoa(head.Number)
		return func(ctx context.Context) error {
			return delivery.UpsertPullRequestHead(ctx, rig.Database.Pool, (*api.ServerDepsForTest(rig.Served)).Events, head)
		}
	}
	t.Run("joiner", func(t *testing.T) {
		t.Parallel()
		rig, parent := newParentedDocumentCloseRig(t, "VCWA")
		apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, 71, parentHead, parent, "main", parentMerge)
		response, waited := writeDuringTheConfirmation(t, rig, headWrite(rig, delivery.PullRequestHead{
			Repo: apitest.CloseRepo, Number: 72, HeadSHA: parentMerge, HeadRef: "release", BaseRef: "main",
			State: "merged", MergeCommitSHA: joinerMerge, AttributionSource: "none",
		}))
		testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
		if !waited {
			t.Error("the head write of a pull request that merged through the parent's merge landed between the close's reads")
		}
	})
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
				"cancellations": []core.PlanTaskCancellationForTest{{Task: "drop", Reason: "The close delivers the change without it."}},
			}).Code))
			return nil
		})
		testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
		if !waited {
			t.Errorf("the cancellation of the closing issue's task (answered %d) landed between the close's reads", cancelled.Load())
		}
	})
}
