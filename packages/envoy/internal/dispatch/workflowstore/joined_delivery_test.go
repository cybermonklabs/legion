package workflowstore

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// joinedDeliveryWorkflow is a merged protected pull request whose top task joins the work of an
// undelivered base task: the top attempt reports the pull request by name, and the base attempt
// reports its passed commit from a launch on the same repository.
func joinedDeliveryWorkflow(reportedRepo, currentRepo string, topCommit, head string) (*TaskWorkflow, *TaskPull) {
	const number = 17
	const merge = "3333333333333333333333333333333333333333"
	const base = "4444444444444444444444444444444444444444"
	const baseCommit = "5555555555555555555555555555555555555555"
	baseTask := PlanTask{ID: "base", Role: "implementer"}
	topTask := PlanTask{ID: "top", Role: "implementer", Needs: &[]string{"base"}}
	baseKey, topKey := baseTask.TaskKey(), topTask.TaskKey()
	pull := TaskPull{Repository: currentRepo, Number: number, Head: head, Merge: merge, State: "merged", Protected: true}
	facts := taskPullState{repositoryID: 501, pullRequestID: 9001}
	w := &TaskWorkflow{
		TaskWorkflow: report.TaskWorkflow{
			Issue: "EXAMPLE-1", Open: true,
			Tasks: []TaskSlot{{ID: "base", Key: baseKey}, {ID: "top", Key: topKey}},
			Attempts: []TaskAttempt{
				{ID: "base-run", Task: "base", TaskKey: baseKey, Definition: report.AttemptPlanTask(baseTask), PassStands: true,
					Report: &report.Receipt{ID: "base-receipt", Launch: 1, Session: "base-session", Facts: report.Facts{Verdict: "pass", Commit: baseCommit}},
					Launches: []AttemptLaunch{{Number: 1, Session: "base-session", ReviewBase: base,
						Placement: &report.Placement{Repository: reportedRepo, Revision: baseCommit}}}},
				{ID: "top-run", Task: "top", TaskKey: topKey, Definition: report.AttemptPlanTask(topTask), PassStands: true, Delivered: true,
					Inputs: []AttemptInput{{Attempt: "base-run"}},
					Report: &report.Receipt{ID: "top-receipt", Launch: 1, Session: "top-session", Facts: report.Facts{Verdict: "pass", Commit: topCommit,
						PullRequest: &report.ResultPullRequest{Repository: reportedRepo, Number: number}}}},
			},
			PullRequests: []TaskPull{pull},
		},
		Plan:      &Plan{Tasks: []PlanTask{baseTask, topTask}},
		byTaskKey: map[string]taskSlotState{baseKey: {index: 0}, topKey: {index: 1}},
		bySlug:    map[string]int{"base": 0, "top": 1},
		byAttempt: map[string]taskAttemptState{"base-run": {index: 0},
			"top-run": {index: 1, pullRepositoryID: 501, pullRequestID: 9001, identityChecked: true}},
		pullState: map[taskPullID]taskPullState{{currentRepo, number}: facts},
	}
	if reportedRepo != currentRepo {
		// The issue's other attributed occurrence of the same pull request: its name before the
		// repository was renamed, with the same immutable ids.
		old := pull
		old.Repository = reportedRepo
		w.otherPullObservations = append(w.otherPullObservations, old)
		w.pullState[taskPullID{reportedRepo, number}] = facts
	}
	return w, &w.PullRequests[0]
}

