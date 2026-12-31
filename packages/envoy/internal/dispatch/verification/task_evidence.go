package verification

import (
	"cmp"
	"context"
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
	var planned []workflowstore.PlanTask
	if decided.Producer != nil {
		planned = w.MergePlanChecks(workflowstore.PlanTask(decided.Producer.Definition))
	}
	var acceptances []Record
	for _, deciding := range decided.Basis.Reports {
		task := w.Plan.TaskByKey(deciding.Task)
		if task == nil || !task.Checking() {
			continue
		}
		role := cmp.Or(task.Role, task.Type)
		a := w.Attempt(deciding.Attempt)
		made := a.Definition.Role == task.Role && a.Definition.Type == task.Type
		named, elsewhere := workflowstore.ResultPullRequest(a), d.namedElsewhere(a, deciding.Launch)
		record := Record{ID: deciding.Receipt, Commit: deciding.Commit, Source: reportSource(a, deciding)}
		if task.Role == workflowstore.RoleAcceptance {
			if made && elsewhere == nil && (d.namedHere(named) || named == nil && slices.ContainsFunc(planned, func(check workflowstore.PlanTask) bool {
				return check.TaskKey() == task.TaskKey()
			})) {
				record.Kind, record.Detail = KindAcceptance, "task "+task.ID+" (acceptance): pass"
				acceptances = append(acceptances, record)
			}
			continue
		}
		unattested := d.unattestedWhenMade(a, *task)
		switch {
		case !made:
			d.miss(KindAttestation, "task %s (%s): report %s was made for %s", task.ID, role, deciding.Receipt, madeFor(a))
		case len(unattested) > 0:
			d.miss(KindAttestation, "task %s (%s): report %s was made by a task that did not attest %s", task.ID, role, deciding.Receipt,
				strings.Join(unattested, ", "))
		case elsewhere != nil:
			d.miss(KindAttestation, "task %s (%s): report %s names %s#%d, not #%d", task.ID, role, deciding.Receipt,
				elsewhere.Repository, elsewhere.Number, d.pr.Number)
		default:
			record.Kind, record.Detail = KindAttestation, "task "+task.ID+" ("+role+") attests "+strings.Join(task.Attests, ", ")+": pass"
			d.count(record)
		}
	}
	for _, item := range workflowstore.ValidMissingEvidence(decided.Missing) {
		d.miss(KindAttestation, "%s", evidenceDetail(w, item))
	}
	if decided.Producer != nil {
		d.unattestedWork(w, decided.Producer)
	}
	if !decided.Accepted || len(acceptances) == 0 {
		d.miss(KindAcceptance, "no acceptance names #%d: no standing report of an acceptance task accepts it at %s", d.pr.Number, d.head10())
		return nil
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

func (d *decider) unattestedWork(w *workflowstore.TaskWorkflow, producer *workflowstore.TaskAttempt) {
	contributors := w.MergeContributors(producer)
	for _, task := range w.Plan.Tasks {
		input := contributors[task.TaskKey()]
		if input == nil || !workflowstore.PlanTask(input.Definition).ProducesWork() {
			continue
		}
		if !slices.ContainsFunc(w.Plan.Tasks, func(check workflowstore.PlanTask) bool {
			return check.Role != workflowstore.RoleAcceptance && (check.Testing() || check.ReviewsWork()) && slices.Contains(check.Attests, task.ID)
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
