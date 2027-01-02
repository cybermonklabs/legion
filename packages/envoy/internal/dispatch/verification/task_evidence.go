package verification

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// taskEvidence decides the task evidence in two passes of MergeEvidence, which reads only the
// workflow snapshot and its reads: the first answers every carry read true and records its range, so
// the one Carries call asks exactly the ranges the second pass can read, and the second decides with
// the worker's answers.
func (d *decider) taskEvidence() error {
	w := d.workflow
	recorded := &taskReads{d: d, record: true}
	if _, err := w.MergeEvidence(d.ctx, recorded, d.pr.Head, d.pr.Repo, "", d.pr.Number); err != nil {
		return err
	}
	if err := d.ask(recorded.pairs); err != nil {
		return err
	}
	decided, err := w.MergeEvidence(d.ctx, &taskReads{d: d}, d.pr.Head, d.pr.Repo, "", d.pr.Number)
	if err != nil {
		return err
	}
	var acceptances []Record
	var refusedAcceptances []string
	for _, deciding := range decided.Basis.Reports {
		task := w.Plan.TaskByKey(deciding.Task)
		if task == nil || !task.Checking() {
			continue
		}
		a := w.Attempt(deciding.Attempt)
		made := a.Definition.Role == task.Role && a.Definition.Type == task.Type
		named, elsewhere := workflowstore.ResultPullRequest(a), d.namedElsewhere(a, deciding.Launch)
		record := Record{ID: deciding.Receipt, Commit: deciding.Commit, Source: reportSource(a, deciding)}
		record.Carried, _ = d.carry(deciding.Commit)
		role, acceptance := cmp.Or(task.Role, task.Type), task.Role == workflowstore.RoleAcceptance
		var unattested []string
		if !acceptance {
			unattested = d.unattestedWhenMade(a, *task)
		}
		var refused string
		offending := d.refusedElsewhere(*task, elsewhere, decided.Producer)
		switch {
		case !made:
			refused = fmt.Sprintf("task %s (%s): report %s was made for %s", task.ID, role, deciding.Receipt, madeFor(a))
		case len(unattested) > 0:
			refused = fmt.Sprintf("task %s (%s): report %s was made by a task that did not attest %s", task.ID, role, deciding.Receipt,
				strings.Join(unattested, ", "))
		case offending != nil:
			refused = fmt.Sprintf("task %s (%s): report %s names %s#%d, not #%d", task.ID, role, deciding.Receipt,
				offending.Repository, offending.Number, d.pr.Number)
		case acceptance && (named != nil || record.Carried == nil && d.took(a, decided.Producer)):
			record.Kind, record.Detail = KindAcceptance, "task "+task.ID+" (acceptance): pass"
			acceptances = append(acceptances, record)
		case acceptance && d.took(a, decided.Producer):
			// The attempt's inputs stand in for a pull request only at the commit it accepted: an
			// acceptance carries to a later head only where it names the pull request (spec R24 (3)).
			refused = fmt.Sprintf("task %s (acceptance): report %s names no pull request, so it counts at %s alone and does not carry to %s",
				task.ID, deciding.Receipt, short(deciding.Commit), d.head10())
		case acceptance:
			refused = fmt.Sprintf("task %s (acceptance): report %s names no pull request, and its attempt took no attempt of the work that binds #%d",
				task.ID, deciding.Receipt, d.pr.Number)
		case attester(*task):
			record.Kind, record.Detail = KindAttestation, "task "+task.ID+" ("+role+") attests "+strings.Join(task.Attests, ", ")+": pass"
			d.count(record)
		case record.Carried != nil:
			// The merge gate carries every task report across a merge of the base; a check's pass
			// counts only through a result recorded at the head (spec R41, R25 (1)).
			d.miss(KindCheck, "task %s (%s): report %s passed at %s, and a check's pass counts at %s only through a result recorded there",
				task.ID, role, deciding.Receipt, short(deciding.Commit), d.head10())
		default:
			record.Kind, record.Detail = KindCheck, "task "+task.ID+" ("+role+"): pass"
			d.count(record)
		}
		switch {
		case refused == "":
		case acceptance:
			refusedAcceptances = append(refusedAcceptances, refused)
		default:
			d.miss(KindAttestation, "%s", refused)
		}
	}
	for _, item := range workflowstore.ValidMissingEvidence(decided.Missing) {
		if item.Kind == workflowstore.MissingJoinedMergeContent {
			// The merge candidate's tree is the merge gate's GitHub read, which this decision does
			// not make (spec R32); taskReads answers none, so the item names nothing missing here.
			continue
		}
		detail := evidenceDetail(w, item)
		if answer, asked := d.answers[d.carryPair(item.Found)]; asked && !answer.Carries() && item.Found != "" {
			detail += ": " + d.noCarry("the report", item.Found)
		}
		d.miss(KindAttestation, "%s", detail)
	}
	if decided.Producer != nil {
		d.unattestedWork(w, decided.Producer)
	}
	for _, detail := range refusedAcceptances {
		d.miss(KindAcceptance, "%s", detail)
	}
	if len(acceptances) == 0 {
		d.miss(KindAcceptance, "no acceptance names #%d: no standing report of an acceptance task accepts it at %s", d.pr.Number, d.head10())
	}
	if !decided.Accepted && decided.Producer != nil {
		detail := fmt.Sprintf("an acceptance task the merge gate needs has no standing pass for #%d at %s", d.pr.Number, d.head10())
		for _, refused := range d.uncarriedAcceptances(decided.Producer) {
			detail += ": " + refused
		}
		d.miss(KindAcceptance, "%s", detail)
	}
	for _, record := range acceptances {
		d.count(record)
	}
	return nil
}