func TestReportedLaunchKeepsItsDeliveryAndAuthorshipAcrossUpgrade(t *testing.T) {
	const repo = "example-org/source"
	const head = "2222222222222222222222222222222222222222"
	for _, tc := range []struct {
		name, role, declaredType, roleType, assigned string
		merges                                       *bool
		produced, possibleAuthor                     bool
		pullOnLaunch                                 bool
	}{
		{name: "older daemon", merges: new(true), produced: true},
		{name: "older daemon with default merge", produced: true},
		{name: "typed launch", roleType: "joining", merges: new(true), possibleAuthor: true},
		{name: "typed launch with an implicit result pull", roleType: "joining", assigned: head, merges: new(true), possibleAuthor: true, pullOnLaunch: true},
		{name: "older repository producer", role: "repo-builder", declaredType: "implementation", roleType: "implementation",
			assigned: "5555555555555555555555555555555555555555", merges: new(true), produced: true},
		{name: "repository attester on its assigned revision", role: "repo-builder", declaredType: "implementation", roleType: "implementation",
			assigned: head, merges: new(true), possibleAuthor: true},
		{name: "older repository role type only", role: "repo-builder", roleType: "implementation", assigned: head, merges: new(true), possibleAuthor: true},
		{name: "recorded check", role: "repo-builder", declaredType: "implementation", roleType: "review", assigned: head, merges: new(true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, pull := joinedDeliveryWorkflow(repo, repo, head, head)
			base, join := w.Attempt("base-run"), w.Attempt("top-run")
			if tc.role != "" {
				base.Report.PullRequest = &report.ResultPullRequest{Repository: repo, Number: pull.Number}
				if tc.produced {
					base.Report.PullRequest.Number--
				}
			}
			w.Plan.Tasks[0].Merges = new(false)
			w.Plan.Tasks[1].Role = "joiner"
			if tc.role != "" {
				w.Plan.Tasks[1].Role = tc.role
			}
			w.Plan.Tasks[1].Type = tc.declaredType
			w.Plan.Tasks[1].Attests = []string{"base"}
			w.Plan.Tasks[1].Merges = tc.merges
			base.Definition = report.AttemptPlanTask(w.Plan.Tasks[0])
			join.Definition = report.AttemptPlanTask(w.Plan.Tasks[1])
			if tc.produced {
				join.Definition.Attests = nil
			}
			join.Inputs[0].Attests = true
			base.Decision, join.Decision = report.TaskPass, report.TaskPass
			base.Launches[0].Agent = "builder"
			join.Launches = []AttemptLaunch{
				{Number: 1, Session: "top-session", Agent: "joiner", RoleType: tc.roleType},
				{Number: 2, Session: "later-session", Agent: "joiner", RoleType: "joining"},
			}
			if tc.assigned != "" {
				join.Launches[0].Placement = &report.Placement{Repository: repo, Revision: tc.assigned}
			}
			if tc.pullOnLaunch {
				join.Report.PullRequest = nil
				join.Launches[0].Placement.PullRequest = pull.Number
			}
			w.setSlotResultAttempt(w.Slot(base.TaskKey), base.ID)
			w.setSlotResultAttempt(w.Slot(join.TaskKey), join.ID)
			w.pullState[taskPullID{repo, pull.Number}] = taskPullState{repositoryID: 501, pullRequestID: 9001,
				carriedReceipts: []string{base.Report.ID}, provedReceipts: []string{base.Report.ID}}

			review := PlanTask{ID: "review", Role: "reviewer", Attests: []string{"top"}}
			w.Plan.Tasks = append(w.Plan.Tasks, review)
			reviewer := TaskAttempt{ID: "review-run", Task: review.ID, TaskKey: review.TaskKey(), Definition: report.AttemptPlanTask(review),
				Inputs: []AttemptInput{{Attempt: join.ID, Attests: true}}, Decision: report.TaskPass,
				Report:   &report.Receipt{Launch: 1, Session: "review-session", Facts: report.Facts{Verdict: "pass", Commit: head}},
				Launches: []AttemptLaunch{{Number: 1, Session: "review-session", Agent: "joiner"}}}
			w.byTaskKey[reviewer.TaskKey] = taskSlotState{index: len(w.Tasks), resultAttempt: reviewer.ID}
			w.Tasks = append(w.Tasks, TaskSlot{ID: review.ID, Key: reviewer.TaskKey})
			w.byAttempt[reviewer.ID] = taskAttemptState{index: len(w.Attempts)}
			w.Attempts = append(w.Attempts, reviewer)

			w.deriveAttempts()
			if got := w.Attempt(join.ID).Delivered; got != tc.produced {
				t.Errorf("join delivered = %t, want %t", got, tc.produced)
			}
			if tc.produced && w.MergeProducer(repo, pull.Number) != w.Attempt(join.ID) {
				t.Error("the older join launch lost its pull request binding")
			}
			settled := w.Attempt(reviewer.ID)
			independent := !tc.produced && !tc.possibleAuthor
			if !settled.PassStands || slices.Contains(settled.Independent, join.TaskKey) != independent {
				t.Errorf("the reporting agent's review stands = %t, independent for %v, want independent = %t",
					settled.PassStands, settled.Independent, independent)
			}
			if tc.produced && tc.role != "" {
				settled.Launches[0].Agent = "independent-reviewer"
				w.deriveAttempts()
				delivered := w.Attempt(join.ID)
				t.Logf("stored %s receipt %s names %s#%d, delivered %t, independent check %v",
					delivered.Launches[0].RoleType, delivered.Report.ID, repo, pull.Number, delivered.Delivered, settled.Independent)
				if delivered.Report.ID != "top-receipt" || !delivered.Delivered || !slices.Contains(settled.Independent, join.TaskKey) {
					t.Fatal("the retained producer's own pull lost delivery or its independent pass")
				}
			}
		})
	}
}

