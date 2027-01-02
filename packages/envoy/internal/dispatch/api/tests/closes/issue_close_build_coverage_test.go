//go:build testhooks

package closes_test

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestVerifiedCloseRequiresBuildCoverageForEachDelivery(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"after_merge", "default_branch"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name, project, firstPass                            string
				coversBoth, earlierOnly, differentRepo, fails, live bool
			}{
				{name: "one later pass covers both", project: "VCLCL", coversBoth: true},
				{name: "earlier pass misses the later merge", project: "VCLCE", earlierOnly: true, coversBoth: true},
				{name: "different repositories", project: "VCLCR", differentRepo: true},
				{name: "live check in the issue repository", project: "VCLCV", differentRepo: true, live: true},
				{name: "containment unread", project: "VCLCU"},
				{name: "later build failed", project: "VCLCF", coversBoth: true, fails: true},
				{name: "first check alone on the joint build", project: "VCLCT", coversBoth: true, firstPass: "k1"},
				{name: "second check alone on the joint build", project: "VCLCS", coversBoth: true, firstPass: "k2"},
			} {
				if tc.firstPass != "" && when != "after_merge" {
					continue
				}
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					earlier, later := strings.Repeat("c", 40), apitest.MergeCommit
					result := later
					if tc.earlierOnly {
						earlier, later = later, earlier
						result = earlier
					}
					unread := !tc.coversBoth && !tc.differentRepo
					var compareCalls atomic.Int32
					rig := testserver.NewCloseRigWithComparison(t, tc.project, func(base, head string) (int, string) {
						if unread && base == later && head == earlier {
							compareCalls.Add(1)
							return http.StatusServiceUnavailable, ""
						}
						if base == "main" && head == apitest.MergeCommit {
							return http.StatusOK, "behind"
						}
						return http.StatusOK, "diverged"
					})
					firstRepo := apitest.CloseRepo
					if tc.differentRepo {
						firstRepo = "acme/second"
						apitest.SeedExec(t, rig.Database, "the second repository's protected branch", `insert into merge_window_repositories
							(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', '{}', now())`, firstRepo)
					}
					attributes := ""
					if tc.live {
						attributes = ` subject="production" program="` + testserver.CloseDeployProgram + `"`
					}
					verification := ":::check{#k1 when=\"" + when + "\"" + attributes + "}\nExercise the delivered work.\n:::\n"
					if tc.firstPass != "" {
						verification += "\n:::check{#k2 when=\"after_merge\"}\nVerify the output of the delivered work.\n:::\n"
					}
					rig.ApproveVerification(t, verification)
					apitest.WantStatus(t, "select two separately delivered tasks", rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{
						apitest.CloseTask("earlier", map[string]any{"merges": true}),
						apitest.CloseTask("later", map[string]any{"merges": true}),
					}}), http.StatusOK)
					const earlierPull, laterPull = 70, 71
					for _, d := range []struct {
						task, repo, merge string
						pull              int
					}{{"earlier", firstRepo, earlier, earlierPull}, {"later", apitest.CloseRepo, later, laterPull}} {
						rig.SeedAttempt(t, d.task, uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":%d}`, d.repo, d.pull))
						apitest.WriteKnownMergeOnBase(t, rig.Database, d.repo, d.pull, apitest.HeadCommit, rig.Issue, "main", d.merge)
						apitest.VerifyFixturePullRepository(t, rig.Database, d.repo, d.pull)
					}
					apitest.SeedExec(t, rig.Database, "order the two protected merges", `update pull_request_heads set merged_at = merged_at - interval '1 hour'
						where repo = $1 and number = $2`, firstRepo, earlierPull)
					if tc.coversBoth {
						apitest.SeedExec(t, rig.Database, "record directional build containment", `insert into commit_holds
							(repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, true, now()), ($1, $3, $2, false, now())`, apitest.CloseRepo, later, earlier)
					}
					workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue)
					if err != nil || workflow == nil {
						t.Fatalf("read both delivered attempts: %v", err)
					}
					for task, merge := range map[string]string{"default/earlier": earlier, "default/later": later} {
						if slot := workflow.Slot(task); slot == nil || workflow.TaskCloseMerge(slot) != merge {
							t.Fatalf("fixture did not deliver %s at %s: %+v", task, merge, slot)
						}
					}
					if tc.live {
						at := apitest.DatabaseClock(t, rig.Database).Add(-time.Minute)
						if err := testserver.FloorRecordRun(t.Context(), rig.Database, later, at); err != nil {
							t.Fatalf("record the live deploy of the issue repository: %v", err)
						}
					}
					if tc.firstPass != "" {
						missing := "k2"
						if tc.firstPass == "k2" {
							missing = "k1"
						}
						rig.Record(t, tc.firstPass, "pass", later)
						testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckPending, missing)
						before := rig.CloseState(t, rig.Daemon)
						subjects := []issuekit.IssueCloseCheckDelivery{
							{Check: missing, Repository: apitest.CloseRepo, PullRequest: earlierPull, MergeCommit: earlier},
							{Check: missing, Repository: apitest.CloseRepo, PullRequest: laterPull, MergeCommit: later},
						}
						if before.State != "open" || len(before.Blockers) != 1 || before.Blockers[0].Rule != apicode.CloseCheckPending.Name() ||
							!slices.Equal(before.Blockers[0].Keys, []string{missing}) || !slices.Equal(before.Blockers[0].Checks, subjects) {
							t.Fatalf("close state with only %s passed: %+v, want %s pending for %+v", tc.firstPass, before, missing, subjects)
						}
						rig.Record(t, missing, "pass", later)
						request, revision := uuid.NewString(), rig.Revision(t)
						closed := rig.Close(t, rig.Daemon, request, revision)
						testserver.WantClosed(t, closed, core.CloseOutcomeClosedForTest)
						replayed := rig.Close(t, rig.Daemon, request, revision)
						if replayed.Code != closed.Code || replayed.Body.String() != closed.Body.String() || rig.Events(t, "issue.closed") != 1 {
							t.Fatalf("verified close did not replay its single transition: close %d %s, replay %d %s", closed.Code, closed.Body, replayed.Code, replayed.Body)
						}
						return
					}
					verdict := "pass"
					if tc.fails {
						rig.Record(t, "k1", "pass", earlier)
						verdict = "fail"
					}
					recorded := apitest.DecodeBody[struct{ Result struct{ ID string } }](t,
						apitest.WantStatus(t, "record the result", testserver.RecordResult(t, rig.Handler, rig.Issue,
							apitest.ResultBody("k1", verdict, result, nil)), http.StatusCreated))
					if recorded.Result.ID == "" {
						t.Fatal("the recorded check has no result ID")
					}
					if tc.live {
						rig.PassStands(t, "k1", model.PassStandsYes)
						testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
						return
					}
					if tc.coversBoth && !tc.earlierOnly && !tc.fails {
						testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
						return
					}
					want := apicode.CloseCheckPending
					earlierDelivery := issuekit.IssueCloseCheckDelivery{Check: "k1", Repository: firstRepo, PullRequest: earlierPull, MergeCommit: earlier}
					laterDelivery := issuekit.IssueCloseCheckDelivery{Check: "k1", Repository: apitest.CloseRepo, PullRequest: laterPull, MergeCommit: later}
					subjects := []issuekit.IssueCloseCheckDelivery{earlierDelivery}
					if tc.earlierOnly {
						subjects = []issuekit.IssueCloseCheckDelivery{laterDelivery}
					}
					if tc.fails {
						want = apicode.CloseCheckFailed
						earlierDelivery.ResultID, laterDelivery.ResultID = recorded.Result.ID, recorded.Result.ID
						subjects[0] = earlierDelivery
						subjects = append(subjects, laterDelivery)
					}
					testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), want, "k1")
					after := rig.CloseState(t, rig.Daemon)
					if after.State != "open" || rig.Events(t, "issue.closed") != 0 {
						t.Fatalf("the blocked close changed the issue: %+v", after)
					}
					if len(after.Blockers) == 0 || after.Blockers[0].Rule != want.Name() ||
						!slices.Equal(after.Blockers[0].Keys, []string{"k1"}) || !slices.Equal(after.Blockers[0].Checks, subjects) {
						t.Fatalf("close blockers %+v, want %s for %+v", after.Blockers, want.Name(), subjects)
					}
					if tc.fails && when == "after_merge" {
						if len(after.Blockers) != 2 || after.Blockers[1].Rule != apicode.CloseDefectOpen.Name() {
							t.Fatalf("close blockers %+v, want the failed check and its open defect", after.Blockers)
						}
					} else if len(after.Blockers) != 1 {
						t.Fatalf("unexpected additional close blockers: %+v", after.Blockers[1:])
					}
					if !unread {
						tested := 1
						if tc.fails {
							tested = 2
						}
						requireSelectedDeliveries(t, rig, map[string]int{"all": 2, recorded.Result.ID: tested, uuid.NewString(): 0, "no-result-id": 0})
					}
					if unread {
						if compareCalls.Load() == 0 {
							t.Fatal("the configured failure of the containment read did not run")
						}
						route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
							Method: http.MethodGet, Pattern: "/api/v2/issues/" + rig.Issue + "/close",
						}})
						projection := func() *http.Request {
							request := rig.Request(t, route, testserver.TourRequest{As: rig.Daemon}, "")
							request.URL.RawQuery = "verification=" + recorded.Result.ID
							return request
						}
						apitest.WantStatus(t, "retry unread verification coverage", rig.Serve(projection()), http.StatusInternalServerError)
						apitest.SeedExec(t, rig.Database, "the recovered containment proof", `insert into commit_holds
							(repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, true, now())`, apitest.CloseRepo, later, earlier)
						recovered := apitest.DecodeBody[struct {
							Verification issuekit.IssueCloseVerification
						}](t,
							apitest.WantStatus(t, "read recovered verification coverage", rig.Serve(projection()), http.StatusOK))
						if len(recovered.Verification.Deliveries) != 2 {
							t.Fatalf("recovered coverage: %+v, want both deliveries", recovered.Verification)
						}
						requireSelectedDeliveries(t, rig, map[string]int{"all": 2, recorded.Result.ID: 2, uuid.NewString(): 0})
						testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
					}
				})
			}
		})
	}
}

