//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type productionCensusTask struct {
	id, role, merges, attests, check string
	needs                            []string
}

type productionCensusPlan struct {
	testserver.TaskSettlementFixture
	architect testserver.TourCaller
	custody   string
	id        string
}

type productionCensusWriter struct {
	name           string
	caller         func(productionCensusPlan, map[string]any) testserver.TourCaller
	rolelessStatus int
	rolelessCode   string
}

var productionCensusWriters = []productionCensusWriter{
	{"architect", func(p productionCensusPlan, _ map[string]any) testserver.TourCaller {
		return p.architect
	}, http.StatusForbidden, "STEP_WRITER"},
	{"daemon_relay", func(p productionCensusPlan, body map[string]any) testserver.TourCaller {
		body["plan_attempt"], body["architect_session"] = p.custody, p.architect.Token
		return p.Daemon
	}, http.StatusBadRequest, "PLAN_INPUT"},
}

func newProductionCensusPlan(t *testing.T) productionCensusPlan {
	t.Helper()
	f, architect, custody := authoredCheckFixture(t)
	return productionCensusPlan{f, architect, custody, uuid.NewString()}
}

func (p productionCensusPlan) write(t *testing.T, writer productionCensusWriter, heading string, tasks []productionCensusTask) (apitest.UploadedArtifact, *httptest.ResponseRecorder) {
	t.Helper()
	var md strings.Builder
	fmt.Fprintf(&md, "# %s\n\n", heading)
	var definitions []map[string]any
	artifact := "dispatch://" + p.Issue.Key + "/artifact/"
	native := slices.ContainsFunc(tasks, func(task productionCensusTask) bool { return task.role != "" })
	for _, task := range tasks {
		definition := map[string]any{"id": task.id}
		fmt.Fprintf(&md, ":::plan_task{#%s", task.id)
		if task.role != "" {
			fmt.Fprintf(&md, " role=%q", task.role)
			definition["role"] = task.role
		}
		if task.merges != "" {
			fmt.Fprintf(&md, " merge_of=%q", task.merges)
			if native {
				definition["merge_of"] = task.merges
			}
		}
		if task.attests != "" {
			fmt.Fprintf(&md, " attests=%q", artifact+"plan-md#b-"+task.attests)
			definition["attests"] = []string{task.attests}
		}
		if task.check != "" {
			fmt.Fprintf(&md, " check=%q", artifact+"verification-md#b-"+task.check)
		}
		if len(task.needs) != 0 {
			var refs []string
			for _, need := range task.needs {
				refs = append(refs, artifact+"plan-md#b-"+need)
			}
			fmt.Fprintf(&md, " needs=%q", strings.Join(refs, " "))
			definition["needs"] = task.needs
		}
		fmt.Fprintf(&md, "}\nRun %s.\n:::\n\n", task.id)
		definitions = append(definitions, definition)
	}
	doc := uploadAuthoredCheckPlan(t, p.TaskSettlementFixture, p.architect, md.String())
	testserver.AwaitSettled(t, p.Database, doc.Artifact.ID)
	body := map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc.Artifact.ID, "version": doc.Version.Number,
		"tasks": definitions,
	}
	if native && slices.ContainsFunc(tasks, func(task productionCensusTask) bool { return task.merges != "" }) {
		body["merge_mode"] = "explicit"
	}
	return doc, p.Call(t, http.MethodPut, "/plans/"+p.id, writer.caller(p, body), body)
}

func (p productionCensusPlan) read(t *testing.T) report.IssueWorkflowSnapshot {
	t.Helper()
	return apitest.DecodeBody[report.IssueWorkflowSnapshot](t, apitest.WantStatus(t, "read the selected workflow", p.Call(t, http.MethodGet, "/workflow", p.Daemon, nil), http.StatusOK))
}

func productionCensusPair() []productionCensusTask {
	return []productionCensusTask{
		{id: "work-a", role: "implementer"},
		{id: "review-a", role: "reviewer", attests: "work-a"},
		{id: "merge-a", role: "merger", merges: "work-a", needs: []string{"review-a"}},
		{id: "work-b", role: "implementer"},
		{id: "review-b", role: "reviewer", attests: "work-b"},
		{id: "merge-b", role: "merger", merges: "work-b", needs: []string{"review-b"}},
	}
}