// uncarriedAcceptances names each standing report at an earlier commit, of an acceptance task that
// the merge gate reads for producer's work, that the worker's answer did not carry to the head.
func (d *decider) uncarriedAcceptances(producer *workflowstore.TaskAttempt) []string {
	var refused []string
	w := d.workflow
	planned := w.MergePlanChecks(workflowstore.PlanTask(producer.Definition))
	for _, task := range w.Plan.Tasks {
		if task.Role != workflowstore.RoleAcceptance {
			continue
		}
		slot := w.Slot(task.TaskKey())
		if slot == nil || slot.Cancelled {
			continue
		}
		a := w.TaskResultAttempt(slot)
		if !w.MergeReadsAcceptance(task, a, planned, d.pr.Repo, d.pr.Number) || a == nil || !a.PassStands || a.Report == nil {
			continue
		}
		if _, asked := d.answers[d.carryPair(a.Report.Commit)]; asked {
			if _, carries := d.carry(a.Report.Commit); !carries {
				refused = append(refused, "task "+task.ID+": "+d.noCarry("report "+a.Report.ID, a.Report.Commit))
			}
		}
	}
	return refused
}

func (d *decider) namedHere(pull *report.ResultPullRequest) bool {
	return pull != nil && pull.Number == d.pr.Number && strings.EqualFold(pull.Repository, d.pr.Repo)
}

func (d *decider) namedElsewhere(a *workflowstore.TaskAttempt, launch uint64) []*report.ResultPullRequest {
	var elsewhere []*report.ResultPullRequest
	add := func(pull *report.ResultPullRequest) {
		if pull == nil || d.namedHere(pull) || slices.ContainsFunc(elsewhere, func(seen *report.ResultPullRequest) bool {
			return seen.Number == pull.Number && strings.EqualFold(seen.Repository, pull.Repository)
		}) {
			return
		}
		elsewhere = append(elsewhere, pull)
	}
	add(workflowstore.ResultPullRequest(a))
	for _, made := range a.Launches {
		if uint64(made.Number) == launch && made.Placement != nil && made.Placement.PullRequest > 0 {
			add(&report.ResultPullRequest{Repository: made.Placement.Repository, Number: made.Placement.PullRequest})
		}
	}
	return elsewhere
}

// refusedElsewhere is the first pull request of elsewhere that decides nothing for the pull request:
// a report whose report or launch names a pull request counts only where that pull request is the
// decided one, or the own pull request of every task the attesting task attests (spec R25 (2)), so
// a report that also names a third pull request counts nothing (spec R25).
func (d *decider) refusedElsewhere(task workflowstore.PlanTask, elsewhere []*report.ResultPullRequest, producer *workflowstore.TaskAttempt) *report.ResultPullRequest {
	for _, pull := range elsewhere {
		if !attester(task) || !d.attestsInputsOn(task, pull, producer) {
			return pull
		}
	}
	return nil
}