func requireSelectedDeliveries(t *testing.T, rig testserver.CloseRig, want map[string]int) {
	t.Helper()
	read := func(path string) map[string]any {
		t.Helper()
		return apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "read "+path,
			apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+rig.Issue+path, nil, "alice"), http.StatusOK))
	}
	for selection, deliveries := range want {
		closes := read("/close?verification=" + selection)
		verification, given := closes["verification"].(map[string]any)
		if listed, _ := verification["deliveries"].([]any); !given || len(listed) != deliveries {
			t.Errorf("verification=%s lists %v, want %d deliveries", selection, closes["verification"], deliveries)
		}
		if part := read("?exclude=artifacts&include=close&close_verification=" + selection)["close"]; !reflect.DeepEqual(part, any(closes)) {
			t.Errorf("close_verification=%s answers the close %v, want %v", selection, part, closes)
		}
	}
}

// TestAnIssueWithManyMergesAsksGitHubOnlyAboutItsTasksMerge closes an issue that has far more merged pull
// requests than its plan has tasks. Each GitHub call costs about a third of a second, so a read of every pair
// of a result and a merge would outlast the request.
func TestAnIssueWithManyMergesAsksGitHubOnlyAboutItsTasksMerge(t *testing.T) {
	t.Parallel()
	const otherMerges = 12
	earlier, later := strings.Repeat("e1", 20), strings.Repeat("e2", 20)
	merges := map[string]bool{apitest.MergeCommit: true}
	for i := range otherMerges {
		merges[fmt.Sprintf("%040x", 0xabc000+i)] = true
	}
	var aboutMerges, aboutOthers atomic.Int32
	rig := testserver.NewCloseRigWithComparison(t, "VCLCM", func(base, head string) (int, string) {
		switch {
		case base == "main":
			return http.StatusOK, "behind"
		case head == apitest.MergeCommit:
			aboutMerges.Add(1)
			if base == later {
				return http.StatusOK, "behind"
			}
		case merges[head]:
			aboutOthers.Add(1)
		}
		return http.StatusOK, "diverged"
	})
	rig.ApproveVerification(t, ":::check{#k1 when=\"after_merge\"}\nExercise the delivered work.\n:::\n")
	apitest.WantStatus(t, "select the one merging task", rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{
		apitest.CloseTask("work", map[string]any{"merges": true}),
	}}), http.StatusOK)
	number := 100
	for merge := range merges {
		if merge != apitest.MergeCommit {
			number++
			rig.ProtectedMergeAt(t, number, apitest.NearHeadCommit, merge)
		}
	}
	rig.SeedAttempt(t, "work", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, apitest.CloseRepo))
	rig.ProtectedMerge(t, 70)
	apitest.SeedExec(t, rig.Database, "the task's merge is the newest", `update pull_request_heads set merged_at = merged_at - interval '1 hour'
		where repo = $1 and number <> 70`, apitest.CloseRepo)

	rig.Record(t, "k1", "fail", earlier)
	recorded := apitest.DecodeBody[struct{ Result struct{ ID string } }](t,
		apitest.WantStatus(t, "record the later failure", testserver.RecordResult(t, rig.Handler, rig.Issue,
			apitest.ResultBody("k1", "fail", later, nil)), http.StatusCreated))
	if recorded.Result.ID == "" {
		t.Fatal("the later failure has no result ID")
	}
	if others := aboutOthers.Load(); others != 0 {
		t.Errorf("recording two failures after the merge asked GitHub %d times about merges of no task, want 0", others)
	}
	aboutMerges.Store(0)
	state := rig.CloseState(t, rig.Daemon)
	delivered := []issuekit.IssueCloseCheckDelivery{{
		Check: "k1", Repository: apitest.CloseRepo, PullRequest: 70, MergeCommit: apitest.MergeCommit, ResultID: recorded.Result.ID,
	}}
	if len(state.Blockers) == 0 || state.Blockers[0].Rule != apicode.CloseCheckFailed.Name() || !slices.Equal(state.Blockers[0].Checks, delivered) {
		t.Errorf("the close state's blockers are %+v, want k1 failed at the task's merge", state.Blockers)
	}
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckFailed, "k1")
	if about, others := aboutMerges.Load(), aboutOthers.Load(); about > 4 || others != 0 {
		t.Errorf("the close state and a close asked GitHub %d times about the task's merge and %d times about the others, want at most 4 and 0", about, others)
	}
}

