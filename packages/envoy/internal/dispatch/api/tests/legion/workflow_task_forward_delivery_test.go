//go:build testhooks

package legion_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestSignedSameTimestampMergeRequiresProtectedBase(t *testing.T) {
	const repo, number, head = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead
	const sourceTask = "input"
	merge := strings.Repeat("a", 40)
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	for _, tc := range []struct {
		name, mergeBase                                  string
		omitPullID, omitRepositoryID, advanceWithoutTime bool
	}{
		{name: "same_base_main", mergeBase: "main"},
		{name: "retarget_at_same_timestamp", mergeBase: "staging"},
		{name: "retarget_with_missing_merge_pull_id", mergeBase: "staging", omitPullID: true},
		{name: "retarget_with_both_merge_ids_missing", mergeBase: "staging", omitPullID: true, omitRepositoryID: true},
		{name: "retarget_with_undated_merge_update", mergeBase: "staging", omitPullID: true, omitRepositoryID: true, advanceWithoutTime: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			observe := startSignedPullIntake(t, rig, func(event map[string]any) {
				pull := event["pull_request"].(map[string]any)
				base := pull["base"].(map[string]any)
				switch event["action"] {
				case "edited":
					base["ref"] = "staging"
					event["changes"] = map[string]any{"base": map[string]any{"ref": map[string]any{"from": "main"}}}
				case "closed":
					base["ref"] = tc.mergeBase
					pull["merge_commit_sha"] = merge
					if _, dated := pull["merged_at"]; dated {
						pull["merged_at"] = at.Format(time.RFC3339)
					}
				}
			})
			apitest.WantStatus(t, "register the plan",
				f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
					"source": "default", "generation": 1,
					"tasks": []map[string]any{{"id": sourceTask, "role": "implementer", "merges": true}},
				}), http.StatusOK)
			apitest.SeedExec(t, f.Database, "record the protected main branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, repo, signedPullBase)

			body := "Dispatch: " + f.Issue.Key
			observe(number, repositoryID, pullID, at, "opened", body)
			checkSignedPullHead(t, rig, number, repositoryID, pullID, "open", f.Issue.Key, true, false)
			worker := f.Worker(t, "session-signed-retarget-input")
			input := f.Take(t, sourceTask, f.Team)
			receipt := f.ReportFor(t, input, f.Confirm(t, input, f.Team, worker), worker, report.Facts{
				Summary: "Work published", Body: "{}", Commit: head,
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: number},
			})

			type observation struct {
				state, head, merge, base, baseSHA      string
				eventAt                                time.Time
				mergedAt                               *time.Time
				repositoryID, pullID                   int64
				baseMatchesObservation, unordered, due bool
			}
			readPull := func() observation {
				t.Helper()
				var got observation
				err := f.Database.Pool.QueryRow(t.Context(), `select state, head_sha, coalesce(merge_commit_sha, ''), base_ref,
					coalesce(base_sha, ''), event_at, merged_at,
					coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0),
					coalesce(base_sha_head = head_sha and base_sha_ref = base_ref and base_sha_event_at = event_at, false),
					base_sha_unordered, checked_at is null
					from pull_request_heads where repo = $1 and number = $2`, repo, number).
					Scan(&got.state, &got.head, &got.merge, &got.base, &got.baseSHA, &got.eventAt, &got.mergedAt,
						&got.repositoryID, &got.pullID, &got.baseMatchesObservation, &got.unordered, &got.due)
				if err != nil {
					t.Fatalf("read signed pull observation: %v", err)
				}
				return got
			}
			mergeEventAt := at
			checkMergedPull := func() observation {
				t.Helper()
				got := readPull()
				if got.state != "merged" || got.head != head || got.merge != merge ||
					!got.eventAt.Equal(mergeEventAt) || got.mergedAt == nil || !got.mergedAt.Equal(at) {
					t.Fatalf("the signed close did not record the exact pull head, merge, and provider times: %+v", got)
				}
				return got
			}
			checkSettledBase := func(got observation) {
				t.Helper()
				if got.base != tc.mergeBase || got.baseSHA != signedPullBase || !got.baseMatchesObservation ||
					got.unordered || got.repositoryID != repositoryID || got.pullID != pullID {
					t.Errorf("the matching signed merge should settle the exact base %s at %s: %+v", tc.mergeBase, signedPullBase, got)
				}
			}
			if tc.mergeBase == "staging" {
				observe(number, repositoryID, pullID, at, "edited", body)
				if got := readPull(); got.state != "open" || got.head != head || got.merge != "" || got.mergedAt != nil ||
					!got.eventAt.Equal(at) || got.repositoryID != repositoryID || got.pullID != pullID ||
					got.base != "main" || got.baseSHA != signedPullBase || !got.baseMatchesObservation || !got.unordered || !got.due {
					t.Errorf("tied edit should retain the opening's exact base as unordered and leave a read due: %+v", got)
				}
			}

			mergeRepositoryID, mergePullID := repositoryID, pullID
			if tc.omitPullID {
				mergePullID = 0
			}
			if tc.omitRepositoryID {
				mergeRepositoryID = 0
			}
			observe(number, mergeRepositoryID, mergePullID, mergeEventAt, "closed", body)
			stored := checkMergedPull()
			if tc.omitPullID {
				if !stored.unordered || !stored.due {
					t.Errorf("a merge envelope missing the pull ID resolved the unordered base or cleared the read due: %+v", stored)
				}
				if tc.omitRepositoryID && (stored.repositoryID != 0 || stored.pullID != 0 || stored.base != "main") {
					t.Fatalf("the ambiguous merge should retain the opening's base ref without either identity: %+v", stored)
				}
				if tc.advanceWithoutTime {
					mergeEventAt = at.Add(time.Second)
					observe(number, 0, 0, mergeEventAt, "closed", body, "merged_at")
					if got := checkMergedPull(); got.repositoryID != 0 || got.pullID != 0 || got.base != "main" ||
						got.baseSHA != "" || got.baseMatchesObservation || !got.unordered || !got.due {
						t.Fatalf("advancing the event time without merge time or IDs made the old base usable: %+v", got)
					}
				}
				if err := delivery.MarkPullRequestHeadChecked(t.Context(), f.Database.Pool, repo, number, 0, time.Now()); err != nil {
					t.Fatal(err)
				}
				if got := checkMergedPull(); !got.unordered || got.due {
					t.Errorf("an unanswered read should leave the merged base unordered and record that the read ran: %+v", got)
				}
			} else {
				checkSettledBase(stored)
			}

			apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", ownCheckAfterMerge)
			workflow := f.Workflow(t)
			wantDelivered := tc.mergeBase == "main"
			if !tc.omitPullID && !slices.ContainsFunc(workflow.PullRequests, func(p workflowstore.TaskPull) bool {
				return p.Repository == repo && p.Number == number && p.RepositoryID == repositoryID && p.PullID == pullID &&
					p.Head == head && p.State == "merged" && p.Merge == merge && p.Base == tc.mergeBase &&
					p.BaseCommit == signedPullBase && p.Protected == wantDelivered
			}) {
				t.Errorf("workflow does not project the exact signed merge on %s with protected=%t: %+v",
					tc.mergeBase, wantDelivered, workflow.PullRequests)
			}
			if tc.omitPullID && slices.ContainsFunc(workflow.PullRequests, func(p workflowstore.TaskPull) bool {
				return p.Repository == repo && p.Number == number && (p.Protected || p.BaseCommit != "")
			}) {
				t.Errorf("workflow offered a usable base for the unresolved merge: %+v", workflow.PullRequests)
			}
			if attempt := apitest.TaskAttemptIn(t, workflow, input); attempt.Report == nil ||
				attempt.Report.ID != receipt.ID || attempt.Report.Commit != head || attempt.Delivered != wantDelivered {
				t.Errorf("accepted report %s at %s should have Delivered=%t: %+v", receipt.ID, head, wantDelivered, attempt)
			}
			rig.ServeRepositoryRead(repo)
			closer := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
			if !wantDelivered {
				if slices.ContainsFunc(workflow.Tasks, func(slot workflowstore.TaskSlot) bool {
					return strings.HasPrefix(slot.Key, "generated/production/")
				}) {
					t.Errorf("the signed merge outside protected main offered a production-check slot: %+v", workflow.Tasks)
				}
				response := closer.Close(t, f.Daemon, uuid.NewString(), closer.Revision(t))
				if state := closer.CloseState(t, f.Daemon); state.State != "open" || closer.Events(t, "issue.closed") != 0 {
					t.Errorf("the signed merge outside protected main let the issue close: %+v", state)
				}
				testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, sourceTask)
				if tc.omitPullID {
					observe(number, repositoryID, pullID, mergeEventAt, "closed", body)
					checkSettledBase(checkMergedPull())
				}
				return
			}

			testserver.WantCloseRefused(t, closer.Close(t, f.Daemon, uuid.NewString(), closer.Revision(t)),
				apicode.CloseCheckPending, "k1")
			passAfterMerge(t, f, "k1", merge)
			testserver.WantClosed(t, closer.Close(t, f.Daemon, uuid.NewString(), closer.Revision(t)), core.CloseOutcomeClosedForTest)
			if state := closer.CloseState(t, f.Daemon); state.State != "closed" || state.Disposition == nil ||
				*state.Disposition != "verified" || closer.Events(t, "issue.closed") != 1 {
				t.Fatalf("the exact main merge and its standing checks should verify close once: %+v", state)
			}
		})
	}
}