func TestAnAttestersOwnPullRequiresStandingInputsAndOneOwner(t *testing.T) {
	const repo, renamed = "example-org/source", "example-org/renamed"
	const head = "2222222222222222222222222222222222222222"
	for _, scenario := range []struct {
		name                string
		replaced, duplicate bool
	}{
		{name: "standing input and sole owner"},
		{name: "replaced input", replaced: true},
		{name: "competing output under the new repository name", duplicate: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			w, pull := joinedDeliveryWorkflow(repo, renamed, head, head)
			input, owner := w.Attempt("base-run"), w.Attempt("top-run")
			w.Plan.Tasks[0].Merges = new(true)
			w.Plan.Tasks[1].Merges = new(true)
			w.Plan.Tasks[1].Attests = []string{"base"}
			input.Definition, owner.Definition = report.AttemptPlanTask(w.Plan.Tasks[0]), report.AttemptPlanTask(w.Plan.Tasks[1])
			input.Decision, owner.Decision = report.TaskPass, report.TaskPass
			input.Launches[0].Agent = "writer"
			owner.Inputs[0].Attests = true
			owner.Launches = []AttemptLaunch{{Number: 1, Session: owner.Report.Session, Agent: "joiner", RoleType: "review",
				Placement: &report.Placement{Repository: repo, PullRequest: pull.Number, Revision: head, RepositoryID: 501, PullID: 9001}}}
			record := func(a TaskAttempt, task PlanTask, facts taskAttemptState) {
				facts.index = len(w.Attempts)
				w.byAttempt[a.ID] = facts
				w.Attempts = append(w.Attempts, a)
				w.byTaskKey[a.TaskKey] = taskSlotState{index: len(w.Tasks), resultAttempt: a.ID}
				w.Tasks = append(w.Tasks, TaskSlot{ID: task.ID, Key: task.TaskKey()})
				w.bySlug[task.ID] = len(w.Plan.Tasks)
				w.Plan.Tasks = append(w.Plan.Tasks, task)
			}
			w.setSlotResultAttempt(w.Slot(input.TaskKey), input.ID)
			w.setSlotResultAttempt(w.Slot(owner.TaskKey), owner.ID)
			if scenario.replaced {
				replacement := *input
				replacement.ID = "replacement"
				facts := *input.Report
				facts.Commit = head
				replacement.Report = &facts
				w.byAttempt[replacement.ID] = taskAttemptState{index: len(w.Attempts)}
				w.Attempts = append(w.Attempts, replacement)
				w.setSlotResultAttempt(w.Slot(input.TaskKey), replacement.ID)
			}
			if scenario.duplicate {
				other := w.Plan.Tasks[1]
				other.ID = "duplicate"
				second := *owner
				second.ID, second.Task, second.TaskKey, second.Definition = "duplicate", other.ID, other.TaskKey(), report.AttemptPlanTask(other)
				facts, output := *owner.Report, *owner.Report.PullRequest
				facts.ID = "competing-receipt"
				output.Repository, facts.PullRequest = renamed, &output
				second.Report, second.Launches = &facts, slices.Clone(owner.Launches)
				placement := *second.Launches[0].Placement
				placement.Repository = renamed
				second.Launches[0].Placement = &placement
				record(second, other, taskAttemptState{pullRepositoryID: 501, pullRequestID: 9001, identityChecked: true})
			}
			tester := PlanTask{ID: "test", Role: "tester", Attests: []string{"top"}}
			check := TaskAttempt{ID: "test-run", TaskKey: tester.TaskKey(), Definition: report.AttemptPlanTask(tester),
				Inputs: []AttemptInput{{Attempt: owner.ID, Attests: true}}, Decision: report.TaskPass,
				Report:   &report.Receipt{Launch: 1, Session: "test-session", Facts: report.Facts{Commit: head, Verdict: "pass"}},
				Launches: []AttemptLaunch{{Number: 1, Session: "test-session", Agent: "joiner"}}}
			record(check, tester, taskAttemptState{})
			w.deriveAttempts()
			owner = w.Attempt(owner.ID)
			if want := !scenario.replaced && !scenario.duplicate; owner.Delivered != want {
				t.Errorf("protected output delivered = %t, want %t", owner.Delivered, want)
			}
			if scenario.duplicate {
				facts := w.pullFacts(pull)
				facts.joinedReceipts = []string{owner.Report.ID}
				w.pullState[taskPullID{pull.Repository, pull.Number}] = facts
				if w.MergeProducer(pull.Repository, pull.Number) != nil || w.OwedJoinedMergeSource(pull) != owner {
					t.Error("a competing result changed which stored approval must land")
				}
			}
			if !scenario.replaced && !scenario.duplicate {
				if w.IndependentOf(w.Attempt(check.ID), owner) {
					t.Error("the output owner counted as its own independent tester")
				}
				pull.State, pull.Merge = "open", ""
				evidence, err := w.MergeEvidence(t.Context(), nil, pull.Head, pull.Repository, pull.Base, pull.Number)
				if err != nil || !slices.ContainsFunc(evidence.Missing, func(missing MissingEvidence) bool {
					return missing.Kind == MissingIndependentPass && missing.Input == owner.TaskKey
				}) {
					t.Errorf("the merge gate accepted the owner's own test: missing %v, error %v", evidence.Missing, err)
				}
			}
		})
	}
}

func TestProducerRoleAttestersKeepTheirPassOnTheCleanupHead(t *testing.T) {
	const repo = "example-org/source"
	const head = "2222222222222222222222222222222222222222"
	for _, role := range []string{"implementer", "repo-builder"} {
		t.Run(role, func(t *testing.T) {
			w, pull := joinedDeliveryWorkflow(repo, repo, head, head)
			input, check := w.Attempt("base-run"), w.Attempt("top-run")
			pull.State, pull.Merge = "open", ""
			w.Plan.Tasks[0].Merges = new(true)
			w.Plan.Tasks[1].Role = role
			w.Plan.Tasks[1].Type = "implementation"
			w.Plan.Tasks[1].Attests = []string{"base"}
			input.Definition = report.AttemptPlanTask(w.Plan.Tasks[0])
			check.Definition = report.AttemptPlanTask(w.Plan.Tasks[1])
			input.Report.PullRequest = &report.ResultPullRequest{Repository: repo, Number: pull.Number}
			check.Inputs[0].Attests = true
			check.Launches = []AttemptLaunch{{Number: 1, Session: "top-session", Agent: "checker", RoleType: "implementation",
				Placement: &report.Placement{Repository: repo, PullRequest: pull.Number, Revision: input.Report.Commit}}}
			input.Launches[0].Agent = "author"
			input.Decision, check.Decision = report.TaskPass, report.TaskPass
			w.setSlotResultAttempt(w.Slot(input.TaskKey), input.ID)
			w.setSlotResultAttempt(w.Slot(check.TaskKey), check.ID)
			w.pullState[taskPullID{repo, pull.Number}] = taskPullState{repositoryID: 501, pullRequestID: 9001,
				carriedReceipts: []string{input.Report.ID}}

			w.deriveAttempts()
			if !check.PassStands || !slices.Contains(check.Independent, input.TaskKey) {
				t.Errorf("cleanup report lost its independent pass on the producer: %+v", check)
			}
			if got := w.MergeProducer(repo, pull.Number); got != input {
				t.Errorf("cleanup report displaced the pull's producer: %v", got)
			}
			got, ready := w.generatedInputs(generatedTask{serves: input.TaskKey, role: generatedMerger}, false)
			if !ready || !slices.Equal(got, []AttemptInput{{Attempt: input.ID}, {Attempt: check.ID}}) {
				t.Errorf("merger inputs after cleanup = %v, ready = %t, want the producer and its attester", got, ready)
			}
		})
	}
}

