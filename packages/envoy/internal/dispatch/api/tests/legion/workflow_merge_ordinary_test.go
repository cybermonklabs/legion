//go:build testhooks

package legion_test

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const ordinaryRepo = apitest.SettlementRepo

type ordinaryWorkflow struct {
	testserver.TaskSettlementFixture
	origin *mergewindowtest.Origin
	work   string
	base   string
}

func newOrdinaryWorkflow(t *testing.T, f testserver.TaskSettlementFixture) ordinaryWorkflow {
	t.Helper()
	origin := mergewindowtest.NewOrigin(t)
	base := origin.SHA("main")
	apitest.SeedExec(t, f.Database, "observe the protected base", `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`, ordinaryRepo, base)
	f.Github.Answer(http.MethodGet, "/repos/"+ordinaryRepo+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]string{"type": "commit", "sha": base}})
	})
	r := ordinaryWorkflow{TaskSettlementFixture: f, origin: origin, work: origin.Clone(t), base: base}
	r.git(t, "push", "--quiet", "origin", base+":refs/heads/main")
	return r
}

func (r ordinaryWorkflow) main(t *testing.T) string {
	t.Helper()
	return r.origin.Git(t, r.origin.Repository(), "rev-parse", "refs/heads/main")
}

func newOrdinaryFixture(t *testing.T) testserver.TaskSettlementFixture {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	settler := apidelivery.NewCheckStatesSettlerForTest(*api.ServerDepsForTest(rig.Served), nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	return testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString(), Settler: settler}
}

func (r ordinaryWorkflow) selectPlan(t *testing.T, plan string, tasks ...map[string]any) {
	t.Helper()
	doc := testserver.CreateIssueDocument(t, r.Handler, r.Issue.Key, "plan.md", plan)
	apitest.WantStatus(t, "select the explicit plan", r.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), r.Daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1, "merge_mode": "explicit", "tasks": tasks,
	}), http.StatusOK)
}

func (r ordinaryWorkflow) git(t *testing.T, args ...string) string {
	t.Helper()
	return r.origin.Git(t, r.work, args...)
}

func (r ordinaryWorkflow) commit(t *testing.T, id string) string {
	t.Helper()
	return r.origin.Commit(t, r.work, r.base, "Implement "+id, map[string]string{id + ".txt": id + "\n"})
}

func (r ordinaryWorkflow) observe(t *testing.T, id string, number int, head, merge string) report.ResultPullRequest {
	t.Helper()
	r.ServeTaskPullIdentity(ordinaryRepo, number)
	at := testserver.DatabaseNow(t, r.Database.Pool)
	pull := apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: ordinaryRepo, Number: number, HeadSHA: head, HeadRef: "legion/" + r.Issue.Key + "." + id, BaseRef: "main",
		IssueKey: &r.Issue.Key, AttributionSource: "branch", AttributionComplete: true, State: "open",
		VerifiedHeadRepository: ordinaryRepo, EventAt: &at, CheckedAt: &at,
	})
	if merge != "" {
		pull.State, pull.MergeCommitSHA, pull.MergedAt = "merged", merge, &at
	}
	recordResultPullObservation(t, r.TaskSettlementFixture, pull)
	return report.ResultPullRequest{Repository: ordinaryRepo, Number: number, RepositoryID: pull.PullRepositoryID, PullID: pull.PullRequestID, MergeCommit: merge}
}

type ordinaryStart struct {
	attempt string
	binding string
	worker  testserver.TourCaller
	place   *report.Placement
}

func (r ordinaryWorkflow) start(t *testing.T, id string) ordinaryStart {
	t.Helper()
	attempt := takeAuthoredCheckFixtureTask(t, r.TaskSettlementFixture, id)
	worker, binding := r.Worker(t, "session-ordinary-"+id), uuid.NewString()
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm "+id,
		r.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, r.Daemon, report.Binding{
			TeamRun: r.Team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding,
			ReadinessRevision: r.LaunchRevision(t, attempt),
		}), http.StatusOK))
	return ordinaryStart{attempt, binding, worker, confirmed.Placement}
}

func (r ordinaryWorkflow) report(t *testing.T, start ordinaryStart, head string, pull *report.ResultPullRequest) report.Receipt {
	t.Helper()
	return r.ReportFor(t, start.attempt, start.binding, start.worker, report.Facts{Summary: "Work reported", Commit: head, Body: "{}", PullRequest: pull})
}

func (r ordinaryWorkflow) land(t *testing.T, id string, original report.ResultPullRequest, head string, start ordinaryStart) string {
	t.Helper()
	before := r.main(t)
	r.git(t, "checkout", "--quiet", "--detach", before)
	r.git(t, "merge", "--quiet", "--no-ff", "-m", "Deliver "+id, head)
	landed := r.git(t, "rev-parse", "HEAD")
	r.git(t, "push", "--quiet", "origin", landed+":refs/heads/main")
	pulled := r.observe(t, id, original.Number, head, landed)
	r.ReportFor(t, start.attempt, start.binding, start.worker, report.Facts{Summary: "Delivered " + id, Commit: head, PullRequest: &pulled})
	return landed
}