func TestSignedForwardedDeliveryWaitsForAnOrderedJoiner(t *testing.T) {
	t.Parallel()
	const repo, source, joiner, head = apitest.SettlementRepo, apitest.SettlementPull, apitest.SettlementPull + 1, apitest.TaskWorkflowHead
	const task = "input"
	sourceMerge, joinerMerge := strings.Repeat("a", 40), strings.Repeat("b", 40)
	repositoryID, sourceID := apitest.TestPullIDs(repo, source)
	_, joinerID := apitest.TestPullIDs(repo, joiner)
	for _, order := range []string{"source_closes_first", "joiner_closes_first"} {
		t.Run(order, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			send := startSignedPullEventSender(t, rig)
			joinedIssue := apitest.CreateIssue(t, f.Handler, map[string]any{
				"project": core.LegionProjectOfForTest(f.Issue.Key), "title": "Integrate the reported work", "force": true,
			}, "alice")
			f.SetPlan(t, map[string]any{"id": task, "role": "implementer", "merges": true})
			apitest.SeedExec(t, f.Database, "record the protected main branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, repo, signedPullBase)

			at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			sourceBody, joinerBody := "Dispatch: "+f.Issue.Key, "Dispatch: "+joinedIssue.Key
			send(repo, source, repositoryID, sourceID, at, "opened", sourceBody, func(map[string]any) {})
			checkSignedPullHead(t, rig, source, repositoryID, sourceID, "open", f.Issue.Key, true, false)
			sendJoiner := func(action, base string, pullID int64) {
				t.Helper()
				send(repo, joiner, repositoryID, pullID, at.Add(2*time.Second), action, joinerBody, func(event map[string]any) {
					pull := event["pull_request"].(map[string]any)
					pull["head"].(map[string]any)["sha"] = sourceMerge
					pull["base"].(map[string]any)["ref"] = base
					switch action {
					case "edited":
						event["changes"] = map[string]any{"base": map[string]any{"ref": map[string]any{"from": "main"}}}
					case "closed":
						pull["merge_commit_sha"] = joinerMerge
					}
				})
			}

			worker := f.Worker(t, "session-signed-forward-input")
			attempt := f.Take(t, task, f.Team)
			receipt := f.ReportFor(t, attempt, f.Confirm(t, attempt, f.Team, worker), worker, report.Facts{
				Summary: "Work published", Verdict: "pass", Body: "{}", Commit: head,
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: source},
			})
			closeSource := func() {
				t.Helper()
				send(repo, source, repositoryID, sourceID, at.Add(time.Second), "closed", sourceBody, func(event map[string]any) {
					event["pull_request"].(map[string]any)["merge_commit_sha"] = sourceMerge
				})
			}
			closeUnorderedJoiner := func() {
				t.Helper()
				sendJoiner("opened", "main", joinerID)
				sendJoiner("edited", "staging", joinerID)
				sendJoiner("closed", "staging", 0)
			}
			if order == "source_closes_first" {
				closeSource()
				var directlyFinalized bool
				if err := f.Database.Pool.QueryRow(t.Context(), `select exists (
					select from events where issue_key = $1 and type = 'pull_request.finalized'
					and payload @> jsonb_build_object('repository', $2::text, 'number', $3::int,
						'state', 'merged', 'merge', $4::text, 'protected', true)
				)`, f.Issue.Key, repo, source, sourceMerge).Scan(&directlyFinalized); err != nil || !directlyFinalized {
					t.Fatalf("the source did not have a protected finalization before the joiner arrived: %t, %v", directlyFinalized, err)
				}
				closeUnorderedJoiner()
			} else {
				closeUnorderedJoiner()
				closeSource()
			}

			checkJoiner := func(wantUnordered bool) {
				t.Helper()
				var storedHead, merge, base, state, issue string
				var storedRepositoryID, storedPullID int64
				var unordered, complete bool
				if err := f.Database.Pool.QueryRow(t.Context(), `select head_sha, merge_commit_sha, base_ref, state,
					coalesce(issue_key, ''), coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0),
					base_sha_unordered, attribution_complete
					from pull_request_heads where repo = $1 and number = $2`, repo, joiner).
					Scan(&storedHead, &merge, &base, &state, &issue, &storedRepositoryID, &storedPullID, &unordered, &complete); err != nil {
					t.Fatal(err)
				}
				if storedHead != sourceMerge || merge != joinerMerge || base != "main" || state != "merged" ||
					issue != joinedIssue.Key || storedRepositoryID != repositoryID || storedPullID != joinerID ||
					unordered != wantUnordered || !complete {
					t.Fatalf("joiner #%d stored %s/%s on %s, state %s, issue %s, IDs (%d, %d), complete %t, unordered %t (want %t)",
						joiner, storedHead, merge, base, state, issue, storedRepositoryID, storedPullID, complete, unordered, wantUnordered)
				}
			}
			checkDelivery := func(wantDelivered bool, wantQualified, wantOwed int64) {
				t.Helper()
				workflow := f.Workflow(t)
				if !slices.ContainsFunc(workflow.PullRequests, func(p workflowstore.TaskPull) bool {
					return p.Repository == repo && p.Number == source && p.RepositoryID == repositoryID && p.PullID == sourceID &&
						p.Head == head && p.Merge == sourceMerge && p.Base == "main" && p.State == "merged" && !p.Protected
				}) {
					t.Fatalf("workflow did not show the source's exact unprotected merge: %+v", workflow.PullRequests)
				}
				result := apitest.TaskAttemptIn(t, workflow, attempt)
				if result.Report == nil || result.Report.ID != receipt.ID || result.Report.Commit != head || result.Delivered != wantDelivered {
					t.Errorf("the signed joiner should leave report %s at %s with Delivered=%t: %+v", receipt.ID, head, wantDelivered, result)
				}
				if slot := apitest.TaskSlotIn(t, workflow, task); slot.DeliveryReady == nil || *slot.DeliveryReady != wantDelivered {
					t.Errorf("workflow delivery readiness should be %t: %+v", wantDelivered, slot)
				}
				var integrations, qualified, owed int64
				if err := f.Database.Pool.QueryRow(t.Context(), `
					select integrations, qualified, owed from issue_blocker_deliveries(array[$1::text])`, f.Issue.Key).
					Scan(&integrations, &qualified, &owed); err != nil {
					t.Fatal(err)
				}
				if integrations != 1 || qualified != wantQualified || owed != wantOwed {
					t.Errorf("blocker delivery = (%d integrations, %d qualified, %d owed); want (1, %d, %d)",
						integrations, qualified, owed, wantQualified, wantOwed)
				}
			}

			checkJoiner(true)
			checkDelivery(false, 0, 1)
			sendJoiner("closed", "main", joinerID)
			checkJoiner(false)
			checkDelivery(true, 1, 0)
		})
	}
}