func TestPlannerWaitsForAnOlderJoinsProtectedDelivery(t *testing.T) {
	const repo = "example-org/source"
	const head = "2222222222222222222222222222222222222222"
	w, pull := joinedDeliveryWorkflow(repo, repo, head, head)
	base, join := w.Attempt("base-run"), w.Attempt("top-run")
	w.Plan.Tasks[0].Merges = new(false)
	base.Definition = report.AttemptPlanTask(w.Plan.Tasks[0])
	w.Plan.Tasks[1].Role = "joiner"
	w.Plan.Tasks[1].Attests = []string{"base"}
	join.Definition = report.AttemptPlanTask(w.Plan.Tasks[1])
	join.Definition.Attests = nil
	join.Launches = []AttemptLaunch{{Number: 1, Session: "top-session", Agent: "joiner"}}
	w.setSlotResultAttempt(w.Slot(base.TaskKey), base.ID)
	w.setSlotResultAttempt(w.Slot(join.TaskKey), join.ID)
	planner := PlanTask{ID: "plan-next", Role: "planner", Needs: &[]string{"top"}}
	w.Plan.Tasks = append(w.Plan.Tasks, planner)

	key := taskPullID{repo, pull.Number}
	facts := w.pullState[key]
	facts.carriedReceipts = []string{base.Report.ID}
	w.pullState[key] = facts

	w.holdJoinedDeliveries()
	if join.Delivered || !join.PassStands || !w.sourceSeparatelyMerges(w.Plan.Tasks[1]) {
		t.Fatalf("the older join must have a standing report and owe delivery: %+v", join)
	}
	if inputs, ready := w.CurrentInputs(planner); ready {
		t.Errorf("planner bound %v before the join's protected delivery", inputs)
	}
	reportedPull := join.Report.PullRequest
	join.Report.PullRequest = nil
	if inputs, ready := w.CurrentInputs(planner); !ready || !slices.Equal(inputs, []AttemptInput{{Attempt: join.ID}}) {
		t.Errorf("planner inputs for an older report with no pull = %v, ready = %t, want the standing result", inputs, ready)
	}
	join.Report.PullRequest = reportedPull

	facts.provedReceipts = []string{base.Report.ID}
	w.pullState[key] = facts
	join.Delivered = true
	w.holdJoinedDeliveries()
	if inputs, ready := w.CurrentInputs(planner); !join.Delivered || !ready || !slices.Equal(inputs, []AttemptInput{{Attempt: join.ID}}) {
		t.Fatalf("planner inputs after delivery = %v, ready = %t, delivered = %t", inputs, ready, join.Delivered)
	}
}

func TestJoinedDeliveryReadsItsPullRequestByIdentityAfterARename(t *testing.T) {
	const head = "2222222222222222222222222222222222222222"
	w, pull := joinedDeliveryWorkflow("example-org/old-name", "example-org/new-name", head, head)
	top := w.Attempt("top-run")
	if got := w.DeliveryPull(top); got != pull {
		t.Fatalf("DeliveryPull(top) = %+v, want the renamed pull request %+v", got, pull)
	}
	if got := w.ReportedPull(top); got != nil {
		t.Fatalf("ReportedPull(top) = %+v, want nil: the report names the repository before its rename", got)
	}
	w.pullState[taskPullID{pull.Repository, pull.Number}] = taskPullState{repositoryID: 501, pullRequestID: 9001,
		carriedReceipts: []string{"base-receipt"}, provedReceipts: []string{"base-receipt"}}

	w.holdJoinedDeliveries()

	if !top.Delivered {
		t.Fatalf("the renamed pull request carries the base report, but the joined delivery was held")
	}
}

func TestQualifiedCodeUsesTheSameRenamedDeliveryAsVerifiedClose(t *testing.T) {
	const head = "2222222222222222222222222222222222222222"
	const merge = "3333333333333333333333333333333333333333"
	const repository = "example-org/new-name"
	w, pull := joinedDeliveryWorkflow("example-org/old-name", repository, head, head)
	top := w.Attempt("top-run")
	w.setSlotResultAttempt(w.Slot(top.TaskKey), top.ID)
	w.pullState[taskPullID{pull.Repository, pull.Number}] = taskPullState{repositoryID: 501, pullRequestID: 9001,
		carriedReceipts: []string{"base-receipt"}, provedReceipts: []string{"base-receipt"}}
	w.holdJoinedDeliveries()
	if !top.Delivered || w.DeliveryPull(top) != pull {
		t.Fatal("the retained joined result must have an exact protected delivery under the new repository name")
	}
	reader := newDependencyResultsReader(nil)
	reader.workflows[w.Issue] = w
	got, err := reader.taskResult(t.Context(), w.Issue, top.TaskKey, true)
	if err != nil || got == nil || got.Repository != repository || got.Revision != merge || got.Attempt != top.ID {
		t.Fatalf("qualified code input = %+v, %v; want %s at %s from %s", got, err, repository, merge, top.ID)
	}
}