func (r ordinaryWorkflow) requireWaiting(t *testing.T, id, failure string) {
	t.Helper()
	slot := apitest.TaskSlotIn(t, r.Workflow(t), id)
	response := r.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", r.Daemon, report.TaskTake{
		TeamRun: r.Team, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs,
	})
	if slot.Ready || slot.Attempt != "" || response.Code != http.StatusConflict {
		t.Fatalf("%s: ready=%t attempt=%q take=%d", failure, slot.Ready, slot.Attempt, response.Code)
	}
}

func (r ordinaryWorkflow) requireInputStart(t *testing.T, id, producer, attempt, revision, evidence string) {
	t.Helper()
	view := r.Workflow(t)
	slot := apitest.TaskSlotIn(t, view, id)
	want := report.TaskDependencyResult{Issue: r.Issue.Key, TaskKey: apitest.TaskSlotIn(t, view, producer).Key,
		Attempt: attempt, Repository: ordinaryRepo, Revision: revision, Evidence: evidence}
	if !slot.Ready || !slices.Equal(slot.DependencyInputs, []report.TaskDependencyResult{want}) {
		t.Fatalf("%s did not start on the named %s result without further delivery: ready=%t, inputs=%+v, want %+v", id, producer, slot.Ready, slot.DependencyInputs, want)
	}
	start := r.start(t, id)
	if p := start.place; p == nil || p.Revision != revision || p.CheckoutRevision != revision || p.PullRequest != 0 {
		t.Fatalf("%s started at %+v, want the %s checkout %s without a pull request", id, p, producer, revision)
	}
}

//nolint:paralleltest // The document fixture enables staged attribute authoring.
func TestATesterOfReportedWorkStartsBeforeItsMergeAndTheMergeWaitsForItsPass(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	r := newOrdinaryWorkflow(t, newOrdinaryFixture(t))
	r.selectPlan(t, `:::plan_task{#a workspace="worktree"}
Implement A.
:::

:::plan_task{#t}
Test A independently.
:::

:::plan_task{#deliver-a merge_of="a"}
Deliver A.
:::

:::plan_task{#n workspace="worktree"}
Use the protected delivery of A.
:::
`, map[string]any{"id": "a", "role": "implementer"},
		map[string]any{"id": "t", "role": "tester", "needs": []string{"a"}, "attests": []string{"a"}},
		map[string]any{"id": "deliver-a", "role": "merger", "merge_of": "a"},
		map[string]any{"id": "n", "role": "implementer", "needs": []string{"deliver-a"}})
	head := r.commit(t, "a")
	pull := r.observe(t, "a", apitest.SettlementPull, head, "")
	a := r.start(t, "a")
	ready := r.report(t, a, head, &pull)
	proof := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", Version: 1, State: "no", Reason: "no_result"})
	r.PublishAt(t, head, nil, proof)
	view := r.Workflow(t)
	slot := apitest.TaskSlotIn(t, view, "t")
	if !slot.Ready || !slices.ContainsFunc(slot.DependencyInputs, func(in report.TaskDependencyResult) bool {
		return in.Attempt == a.attempt && in.Revision == head && in.Evidence == ready.ID
	}) {
		t.Fatalf("T did not become ready on A's reported revision: %+v", slot)
	}
	tester := r.start(t, "t")
	if tester.place == nil || tester.place.Revision != head || apitest.TaskAttemptIn(t, r.Workflow(t), a.attempt).Delivered {
		t.Fatalf("T did not start at A's reported revision before delivery: %+v", tester.place)
	}
	r.requireWaiting(t, "deliver-a", "A's merge started before T's attestation counted")
	r.requireWaiting(t, "n", "N started on ready but undelivered work")
	checked := r.ReportFor(t, tester.attempt, tester.binding, tester.worker, report.Facts{Summary: "Tested A", Commit: head, Verdict: "pass", Body: "{}"})
	r.RequireStoredDecision(t, checked.ID, "waiting")
	r.requireWaiting(t, "deliver-a", "A's merge started before T's attestation counted")
	*apidelivery.CheckStateAtStateForTest(&proof), *apidelivery.CheckStateAtReasonForTest(&proof) = "yes", ""
	r.PublishAt(t, head, nil, proof)
	r.RequireStoredDecision(t, checked.ID, "pass")
	merger := r.start(t, "deliver-a")
	r.requireWaiting(t, "n", "N started on ready but undelivered work")
	landed := r.land(t, "a", pull, head, merger)
	var evidence string
	if err := r.Database.Pool.QueryRow(t.Context(), `select id::text from events where issue_key = $1 and type = $2
		and payload @> jsonb_build_object('number', $3::int, 'merge', $4::text, 'protected', true)`, r.Issue.Key, delivery.FinalizedEventType, pull.Number, landed).Scan(&evidence); err != nil {
		t.Fatalf("read A's protected finalization: %v", err)
	}
	r.requireInputStart(t, "n", "deliver-a", a.attempt, landed, evidence)
}