func TestTaskDeliveryNeedsTheExactForwardedHeadAndProtectedBase(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"),
				map[string]any{"id": "downstream", "role": "implementer", "needs": []string{"join"}})
			h := mergewindowtest.NewHarness(t, f.Database)
			const repo, pull = mergewindowtest.Repo, 70
			f.ServeTaskPullIdentity(repo, pull)
			testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
			reported := h.Origin.SHA("p11")
			apitest.WriteHead(t, f.Database, repo, pull, reported, "open", f.Issue.Key)
			apitest.VerifyFixturePullRepository(t, f.Database, repo, pull)

			finish := func(task, session, body string) (string, string) {
				t.Helper()
				attempt := f.Take(t, task, f.Team)
				worker := f.Worker(t, session)
				binding := uuid.NewString()
				apitest.WantStatus(t, "bind exact repository and report head", f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
					"team_run": f.Team, "session": session, "agent_key": session, "binding_id": binding,
					"repository": repo, "pull_request": pull, "revision": reported, "readiness_revision": f.LaunchRevision(t, attempt),
				}), http.StatusOK)
				f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Completed " + task, Verdict: "pass", Commit: reported, Body: body})
				return attempt, binding
			}
			producer, producerBinding := finish("join", "session-joiner", "")
			finish("review", "session-reviewer", "{}")
			if tc.releaseProducer {
				path := "/tasks/join/release/"
				closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the exact reporting launch before merge",
					f.Call(t, http.MethodPost, path+"close", f.Daemon, map[string]string{"team_run": f.Team, "attempt": producer}), http.StatusOK))
				if !slices.Equal(closed.Launches, []workflowstore.LaunchEnd{{Attempt: producer, Number: 1}}) {
					t.Fatalf("release named the wrong process: %+v", closed)
				}
				open := func(ends []workflowstore.LaunchEnd) *httptest.ResponseRecorder {
					return f.Call(t, http.MethodPost, path+"open", f.Daemon, map[string]any{
						"team_run": f.Team, "release_id": closed.ReleaseID, "ended": ends,
					})
				}
				apitest.WantStatus(t, "refuse a launch list without the retained process binding",
					open(closed.Launches), http.StatusConflict)
				ended := slices.Clone(closed.Launches)
				ended[0].BindingID = producerBinding
				apitest.WantStatus(t, "release after the exact reporting process ends", open(ended), http.StatusOK)
				if slot := apitest.TaskSlotIn(t, f.Workflow(t), "join"); slot.Attempt != "" || slot.ClosedAt != nil {
					t.Fatalf("the fixture did not release the completed work: %+v", slot)
				}
			}
			work := h.Origin.Clone(t)
			base := h.Origin.Commit(t, work, h.Origin.SHA("main"), "advance main", map[string]string{"base.txt": "base work\n"})
			h.Origin.Git(t, work, "checkout", "--quiet", "--detach", reported)
			h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", base)
			carried := h.Origin.Git(t, work, "rev-parse", "HEAD")
			h.Origin.Push(t, work, carried)
			apitest.WriteHead(t, f.Database, repo, pull, carried, "open", f.Issue.Key)
			apitest.VerifyFixturePullRepository(t, f.Database, repo, pull)
			h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, base, repo)
			deps := (*api.ServerDepsForTest(f.Served))
			deps.GitHub = h.GitHubClient()
			gate := apidelivery.NewGateReader(deps, h.Evaluator.Worker)
			decision, err := gate.ResultsAt(t.Context(), f.Issue.Key, carried, repo, base, pull)
			if err != nil || !decision.Read || !decision.AcceptancePassed || len(decision.Failing) != 0 {
				t.Fatalf("the existing merge gate refused the real forward proof for %s: %+v %v", carried, decision, err)
			}
			if open := f.Workflow(t); apitest.TaskAttemptIn(t, open, producer).Delivered || apitest.TaskSlotIn(t, open, "downstream").Ready {
				t.Fatalf("a gate pass marked the open pull request as delivered: %+v", open)
			}

			landedHead := carried
			if tc.wrongHead {
				landedHead = h.Origin.Commit(t, work, carried, "ordinary edit", map[string]string{"own.txt": "unreviewed\n"})
				h.Origin.Push(t, work, landedHead)
				apitest.WriteHead(t, f.Database, repo, pull, landedHead, "open", f.Issue.Key)
				apitest.VerifyFixturePullRepository(t, f.Database, repo, pull)
				rejected, err := gate.ResultsAt(t.Context(), f.Issue.Key, landedHead, repo, base, pull)
				if err != nil || !slices.Contains(rejected.Failing, "task_delivery_head") {
					t.Fatalf("gate failed to distinguish an ordinary descendant from a forward merge: %+v %v", rejected, err)
				}
			}
			h.Origin.Git(t, work, "checkout", "--quiet", "--detach", base)
			h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", landedHead)
			merge := h.Origin.Git(t, work, "rev-parse", "HEAD")
			when := time.Now()
			repositoryID, pullID := apitest.TestPullIDs(repo, pull)
			if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, nil, delivery.PullRequestHead{
				Repo: repo, Number: pull, HeadSHA: landedHead, HeadRef: "legion/" + f.Issue.Key, BaseRef: tc.mergeBase,
				PullRepositoryID: repositoryID, PullRequestID: pullID,
				IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true, State: "merged", MergeCommitSHA: merge,
				MergedAt: &when, EventAt: &when, CheckedAt: &when, VerifiedHeadRepository: repo,
			}); err != nil {
				t.Fatal(err)
			}
			snapshot := f.Workflow(t)
			merged := slices.IndexFunc(snapshot.PullRequests, func(got workflowstore.TaskPull) bool {
				return got.Repository == repo && got.Number == pull && got.Head == landedHead && got.Merge == merge && got.Base == tc.mergeBase && got.State == "merged"
			})
			if merged < 0 || snapshot.PullRequests[merged].Protected != (tc.mergeBase == "main") {
				t.Fatalf("the snapshot did not read the exact stored merge or its protection: %+v", snapshot.PullRequests)
			}
			attempt := apitest.TaskAttemptIn(t, snapshot, producer)
			downstream := apitest.TaskSlotIn(t, snapshot, "downstream")
			if attempt.Delivered != tc.wantDelivered || downstream.Ready != tc.wantDelivered || attempt.Report.Commit != reported {
				t.Fatalf("eligibility and delivery after observed merge are %t/%t, want %t; report=%s carried=%s merged=%+v", downstream.Ready, attempt.Delivered, tc.wantDelivered, attempt.Report.Commit, carried, snapshot.PullRequests[merged])
			}
		})
	}
}