func TestInclusionOnlyJoinedDeliveryAsksForItsInputsPostMergeProof(t *testing.T) {
	const repo = "example-org/source"
	const head = "2222222222222222222222222222222222222222"
	const reported = "6666666666666666666666666666666666666666"
	w, pull := joinedDeliveryWorkflow(repo, repo, reported, head)
	top := w.Attempt("top-run")
	key := w.mergeInclusionOf(top, pull)
	if !key.CanCompare() {
		t.Fatalf("mergeInclusionOf(top) = %+v, want a comparable inclusion key", key)
	}
	w.mergeInclusions = map[MergeInclusion]bool{key: true}

	w.holdJoinedDeliveries()

	if top.Delivered {
		t.Fatalf("no evidence shows the merged pull request holds the base report, but the joined delivery was not held")
	}
	want := []JoinedInputProof{{Receipt: "base-receipt", Commit: "5555555555555555555555555555555555555555",
		Base: "4444444444444444444444444444444444444444"}}
	if got := w.UnheldJoinedInputs(top, pull); !slices.Equal(got, want) {
		t.Fatalf("UnheldJoinedInputs(top) = %+v, want %+v: the merge inclusion proof delivers the top report", got, want)
	}
}

func TestRetainedProductionTaskUsesItsSavedDefinition(t *testing.T) {
	const repo = "example-org/source"
	const head = "2222222222222222222222222222222222222222"
	const key = "generated/production/1/default/top"
	const untaken = "generated/production/1/default/base"
	w, pull := joinedDeliveryWorkflow(repo, repo, head, head)
	w.Plan.Generation = 1
	w.Tasks[1].Attempt = "top-run"
	w.byTaskKey[key] = taskSlotState{index: len(w.Tasks)}
	w.Tasks = append(w.Tasks, TaskSlot{Key: key, ID: key, Attempt: "taken"})
	w.byTaskKey[untaken] = taskSlotState{index: len(w.Tasks)}
	w.Tasks = append(w.Tasks, TaskSlot{Key: untaken, ID: untaken})
	w.addAttempt(TaskAttempt{ID: "taken", Task: key, TaskKey: key, Current: true,
		Definition: report.AttemptPlanTask{ID: key, BlockID: key, Role: "tester", Type: "production",
			Agent: "test-worker", Repository: repo, PullRequest: pull.Number}})
	held := w.Attempt("taken")
	held.Inputs = []AttemptInput{{Attempt: "top-run"}}

	slot := w.Slot(key)
	w.deriveGeneratedTaskSlot(slot)
	if slot.Role != "tester" || !slot.LaunchReady || slot.Ready {
		t.Fatalf("taken task must stay launchable under its saved role, without a new offer: %+v", *slot)
	}
	if _, merge, legacy := w.ProductionMerge(held); !legacy || merge != pull.Merge {
		t.Fatalf("retained attempt's merge = %q, legacy = %t, want %q", merge, legacy, pull.Merge)
	}
	w.deriveGeneratedTaskSlot(w.Slot(untaken))
	if slots := w.VisibleTaskSlots(false); slices.ContainsFunc(slots, func(slot TaskSlot) bool {
		return slot.Key == untaken
	}) {
		t.Fatalf("untaken production task remains visible: %+v", slots)
	}

	held.Report = &report.Receipt{ID: "saved-report", Facts: report.Facts{Commit: pull.Merge}}
	slot.Attempt = ""
	w.setSlotResultAttempt(slot, held.ID)
	w.deriveGeneratedTaskSlot(slot)
	if slots := w.VisibleTaskSlots(false); !slices.ContainsFunc(slots, func(slot TaskSlot) bool {
		return slot.Key == key && slot.Role == "tester" && !slot.Ready
	}) {
		t.Fatalf("released production result disappeared: %+v", slots)
	}
}

