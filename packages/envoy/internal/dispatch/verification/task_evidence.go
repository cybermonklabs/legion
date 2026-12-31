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
		if task.Role == workflowstore.RoleAcceptance {
			// The merge gate counted this report by its own rule (MergeEvidence): the decision only
			// refuses more. The report counts where it or its launch names pr, or, where neither
			// names a pull request, where its attempt took the work that binds pr.
			switch {
			case !made:
				refusedAcceptances = append(refusedAcceptances, fmt.Sprintf("task %s (acceptance): report %s was made for %s", task.ID, deciding.Receipt, madeFor(a)))
			case elsewhere != nil:
				refusedAcceptances = append(refusedAcceptances, fmt.Sprintf("task %s (acceptance): report %s names %s#%d, not #%d", task.ID, deciding.Receipt,
					elsewhere.Repository, elsewhere.Number, d.pr.Number))
			case d.namedHere(named) || d.launchedHere(a, deciding.Launch) || named == nil && d.took(a, decided.Producer):
				record.Kind, record.Detail = KindAcceptance, "task "+task.ID+" (acceptance): pass"
				acceptances = append(acceptances, record)
			default:
				refusedAcceptances = append(refusedAcceptances, fmt.Sprintf("task %s (acceptance): report %s names no pull request, and its attempt took no attempt of the work that binds #%d",
					task.ID, deciding.Receipt, d.pr.Number))
			}
			continue
		}
		// Any other checking report the gate counted is refused where its attempt was made for
		// another role or type, did not attest the work its task attests now, or names another pull
		// request; only an attester's report counts, as an attestation.
		role := cmp.Or(task.Role, task.Type)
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
		case attester(*task):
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
	// Each acceptance report the gate counted and the decision refuses is missing, whether or not
	// another counts, and each one the decision counts is counted, whether or not the gate's
	// acceptance passes.
	for _, detail := range refusedAcceptances {
		d.miss(KindAcceptance, "%s", detail)
	}
	switch {
	case len(acceptances) == 0:
		d.miss(KindAcceptance, "no acceptance names #%d: no standing report of an acceptance task accepts it at %s", d.pr.Number, d.head10())
	case !decided.Accepted:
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

// launchedHere reports whether the launch that made the report is placed on pr.
func (d *decider) launchedHere(a *workflowstore.TaskAttempt, launch uint64) bool {
	return slices.ContainsFunc(a.Launches, func(made workflowstore.AttemptLaunch) bool {
		return uint64(made.Number) == launch && made.Placement != nil &&
			d.namedHere(&report.ResultPullRequest{Repository: made.Placement.Repository, Number: made.Placement.PullRequest})
	})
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

// attester reports whether task attests the work it names: a testing or review task (spec R25
// (2)). An acceptance task attests nothing, whatever its type and attests say.
func attester(task workflowstore.PlanTask) bool {
	return task.Role != workflowstore.RoleAcceptance && (task.Testing() || task.ReviewsWork())
}

// took reports whether attempt a took work, the attempt of the work that binds the pull request,
// as an input, directly or through the attempts it took. Inputs are saved when an attempt is made,
// so a later plan edit gives a report no new subject.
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
			if edge.Attempt == work.ID {
				return true
			}
			if input := d.workflow.Attempt(edge.Attempt); input != nil && !seen[edge.Attempt] {
				seen[edge.Attempt] = true
				next = append(next, input)
			}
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