//nolint:paralleltest // The document fixture enables staged attribute authoring.
func TestOnlyANamedMergeTaskSelectsASeparateDelivery(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	for _, name := range []string{"with_named_merge", "without_named_merge"} {
		t.Run(name, func(t *testing.T) {
			named := name == "with_named_merge"
			r := newOrdinaryWorkflow(t, newOrdinaryFixture(t))
			plan := `:::plan_task{#b workspace="worktree"}
Implement B.
:::

:::plan_task{#check-b}
Check B independently.
:::
`
			tasks := []map[string]any{{"id": "b", "role": "implementer"},
				{"id": "check-b", "role": "reviewer", "needs": []string{"b"}, "attests": []string{"b"}}}
			if named {
				plan += "\n:::plan_task{#m merge_of=\"b\"}\nDeliver B.\n:::\n"
				tasks = append(tasks, map[string]any{"id": "m", "role": "merger", "merge_of": "b"})
			}
			r.selectPlan(t, plan, tasks...)
			head := r.commit(t, "b")
			b := r.start(t, "b")
			var pull *report.ResultPullRequest
			if named {
				opened := r.observe(t, "b", apitest.SettlementPull, head, "")
				pull = &opened
			}
			r.report(t, b, head, pull)
			check := r.start(t, "check-b")
			if check.place == nil || check.place.Revision != head {
				t.Fatalf("B's checker started at %+v, want the reported revision %s", check.place, head)
			}
			r.ReportFor(t, check.attempt, check.binding, check.worker, report.Facts{Summary: "Checked B", Verdict: "pass", Commit: head, Body: "{}"})
			view := r.Workflow(t)
			mergers := slices.DeleteFunc(slices.Clone(view.Tasks), func(s workflowstore.TaskSlot) bool { return s.Role != "merger" || !s.Ready && s.Attempt == "" })
			if !named {
				if len(mergers) != 0 {
					t.Fatalf("an unnamed delivery launched a merger: %+v", mergers)
				}
				close := testserver.CloseRig{RouteTour: r.RouteTour, Project: core.LegionProjectOfForTest(r.Issue.Key), Issue: r.Issue.Key, Daemon: r.Daemon}
				state := close.CloseState(t, r.Daemon)
				if slices.ContainsFunc(state.Blockers, func(b issuekit.IssueCloseBlocker) bool {
					return b.Rule == "CLOSE_DELIVERY_MISSING" && slices.Contains(b.Keys, "b")
				}) {
					t.Fatalf("a checking consumer selected a separate delivery for B: %+v", state.Blockers)
				}
				if len(view.PullRequests) != 0 || r.main(t) != r.base {
					t.Fatal("B delivered separately with only a checking consumer and no merge task")
				}
				return
			}
			if len(mergers) != 1 || mergers[0].ID != "m" {
				t.Fatalf("the plan named M to deliver B, got mergers %+v", mergers)
			}
			landed := r.land(t, "b", *pull, head, r.start(t, "m"))
			if !apitest.TaskAttemptIn(t, r.Workflow(t), b.attempt).Delivered || r.main(t) != landed || landed == r.base {
				t.Fatalf("M did not deliver the original B result %s to main", head)
			}
		})
	}
}

//nolint:paralleltest // The document fixture enables staged attribute authoring.
func TestEachConsumerOfUnchangedWorkStartsOnItsNamedResult(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	r := newOrdinaryWorkflow(t, newOrdinaryFixture(t))
	r.selectPlan(t, `:::plan_task{#work workspace="worktree"}
Inspect the current revision.
:::

:::plan_task{#deliver merge_of="work" workspace="worktree"}
Deliver any change.
:::

:::plan_task{#from-work workspace="worktree"}
Use the inspection report.
:::

:::plan_task{#from-deliver workspace="worktree"}
Use the delivery result.
:::
`, map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "deliver", "role": "merger", "merge_of": "work"},
		map[string]any{"id": "from-work", "role": "implementer", "needs": []string{"work"}},
		map[string]any{"id": "from-deliver", "role": "implementer", "needs": []string{"deliver"}})
	work := r.start(t, "work")
	receipt := r.report(t, work, "", nil)
	r.requireWaiting(t, "from-deliver", "the delivery consumer started before the unchanged merge reported")
	r.requireInputStart(t, "from-work", "work", work.attempt, r.base, receipt.ID)
	merger := r.start(t, "deliver")
	r.ReportFor(t, merger.attempt, merger.binding, merger.worker, report.Facts{Summary: "There is no change to deliver"})
	r.requireInputStart(t, "from-deliver", "deliver", work.attempt, r.base, "")
	if view := r.Workflow(t); len(view.PullRequests) != 0 || r.main(t) != r.base {
		t.Fatalf("unchanged work needed a protected write: pulls=%+v, main=%s, want %s", view.PullRequests, r.main(t), r.base)
	}
}