func TestACarryRecordedWhileACheckWaitedProvesNoJoinedInputAfterTheMerge(t *testing.T) {
	const repo = "example-org/source"
	const head = "2222222222222222222222222222222222222222"
	const reported = "6666666666666666666666666666666666666666"
	for _, tc := range []struct {
		name          string
		proved        []string
		wantDelivered bool
		wantProofs    []JoinedInputProof
	}{
		{name: "carry with a joined approval", proved: []string{"base-receipt", "top-receipt"}, wantDelivered: true},
		{name: "carry while a check waited",
			wantProofs: []JoinedInputProof{{Receipt: "base-receipt", Commit: "5555555555555555555555555555555555555555",
				Base: "4444444444444444444444444444444444444444"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, pull := joinedDeliveryWorkflow(repo, repo, reported, head)
			top := w.Attempt("top-run")
			w.pullState[taskPullID{pull.Repository, pull.Number}] = taskPullState{repositoryID: 501, pullRequestID: 9001,
				carriedReceipts: []string{"base-receipt", "top-receipt"}, provedReceipts: tc.proved}

			w.holdJoinedDeliveries()

			if top.Delivered != tc.wantDelivered {
				t.Fatalf("delivered = %t, want %t: the merged pull request carries both reports at %s", top.Delivered, tc.wantDelivered, head)
			}
			if got := w.UnheldJoinedInputs(top, pull); !slices.Equal(got, tc.wantProofs) {
				t.Fatalf("UnheldJoinedInputs(top) = %+v, want %+v: the carry of the top report holds the merged head", got, tc.wantProofs)
			}
		})
	}
}

// TestExpectedTaskCloseMergeNamesTheMergeOfAReviewBeforeItsInputCounts has a review that merged an existing pull
// request and needs work that merged on its own. The plan gave the work another agent since, so the review counts as
// delivered only once the work's own delivery is recorded, which a verified close does after it read the checks.
func TestExpectedTaskCloseMergeNamesTheMergeOfAReviewBeforeItsInputCounts(t *testing.T) {
	const repository, number = "example-org/example", 17
	const head = "2222222222222222222222222222222222222222"
	const merge = "3333333333333333333333333333333333333333"
	merges := true
	work := PlanTask{ID: "work", Role: "implementer", Merges: &merges}
	review := PlanTask{ID: "review", Role: "reviewer", Needs: &[]string{"work"}, Repository: repository, PullRequest: number, Merges: &merges}
	replanned := work
	replanned.Agent = "another"
	w := &TaskWorkflow{
		TaskWorkflow: report.TaskWorkflow{
			Issue: "EXAMPLE-1", Open: true,
			Tasks: []TaskSlot{{ID: work.ID, Key: work.TaskKey(), Attempt: "work-run"}, {ID: review.ID, Key: review.TaskKey(), Attempt: "review-run"}},
			Attempts: []TaskAttempt{
				{ID: "work-run", Task: work.ID, TaskKey: work.TaskKey(), Definition: report.AttemptPlanTask(work),
					Report: &report.Receipt{ID: "work-receipt", Facts: report.Facts{Verdict: "pass"}}},
				{ID: "review-run", Task: review.ID, TaskKey: review.TaskKey(), Definition: report.AttemptPlanTask(review), PassStands: true,
					Inputs: []AttemptInput{{Attempt: "work-run"}},
					Report: &report.Receipt{ID: "review-receipt", Issue: "EXAMPLE-1", Run: "review-run", Launch: 1, Session: "review-session",
						Facts: report.Facts{Verdict: "pass", Commit: head}},
					Launches: []AttemptLaunch{{Number: 1, Session: "review-session",
						Placement: &report.Placement{Repository: repository, PullRequest: number, Revision: head}}}},
			},
			PullRequests: []TaskPull{{Repository: repository, Number: number, Head: head, Merge: merge, State: "merged", Protected: true}},
		},
		Plan:      &Plan{Tasks: []PlanTask{replanned, review}},
		byTaskKey: map[string]taskSlotState{work.TaskKey(): {index: 0}, review.TaskKey(): {index: 1}},
		bySlug:    map[string]int{work.ID: 0, review.ID: 1},
		byAttempt: map[string]taskAttemptState{"work-run": {index: 0}, "review-run": {index: 1}},
	}
	slot, attempt := w.Slot(review.TaskKey()), w.Attempt("review-run")
	if basis, got := w.checkedPullDeliveryBasis(attempt), w.TaskCloseMerge(slot); len(basis) != 0 || got != "" {
		t.Fatalf("before the work's delivery is recorded the review counts by %d attempts at merge %q, want none", len(basis), got)
	}
	if got := w.ExpectedTaskCloseMerge(slot); got != merge {
		t.Errorf("the merge that a close can come to judge is %q, want %q", got, merge)
	}

	w.Attempt("work-run").Delivered = true
	attempt.Delivered = len(w.checkedPullDeliveryBasis(attempt)) != 0

	if got := w.TaskCloseMerge(slot); got != merge {
		t.Errorf("with the work's delivery recorded the review's merge is %q, want %q", got, merge)
	}

	w.Plan.Tasks[1].Attests = []string{"work"}
	attempt.Definition.Attests = []string{"work"}
	attempt.Inputs[0].Attests = true
	attempt.Launches[0].RoleType = "review"
	attempt.Delivered = len(w.checkedPullDeliveryBasis(attempt)) != 0
	if got := w.TaskCloseMerge(slot); got != merge || w.ExpectedTaskCloseMerge(slot) != merge {
		t.Errorf("the recorded review of a declared existing pull has delivery %q, want %q", got, merge)
	}
}

func TestJoinedPullBindingUsesTheReportedOrAssignedPull(t *testing.T) {
	const repo = "example-org/source"
	const head = "2222222222222222222222222222222222222222"
	for _, tc := range []struct {
		name, roleType, wantProducer     string
		sharedPull, merges, reportedPull bool
	}{
		{name: "join brings its own pull", merges: true, wantProducer: "top-run"},
		{name: "check reads its input pull", sharedPull: true, wantProducer: "base-run"},
		{name: "recorded reviewer needs an output", roleType: "review", merges: true},
		{name: "recorded tester needs an output", roleType: "testing", merges: true},
		{name: "recorded reviewer names its output", roleType: "review", merges: true, reportedPull: true, wantProducer: "top-run"},
		{name: "two tasks bind the same pull", roleType: "review", sharedPull: true, merges: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, pull := joinedDeliveryWorkflow(repo, repo, head, head)
			pull.RepositoryID, pull.PullID, pull.State = 501, 9001, "open"
			base, top := w.Attempt("base-run"), w.Attempt("top-run")
			top.Delivered = false
			inputPull, inputID := pull.Number-1, int64(9000)
			if tc.sharedPull {
				inputPull, inputID = pull.Number, pull.PullID
			}
			w.Plan.Tasks[0].Merges = new(tc.sharedPull)
			w.Plan.Tasks[1].Role, w.Plan.Tasks[1].Attests, w.Plan.Tasks[1].Merges = "joiner", []string{"base"}, new(tc.merges)
			base.Definition = report.AttemptPlanTask(w.Plan.Tasks[0])
			top.Definition = report.AttemptPlanTask(w.Plan.Tasks[1])
			base.Launches[0].Placement.PullRequest = inputPull
			top.Inputs[0].Attests = true
			top.Launches = []AttemptLaunch{{Number: 1, Session: top.Report.Session, RoleType: tc.roleType,
				Placement: &report.Placement{Repository: repo, PullRequest: pull.Number, Revision: head, RepositoryID: 501, PullID: 9001}}}
			if tc.sharedPull {
				base.Report.Commit, base.Launches[0].Placement.Revision = head, head
				base.Report.PullRequest = &report.ResultPullRequest{Repository: repo, Number: inputPull}
			}
			if !tc.reportedPull {
				top.Report.PullRequest = nil
			}
			w.byAttempt[base.ID] = taskAttemptState{index: 0, pullRepositoryID: 501, pullRequestID: inputID}
			w.setSlotResultAttempt(w.Slot(base.TaskKey), base.ID)
			w.setSlotResultAttempt(w.Slot(top.TaskKey), top.ID)

			got := w.MergeProducer(repo, pull.Number)
			refusals := w.MergeBindingRefusals()
			if tc.wantProducer != "" {
				if got == nil || got.ID != tc.wantProducer || len(refusals) != 0 {
					t.Fatalf("producer = %v, refusals = %v, want only %s", got, refusals, tc.wantProducer)
				}
				return
			}
			if !tc.sharedPull {
				if got != nil || len(refusals) != 0 {
					t.Fatalf("producer = %v, refusals = %v, want no binder", got, refusals)
				}
				return
			}
			if got != nil || len(refusals) != 1 || !strings.Contains(refusals[0], "Tasks base, top bind the same pull request") {
				t.Fatalf("producer = %v, refusals = %v, want duplicate binding of base and top", got, refusals)
			}
		})
	}
}

