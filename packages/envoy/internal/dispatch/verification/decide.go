package verification

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// The kinds of a counted record or a missing item.
const (
	KindDesignGate  = "design_gate"
	KindCheck       = "check"
	KindAttestation = "attestation"
	KindAcceptance  = "acceptance"
)

// PR is the pull request a decision is for: its repository (owner/name), number, the head it is
// decided at, a full commit SHA, and the head branch Dispatch stored for it.
type PR struct {
	Repo    string
	Number  int
	Head    string
	HeadRef string
}

// Decision is the decision for a pull request at a head (spec R25), with the source of each record
// it counted (spec R31). Pass holds when Missing is empty.
type Decision struct {
	Pass     bool      `json:"pass"`
	LegionPR bool      `json:"legion_pr"`
	Counted  []Record  `json:"counted"`
	Missing  []Missing `json:"missing"`
}

// Record is one record a decision counted. Commit is the commit the record is at. Source names who
// or what made it. Carried is set where the record counts at the head through an earlier commit.
// ResultID is the id of the check result that a check record counts; ID joins it to the check's id,
// and a block id can hold "/", so a reader takes the result from ResultID.
type Record struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	ResultID string `json:"result_id,omitempty"`
	Commit   string `json:"commit"`
	Source   string `json:"source"`
	Detail   string `json:"detail"`
	Carried  *Carry `json:"carried"`
}

// Carry names the earlier commit a counted record comes from: a check result an agent recorded at
// the head as carried from that commit.
type Carry struct {
	From string `json:"from"`
}

// Missing is one item a decision found missing.
type Missing struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

// Check is one before-merge check of the issue that applies to the pull request, as the merge gate
// reads it at the head. Pass is the gate's answer: a standing pass at the head. State and Reason
// are the check's standing answer and its reason. Results are the results its pass stands on.
type Check struct {
	ID      string
	Pass    bool
	State   string
	Reason  string
	Results []CheckResult
}

// CheckResult is one result a check's pass stands on. Source names its recording session and role,
// or the CI job and run. CarriedFrom is the earlier commit an agent's carry names, or "". A result
// whose issue the caller does not see gives its Commit alone, and its record is named by its check.
type CheckResult struct {
	ID          string
	Commit      string
	Source      string
	Detail      string
	CarriedFrom string
}

// Reader reads the records a decision is made of. Every read answers its error; Decide answers no
// decision where a read fails. Decide makes each read at most once.
type Reader interface {
	DesignGateOpen(ctx context.Context, issueKey string) (bool, error)
	Checks(ctx context.Context, issueKey string, pr PR) ([]Check, error)
	Steps(ctx context.Context, issueKey string) ([]workflowstore.StepRead, error)
	LegionPR(ctx context.Context, issueKey string, pr PR, steps []workflowstore.StepRead) (bool, error)
	Attestations(ctx context.Context, issueKey string) ([]workflowstore.Attestation, error)
	TaskWorkflow(ctx context.Context, issueKey string) (*workflowstore.TaskWorkflow, error)
}

