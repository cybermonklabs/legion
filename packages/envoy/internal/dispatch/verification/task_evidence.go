package verification

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// noCarry answers TaskWorkflow.MergeEvidence's revision questions with no conflict worker or GitHub
// read: no report at another commit carries to the head across merges of the base, no joined head
// keeps a component reviewed before the join, and no merge candidate holds the joined scopes. So a
// report counts only at the head itself, and a joined input whose components were checked before
// the join stays missing until the decision reads the conflict worker's carry (R41).
type noCarry struct{}

func (noCarry) Carries(context.Context, string, string) (bool, error) { return false, nil }

func (noCarry) JoinedContains(context.Context, string, string, string) (bool, error) {
	return false, nil
}

func (noCarry) JoinedTree(context.Context, string, string, []workflowstore.JoinedContentScope) (string, error) {
	return "", nil
}

// taskEvidence decides a Legion pull request under a task plan from the task evidence the merge
// gate reads: the issue's task workflow and its one R24 decision, TaskWorkflow.MergeEvidence, read
// with noCarry. No step or attestation record is written for a task plan. Each report that
// decision counted as a pass at the head counts here with its attempt, report and session: a
// testing or review task's report as an attestation, an acceptance task's report as the
// acceptance. Each item of evidence it found missing is a missing attestation. Two rules hold the
// decision tighter than the gate: a work task that no testing or review task of the plan attests
// is missing (R25 (2)), whatever the plan's group waives, and the acceptance stands only where a
// counted report of an acceptance task accepts the head (R25 (3)), where the gate reads a plan
// with no acceptance task as accepted.
func (d *decider) taskEvidence() error {
	w, err := d.readWorkflow()
	if err != nil {
		return err
	}
	if w == nil || !w.Plan.TaskForm() {
		d.miss(KindAttestation, "%s holds no task workflow of its task plan", d.issue)
		d.miss(KindAcceptance, "no acceptance of #%d counts at %s", d.pr.Number, d.head10())
		return nil
	}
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
		record := Record{ID: deciding.Receipt, Commit: deciding.Commit, Source: reportSource(w, deciding)}
		if task.Role == workflowstore.RoleAcceptance {
			record.Kind, record.Detail = KindAcceptance, "task "+task.ID+" (acceptance): pass"
			acceptances = append(acceptances, record)
			continue
		}
		record.Kind, record.Detail = KindAttestation, "task "+task.ID+" ("+cmp.Or(task.Role, task.Type)+") attests "+strings.Join(task.Attests, ", ")+": pass"
		d.count(record)
	}
	for _, item := range workflowstore.ValidMissingEvidence(decided.Missing) {
		d.miss(KindAttestation, "%s", evidenceDetail(w, item))
	}
	if decided.Producer != nil {
		d.unattestedWork(w, decided.Producer)
	}
	switch {
	case decided.Producer == nil:
		d.miss(KindAcceptance, "no acceptance of #%d counts at %s while no task binds it", d.pr.Number, d.head10())
	case !decided.Accepted:
		d.miss(KindAcceptance, "an acceptance task of the plan holds no standing pass of #%d at %s", d.pr.Number, d.head10())
	case len(acceptances) == 0:
		d.miss(KindAcceptance, "no report of an acceptance task accepts #%d at %s", d.pr.Number, d.head10())
	default:
		for _, record := range acceptances {
			d.count(record)
		}
	}
	return nil
}

// unattestedWork names each work task the pull request carries that no testing or review task of
// the plan attests.
func (d *decider) unattestedWork(w *workflowstore.TaskWorkflow, producer *workflowstore.TaskAttempt) {
	contributors := w.MergeContributors(producer)
	for _, task := range w.Plan.Tasks {
		input := contributors[task.TaskKey()]
		if input == nil || !workflowstore.PlanTask(input.Definition).ProducesWork() {
			continue
		}
		if !slices.ContainsFunc(w.Plan.Tasks, func(check workflowstore.PlanTask) bool {
			return check.Checking() && check.Role != workflowstore.RoleAcceptance && slices.Contains(check.Attests, task.ID)
		}) {
			d.miss(KindAttestation, "the plan records no attesters for task %s", task.ID)
		}
	}
}

// reportSource names the session that filed a counted report, its attempt and the report.
func reportSource(w *workflowstore.TaskWorkflow, deciding workflowstore.DecidingReport) string {
	source := "attempt " + deciding.Attempt + ", report " + deciding.Receipt
	if a := w.Attempt(deciding.Attempt); a != nil && a.Report != nil && a.Report.Session != "" {
		return "session " + a.Report.Session + " (" + source + ")"
	}
	return source
}

// evidenceDetail names one item of missing task evidence by the merge gate's word for it
// (FailingName), the plan id of the task it names, and the revision it needs and the one found.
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