func TestProductionCheckWritersSelectTheSamePlan(t *testing.T) {
	p := newProductionCensusPlan(t)
	tasks := append(productionCensusPair()[:3],
		productionCensusTask{id: "verify", check: "protected", needs: []string{"merge-a"}})
	var baseline *report.PlanRecord
	for _, writer := range productionCensusWriters {
		t.Run(writer.name, func(t *testing.T) {
			doc, reply := p.write(t, writer, "Plan selected by "+writer.name, tasks)
			apitest.WantStatus(t, "select the named delivery and check", reply, http.StatusOK)
			selected := p.read(t).Plan
			if selected == nil || selected.MergeMode != "explicit" || selected.Version == nil ||
				*selected.Version != doc.Version.Number || len(selected.Tasks) != 4 {
				t.Fatalf("writer lost the explicit merge plan: %+v", selected)
			}
			merge, check := selected.Tasks[2], selected.Tasks[3]
			if merge.ID != "merge-a" || merge.MergeOf != "work-a" || check.ID != "verify" || check.Check == nil ||
				check.Check.Block != "protected" || check.Check.Merger != merge.ID {
				t.Fatalf("selected plan lost the named merge_of edge or check assignment: merger %+v, check %+v", merge, check)
			}
			if baseline == nil {
				baseline = selected
				return
			}
			if *selected.Version <= *baseline.Version {
				t.Fatalf("writer did not select a new document version: %+v after %+v", selected, baseline)
			}
			comparable := *selected
			comparable.Version = baseline.Version
			if !reflect.DeepEqual(&comparable, baseline) {
				t.Fatalf("writers selected different plans for the same task document: first %+v, then %+v", baseline, selected)
			}
		})
	}
}

func TestProductionCheckWritersRequireOneDirectMerge(t *testing.T) {
	for _, writer := range productionCensusWriters {
		t.Run(writer.name, func(t *testing.T) {
			p := newProductionCensusPlan(t)
			tasks := append(productionCensusPair(),
				productionCensusTask{id: "join", role: "reviewer", needs: []string{"merge-a", "merge-b"}},
				productionCensusTask{id: "verify", check: "protected", needs: []string{"merge-a", "review-a"}})
			doc, selected := p.write(t, writer, "Initial", tasks)
			apitest.WantStatus(t, "select the ordinary join and check with one merge and one ordinary prerequisite", selected, http.StatusOK)
			before := p.read(t)
			if before.Plan == nil || before.Plan.ID != p.id || before.Plan.Version == nil || *before.Plan.Version != doc.Version.Number {
				t.Fatalf("writer did not select the accepted plan version: %+v", before.Plan)
			}
			joinAt := slices.IndexFunc(before.Plan.Tasks, func(task report.PlanTask) bool { return task.ID == "join" })
			verifyAt := slices.IndexFunc(before.Plan.Tasks, func(task report.PlanTask) bool { return task.ID == "verify" })
			if joinAt < 0 || verifyAt < 0 {
				t.Fatalf("the selected plan omitted the ordinary join or its separate check: %+v", before.Plan.Tasks)
			}
			join, verify := before.Plan.Tasks[joinAt], before.Plan.Tasks[verifyAt]
			if join.Check != nil || join.Needs == nil || !slices.Equal(*join.Needs, []string{"merge-a", "merge-b"}) {
				t.Fatalf("ordinary join lost its two merge dependencies: %+v", join)
			}
			if verify.Check == nil || verify.Check.Merger != "merge-a" || verify.Role != "reviewer" ||
				verify.Needs == nil || !slices.Equal(*verify.Needs, []string{"merge-a", "review-a"}) {
				t.Fatalf("check lost its merge, ordinary prerequisite or default reviewer: %+v", verify)
			}
			for _, trial := range []struct {
				name, reason string
				needs        []string
			}{
				{"zero_direct_merges", "needs a named merger", []string{"join"}},
				{"two_direct_merges_a_first", "needs exactly one named merger", []string{"merge-a", "merge-b"}},
				{"two_direct_merges_b_first", "needs exactly one named merger", []string{"merge-b", "merge-a"}},
			} {
				t.Run(trial.name, func(t *testing.T) {
					candidate := slices.Clone(tasks)
					candidate[len(candidate)-1].needs = trial.needs
					_, refused := p.write(t, writer, "Revised", candidate)
					apitest.RequireRefused(t, refused, http.StatusBadRequest, "PLAN_INPUT")
					if !strings.Contains(refused.Body.String(), "task verify "+trial.reason) {
						t.Fatalf("refusal did not identify the check and its delivery problem: %s", refused.Body)
					}
					after := p.read(t)
					if !reflect.DeepEqual(before.Plan, after.Plan) || !reflect.DeepEqual(before.Tasks, after.Tasks) ||
						!reflect.DeepEqual(before.Attempts, after.Attempts) {
						t.Fatalf("refused write changed the selected plan, slots or launches: before %+v, after %+v", before, after)
					}
					requireProductionCensusHeld(t, p, "verify")
				})
			}
		})
	}
}