// Decide decides pr at pr.Head for the issue (spec R25). pr is a Legion pull request where the
// reader's LegionPR, workflowstore.LegionPRAmong over the issue's step records, answers so: its
// head branch is the issue's Legion branch, a proven daemon run names it, or a task run names it (a
// launch placed on it or a report, in any state, whose result names it). On a Legion pull request
// Decide reads the task workflow once and decides from its plan; the design gate must stand open.
// Under a task plan it reads the task evidence the merge gate reads (TaskWorkflow.MergeEvidence),
// with no carry, so a report counts only at the head, and only where the merge gate counts it. A
// checking task's report other than an acceptance is missing where its attempt was made for another
// role or type than its task has now, where the attempt did not have as attested inputs the work
// its task attests now, or where the report or its launch names another pull request (spec R25: a
// run that names another pull request decides nothing for it). Only a testing or review task attests
// (spec R25 (2)), so only its report counts as an attestation; any other checking task's report that
// passes counts as a check. An acceptance task's report counts where its attempt was made for its
// task's role and type, neither it nor its launch names another pull request, and it or its launch
// names pr or, where neither names one, its attempt took an attempt of the task whose attempt binds
// pr as an input, directly or through the attempts it took: the inputs saved when it was made, not
// the plan read now, matched by task, so a later attempt of that task, such as a CI fix, keeps it.
// Each other acceptance report the gate counted is missing, whether or not another counts. A work
// task that no testing or review task attests is missing, and an acceptance task's report must
// accept the head: with none, an item says no acceptance names pr, and, where the gate decided the
// work and its acceptance fails, another says an acceptance task the gate needs has no standing
// pass. Under a plan of steps each task the pull request carries must hold a passing attestation of
// each of its attesters, and the daemon's acceptance must name the head. There an attestation record
// that names no pull request counts only where its task's daemon run names pr and its attesting
// run's step record names no other pull request. On any other pull request the assignee's
// acceptance must name the head. Each applicable before-merge check must hold a standing pass at
// the head. A record at another commit counts nothing. Each counted record names its source (spec
// R31). The description of GET /api/v2/verification in packages/contracts and the page
// dispatch-verification.md state this rule too: a change to it changes all three.
//
// Each read of r is its own statement, so one decision can join records of two moments: a pass
// read before it was retracted and an acceptance read after it arrived. A caller that only answers
// the decision, as GET /api/v2/verification does, stores nothing, and its next read decides again.
// A caller that stores or posts a decision must hold it by the merge gate's rule for a write
// (lockMergeEvidence in package api): take the locks of the owners of the decision's evidence, read
// the workflow again under them, and write only where TaskWorkflow.MergeEvidenceStands holds the
// decision's basis.
func Decide(ctx context.Context, r Reader, issueKey string, pr PR) (Decision, error) {
	d := decider{ctx: ctx, r: r, issue: issueKey, pr: pr}
	if err := d.classify(); err != nil {
		return Decision{}, err
	}
	steps := []func() error{d.checks, d.acceptance}
	if d.decision.LegionPR {
		steps = []func() error{d.designGate, d.checks, d.legionEvidence}
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return Decision{}, err
		}
	}
	d.decision.Pass = len(d.decision.Missing) == 0
	if d.decision.Counted == nil {
		d.decision.Counted = []Record{}
	}
	if d.decision.Missing == nil {
		d.decision.Missing = []Missing{}
	}
	return d.decision, nil
}

type decider struct {
	ctx      context.Context
	r        Reader
	issue    string
	pr       PR
	decision Decision
	steps    []workflowstore.StepRead
	workflow *workflowstore.TaskWorkflow
	own      []string
}

func (d *decider) classify() error {
	steps, err := d.r.Steps(d.ctx, d.issue)
	if err != nil {
		return err
	}
	d.steps = steps
	legion, err := d.r.LegionPR(d.ctx, d.issue, d.pr, steps)
	if err != nil {
		return err
	}
	if d.decision.LegionPR = legion; legion {
		d.workflow, err = d.r.TaskWorkflow(d.ctx, d.issue)
	}
	return err
}

func (d *decider) plan() *workflowstore.Plan {
	if d.workflow == nil {
		return nil
	}
	return d.workflow.Plan
}

func (d *decider) count(record Record) {
	d.decision.Counted = append(d.decision.Counted, record)
}

func (d *decider) miss(kind, format string, args ...any) {
	d.decision.Missing = append(d.decision.Missing, Missing{Kind: kind, Detail: fmt.Sprintf(format, args...)})
}

func (d *decider) head10() string {
	return short(d.pr.Head)
}

func (d *decider) designGate() error {
	open, err := d.r.DesignGateOpen(d.ctx, d.issue)
	if err != nil {
		return err
	}
	if !open {
		d.miss(KindDesignGate, "the design gate of %s is not open", d.issue)
		return nil
	}
	d.count(Record{Kind: KindDesignGate, ID: d.issue, Commit: d.pr.Head, Source: "the design gate the daemon published", Detail: "open"})
	return nil
}