func TestTaskCarryRechecksStandingEvidenceUnderTheIssueLock(t *testing.T) {
	t.Parallel()
	work := map[string]any{"id": "work", "role": "implementer", "merges": false}
	join := apitest.JoinedTask()
	join["needs"] = []string{"work"}
	f := testserver.NewTaskSettlementFixture(t, work, join, map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	h := mergewindowtest.NewHarness(t, f.Database)
	const repo = mergewindowtest.Repo
	const firstHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const secondHead = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	f.ServeTaskPullIdentity(repo, apitest.SettlementPull)
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
	testserver.WriteTaskCarryHead(t, f, repo, apitest.TaskWorkflowHead, "")
	input := f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-implementer")
	f.ReportFor(t, input, f.Confirm(t, input, f.Team, implementer), implementer,
		report.Facts{Summary: "Made the input", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	joined := f.Take(t, "join", f.Team)
	worker := f.Worker(t, "session-joiner")
	receipt := f.ReportFor(t, joined, f.Confirm(t, joined, f.Team, worker), worker,
		report.Facts{Summary: "Joined its input", Commit: apitest.TaskWorkflowHead, PullRequest: &report.ResultPullRequest{Repository: repo, Number: apitest.SettlementPull}})
	gate := apidelivery.NewGateReader((*api.ServerDepsForTest(f.Served)), nil)
	carries := func(head string, want bool) {
		t.Helper()
		testserver.WriteTaskCarryHead(t, f, repo, head, "")
		// The evidence names the receipt as deciding. Only the recheck under the issue lock can
		// refuse it once a failed input leaves the report standing no longer.
		err := apidelivery.GateReaderRecordTaskCarryForTest(gate, t.Context(), f.Issue.Key, repo, apitest.SettlementPull, h.Origin.SHA("main"), head,
			testserver.JoinedCarryEvidence(t, gate, f.Issue.Key, receipt.ID), true)
		if err != nil && (want || !errors.Is(err, core.ErrReportStaleForTest)) {
			t.Fatal(err)
		}
		var got bool
		if err := f.Database.Pool.QueryRow(t.Context(), `select exists(select 1 from workflow_task_carried_heads
			where issue_key = $1 and receipt_id = $2 and head_sha = $3)`, f.Issue.Key, receipt.ID, head).Scan(&got); err != nil || got != want {
			t.Fatalf("carry of %s at %s = %t, want %t: %v", receipt.ID, head, got, want, err)
		}
	}
	carries(firstHead, true)
	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-reviewer")
	f.ReportReview(t, review, f.Confirm(t, review, f.Team, reviewer), reviewer, "fail")
	if got := apitest.TaskAttemptIn(t, f.Workflow(t), joined); !got.Current || got.PassStands {
		t.Fatalf("expected a selected but stale report after replacing its failed input: %+v", got)
	}
	carries(secondHead, false)
}

func TestTaskCarryKeepsAStoppedPassWhenItsInputsStillStand(t *testing.T) {
	t.Parallel()
	workTask := map[string]any{"id": "work", "role": "implementer", "merges": false}
	join := apitest.JoinedTask()
	join["needs"] = []string{"work"}
	review := apitest.ReviewOfJoin("review")
	review["attests"] = []string{"work", "join"}
	f := testserver.NewTaskSettlementFixture(t, workTask, join, review)
	h := mergewindowtest.NewHarness(t, f.Database)
	const repo = mergewindowtest.Repo
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
	reported := h.Origin.SHA("p11")
	testserver.WriteTaskCarryHead(t, f, repo, reported, "")
	finish := func(task, session string, pull int, verdict, body string) report.Receipt {
		t.Helper()
		attempt := f.Take(t, task, f.Team)
		worker := f.Worker(t, session)
		binding := uuid.NewString()
		apitest.WantStatus(t, "bind exact repository and report head", f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
			"team_run": f.Team, "session": session, "agent_key": session, "binding_id": binding,
			"repository": repo, "pull_request": pull, "revision": reported, "readiness_revision": f.LaunchRevision(t, attempt),
		}), http.StatusOK)
		return f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Completed " + task, Verdict: verdict, Commit: reported, Body: body})
	}
	input := finish("work", "session-implementer", 0, "", "{}")
	receipt := finish("join", "session-joiner", apitest.SettlementPull, "pass", "")
	finish("review", "session-reviewer", apitest.SettlementPull, "pass", "{}")
	// The work's report is a joined input of the delivery, so the decision reads GitHub's compare,
	// commits and trees for it (JoinedComponentPreserved and the protected merge candidate). The
	// harness's GitHub fake answers a compare with commits alone and no merge base, so those reads
	// go to Git in a clone of the origin, as in the other joined-delivery tests.
	work := h.Origin.Clone(t)
	transport := &apitest.JoinedContentGitTransport{Dir: work, Env: h.Origin.Environment(), Compared: make(map[[2]string]int)}
	deps := (*api.ServerDepsForTest(f.Served))
	deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	owner, name, _ := strings.Cut(repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, name)
	if err != nil {
		t.Fatal(err)
	}
	transport.ContentsToken = token
	gate := apidelivery.NewGateReader(deps, h.Evaluator.Worker)
	active, err := gate.ResultsAt(t.Context(), f.Issue.Key, reported, repo, h.Origin.SHA("main"), apitest.SettlementPull)
	if err != nil || !active.Read || !active.AcceptanceRequired || !active.AcceptancePassed || len(active.Failing) != 0 {
		t.Fatalf("the gate refused the active producer at its reported revision: %+v %v", active, err)
	}

	testserver.CloseReportedTask(t, f, "join", receipt.Run)
	stopped := f.Workflow(t)
	if got := apitest.TaskAttemptIn(t, stopped, receipt.Run); got.Current || !got.PassStands ||
		got.Report == nil || got.Report.ID != receipt.ID || got.Report.Commit != reported ||
		!slices.Equal(got.Inputs, []workflowstore.AttemptInput{{Attempt: input.Run}}) ||
		!apitest.TaskAttemptIn(t, stopped, input.Run).PassStands {
		t.Fatalf("expected the stopped producer's exact report and input to still stand: %+v", got)
	}

	base := h.Origin.Commit(t, work, h.Origin.SHA("main"), "advance main", map[string]string{"base.txt": "base work\n"})
	h.Origin.Git(t, work, "checkout", "--quiet", "--detach", reported)
	h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", base)
	carried := h.Origin.Git(t, work, "rev-parse", "HEAD")
	h.Origin.Push(t, work, carried)
	h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, base, repo)
	testserver.WriteTaskCarryHead(t, f, repo, carried, "")
	decision, err := gate.ResultsAt(t.Context(), f.Issue.Key, carried, repo, base, apitest.SettlementPull)
	if err != nil || !decision.Read || !decision.AcceptanceRequired || !decision.AcceptancePassed || len(decision.Failing) != 0 {
		t.Fatalf("the gate refused the stopped producer's exact forward merge at %s: %+v %v", carried, decision, err)
	}
	var carry bool
	if err := f.Database.Pool.QueryRow(t.Context(), `select exists(select 1 from workflow_task_carried_heads
		where issue_key = $1 and receipt_id = $2 and repository = $3 and pull_request = $4
		  and base_ref = 'main' and base_sha = $5 and head_sha = $6)`, f.Issue.Key, receipt.ID, repo, apitest.SettlementPull, base, carried).Scan(&carry); err != nil || !carry {
		t.Fatalf("the gate did not record the stopped producer's carry for %s at %s: %v", receipt.ID, carried, err)
	}

	unproven := h.Origin.Commit(t, work, carried, "ordinary edit", map[string]string{"own.txt": "unreviewed\n"})
	h.Origin.Push(t, work, unproven)
	testserver.WriteTaskCarryHead(t, f, repo, unproven, "")
	decision, err = gate.ResultsAt(t.Context(), f.Issue.Key, unproven, repo, base, apitest.SettlementPull)
	if err != nil || !decision.Read || decision.AcceptancePassed || !slices.Equal(decision.Failing, []string{"task_delivery_head"}) {
		t.Fatalf("the gate did not refuse the stopped producer's unproven revision at %s: %+v %v", unproven, decision, err)
	}
	if err := f.Database.Pool.QueryRow(t.Context(), `select exists(select 1 from workflow_task_carried_heads
		where issue_key = $1 and receipt_id = $2 and head_sha = $3)`, f.Issue.Key, receipt.ID, unproven).Scan(&carry); err != nil || carry {
		t.Fatalf("carry for the unproven revision %s = %t, want false: %v", unproven, carry, err)
	}
}