func TestProductionCheckWithNoNamedTaskRoleSelectsNoTaskPlan(t *testing.T) {
	for _, writer := range productionCensusWriters {
		t.Run(writer.name, func(t *testing.T) {
			p := newProductionCensusPlan(t)
			before := p.read(t)
			_, response := p.write(t, writer, "Initial", []productionCensusTask{
				{id: "work"}, {id: "merge", merges: "work"}, {id: "verify", check: "protected", needs: []string{"merge"}},
			})
			apitest.RequireRefused(t, response, writer.rolelessStatus, writer.rolelessCode)
			after := p.read(t)
			if !reflect.DeepEqual(before.Plan, after.Plan) || !reflect.DeepEqual(before.Tasks, after.Tasks) ||
				!reflect.DeepEqual(before.Attempts, after.Attempts) {
				t.Fatalf("a document with no named task roles selected or started native work: before %+v, after %+v", before, after)
			}
		})
	}
}

func TestProductionCheckAssignmentsFollowTheirOwnNamedMerges(t *testing.T) {
	trials := []struct {
		name                         string
		shared, reverse, resultFirst bool
	}{
		{name: "distinct_a_first"},
		{name: "distinct_b_first", reverse: true},
		{name: "shared_a_first", shared: true},
		{name: "shared_b_first", shared: true, reverse: true},
		{name: "assigned_result_before_report", resultFirst: true},
	}
	for _, writer := range productionCensusWriters {
		for _, trial := range trials {
			t.Run(writer.name+"/"+trial.name, func(t *testing.T) {
				t.Parallel()
				p := newProductionCensusPlan(t)
				second := "other"
				if trial.shared {
					second = "protected"
				}
				const repo = apitest.SettlementRepo
				const pullA, pullB = apitest.SettlementPull, apitest.SettlementPull + 1
				p.ServeTaskPullIdentity(repo, pullB)
				base := strings.Repeat("b", 40)
				apitest.SeedExec(t, p.Database, "observe the protected default branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`, repo, base)
				tasks := append(productionCensusPair(),
					productionCensusTask{id: "check-a", check: "protected", needs: []string{"merge-a"}},
					productionCensusTask{id: "check-b", check: second, role: "implementer", needs: []string{"merge-b"}})
				doc, selection := p.write(t, writer, "Initial", tasks)
				apitest.WantStatus(t, "select the two named check assignments", selection, http.StatusOK)
				if selected := p.read(t).Plan; selected == nil || selected.Version == nil || *selected.Version != doc.Version.Number {
					t.Fatalf("missing selected version %d: %+v", doc.Version.Number, selected)
				}

				deliveries := []productionCensusDelivery{
					{suffix: "a", block: "protected", role: "reviewer", repo: repo, number: pullA, head: apitest.TaskWorkflowHead, merge: apitest.MergeCommit},
					{suffix: "b", block: second, role: "implementer", repo: repo, number: pullB, head: apitest.LifecycleNextHead, merge: strings.Repeat("c", 40)},
				}
				if trial.reverse {
					slices.Reverse(deliveries)
				}
				for _, d := range deliveries {
					d.observe(t, p, "open")
					requireProductionCensusHeld(t, p, "check-"+d.suffix)
				}
				first := deliveries[0].run(t, p, trial.resultFirst, nil)
				requireProductionCensusHeld(t, p, "check-"+deliveries[1].suffix)
				last := deliveries[1].run(t, p, false, nil)
				firstDecision := report.TaskWaiting
				if trial.resultFirst {
					firstDecision = report.TaskPass
				}
				first.require(t, p, firstDecision)
				last.require(t, p, report.TaskWaiting)

				for i := range tasks {
					if tasks[i].check == "protected" {
						tasks[i].check = "other"
					} else if tasks[i].check == "other" {
						tasks[i].check = "protected"
					}
				}
				amended, selection := p.write(t, writer, "Revised", tasks)
				apitest.WantStatus(t, "select the edit while the original receipt remains", selection, http.StatusOK)
				updated := p.read(t).Plan
				if updated == nil || updated.Version == nil || *updated.Version != amended.Version.Number || *updated.Version <= doc.Version.Number {
					t.Fatalf("the edit did not become the selected plan version: %+v", updated)
				}
				for _, running := range []productionCensusReceipt{first, last} {
					id := "check-" + running.delivery.suffix
					index := slices.IndexFunc(updated.Tasks, func(task report.PlanTask) bool { return task.ID == id })
					replacement := "protected"
					if running.check.Block == "protected" {
						replacement = "other"
					}
					wantRef := "dispatch://" + p.Issue.Key + "/artifact/verification-md#b-" + replacement
					if index < 0 || updated.Tasks[index].Check == nil || updated.Tasks[index].Check.Reference != wantRef ||
						updated.Tasks[index].Check.Block != replacement || updated.Tasks[index].Check.Merger != running.check.Merger {
						t.Fatalf("selected version did not replace %s with %s on %s: %+v", id, wantRef, running.check.Merger, updated.Tasks)
					}
					decision := report.TaskWaiting
					if running.run == first.run {
						decision = firstDecision
					}
					running.require(t, p, decision)
					if trial.name == "distinct_a_first" {
						running.recordAt(t, p, replacement, running.input.Revision)
						running.require(t, p, report.TaskWaiting)
						running.recordAt(t, p, running.check.Block, running.delivery.head)
						running.require(t, p, report.TaskWaiting)
					}
				}

				if !trial.resultFirst {
					first.record(t, p)
				}
				first.require(t, p, report.TaskPass)
				last.require(t, p, report.TaskWaiting)
				last.record(t, p)
				last.require(t, p, report.TaskPass)
				for _, running := range []productionCensusReceipt{first, last} {
					existing := apitest.TaskAttemptIn(t, p.Workflow(t), running.run).CheckSerial
					if settlements := running.settlements(t, p); settlements != 1 {
						t.Fatalf("receipt %s has %d settlement events before replay, want 1", running.receipt.ID, settlements)
					}
					writeProductionCensusPull(t, p, running.mergeEvent)
					replayed := p.ReportFor(t, running.run, running.binding, running.worker, running.facts)
					settleAuthoredCheckFixture(t, p.TaskSettlementFixture)
					running.require(t, p, report.TaskPass)
					if replayed.ID != running.receipt.ID || existing == 0 || apitest.TaskAttemptIn(t, p.Workflow(t), running.run).CheckSerial != existing ||
						running.settlements(t, p) != 1 {
						t.Fatalf("merge or report replay resettled receipt %s: %+v", running.receipt.ID, replayed)
					}
				}
			})
		}
	}
}

func TestProductionCheckAddedAfterDeliveryUsesTheProtectedRevision(t *testing.T) {
	for _, writer := range productionCensusWriters {
		t.Run(writer.name, func(t *testing.T) {
			p := newProductionCensusPlan(t)
			d := productionCensusDelivery{suffix: "a", block: "protected", role: "reviewer", repo: apitest.SettlementRepo,
				number: apitest.SettlementPull, head: apitest.TaskWorkflowHead, merge: apitest.MergeCommit}
			d.observe(t, p, "open")
			apitest.SeedExec(t, p.Database, "observe the protected default branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`, d.repo, strings.Repeat("b", 40))
			initialTasks := productionCensusPair()[:3]
			initial, selected := p.write(t, writer, "Initial", initialTasks)
			apitest.WantStatus(t, "select the original review and merge with no checker", selected, http.StatusOK)
			amend := func() {
				t.Helper()
				before := p.read(t)
				if before.Plan == nil || before.Plan.Version == nil || *before.Plan.Version != initial.Version.Number ||
					len(before.Plan.Tasks) != 3 {
					t.Fatalf("the merge changed the selected plan before the architect added a check: %+v", before.Plan)
				}
				var attempted []string
				for _, attempt := range before.Attempts {
					attempted = append(attempted, attempt.Task)
					if attempt.Task == "work-a" && !attempt.Delivered {
						t.Fatalf("the source had no protected delivery before the amendment: %+v", attempt)
					}
				}
				slices.Sort(attempted)
				if !slices.Equal(attempted, []string{"@plan", "merge-a", "review-a", "work-a"}) {
					t.Fatalf("the merge changed the set of attempts before the architect added a check: %v", attempted)
				}
				tasks := append(initialTasks, productionCensusTask{id: "check-a", check: d.block, needs: []string{"merge-a"}})
				doc, selected := p.write(t, writer, "Add a production check", tasks)
				apitest.WantStatus(t, "select the architect's post-delivery amendment", selected, http.StatusOK)
				after := p.read(t).Plan
				if after == nil || after.Version == nil || *after.Version != doc.Version.Number || len(after.Tasks) != 4 {
					t.Fatalf("the post-delivery check is absent from the selected version: %+v", after)
				}
			}
			running := d.run(t, p, false, amend)
			running.require(t, p, report.TaskWaiting)
			p.recordAt(t, p.architect, d.repo, "other", d.merge)
			running.require(t, p, report.TaskWaiting)
			close := testserver.CloseRig{RouteTour: p.RouteTour, Project: core.LegionProjectOfForTest(p.Issue.Key), Issue: p.Issue.Key, Daemon: p.Daemon}
			apitest.RequireRefused(t, close.Close(t, p.Daemon, uuid.NewString(), close.Revision(t)), http.StatusConflict, "CLOSE_CHECK_PENDING")
			if close.Events(t, "issue.closed") != 0 {
				t.Fatal("the architect's other pass closed the issue before the assigned check")
			}
			running.record(t, p)
			running.require(t, p, report.TaskPass)
			requireVerifiedCloseOnce(t, close)
		})
	}
}

func TestProductionCheckArchitectRecordsPassAfterNamedTestedDelivery(t *testing.T) {
	p := newProductionCensusPlan(t)
	d := productionCensusDelivery{"a", "protected", "", apitest.SettlementRepo,
		apitest.SettlementPull, apitest.TaskWorkflowHead, strings.Repeat("3", 40)}
	tasks := productionCensusPair()[:3]
	tasks[1].role = "tester"
	_, selected := p.write(t, productionCensusWriters[0], "Deliver with a pre-merge tester", tasks)
	apitest.WantStatus(t, "select the named delivery and pre-merge tester", selected, http.StatusOK)
	original := p.read(t).Plan
	d.observe(t, p, "open")
	d.land(t, p, nil)
	close := testserver.CloseRig{RouteTour: p.RouteTour, Project: core.LegionProjectOfForTest(p.Issue.Key), Issue: p.Issue.Key, Daemon: p.Daemon}
	testserver.WantCloseRefused(t, close.Close(t, p.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, "protected")
	p.recordAt(t, p.architect, d.repo, "other", d.merge)
	p.recordAt(t, p.architect, d.repo, "protected", d.head)
	testserver.WantCloseRefused(t, close.Close(t, p.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, "protected")
	p.recordAt(t, p.architect, d.repo, "protected", d.merge)
	final := p.read(t)
	if original == nil || !reflect.DeepEqual(final.Plan, original) {
		t.Fatalf("the architect's pass changed the selected plan: before %+v, after %+v", original, final.Plan)
	}
	attempts := make([]string, 0, len(final.Attempts))
	for _, attempt := range final.Attempts {
		attempts = append(attempts, attempt.Task)
	}
	slices.Sort(attempts)
	if !slices.Equal(attempts, []string{"@plan", "merge-a", "review-a", "work-a"}) {
		t.Fatalf("the architect's pass changed the planned attempts: %v", attempts)
	}
	requireVerifiedCloseOnce(t, close)
}

func requireProductionCensusHeld(t *testing.T, p productionCensusPlan, task string) {
	t.Helper()
	slot := apitest.TaskSlotIn(t, p.Workflow(t), task)
	if slot.Ready || slot.LaunchReady || slot.Attempt != "" {
		t.Fatalf("check %s was launchable without its protected delivery: %+v", task, slot)
	}
	apitest.WantStatus(t, "refuse an early take of "+task,
		p.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", p.Daemon, report.TaskTake{
			TeamRun: p.Team, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs,
		}), http.StatusConflict)
}

type productionCensusDelivery struct {
	suffix, block, role, repo string
	number                    int
	head, merge               string
}

func (d productionCensusDelivery) observe(t *testing.T, p productionCensusPlan, state string) delivery.PullRequestHead {
	t.Helper()
	at := testserver.DatabaseNow(t, p.Database.Pool)
	pull := apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: d.repo, Number: d.number, HeadSHA: d.head, HeadRef: "legion/" + p.Issue.Key + "-" + d.suffix,
		BaseRef: "main", IssueKey: &p.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
		VerifiedHeadRepository: d.repo, EventAt: &at, CheckedAt: &at, State: state,
	})
	if state == "merged" {
		pull.MergeCommitSHA, pull.MergedAt = d.merge, &at
	}
	writeProductionCensusPull(t, p, pull)
	return pull
}

