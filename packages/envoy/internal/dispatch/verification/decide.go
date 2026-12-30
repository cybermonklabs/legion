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
type Record struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Commit  string `json:"commit"`
	Source  string `json:"source"`
	Detail  string `json:"detail"`
	Carried *Carry `json:"carried"`
}

// Carry names the earlier commit a counted record comes from. Answer is the conflict worker's
// answer that carried an attestation or an acceptance across merges of the base; it is empty for a
// check result an agent recorded at the head as carried from the earlier commit.
type Carry struct {
	From   string `json:"from"`
	Answer string `json:"answer,omitempty"`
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
// or the CI job and run. CarriedFrom is the earlier commit an agent's carry names, or "".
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
	// DesignGateOpen reports whether the issue's design gate stands open as the daemon publishes it.
	DesignGateOpen(ctx context.Context, issueKey string) (bool, error)
	// Checks answers the issue's before-merge checks that apply to pr, read at pr.Head.
	Checks(ctx context.Context, issueKey string, pr PR) ([]Check, error)
	// Plan answers the issue's newest plan, or nil.
	Plan(ctx context.Context, issueKey string) (*workflowstore.Plan, error)
	// Steps answers the issue's step records (workflowstore.IssueSteps).
	Steps(ctx context.Context, issueKey string) ([]workflowstore.StepRead, error)
	// Attestations answers the issue's attestation records (workflowstore.IssueAttestations).
	Attestations(ctx context.Context, issueKey string) ([]workflowstore.Attestation, error)
	// TaskWorkflow answers the issue's task workflow as the merge gate reads it.
	TaskWorkflow(ctx context.Context, issueKey string) (*workflowstore.TaskWorkflow, error)
}

// Decide decides pr at pr.Head for the issue (spec R25). pr is a Legion pull request where its head
// branch is the issue's Legion branch or a proven daemon run names it (workflowstore.LegionPROf), or
// where a task attempt's launch or report names it (attemptNames); one read of the step records
// decides that and the acceptance rule both. On a Legion pull request the design gate must stand
// open. Under a task plan the decision reads the task evidence the merge gate reads
// (taskEvidence). Under a plan of steps each task the pull request carries must hold a passing
// attestation of each of its attesters, and the daemon's acceptance must name the head. On any
// other pull request the assignee's acceptance must. Each applicable before-merge check must hold
// a standing pass at the head. A record at another commit counts nothing. Each counted record
// names its source (spec R31).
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
	ctx          context.Context
	r            Reader
	issue        string
	pr           PR
	decision     Decision
	steps        []workflowstore.StepRead
	plan         *workflowstore.Plan
	planRead     bool
	workflow     *workflowstore.TaskWorkflow
	workflowRead bool
}

// classify reads the step records once and decides whether pr is a Legion pull request. Where
// neither its branch nor a step record makes it one, it reads the task workflow: a task attempt is
// a run of the daemon too, and no step record names its pull request.
func (d *decider) classify() error {
	steps, err := d.r.Steps(d.ctx, d.issue)
	if err != nil {
		return err
	}
	d.steps = steps
	if d.decision.LegionPR = workflowstore.LegionPROf(steps, d.issue, d.pr.Repo, d.pr.Number, d.pr.HeadRef); d.decision.LegionPR {
		return nil
	}
	w, err := d.readWorkflow()
	if err != nil {
		return err
	}
	d.decision.LegionPR = attemptNames(w, d.pr)
	return nil
}

// attemptNames reports whether a task attempt of w names pr: the placement of one of its launches,
// or its reported pull request, in any plan generation and whether or not the attempt ended.
func attemptNames(w *workflowstore.TaskWorkflow, pr PR) bool {
	if w == nil {
		return false
	}
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if pull := workflowstore.ResultPullRequest(a); pull != nil && pull.Number == pr.Number && strings.EqualFold(pull.Repository, pr.Repo) {
			return true
		}
		for _, launch := range a.Launches {
			if place := launch.Placement; place != nil && place.PullRequest == pr.Number && strings.EqualFold(place.Repository, pr.Repo) {
				return true
			}
		}
	}
	return false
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
			record := Record{Kind: KindCheck, ID: check.ID, Commit: result.Commit, Source: result.Source, Detail: result.Detail}
			if result.CarriedFrom != "" {
				record.Carried = &Carry{From: result.CarriedFrom}
			}
			d.count(record)
		}
	}
	return nil
}

func (d *decider) readPlan() (*workflowstore.Plan, error) {
	if !d.planRead {
		plan, err := d.r.Plan(d.ctx, d.issue)
		if err != nil {
			return nil, err
		}
		d.plan, d.planRead = plan, true
	}
	return d.plan, nil
}

func (d *decider) readWorkflow() (*workflowstore.TaskWorkflow, error) {
	if !d.workflowRead {
		w, err := d.r.TaskWorkflow(d.ctx, d.issue)
		if err != nil {
			return nil, err
		}
		d.workflow, d.workflowRead = w, true
	}
	return d.workflow, nil
}

// legionEvidence decides a Legion pull request's attestations and acceptance: from the task
// evidence under a task plan, else from the attestation records and the daemon's acceptance.
func (d *decider) legionEvidence() error {
	plan, err := d.readPlan()
	if err != nil {
		return err
	}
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
		return d.names(a.PullRequest)
	}
	for _, step := range d.steps {
		if step.Generation == a.Generation && step.Task == a.Task && step.MadeByDaemon() && d.names(step.PullRequest) {
			return true
		}
	}
	return false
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

// acceptance counts the newest acceptance of the kind pr requires among the step records the
// decision read (workflowstore.AcceptanceOf): the daemon's of the newest plan's generation on a
// Legion pull request, else the assignee's.
func (d *decider) acceptance() error {
	var plan *workflowstore.Plan
	if d.decision.LegionPR {
		var err error
		if plan, err = d.readPlan(); err != nil {
			return err
		}
	}
	step, found := workflowstore.AcceptanceOf(d.steps, d.decision.LegionPR, plan, d.pr.Repo, d.pr.Number)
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