func TestDuplicateBindingNamesTheCurrentTaskAfterTransfer(t *testing.T) {
	const head = "2222222222222222222222222222222222222222"
	const current = "example-org/source"
	const moved = "moved-work"
	for _, tc := range []struct {
		name, prior                          string
		transfer, differentIdentity, removed bool
	}{
		{name: "same name is caught", prior: current},
		{name: "same number in another repository", prior: "example-org/other", differentIdentity: true},
		{name: "a transferred task keeps its attempt and its old slug is reused", prior: current, transfer: true},
		{name: "a task removed from the plan keeps its report but binds nothing", prior: current, removed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, pull := joinedDeliveryWorkflow(tc.prior, current, head, head)
			pull.RepositoryID, pull.PullID, pull.State = 501, 9001, "open"
			base, top := w.Attempt("base-run"), w.Attempt("top-run")
			base.Report.Commit, base.Delivered, top.Delivered = head, false, false
			base.Report.PullRequest = &report.ResultPullRequest{Repository: tc.prior, Number: pull.Number}
			top.Report.PullRequest.Repository = current
			top.Inputs = nil
			w.Plan.Tasks[0].Merges, w.Plan.Tasks[1].Merges = new(true), new(true)
			w.Plan.Tasks[1].Needs = nil
			w.Plan.Tasks[1].Repository, w.Plan.Tasks[1].PullRequest = current, pull.Number
			identity := taskAttemptState{index: 0, identityChecked: true, pullRepositoryID: 501, pullRequestID: 9001}
			if tc.differentIdentity {
				identity.pullRepositoryID, identity.pullRequestID = 502, 9002
			}
			w.byAttempt[base.ID] = identity
			w.setSlotResultAttempt(w.Slot(base.TaskKey), base.ID)
			w.setSlotResultAttempt(w.Slot(top.TaskKey), top.ID)
			baseName := base.Task
			if tc.transfer {
				w.Plan.Tasks[0].SlotKey, w.Plan.Tasks[0].ID = base.TaskKey, moved
				w.Slot(base.TaskKey).ID = moved
				w.bySlug[moved] = 0
				w.bySlug[base.Task] = len(w.Plan.Tasks)
				w.Plan.Tasks = append(w.Plan.Tasks, PlanTask{ID: base.Task, SlotKey: "new-unrelated-block", Role: "reviewer"})
				baseName = moved
			}
			if tc.removed {
				w.Plan.Tasks = w.Plan.Tasks[1:]
				delete(w.bySlug, base.Task)
				w.bySlug[top.Task] = 0
			}
			check := PlanTask{ID: "review-top", Role: "reviewer", Attests: []string{"top"}}
			key := check.TaskKey()
			w.bySlug[check.ID] = len(w.Plan.Tasks)
			w.Plan.Tasks = append(w.Plan.Tasks, check)
			w.byTaskKey[key] = taskSlotState{index: len(w.Tasks), resultAttempt: "check-run"}
			w.Tasks = append(w.Tasks, TaskSlot{ID: check.ID, Key: key})
			w.byAttempt["check-run"] = taskAttemptState{index: len(w.Attempts)}
			w.Attempts = append(w.Attempts, TaskAttempt{ID: "check-run", Task: check.ID, TaskKey: key, Definition: report.AttemptPlanTask(check), PassStands: true,
				Independent: []string{top.TaskKey}, Inputs: []AttemptInput{{Attempt: top.ID, Attests: true}},
				Report:   &report.Receipt{ID: "check-receipt", Launch: 1, Session: "reviewer", Facts: report.Facts{Verdict: "pass", Commit: head}},
				Launches: []AttemptLaunch{{Number: 1, Session: "reviewer", Agent: "independent"}},
			})
			got, err := w.MergeEvidence(t.Context(), nil, head, current, "main", pull.Number)
			if err != nil {
				t.Fatal(err)
			}
			refusals := w.MergeBindingRefusals()
			if tc.differentIdentity || tc.removed {
				if got.Producer == nil || got.Producer.ID != top.ID || !got.Accepted || len(got.Missing) != 0 || len(refusals) != 0 {
					t.Fatalf("the current producer should have no competing binding: gate=%+v workflow=%v", got, refusals)
				}
				return
			}
			if len(got.Missing) != 1 || got.Missing[0].Kind != MissingPullRequestBinding ||
				!strings.Contains(got.Missing[0].Detail, "Tasks "+baseName+", top ") {
				t.Errorf("merge gate accepted=%t, missing=%+v; want duplicate detail naming %q and top", got.Accepted, got.Missing, baseName)
			}
			if len(got.Missing) != 1 || !slices.Equal(refusals, []string{got.Missing[0].Detail}) {
				t.Errorf("workflow refusals %v do not match gate evidence %+v", refusals, got.Missing)
			}
		})
	}
}