func writeProductionCensusPull(t *testing.T, p productionCensusPlan, pull delivery.PullRequestHead) {
	t.Helper()
	if err := delivery.UpsertPullRequestHead(t.Context(), p.Database.Pool, api.ServerDepsForTest(p.Served).Events, pull); err != nil {
		t.Fatalf("observe %s pull %d: %v", pull.State, pull.Number, err)
	}
}

func (d productionCensusDelivery) take(t *testing.T, f testserver.TaskSettlementFixture, name, roleType, revision string, number int) (string, testserver.TourCaller, report.Binding, report.Confirmation) {
	t.Helper()
	attempt := takeAuthoredCheckFixtureTask(t, f, name)
	worker := f.Worker(t, "session-"+name)
	binding := report.Binding{
		TeamRun: f.Team, Session: worker.Token, BindingID: uuid.NewString(), AgentKey: worker.Token, RoleType: roleType,
		Repository: d.repo, Revision: revision, PullRequest: number, ReadinessRevision: f.LaunchRevision(t, attempt),
	}
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm "+name,
		f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, binding), http.StatusOK))
	return attempt, worker, binding, confirmed
}

func (d productionCensusDelivery) land(t *testing.T, p productionCensusPlan, beforeMerge func()) delivery.PullRequestHead {
	t.Helper()
	f := p.TaskSettlementFixture
	repoID, pullID := apitest.TestPullIDs(d.repo, d.number)
	pull := report.ResultPullRequest{Repository: d.repo, Number: d.number, RepositoryID: repoID, PullID: pullID}
	work, implementer, implBinding, _ := d.take(t, f, "work-"+d.suffix, "implementation", d.head, d.number)
	f.ReportFor(t, work, implBinding.BindingID, implementer, report.Facts{Summary: "Publish work", Body: "{}", Commit: d.head, PullRequest: &pull})
	if apitest.TaskSlotIn(t, f.Workflow(t), "merge-"+d.suffix).Ready {
		t.Fatalf("merge %s was ready before the independent review", d.suffix)
	}
	review, reviewer, reviewBinding, _ := d.take(t, f, "review-"+d.suffix, "", d.head, d.number)
	settleAuthoredCheckFixture(t, f)
	f.ReportFor(t, review, reviewBinding.BindingID, reviewer, report.Facts{
		Summary: "Review pass", Verdict: "pass", Commit: d.head, Body: "{}",
	})
	settleAuthoredCheckFixture(t, f)
	row := apitest.TaskAttemptIn(t, f.Workflow(t), review)
	if !row.PassStands || len(row.Independent) != 1 {
		t.Fatalf("the pre-merge attestation of %s did not stand independently: %+v", d.suffix, row)
	}
	merge, merger, mergeBinding, _ := d.take(t, f, "merge-"+d.suffix, "", d.head, d.number)
	if beforeMerge != nil {
		beforeMerge()
	}
	mergeEvent := d.observe(t, p, "merged")
	pull.MergeCommit = d.merge
	f.ReportFor(t, merge, mergeBinding.BindingID, merger, report.Facts{Summary: "Delivered after review", Commit: d.head, PullRequest: &pull})
	return mergeEvent
}