func (d *decider) checks() error {
	checks, err := d.r.Checks(d.ctx, d.issue, d.pr)
	if err != nil {
		return err
	}
	for _, check := range checks {
		if !check.Pass {
			if check.State == "" {
				d.miss(KindCheck, "%s has no state at %s", check.ID, d.head10())
			} else {
				d.miss(KindCheck, "%s reads %s (%s) at %s", check.ID, check.State, check.Reason, d.head10())
			}
			continue
		}
		for _, result := range check.Results {
			record := Record{Kind: KindCheck, ID: check.ID, ResultID: result.ID, Commit: result.Commit, Source: result.Source, Detail: result.Detail}
			if result.ID != "" {
				record.ID += "/" + result.ID
			}
			if result.CarriedFrom != "" {
				record.Carried = &Carry{From: result.CarriedFrom}
			}
			d.count(record)
		}
	}
	return nil
}

func (d *decider) legionEvidence() error {
	plan := d.plan()
	if plan.TaskForm() {
		return d.taskEvidence()
	}
	if err := d.attestations(plan); err != nil {
		return err
	}
	return d.acceptance()
}

func (d *decider) attestations(plan *workflowstore.Plan) error {
	if plan == nil {
		d.miss(KindAttestation, "%s records no plan", d.issue)
		return nil
	}
	own := d.ownTasks(plan, d.steps)
	d.own = own
	if len(own) == 0 {
		d.miss(KindAttestation, "no run of plan generation %d names #%d", plan.Generation, d.pr.Number)
		return nil
	}
	carried, ok := d.carriedTasks(plan, own)
	if !ok {
		return nil
	}
	attestations, err := d.r.Attestations(d.ctx, d.issue)
	if err != nil {
		return err
	}
	sessions := make(map[string]string, len(d.steps))
	for _, step := range d.steps {
		sessions[step.ID] = step.Session
	}
	for _, task := range carried {
		if task.Attesters == nil {
			d.miss(KindAttestation, "the plan records no attesters for task %s", task.ID)
			continue
		}
		for _, attester := range *task.Attesters {
			d.attestation(plan, sessions, attestations, task.ID, attester)
		}
	}
	return nil
}

func (d *decider) ownTasks(plan *workflowstore.Plan, steps []workflowstore.StepRead) []string {
	named := map[string]bool{}
	for _, step := range steps {
		if step.Generation == plan.Generation && step.MadeByDaemon() && d.names(step.PullRequest) {
			named[step.Task] = true
		}
	}
	var own []string
	for _, task := range plan.Tasks {
		if named[task.ID] {
			own = append(own, task.ID)
		}
	}
	return own
}

func (d *decider) names(pull *workflowstore.StepPullRequest) bool {
	return pull != nil && pull.Number == d.pr.Number && strings.EqualFold(pull.Repo, d.pr.Repo)
}

func (d *decider) carriedTasks(plan *workflowstore.Plan, own []string) ([]workflowstore.PlanTask, bool) {
	byID := make(map[string]workflowstore.PlanTask, len(plan.Tasks))
	for _, task := range plan.Tasks {
		byID[task.ID] = task
	}
	seen := map[string]bool{}
	complete := true
	queue := slices.Clone(own)
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		task, ok := byID[id]
		if !ok {
			continue
		}
		if task.Needs == nil {
			d.miss(KindAttestation, "the plan records no needs for task %s", id)
			complete = false
			continue
		}
		queue = append(queue, *task.Needs...)
	}
	var carried []workflowstore.PlanTask
	for _, task := range plan.Tasks {
		if seen[task.ID] {
			carried = append(carried, task)
		}
	}
	return carried, complete
}

