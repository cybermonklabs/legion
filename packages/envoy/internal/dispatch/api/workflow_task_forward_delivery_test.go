package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskDeliveryNeedsTheExactForwardedHeadAndProtectedBase(t *testing.T) {
	for _, tc := range []struct {
		name, mergeBase string
		wrongHead       bool
		wantDelivered   bool
		releaseProducer bool
	}{
		{name: "carried head on protected base", mergeBase: "main", wantDelivered: true},
		{name: "retained carried head on protected base", mergeBase: "main", wantDelivered: true, releaseProducer: true},
		{name: "carried head on intermediate base", mergeBase: "integration"},
		{name: "different head on protected base", mergeBase: "main", wrongHead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"),
				map[string]any{"id": "downstream", "role": "implementer", "needs": []string{"join"}})
			h := mergewindowtest.NewHarness(t, f.database)
			const repo, pull = mergewindowtest.Repo, 70
			f.serveTaskPullIdentity(repo, pull)
			setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), repo)
			reported := h.Origin.SHA("p11")
			writeHead(t, f.database, repo, pull, reported, "open", f.issue.Key)
			verifyFixturePullRepository(t, f.database, repo, pull)

			finish := func(task, session, body string) (string, string) {
				t.Helper()
				attempt := f.take(t, task, f.team)
				worker := f.worker(t, session)
				binding := uuid.NewString()
				wantStatus(t, "bind exact repository and report head", f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", f.daemon, map[string]any{
					"team_run": f.team, "session": session, "agent_key": session, "binding_id": binding,
					"repository": repo, "pull_request": pull, "revision": reported, "readiness_revision": f.launchRevision(t, attempt),
				}), http.StatusOK)
				f.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Completed " + task, Verdict: "pass", Commit: reported, Body: body})
				return attempt, binding
			}
			producer, producerBinding := finish("join", "session-joiner", "")
			finish("review", "session-reviewer", "{}")
			if tc.releaseProducer {
				path := "/tasks/join/release/"
				closed := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the exact reporting launch before merge",
					f.call(t, http.MethodPost, path+"close", f.daemon, map[string]string{"team_run": f.team, "attempt": producer}), http.StatusOK))
				if !slices.Equal(closed.Launches, []workflowstore.LaunchEnd{{Attempt: producer, Number: 1}}) {
					t.Fatalf("release named the wrong process: %+v", closed)
				}
				open := func(ends []workflowstore.LaunchEnd) *httptest.ResponseRecorder {
					return f.call(t, http.MethodPost, path+"open", f.daemon, map[string]any{
						"team_run": f.team, "release_id": closed.ReleaseID, "ended": ends,
					})
				}
				wantStatus(t, "refuse a launch list without the retained process binding",
					open(closed.Launches), http.StatusConflict)
				ended := slices.Clone(closed.Launches)
				ended[0].BindingID = producerBinding
				wantStatus(t, "release after the exact reporting process ends", open(ended), http.StatusOK)
				if slot := taskSlotIn(t, f.workflow(t), "join"); slot.Attempt != "" || slot.ClosedAt != nil {
					t.Fatalf("the fixture did not release the completed work: %+v", slot)
				}
			}
			work := h.Origin.Clone(t)
			base := h.Origin.Commit(t, work, h.Origin.SHA("main"), "advance main", map[string]string{"base.txt": "base work\n"})
			h.Origin.Git(t, work, "checkout", "--quiet", "--detach", reported)
			h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", base)
			carried := h.Origin.Git(t, work, "rev-parse", "HEAD")
			h.Origin.Push(t, work, carried)
			writeHead(t, f.database, repo, pull, carried, "open", f.issue.Key)
			verifyFixturePullRepository(t, f.database, repo, pull)
			h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, base, repo)
			deps := f.served.deps
			deps.GitHub = h.GitHubClient()
			gate := NewGateReader(deps, h.Evaluator.Worker)
			decision, err := gate.ResultsAt(t.Context(), f.issue.Key, carried, repo, base, pull)
			if err != nil || !decision.Read || !decision.AcceptancePassed || len(decision.Failing) != 0 {
				t.Fatalf("the existing merge gate refused the real forward proof for %s: %+v %v", carried, decision, err)
			}
			if open := f.workflow(t); taskAttemptIn(t, open, producer).Delivered || taskSlotIn(t, open, "downstream").Ready {
				t.Fatalf("a gate pass marked the open pull request as delivered: %+v", open)
			}

			landedHead := carried
			if tc.wrongHead {
				landedHead = h.Origin.Commit(t, work, carried, "ordinary edit", map[string]string{"own.txt": "unreviewed\n"})
				h.Origin.Push(t, work, landedHead)
				writeHead(t, f.database, repo, pull, landedHead, "open", f.issue.Key)
				verifyFixturePullRepository(t, f.database, repo, pull)
				rejected, err := gate.ResultsAt(t.Context(), f.issue.Key, landedHead, repo, base, pull)
				if err != nil || !slices.Contains(rejected.Failing, "task_delivery_head") {
					t.Fatalf("gate failed to distinguish an ordinary descendant from a forward merge: %+v %v", rejected, err)
				}
			}
			h.Origin.Git(t, work, "checkout", "--quiet", "--detach", base)
			h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", landedHead)
			merge := h.Origin.Git(t, work, "rev-parse", "HEAD")
			when := time.Now()
			repositoryID, pullID := testPullIDs(repo, pull)
			if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, nil, delivery.PullRequestHead{
				Repo: repo, Number: pull, HeadSHA: landedHead, HeadRef: "legion/" + f.issue.Key, BaseRef: tc.mergeBase,
				PullRepositoryID: repositoryID, PullRequestID: pullID,
				IssueKey: &f.issue.Key, AttributionSource: "branch", AttributionComplete: true, State: "merged", MergeCommitSHA: merge,
				MergedAt: &when, EventAt: &when, CheckedAt: &when, VerifiedHeadRepository: repo,
			}); err != nil {
				t.Fatal(err)
			}
			snapshot := f.workflow(t)
			merged := slices.IndexFunc(snapshot.PullRequests, func(got workflowstore.TaskPull) bool {
				return got.Repository == repo && got.Number == pull && got.Head == landedHead && got.Merge == merge && got.Base == tc.mergeBase && got.State == "merged"
			})
			if merged < 0 || snapshot.PullRequests[merged].Protected != (tc.mergeBase == "main") {
				t.Fatalf("the snapshot did not read the exact stored merge or its protection: %+v", snapshot.PullRequests)
			}
			attempt := taskAttemptIn(t, snapshot, producer)
			downstream := taskSlotIn(t, snapshot, "downstream")
			if attempt.Delivered != tc.wantDelivered || downstream.Ready != tc.wantDelivered || attempt.Report.Commit != reported {
				t.Fatalf("eligibility and delivery after observed merge are %t/%t, want %t; report=%s carried=%s merged=%+v", downstream.Ready, attempt.Delivered, tc.wantDelivered, attempt.Report.Commit, carried, snapshot.PullRequests[merged])
			}
		})
	}
}