func (d productionCensusDelivery) run(t *testing.T, p productionCensusPlan, resultFirst bool, afterMerge func()) productionCensusReceipt {
	t.Helper()
	f := p.TaskSettlementFixture
	var beforeMerge func()
	if afterMerge == nil {
		beforeMerge = func() { requireProductionCensusHeld(t, p, "check-"+d.suffix) }
	}
	mergeEvent := d.land(t, p, beforeMerge)
	if afterMerge != nil {
		afterMerge()
	}
	roleType := "reviewing"
	if d.role == "implementer" {
		roleType = "implementation"
	}
	check, worker, binding, confirmed := d.take(t, f, "check-"+d.suffix, roleType, d.merge, 0)
	repoID, pullID := apitest.TestPullIDs(d.repo, d.number)
	if place := confirmed.Placement; place == nil || place.Repository != d.repo || place.RepositoryID != repoID || place.Revision != d.merge || place.PullRequest != 0 {
		t.Fatalf("assigned check for merge %s did not use the protected checkout: %+v", d.suffix, place)
	}
	facts := report.Facts{Summary: "Checked the delivered revision", Body: "{}", Verdict: "pass"}
	row := apitest.TaskAttemptIn(t, f.Workflow(t), check)
	bound := report.CheckDelivery(row.Definition.DependencyInputs)
	if row.Definition.Check == nil || row.Definition.Check.Block != d.block || row.Definition.Check.Merger != "merge-"+d.suffix ||
		row.Definition.Check.Reference != "dispatch://"+p.Issue.Key+"/artifact/verification-md#b-"+d.block ||
		row.Definition.Check.ApprovedVersion != 1 || row.Definition.Check.BlockVersion != 1 ||
		bound == nil || bound.Revision != d.merge || bound.Repository != d.repo || bound.RepositoryID != repoID ||
		bound.PullRequest != d.number || bound.PullID != pullID || bound.Evidence == "" {
		t.Fatalf("check %s took a different check or delivery: %+v", d.suffix, row.Definition)
	}
	running := productionCensusReceipt{
		delivery: d, run: check, worker: worker, binding: binding.BindingID, facts: facts,
		check: *row.Definition.Check, input: *bound, planVersion: row.PlanVersion, roleType: roleType, mergeEvent: mergeEvent,
	}
	if resultFirst {
		running.record(t, p)
		if row := apitest.TaskAttemptIn(t, f.Workflow(t), check); row.Report != nil || row.PassStands {
			t.Fatalf("a qualified result settled the check before its agent reported: %+v", row)
		}
	}
	running.receipt = f.ReportFor(t, check, binding.BindingID, worker, facts)
	if resultFirst {
		settleAuthoredCheckFixture(t, f)
	}
	return running
}

