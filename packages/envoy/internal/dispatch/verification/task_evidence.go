package verification

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type noCarry struct{}

func (noCarry) Carries(context.Context, string, string) (bool, error) { return false, nil }

func (noCarry) JoinedContains(context.Context, string, string, string) (bool, error) {
	return false, nil
}

func (noCarry) JoinedTree(context.Context, string, string, []workflowstore.JoinedContentScope) (string, error) {
	return "", nil
}

func (d *decider) taskEvidence() error {
	w := d.workflow
	decided, err := w.MergeEvidence(d.ctx, noCarry{}, d.pr.Head, d.pr.Repo, "", d.pr.Number)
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
		role, acceptance := cmp.Or(task.Role, task.Type), task.Role == workflowstore.RoleAcceptance
		if elsewhere != nil && !acceptance && d.neededTasksOwnPull(*task, elsewhere) {
			elsewhere = nil
		}
		var unattested []string
		if !acceptance {
			unattested = d.unattestedWhenMade(a, *task)
		}
		var refused string
		switch {
		case !made:
			refused = fmt.Sprintf("task %s (%s): report %s was made for %s", task.ID, role, deciding.Receipt, madeFor(a))
		case len(unattested) > 0:
			refused = fmt.Sprintf("task %s (%s): report %s was made by a task that did not attest %s", task.ID, role, deciding.Receipt,
				strings.Join(unattested, ", "))
		case elsewhere != nil:
			refused = fmt.Sprintf("task %s (%s): report %s names %s#%d, not #%d", task.ID, role, deciding.Receipt,
				elsewhere.Repository, elsewhere.Number, d.pr.Number)
		case acceptance && (named != nil || d.took(a, decided.Producer)):
			record.Kind, record.Detail = KindAcceptance, "task "+task.ID+" (acceptance): pass"
			acceptances = append(acceptances, record)
		case acceptance:
			refused = fmt.Sprintf("task %s (acceptance): report %s names no pull request, and its attempt took no attempt of the work that binds #%d",
				task.ID, deciding.Receipt, d.pr.Number)
		case attester(*task):
			record.Kind, record.Detail = KindAttestation, "task "+task.ID+" ("+role+") attests "+strings.Join(task.Attests, ", ")+": pass"
			d.count(record)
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
		d.miss(KindAttestation, "%s", evidenceDetail(w, item))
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
		d.miss(KindAcceptance, "an acceptance task the merge gate needs has no standing pass for #%d at %s", d.pr.Number, d.head10())
	}
	for _, record := range acceptances {
		d.count(record)
	}
	return nil
}

func (d *decider) namedHere(pull *report.ResultPullRequest) bool {
	return pull != nil && pull.Number == d.pr.Number && strings.EqualFold(pull.Repository, d.pr.Repo)
}

func (d *decider) namedElsewhere(a *workflowstore.TaskAttempt, launch uint64) *report.ResultPullRequest {
	if named := workflowstore.ResultPullRequest(a); named != nil && !d.namedHere(named) {
		return named
	}
	for _, made := range a.Launches {
		if uint64(made.Number) != launch || made.Placement == nil || made.Placement.PullRequest <= 0 {
			continue
		}
		if placed := (&report.ResultPullRequest{Repository: made.Placement.Repository, Number: made.Placement.PullRequest}); !d.namedHere(placed) {
			return placed
		}
	}
	return nil
}

func (d *decider) neededTasksOwnPull(task workflowstore.PlanTask, pull *report.ResultPullRequest) bool {
	own := map[string]bool{}
	for i := range d.workflow.Attempts {
		if a := &d.workflow.Attempts[i]; d.namedHere(workflowstore.ResultPullRequest(a)) {
			own[a.TaskKey] = true
		}
	}
	if len(task.Attests) == 0 || len(own) == 0 || d.workflow.Plan == nil {
		return false
	}
	needed := map[string]bool{}
	var queue []string
	for _, planned := range d.workflow.Plan.Tasks {
		if own[planned.TaskKey()] && planned.Needs != nil {
			queue = append(queue, *planned.Needs...)
		}
	}
	for len(queue) > 0 {
		work := d.workflow.PlanTask(queue[0])
		queue = queue[1:]
		if work == nil || needed[work.TaskKey()] {
			continue
		}
		needed[work.TaskKey()] = true
		if work.Needs != nil {
			queue = append(queue, *work.Needs...)
		}
	}
	for _, name := range task.Attests {
		work := d.workflow.PlanTask(name)
		if work == nil || own[work.TaskKey()] || !needed[work.TaskKey()] || !d.taskNames(work.TaskKey(), pull) {
			return false
		}
	}
	return true
}

func (d *decider) taskNames(key string, pull *report.ResultPullRequest) bool {
	for i := range d.workflow.Attempts {
		a := &d.workflow.Attempts[i]
		if named := workflowstore.ResultPullRequest(a); a.TaskKey == key && named != nil && named.Number == pull.Number &&
			strings.EqualFold(named.Repository, pull.Repository) {
			return true
		}
	}
	return false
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

func reportSource(a *workflowstore.TaskAttempt, deciding workflowstore.DecidingReport) string {
	source := "attempt " + deciding.Attempt + ", report " + deciding.Receipt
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