func (d *decider) attestation(plan *workflowstore.Plan, sessions map[string]string, attestations []workflowstore.Attestation, task string, attester workflowstore.PlanAttester) {
	var newest *workflowstore.Attestation
	for i := range attestations {
		a := &attestations[i]
		if a.Generation != plan.Generation || a.Task != task || a.Attester != attester.Task || a.Place != attester.Place || !d.countsFor(a) {
			continue
		}
		if newest == nil || newerAttestation(a, newest) {
			newest = a
		}
	}
	step := "step " + strconv.Itoa(attester.Place) + " of task " + attester.Task
	id := task + "/" + attester.Task + "." + strconv.Itoa(attester.Place)
	if newest == nil || attestedHead(newest) != d.pr.Head {
		d.miss(KindAttestation, "task %s: %s has no attestation record at %s", task, step, d.head10())
		return
	}
	if newest.Verdict != workflowstore.VerdictPass {
		d.miss(KindAttestation, "task %s: %s attested %s at %s", task, step, newest.Verdict, d.head10())
		return
	}
	source := "step " + newest.Step
	if session := sessions[newest.Step]; session != "" {
		source = "session " + session + " (step " + newest.Step + ")"
	}
	d.count(Record{Kind: KindAttestation, ID: id, Commit: attestedHead(newest), Source: source,
		Detail: fmt.Sprintf("task %s, %s, %s", task, step, newest.Verdict)})
}

func (d *decider) countsFor(a *workflowstore.Attestation) bool {
	if a.PullRequest != nil {
		return d.names(a.PullRequest) || !slices.Contains(d.own, a.Task) && d.taskOwns(a.Task, a.Generation, a.PullRequest)
	}
	attesterRead, taskNamesPR := false, false
	for _, step := range d.steps {
		if step.ID == a.Step {
			if step.PullRequest != nil && !d.names(step.PullRequest) {
				return false
			}
			attesterRead = true
		}
		taskNamesPR = taskNamesPR || step.Generation == a.Generation && step.Task == a.Task && step.MadeByDaemon() && d.names(step.PullRequest)
	}
	return attesterRead && taskNamesPR
}

func (d *decider) taskOwns(task string, generation int64, pull *workflowstore.StepPullRequest) bool {
	return slices.ContainsFunc(d.steps, func(step workflowstore.StepRead) bool {
		return step.Generation == generation && step.Task == task && step.MadeByDaemon() && step.PullRequest != nil &&
			step.PullRequest.Number == pull.Number && strings.EqualFold(step.PullRequest.Repo, pull.Repo)
	})
}

func attestedHead(a *workflowstore.Attestation) string {
	if a.PullRequest != nil {
		return a.ReadHead
	}
	return a.SourceHead
}

func newerAttestation(a, b *workflowstore.Attestation) bool {
	return cmp.Or(a.WrittenAt.Compare(b.WrittenAt), cmp.Compare(a.Attempt, b.Attempt), cmp.Compare(a.Entry, b.Entry)) > 0
}

func (d *decider) acceptance() error {
	step, found := workflowstore.AcceptanceOf(d.steps, d.decision.LegionPR, d.plan(), d.pr.Repo, d.pr.Number)
	if !found {
		d.miss(KindAcceptance, "no acceptance names #%d", d.pr.Number)
		return nil
	}
	commit, accepted := workflowstore.AcceptedCommit(step)
	if !accepted {
		d.miss(KindAcceptance, "the acceptance of #%d reads %s", d.pr.Number, orNone(step.Result))
		return nil
	}
	if commit != d.pr.Head {
		d.miss(KindAcceptance, "the acceptance of #%d is at %s, not at %s", d.pr.Number, short(commit), d.head10())
		return nil
	}
	source := step.MadeBy.Kind + " " + step.MadeBy.ID
	if step.Session != "" {
		source += ", acting through " + step.Session
	}
	d.count(Record{Kind: KindAcceptance, ID: step.ID, Commit: commit, Source: source,
		Detail: "role " + step.Role + ", " + step.Result})
	return nil
}

func short(commit string) string {
	if len(commit) > 10 {
		return commit[:10]
	}
	return commit
}

func orNone(value string) string {
	if value == "" {
		return "none"
	}
	return value
}