type productionCensusReceipt struct {
	delivery    productionCensusDelivery
	run         string
	worker      testserver.TourCaller
	binding     string
	facts       report.Facts
	receipt     report.Receipt
	check       report.PlanCheck
	input       report.TaskDependencyResult
	planVersion int
	roleType    string
	mergeEvent  delivery.PullRequestHead
}

func (r productionCensusReceipt) require(t *testing.T, p productionCensusPlan, decision report.TaskDecision) {
	t.Helper()
	workflow := p.Workflow(t)
	row := apitest.TaskAttemptIn(t, workflow, r.run)
	bound := report.CheckDelivery(row.Definition.DependencyInputs)
	if row.PlanVersion != r.planVersion || row.Definition.Check == nil || *row.Definition.Check != r.check ||
		row.Definition.Role != r.delivery.role || bound == nil || *bound != r.input || row.Report == nil || row.Report.ID != r.receipt.ID ||
		row.Report.Commit != r.delivery.merge || row.Report.PullRequest != nil || !row.Report.ForLaunch(p.Issue.Key, r.run, 1, r.worker.Token) {
		t.Fatalf("the retained receipt %s no longer names its original check and protected delivery: %+v", r.receipt.ID, row)
	}
	if row.Decision != decision || row.PassStands != (decision == report.TaskPass) {
		t.Fatalf("receipt %s for %s on %s is %s, want %s", r.receipt.ID, r.check.Block, r.input.Revision, row.Decision, decision)
	}
	if decision == report.TaskPass && row.TestedCommit != r.input.Revision {
		t.Fatalf("receipt %s settled at tested commit %s, want %s", r.receipt.ID, row.TestedCommit, r.input.Revision)
	}
	launch := row.LatestLaunch()
	if len(row.Launches) != 1 || launch == nil || launch.Session != r.worker.Token || launch.RoleType != r.roleType ||
		launch.Placement == nil || launch.Placement.Revision != r.input.Revision {
		t.Fatalf("receipt %s lost its single assigned launch: %+v", r.receipt.ID, row.Launches)
	}
}