func TestPullChecksAllowMergeOnlyForTheRecordedOutsideDefect(t *testing.T) {
	for _, tc := range []struct {
		name, refusal string
		want          bool
	}{
		{name: "outside_defect", want: true},
		{name: "own_failure", refusal: "F can merge after a failed check that blames F itself"},
		{name: "unprotected_input", refusal: "F can merge when K has no protected merge of its own"},
		{name: "no_defect", refusal: "F can merge after a failed check whose defect was not kept"},
		{name: "new_failure", refusal: "F can merge after a failure newer than its tester's decision"},
		{name: "planned_input", refusal: "F can merge after a failure of K's planned delivery"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, pull, input, tester := outsideDefectMergeWorkflow()
			switch tc.name {
			case "own_failure":
				tester.Report.FailedTasks = []string{"top"}
			case "unprotected_input":
				input.Protected = false
			case "no_defect":
				w.Defects = nil
			case "new_failure":
				tester.CheckSerial--
			case "planned_input":
				w.Attempt("base-run").Definition.Merges = new(true)
			}
			if ready := w.PullChecksAllowMerge(w.Attempt("top-run"), pull); ready != tc.want {
				if tc.refusal != "" {
					t.Fatal(tc.refusal)
				}
				t.Fatal("F cannot merge with K's protected outside merge and matching recorded defect")
			}
		})
	}
}

func outsideDefectMergeWorkflow() (*TaskWorkflow, *TaskPull, *TaskPull, *TaskAttempt) {
	const repo, branch, head = "example-org/source", "main", "2222222222222222222222222222222222222222"
	w, _ := joinedDeliveryWorkflow(repo, repo, head, head)
	f, k := w.Attempt("top-run"), w.Attempt("base-run")
	w.Plan.Tasks[0].Merges = new(false)
	w.Plan.Tasks[1].Merges, w.Plan.Tasks[1].Needs = new(true), nil
	k.Definition, f.Definition = report.AttemptPlanTask(w.Plan.Tasks[0]), report.AttemptPlanTask(w.Plan.Tasks[1])
	f.Inputs, f.Delivered = nil, false
	k.Delivered = true
	k.Report.PullRequest = &report.ResultPullRequest{Repository: repo, Number: 18}
	w.byAttempt[k.ID] = taskAttemptState{index: 0, pullRepositoryID: 501, pullRequestID: 9002, identityChecked: true}
	kPull := TaskPull{Repository: repo, Number: 18, State: "merged", Head: k.Report.Commit,
		Merge: w.PullRequests[0].Merge, Base: branch, Protected: true}
	w.PullRequests = append(w.PullRequests, kPull)
	w.pullState[taskPullID{repo, 18}] = taskPullState{repositoryID: 501, pullRequestID: 9002, latest: true}
	pull := &w.PullRequests[0]
	pull.State, pull.Base, pull.Merge, pull.Protected = "open", branch, "", false

	task := PlanTask{ID: "test", Role: "tester", Attests: []string{"base", "top"}}
	tester := TaskAttempt{ID: "tester-run", Task: task.ID, TaskKey: task.TaskKey(), Definition: report.AttemptPlanTask(task),
		Current: true, PassStands: true, Independent: []string{f.TaskKey}, CheckSerial: 4, TestedCommit: head,
		Decision: report.TaskPass, ChecksNotPassed: []string{"test"},
		Inputs: []AttemptInput{{Attempt: f.ID, Attests: true}, {Attempt: k.ID, Attests: true}},
		Report: &report.Receipt{ID: "tester-report", Issue: w.Issue, Run: "tester-run", Launch: 1, Session: "tester-session",
			Facts: report.Facts{Verdict: "fail", Commit: head, FailedTasks: []string{"base"}}},
		Launches: []AttemptLaunch{{Number: 1, Session: "tester-session", Agent: "tester",
			Placement: &report.Placement{Repository: repo, PullRequest: pull.Number, Revision: head}}}}
	w.byAttempt[tester.ID] = taskAttemptState{index: len(w.Attempts), decision: report.TaskPass}
	w.Attempts = append(w.Attempts, tester)
	w.bySlug[task.ID] = len(w.Plan.Tasks)
	w.Plan.Tasks = append(w.Plan.Tasks, task)
	w.byTaskKey[task.TaskKey()] = taskSlotState{index: len(w.Tasks), resultAttempt: tester.ID}
	w.Tasks = append(w.Tasks, TaskSlot{ID: task.ID, Key: task.TaskKey()})
	w.Defects = []TaskDefect{{Attempt: k.ID, Receipt: tester.Report.ID}}
	w.verificationArtifact, w.verificationVersion = "verification", 1
	w.Checks = []TaskCheckSet{{Repository: repo, Head: head, Serial: 5, Current: true,
		Checks: []TaskCheck{{ID: "test", State: "no", Reason: "fail", Cursor: 12}}}}
	w.checkState = map[taskCheckHead]taskCheckState{{repo, head}: {
		checkArtifact: "verification", pullRequests: []int{pull.Number},
		failed: map[string]taskFailedCheckPublication{"test": {serial: 4, results: []string{"failed-result"}}},
		pullChecks: &PublishedPullChecks{VerificationVersion: 1,
			Pulls: []PullCheckScope{{Repository: repo, Number: pull.Number, Checks: []string{"test"}}}},
	}}
	return w, pull, &w.PullRequests[1], w.Attempt(tester.ID)
}