func TestLateFailedTaskReportRecordsOnlyTheDeliveredDefect(t *testing.T) {
	checkLateTaskDefect(t, false)
}

func TestLateFailedTaskReportAfterCloseKeepsOnlyTheReceipt(t *testing.T) {
	t.Parallel()
	checkLateTaskDefect(t, true)
}

func checkLateTaskDefect(t *testing.T, closeFirst bool) {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"))
	h := mergewindowtest.NewHarness(t, f.Database)
	const repo = mergewindowtest.Repo
	head := h.Origin.SHA("p11")
	f.ServeTaskPullIdentity(repo, apitest.SettlementPull)
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
	testserver.WriteTaskCarryHead(t, f, repo, head, "")
	joined := f.Take(t, "join", f.Team)
	worker := f.Worker(t, "session-joiner")
	original := f.ReportFor(t, joined, f.Confirm(t, joined, f.Team, worker), worker,
		report.Facts{Summary: "Joined work", Commit: head, PullRequest: &report.ResultPullRequest{Repository: repo, Number: apitest.SettlementPull}})
	readReceipt := func(receipt report.Receipt, caller testserver.TourCaller) report.Receipt {
		return apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "read the exact receipt by ID",
			f.Call(t, http.MethodGet, "/runs/"+receipt.Run+"/reports/"+receipt.ID, caller, nil), http.StatusOK))
	}
	beforeStop := readReceipt(original, worker)
	if beforeStop.ID != original.ID || beforeStop.Status != "accepted" {
		t.Fatalf("the original accepted result did not stand before stopping the review: %+v", beforeStop)
	}
	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-reviewer")
	binding := f.Confirm(t, review, f.Team, reviewer)
	if closeFirst {
		testserver.CloseReportedTask(t, f, "review", review)
	}
	unmerged := f.Workflow(t)
	if !slices.ContainsFunc(unmerged.PullRequests, func(p workflowstore.TaskPull) bool {
		return p.Repository == repo && p.Number == apitest.SettlementPull && p.Head == head &&
			p.State == "open" && p.Merge == "" && !p.Protected
	}) {
		t.Fatalf("workflow did not read the exact open pull before delivery: %+v", unmerged.PullRequests)
	}
	if got := apitest.TaskAttemptIn(t, unmerged, joined); got.Delivered {
		t.Fatalf("the open pull already delivered the joined attempt %s: %+v", joined, got)
	}
	work := h.Origin.Clone(t)
	h.Origin.Git(t, work, "checkout", "--quiet", "--detach", h.Origin.SHA("main"))
	h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", head)
	merge := h.Origin.Git(t, work, "rev-parse", "HEAD")
	h.Origin.Push(t, work, merge)
	testserver.WriteTaskCarryHead(t, f, repo, head, merge)
	merged := f.Workflow(t)
	if !slices.ContainsFunc(merged.PullRequests, func(p workflowstore.TaskPull) bool {
		return p.Repository == repo && p.Number == apitest.SettlementPull && p.Head == head && p.Merge == merge && p.State == "merged" && p.Protected
	}) {
		t.Fatalf("workflow did not read the exact protected merge %s of %s: %+v", merge, head, merged.PullRequests)
	}
	if got := apitest.TaskAttemptIn(t, merged, joined); !got.Delivered {
		t.Fatalf("workflow did not attribute the protected merge %s to the joined attempt %s: %+v", merge, joined, got)
	}
	facts := report.Facts{Summary: "Found a defect in delivered work", Commit: head, Verdict: "fail", Body: "{}"}
	submit := func() report.Receipt {
		return apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record or replay the review's original failure",
			f.Submit(t, review, binding, reviewer, facts), http.StatusOK))
	}
	late := submit()
	wantState := "accepted"
	var wantDefects []report.TaskDefect
	if closeFirst {
		wantState = "historical"
	} else {
		wantDefects = []report.TaskDefect{{Attempt: joined, Receipt: late.ID}}
		testserver.CloseReportedTask(t, f, "review", review)
	}
	apitest.WantStatus(t, "retire the review's exact launch", f.Call(t, http.MethodDelete,
		"/runs/"+review+"/launches/1?cancel=true", f.Daemon, nil), http.StatusOK)
	replay := submit()
	view := f.Workflow(t)
	if late.ID == "" || late.Status != wantState || replay.ID != late.ID || replay.Status != wantState ||
		!replay.Facts.SameAs(facts) || !slices.Equal(view.Defects, wantDefects) ||
		len(view.FailureRounds) != 0 || len(view.Attempts) != 2 || apitest.TaskSlotIn(t, view, "join").Attempt != joined {
		t.Fatalf("closing or replaying changed the authority of the late report: receipt=%+v replay=%+v workflow=%+v", late, replay, view)
	}
	if stored := readReceipt(original, worker); !reflect.DeepEqual(stored, beforeStop) {
		t.Fatalf("retiring the review changed the original accepted result from %+v to %+v", beforeStop, stored)
	}
	if stored := readReceipt(late, reviewer); !reflect.DeepEqual(stored, late) {
		t.Fatalf("the named review receipt changed after retirement and replay: before %+v, after %+v", late, stored)
	}
	observed := apitest.TaskAttemptIn(t, view, review)
	if launch := observed.LatestLaunch(); launch == nil || launch.Number != 1 || !launch.Retired {
		t.Fatalf("the review's original launch did not retire: %+v", launch)
	}
	if closeFirst && (observed.Report != nil || observed.PassStands || observed.Current) {
		t.Fatalf("the historical receipt changed current progress on the stopped review: %+v", observed)
	}
}