func (r productionCensusReceipt) settlements(t *testing.T, p productionCensusPlan) int {
	t.Helper()
	var count int
	err := p.Database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1
		and type = 'workflow.task.changed' and payload->>'task' = $2 and actor->>'kind' = 'system' and actor->>'id' = $3
		and seq > (select min(seq) from events where issue_key = $1 and type = 'workflow.report.accepted'
			and payload->>'run' = $4 and payload->>'receipt' = $5)`,
		p.Issue.Key, "check-"+r.delivery.suffix, model.CheckStatesActor.ID, r.run, r.receipt.ID).Scan(&count)
	if err != nil {
		t.Fatalf("count settlements of receipt %s: %v", r.receipt.ID, err)
	}
	return count
}

func (r productionCensusReceipt) record(t *testing.T, p productionCensusPlan) {
	t.Helper()
	r.recordAt(t, p, r.check.Block, r.input.Revision)
}

func (r productionCensusReceipt) recordAt(t *testing.T, p productionCensusPlan, block, revision string) {
	t.Helper()
	p.recordAt(t, r.worker, r.delivery.repo, block, revision)
}

func (p productionCensusPlan) recordAt(t *testing.T, actor testserver.TourCaller, repo, block, revision string) {
	t.Helper()
	p.Github.Answer(http.MethodGet, "/repos/"+repo+"/commits/"+revision, func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{"sha": revision})
	})
	body := apitest.ResultBody(block, "pass", revision, map[string]any{"negative_control": "Turn off the tested behaviour to observe a failure."})
	delete(body, "role")
	result := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record the signed check result",
		p.Call(t, http.MethodPost, "/results", actor, body), http.StatusCreated)).Result
	if result.ID == "" || result.Session != actor.Token || result.CheckBlockID != block || result.CommitSHA != revision {
		t.Fatalf("result did not identify the actor or protected build: %+v", result)
	}
	settleAuthoredCheckFixture(t, p.TaskSettlementFixture)
}