// TestAVerifiedCloseReadsAgainForAMergeItsReadDidNotCover registers the plan whose task merges on its own between a
// close's read of the checks and its verdict. The check failed at a build that holds the merge, after it passed at
// the merge itself.
func TestAVerifiedCloseReadsAgainForAMergeItsReadDidNotCover(t *testing.T) {
	t.Parallel()
	later := strings.Repeat("e2", 20)
	rig := testserver.NewCloseRigWithComparison(t, "VCLCN", func(base, head string) (int, string) {
		if base == "main" || base == later && head == apitest.MergeCommit {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	})
	rig.ApproveVerification(t, ":::check{#k1 when=\"after_merge\"}\nExercise the delivered work.\n:::\n")
	plan := func(fields map[string]any) {
		t.Helper()
		apitest.WantStatus(t, "register the plan", rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{apitest.CloseTask("work", fields)}}), http.StatusOK)
	}
	plan(map[string]any{"merges": false})
	rig.SeedAttempt(t, "work", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, apitest.CloseRepo))
	rig.ProtectedMerge(t, 70)
	rig.Record(t, "k1", "pass", apitest.MergeCommit)
	recorded := apitest.DecodeBody[struct{ Result struct{ ID string } }](t,
		apitest.WantStatus(t, "record the later failure", testserver.RecordResult(t, rig.Handler, rig.Issue,
			apitest.ResultBody("k1", "fail", later, nil)), http.StatusCreated))

	closes := issuekit.Of(rig.Served.Server)
	read, err := closes.ReadVerifiedCloseChecks(t.Context(), rig.Issue)
	if err != nil {
		t.Fatal(err)
	}
	outstanding, err := closes.ReadCloseChecksWithVerification(t.Context(), rig.Issue, recorded.Result.ID)
	if err != nil {
		t.Fatal(err)
	}
	plan(map[string]any{"merges": true})
	for _, verification := range []*issuekit.IssueCloseVerification{nil, {Selection: recorded.Result.ID}} {
		held := read
		if verification != nil {
			held = outstanding
		}
		err = rig.Database.Pool.InSnapshot(t.Context(), func(tx pgx.Tx) error {
			_, err := closes.VerifiedCloseBlockers(t.Context(), tx, model.Issue{Key: rig.Issue, Project: rig.Project}, held,
				func(string) bool { return true }, nil, verification)
			return err
		})
		if !errors.Is(err, core.ErrStaleCloseChecks) {
			t.Errorf("the verdict of a read from before the plan named a separate merge, with verification %+v: %v, want %v",
				verification, err, core.ErrStaleCloseChecks)
		}
	}
	delivered := []issuekit.IssueCloseCheckDelivery{{
		Check: "k1", Repository: apitest.CloseRepo, PullRequest: 70, MergeCommit: apitest.MergeCommit, ResultID: recorded.Result.ID,
	}}
	state := rig.CloseState(t, rig.Daemon)
	if len(state.Blockers) == 0 || state.Blockers[0].Rule != apicode.CloseCheckFailed.Name() || !slices.Equal(state.Blockers[0].Checks, delivered) {
		t.Errorf("the next read's blockers are %+v, want k1 failed at the task's merge", state.Blockers)
	}
}
