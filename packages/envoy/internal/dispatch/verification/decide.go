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

// TaskEvidence is the merge gate's decision on a task-form plan's evidence for a pull request at a
// head (workflowstore.TaskWorkflow.MergeEvidence). Accepted is the owner's acceptance. Reports are
// the passing reports it counted, and Missing what it lacks.
type TaskEvidence struct {
	Accepted bool
	Reports  []workflowstore.DecidingReport
	Missing  []workflowstore.MissingEvidence
}

// Reader reads the records a decision is made of. Every read answers its error; Decide answers no
// decision where a read fails.
type Reader interface {
	// LegionPR reports whether pr is a Legion pull request of the issue (workflowstore.IsLegionPR).
	LegionPR(ctx context.Context, issueKey string, pr PR) (bool, error)
	// DesignGateOpen reports whether the issue's design gate stands open as the daemon publishes it.
	DesignGateOpen(ctx context.Context, issueKey string) (bool, error)
	// Checks answers the issue's before-merge checks that apply to pr, read at pr.Head.
	Checks(ctx context.Context, issueKey string, pr PR) ([]Check, error)
	// Plan answers the issue's newest plan, or nil.
	Plan(ctx context.Context, issueKey string) (*workflowstore.Plan, error)
	// TaskEvidence answers the task-form plan's evidence for pr at pr.Head.
	TaskEvidence(ctx context.Context, issueKey string, pr PR) (TaskEvidence, error)
	// Steps answers the issue's step records.
	Steps(ctx context.Context, issueKey string) ([]workflowstore.StepRead, error)
	// Attestations answers the issue's attestation records (workflowstore.IssueAttestations).
	Attestations(ctx context.Context, issueKey string) ([]workflowstore.Attestation, error)
	// Acceptance answers the newest acceptance of the kind pr requires (workflowstore.AcceptanceForPR).
	Acceptance(ctx context.Context, issueKey string, pr PR) (workflowstore.Step, bool, error)
}

// Decide decides pr at pr.Head for the issue (spec R25). On a Legion pull request the design gate
// must stand open, each task the pull request carries must hold a passing attestation of each of
// its attesters, and the daemon's acceptance must name the head; on any other the assignee's
// acceptance must. Each applicable before-merge check must hold a standing pass at the head. A
// record at another commit counts nothing. Each counted record names its source (spec R31).
func Decide(ctx context.Context, r Reader, issueKey string, pr PR) (Decision, error) {
	d := decider{ctx: ctx, r: r, issue: issueKey, pr: pr}
	var err error
	if d.decision.LegionPR, err = r.LegionPR(ctx, issueKey, pr); err != nil {
		return Decision{}, err
	}
	steps := []func() error{d.checks, d.acceptance}
	if d.decision.LegionPR {
		steps = []func() error{d.designGate, d.checks, d.attestations, d.acceptance}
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
	plan     *workflowstore.Plan
	planRead bool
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

func (d *decider) attestations() error {
	plan, err := d.readPlan()
	if err != nil {
		return err
	}
	if plan == nil {
		d.miss(KindAttestation, "%s records no plan", d.issue)
		return nil
	}
	if plan.TaskForm() {
		return d.taskEvidence()
	}
	steps, err := d.r.Steps(d.ctx, d.issue)
	if err != nil {
		return err
	}
	own := d.ownTasks(plan, steps)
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
	sessions := make(map[string]string, len(steps))
	for _, step := range steps {
		sessions[step.ID] = step.Session
	}
	for _, task := range carried {
		if task.Attesters == nil {
			d.miss(KindAttestation, "the plan records no attesters for task %s", task.ID)
			continue
		}
		for _, attester := range *task.Attesters {
			d.attestation(plan, steps, sessions, attestations, task.ID, attester)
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

func (d *decider) attestation(plan *workflowstore.Plan, steps []workflowstore.StepRead, sessions map[string]string, attestations []workflowstore.Attestation, task string, attester workflowstore.PlanAttester) {
	var newest *workflowstore.Attestation
	for i := range attestations {
		a := &attestations[i]
		if a.Generation != plan.Generation || a.Task != task || a.Attester != attester.Task || a.Place != attester.Place ||
			!d.countsFor(steps, a) {
			continue
		}
		if newest == nil || newerAttestation(a, newest) {
			newest = a
		}
	}
	id := task + "/" + attester.Task + "." + strconv.Itoa(attester.Place)
	if newest == nil || attestedHead(newest) != d.pr.Head {
		d.miss(KindAttestation, "task %s: step %d of task %s has no attestation at %s", task, attester.Place, attester.Task, d.head10())
		return
	}
	if newest.Verdict != workflowstore.VerdictPass {
		d.miss(KindAttestation, "task %s: step %d of task %s attested %s", task, attester.Place, attester.Task, newest.Verdict)
		return
	}
	source := "step " + newest.Step
	if session := sessions[newest.Step]; session != "" {
		source = "session " + session + " (step " + newest.Step + ")"
	}
	d.count(Record{Kind: KindAttestation, ID: id, Commit: attestedHead(newest), Source: source,
		Detail: fmt.Sprintf("task %s, step %d of task %s, %s", task, attester.Place, attester.Task, newest.Verdict)})
}

func (d *decider) countsFor(steps []workflowstore.StepRead, a *workflowstore.Attestation) bool {
	if a.PullRequest != nil {
		return d.names(a.PullRequest)
	}
	for _, step := range steps {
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

func (d *decider) taskEvidence() error {
	evidence, err := d.r.TaskEvidence(d.ctx, d.issue, d.pr)
	if err != nil {
		return err
	}
	for _, report := range evidence.Reports {
		if !report.Pass {
			continue
		}
		d.count(Record{Kind: KindAttestation, ID: report.Receipt, Commit: report.Commit,
			Source: "task " + report.Task + " attempt " + report.Attempt, Detail: "a standing pass of task " + report.Task})
	}
	for _, item := range workflowstore.ValidMissingEvidence(evidence.Missing) {
		d.miss(KindAttestation, "%s: expected %s, found %s", item.FailingName(), orNone(short(item.Expected)), orNone(short(item.Found)))
	}
	if !evidence.Accepted {
		d.miss(KindAcceptance, "the plan's acceptance of #%d does not stand at %s", d.pr.Number, d.head10())
	}
	return nil
}

func (d *decider) acceptance() error {
	if d.decision.LegionPR {
		plan, err := d.readPlan()
		if err != nil {
			return err
		}
		if plan != nil && plan.TaskForm() {
			return nil
		}
	}
	step, found, err := d.r.Acceptance(d.ctx, d.issue, d.pr)
	if err != nil {
		return err
	}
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