// attestsInputsOn reports whether every task that task attests is an input of producer's work, not
// producer itself, whose own report or launch names pull. A task that the work needs runs on its own
// pull request, and its attestation there counts for the pull request that joins it (spec R25 (2)).
func (d *decider) attestsInputsOn(task workflowstore.PlanTask, pull *report.ResultPullRequest, producer *workflowstore.TaskAttempt) bool {
	if producer == nil || len(task.Attests) == 0 {
		return false
	}
	contributors := d.workflow.MergeContributors(producer)
	for _, name := range task.Attests {
		work := d.workflow.PlanTask(name)
		if work == nil {
			return false
		}
		input := contributors[work.TaskKey()]
		if input == nil || input == producer {
			return false
		}
		if own := workflowstore.ResultPullRequest(input); own == nil || own.Number != pull.Number || !strings.EqualFold(own.Repository, pull.Repository) {
			return false
		}
	}
	return true
}

func (d *decider) unattestedWhenMade(a *workflowstore.TaskAttempt, task workflowstore.PlanTask) []string {
	var unattested []string
	for _, name := range task.Attests {
		work := d.workflow.PlanTask(name)
		if work == nil || work.ChildIssue != "" {
			continue
		}
		if !slices.ContainsFunc(a.Inputs, func(edge workflowstore.AttemptInput) bool {
			input := d.workflow.Attempt(edge.Attempt)
			return edge.Attests && input != nil && input.TaskKey == work.TaskKey()
		}) {
			unattested = append(unattested, name)
		}
	}
	return unattested
}

func madeFor(a *workflowstore.TaskAttempt) string {
	return "role " + orNone(a.Definition.Role) + ", type " + orNone(a.Definition.Type)
}

func attester(task workflowstore.PlanTask) bool {
	return task.Role != workflowstore.RoleAcceptance && (task.Testing() || task.ReviewsWork())
}

func (d *decider) took(a, work *workflowstore.TaskAttempt) bool {
	if work == nil {
		return false
	}
	seen := map[string]bool{a.ID: true}
	next := []*workflowstore.TaskAttempt{a}
	for len(next) > 0 {
		at := next[0]
		next = next[1:]
		for _, edge := range at.Inputs {
			input := d.workflow.Attempt(edge.Attempt)
			if input == nil || seen[edge.Attempt] {
				continue
			}
			if input.TaskKey == work.TaskKey {
				return true
			}
			seen[edge.Attempt] = true
			next = append(next, input)
		}
	}
	return false
}

func (d *decider) unattestedWork(w *workflowstore.TaskWorkflow, producer *workflowstore.TaskAttempt) {
	contributors := w.MergeContributors(producer)
	for _, task := range w.Plan.Tasks {
		input := contributors[task.TaskKey()]
		if input == nil || !workflowstore.PlanTask(input.Definition).ProducesWork() {
			continue
		}
		if !slices.ContainsFunc(w.Plan.Tasks, func(check workflowstore.PlanTask) bool {
			return attester(check) && slices.Contains(check.Attests, task.ID)
		}) {
			d.miss(KindAttestation, "the plan records no attesters for task %s", task.ID)
		}
	}
}

// reportSource names who made the report and from what: its session, the plan and the version of
// it that its attempt was made from, its launch, attempt and receipt (spec R31, R41).
func reportSource(a *workflowstore.TaskAttempt, deciding workflowstore.DecidingReport) string {
	source := fmt.Sprintf("plan %s version %d, launch %d, attempt %s, report %s", orNone(a.PlanID), a.PlanVersion,
		deciding.Launch, deciding.Attempt, deciding.Receipt)
	if a.Report != nil && a.Report.Session != "" {
		return "session " + a.Report.Session + " (" + source + ")"
	}
	return source
}

func evidenceDetail(w *workflowstore.TaskWorkflow, item workflowstore.MissingEvidence) string {
	detail := item.FailingName()
	if item.Task != "" {
		task := item.Task
		if planned := w.Plan.TaskByKey(item.Task); planned != nil {
			task = planned.ID
		}
		detail += ": task " + task
	}
	if item.Expected != "" {
		detail += ", needed at " + short(item.Expected)
	}
	if item.Found != "" {
		detail += ", found at " + short(item.Found)
	}
	if item.Invalid != "" {
		detail += " (" + item.Invalid + ")"
	}
	return detail
}
