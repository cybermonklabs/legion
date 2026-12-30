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
	var acceptances []Record
	for _, deciding := range decided.Basis.Reports {
		task := w.Plan.TaskByKey(deciding.Task)
		if task == nil || !task.Checking() {
			continue
		}
		role := cmp.Or(task.Role, task.Type)
		a := w.Attempt(deciding.Attempt)
		made := a != nil && a.Definition.Role == task.Role && a.Definition.Type == task.Type
		place := launchPlacement(a, deciding.Launch)
		record := Record{ID: deciding.Receipt, Commit: deciding.Commit, Source: reportSource(a, deciding)}
		if task.Role == workflowstore.RoleAcceptance {
			if made && d.placedOn(place) {
				record.Kind, record.Detail = KindAcceptance, "task "+task.ID+" (acceptance): pass"
				acceptances = append(acceptances, record)
			}
			continue
		}
		switch {
		case !made:
			d.miss(KindAttestation, "task %s (%s): report %s was made for %s", task.ID, role, deciding.Receipt, madeFor(a))
		case place != nil && place.PullRequest != 0 && !d.placedOn(place):
			d.miss(KindAttestation, "task %s (%s): report %s was launched on %s#%d, not on #%d", task.ID, role, deciding.Receipt,
				place.Repository, place.PullRequest, d.pr.Number)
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

func (d *decider) placedOn(place *report.Placement) bool {
	return place != nil && place.PullRequest == d.pr.Number && strings.EqualFold(place.Repository, d.pr.Repo)
}

func launchPlacement(a *workflowstore.TaskAttempt, launch uint64) *report.Placement {
	if a == nil {
		return nil
	}
	for _, made := range a.Launches {
		if uint64(made.Number) == launch {
			return made.Placement
		}
	}
	return nil
}

func madeFor(a *workflowstore.TaskAttempt) string {
	if a == nil {
		return "no attempt of the workflow"
	}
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
			return (check.Testing() || check.ReviewsWork()) && slices.Contains(check.Attests, task.ID)
		}) {
			d.miss(KindAttestation, "the plan records no attesters for task %s", task.ID)
		}
	}
}

func reportSource(a *workflowstore.TaskAttempt, deciding workflowstore.DecidingReport) string {
	source := "attempt " + deciding.Attempt + ", report " + deciding.Receipt
	if a != nil && a.Report != nil && a.Report.Session != "" {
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
