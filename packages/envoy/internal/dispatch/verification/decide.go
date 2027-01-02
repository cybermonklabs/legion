package verification

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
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
// it counted (spec R31). Pass holds when Missing is empty. Retry, where set, names a missing item
// that a read which failed for now caused, such as the conflict worker's call or the base branch
// of a pull request that GitHub must be read again for: the decision lists the item, and a caller
// that stores or posts decisions must store and post nothing and decide again later (spec R27).
type Decision struct {
	Pass     bool      `json:"pass"`
	LegionPR bool      `json:"legion_pr"`
	Counted  []Record  `json:"counted"`
	Missing  []Missing `json:"missing"`
	Retry    string    `json:"-"`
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

// Carry names the earlier commit a counted record comes from and the answer that carries it (spec
// R31, R41): for an attestation or an acceptance, or a task's report, the conflict worker's answer
// for the range from that commit to the head (CarryForwardMergeOnly, CarryBaseMergesOnly); for a
// check result, the
// agent that recorded it at the head as carried from that commit (CarryAgent), which Dispatch
// stores in the result's carried_from and never reads from its observed text. A carried record is
// never a new attestation or acceptance.
type Carry struct {
	From   string `json:"from"`
	Answer string `json:"answer"`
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
	DesignGateOpen(ctx context.Context, issueKey string) (bool, error)
	Checks(ctx context.Context, issueKey string, pr PR) ([]Check, error)
	Steps(ctx context.Context, issueKey string) ([]workflowstore.StepRead, error)
	LegionPR(ctx context.Context, issueKey string, pr PR, steps []workflowstore.StepRead) (bool, error)
	Attestations(ctx context.Context, issueKey string) ([]workflowstore.Attestation, error)
	TaskWorkflow(ctx context.Context, issueKey string) (*workflowstore.TaskWorkflow, error)
	// CarryBase answers the base that a carry to pr.Head is read against, or why it is unread.
	CarryBase(ctx context.Context, pr PR) (Base, error)
	// Carries answers the conflict worker's answer for each range of pairs in repo against base,
	// in one call of conflicts.Client.ForwardMerges. A failed or refused call answers each pair
	// unread, with no error: an error is a read of Dispatch's own records that failed.
	Carries(ctx context.Context, repo, base string, pairs []conflicts.ForwardMergePair) (map[conflicts.ForwardMergePair]CarryAnswer, error)
}

// Decide decides pr at pr.Head for the issue (spec R25). pr is a Legion pull request where the
// reader's LegionPR, workflowstore.LegionPRAmong over the issue's step records, answers so: its
// head branch is the issue's Legion branch, a proven daemon run names it, or a task run names it (a
// launch placed on it or a report, in any state, whose result names it). On a Legion pull request
// Decide reads the task workflow once and decides from its plan; the design gate must stand open.
// Under a task plan it reads the task evidence the merge gate reads (TaskWorkflow.MergeEvidence),
// and counts a report only where the merge gate counts it: at the head, or at an earlier commit
// where the conflict worker's answer carries it to the head, a joined component's report included.
// It reads nothing from GitHub (spec R32), so it does not ask for the tree of the protected merge
// candidate that the gate compares with a joined delivery's components: that is the gate's read,
// and the worker's carry alone decides whether a component's report counts at the head (spec R41).
// Where the delivery report does not reach the head it still decides each other report, so each
// missing item is named (spec R25). A checking task's report other than an acceptance is missing
// where its attempt was made for another role or type than its task has now, where the attempt did
// not have as attested inputs the work its task attests now, or where the report or its launch
// names another pull request (spec R25: a run that names another pull request decides nothing for
// it), except a testing or review task's report on the own pull request of each task it attests,
// where each is an input of the work that binds pr: a task the work needs (spec R25 (2)). Only a
// testing or review task attests (spec R25 (2)), so only its report counts as an attestation; any
// other checking task's report that passes counts as a check at the head, and is missing at an
// earlier commit, since no check's pass is carried (spec R41). An acceptance task's report counts
// where its attempt was made for its task's role and type, neither it nor its launch names another
// pull request, and it or its launch names pr or, where neither names one and the report is at the
// head, its attempt took an attempt of the task whose attempt binds pr as an input, directly or
// through the attempts it took: the inputs saved when it was made, not the plan read now, matched
// by task, so a later attempt of that task, such as a CI fix, keeps it. Only an acceptance that
// names pr carries to a later head (spec R24 (3)). Each other acceptance report the gate counted is
// missing, whether or not another counts. A work task that no testing or review task attests is
// missing, and an acceptance task's report must accept the head: with none, an item says no
// acceptance names pr, and, where the gate decided the work and its acceptance fails, another says
// an acceptance task the gate needs has no standing pass. Under a plan of steps each task the pull
// request carries must hold a passing attestation of each of its attesters, and the daemon's
// acceptance must name the head. There an attestation record that names no pull request counts only
// where its task's daemon run names pr and its attesting run's step record names no other pull
// request. An attestation record that names another pull request counts only for a task that pr's
// own tasks need, is none of them, and has a daemon run that names that pull request: the needed
// task's own pull request (spec R25 (2)). On any other pull request the assignee's acceptance must
// name the head. An attestation at an earlier commit (its ReadHead where it names a pull request,
// else its SourceHead) and an acceptance of an earlier commit count at the head only where the
// conflict worker answers that merges of the base alone lead from that commit to the head (spec
// R41): Decide reads the base once (Reader.CarryBase) and asks one Carries call for every such
// range, reads an unread base, a failed call and an unread answer as no carry, and names each
// carried record's earlier commit and the worker's answer, never as a new record. Each applicable
// before-merge check must hold a standing pass at the head, and no check's pass is carried: a
// result an agent recorded at the head as carried from an earlier commit names that commit
// (CarryAgent). Any other record at another commit counts nothing. Each counted record names its
// source (spec R31). The description of GET /api/v2/verification in packages/contracts and the page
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
	steps := []func() error{d.checks, d.assigneeAcceptance}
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
	base     *Base
	answers  map[conflicts.ForwardMergePair]CarryAnswer
	// own is, under a plan of steps, the tasks whose daemon run names the pull request: their
	// attestations must name it, while a task they need may be attested on its own pull request.
	own map[string]bool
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
			record := Record{Kind: KindCheck, ID: check.ID, Commit: result.Commit, Source: result.Source, Detail: result.Detail}
			if result.CarriedFrom != "" {
				record.Carried = &Carry{From: result.CarriedFrom, Answer: CarryAgent}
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
	wanted, err := d.attestations(plan)
	if err != nil {
		return err
	}
	step, commit, accepted, refused := d.acceptance()
	var pairs []conflicts.ForwardMergePair
	for _, want := range wanted {
		for _, record := range want.records {
			if record.Verdict != workflowstore.VerdictPass {
				break
			}
			pairs = d.addPair(pairs, attestedHead(record))
		}
	}
	if accepted {
		pairs = d.addPair(pairs, commit)
	}
	if err := d.ask(pairs); err != nil {
		return err
	}
	sessions := make(map[string]string, len(d.steps))
	for _, step := range d.steps {
		sessions[step.ID] = step.Session
	}
	for _, want := range wanted {
		d.attestation(sessions, want)
	}
	d.judgeAcceptance(step, commit, accepted, refused)
	return nil
}

// wantedAttestation is the newest attestation record of one attester of one task that counts for
// the pull request, nil where there is none. noAttesters marks a task whose plan records no
// attesters, so its item keeps its place in task order.
type wantedAttestation struct {
	task        string
	attester    workflowstore.PlanAttester
	records     []*workflowstore.Attestation
	noAttesters bool
}

func (d *decider) attestations(plan *workflowstore.Plan) ([]wantedAttestation, error) {
	if plan == nil {
		d.miss(KindAttestation, "%s records no plan", d.issue)
		return nil, nil
	}
	own := d.ownTasks(plan, d.steps)
	d.own = make(map[string]bool, len(own))
	for _, task := range own {
		d.own[task] = true
	}
	if len(own) == 0 {
		d.miss(KindAttestation, "no run of plan generation %d names #%d", plan.Generation, d.pr.Number)
		return nil, nil
	}
	carried, ok := d.carriedTasks(plan, own)
	if !ok {
		return nil, nil
	}
	attestations, err := d.r.Attestations(d.ctx, d.issue)
	if err != nil {
		return nil, err
	}
	var wanted []wantedAttestation
	for _, task := range carried {
		if task.Attesters == nil {
			wanted = append(wanted, wantedAttestation{task: task.ID, noAttesters: true})
			continue
		}
		for _, attester := range *task.Attesters {
			wanted = append(wanted, wantedAttestation{task: task.ID, attester: attester,
				records: d.countingAttestations(plan, attestations, task.ID, attester)})
		}
	}
	return wanted, nil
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

func (d *decider) countingAttestations(plan *workflowstore.Plan, attestations []workflowstore.Attestation, task string, attester workflowstore.PlanAttester) []*workflowstore.Attestation {
	var records []*workflowstore.Attestation
	for i := range attestations {
		a := &attestations[i]
		if a.Generation == plan.Generation && a.Task == task && a.Attester == attester.Task && a.Place == attester.Place && d.countsFor(a) {
			records = append(records, a)
		}
	}
	slices.SortStableFunc(records, func(a, b *workflowstore.Attestation) int {
		switch {
		case newerAttestation(a, b):
			return -1
		case newerAttestation(b, a):
			return 1
		}
		return 0
	})
	return records
}

func (d *decider) attestation(sessions map[string]string, want wantedAttestation) {
	task, attester := want.task, want.attester
	if want.noAttesters {
		d.miss(KindAttestation, "the plan records no attesters for task %s", task)
		return
	}
	step := "step " + strconv.Itoa(attester.Place) + " of task " + attester.Task
	id := task + "/" + attester.Task + "." + strconv.Itoa(attester.Place)
	if len(want.records) == 0 {
		d.miss(KindAttestation, "task %s: %s has no attestation record at %s", task, step, d.head10())
		return
	}
	// R25 (2) asks for a passing attestation: the newest pass that reaches the head decides, past a
	// newer pass at a commit the head does not hold, and a newer failure still fails.
	var newest *workflowstore.Attestation
	var carried *Carry
	for _, record := range want.records {
		at := attestedHead(record)
		if record.Verdict != workflowstore.VerdictPass {
			d.miss(KindAttestation, "task %s: %s attested %s at %s", task, step, record.Verdict, short(at))
			return
		}
		if from, counts := d.carry(at); counts {
			newest, carried = record, from
			break
		}
	}
	if newest == nil {
		d.miss(KindAttestation, "task %s: %s: %s", task, step, d.noCarry("the attestation", attestedHead(want.records[0])))
		return
	}
	at := attestedHead(newest)
	// The source names the plan generation as well as the step, so a read of the stored decision
	// identifies the record after the plan changes (spec R31).
	source := "step " + newest.Step + ", plan generation " + strconv.FormatInt(newest.Generation, 10)
	if session := sessions[newest.Step]; session != "" {
		source = "session " + session + " (" + source + ")"
	}
	d.count(Record{Kind: KindAttestation, ID: id, Commit: at, Source: source,
		Detail: fmt.Sprintf("task %s, %s, %s", task, step, newest.Verdict), Carried: carried})
}

func (d *decider) countsFor(a *workflowstore.Attestation) bool {
	if a.PullRequest != nil {
		needed := d.namesNeededTasksPull(a)
		if !d.names(a.PullRequest) && !needed {
			return false
		}
		// The attesting run read its pull request's checks: one on a pull request that is neither
		// this one nor the needed task's own that the attestation names decides nothing (spec R25).
		for _, step := range d.steps {
			if step.ID == a.Step && step.PullRequest != nil && !d.names(step.PullRequest) &&
				!(needed && step.PullRequest.Number == a.PullRequest.Number && strings.EqualFold(step.PullRequest.Repo, a.PullRequest.Repo)) {
				return false
			}
		}
		return true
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

// namesNeededTasksPull reports whether a, an attestation of a task that the pull request's own tasks
// need but that is none of them, names that task's own pull request: one that a daemon run of the
// task in a's plan generation names. Such a task runs on its own pull request, and its attestation
// there counts for the pull request whose task needs it (spec R25 (2)). An own task's attestation
// must name the pull request itself, and a third pull request decides nothing.
func (d *decider) namesNeededTasksPull(a *workflowstore.Attestation) bool {
	if d.own[a.Task] {
		return false
	}
	for _, step := range d.steps {
		if step.Generation == a.Generation && step.Task == a.Task && step.MadeByDaemon() && step.PullRequest != nil &&
			step.PullRequest.Number == a.PullRequest.Number && strings.EqualFold(step.PullRequest.Repo, a.PullRequest.Repo) {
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

// acceptance reads the acceptance that pr needs: accepted reports whether its accepted commit is to
// be judged, and refused names why it is missing where none names pr or where it accepts nothing.
// The caller lists refused after the attestations' items, so the acceptance is read before the one
// carry read and listed last.
func (d *decider) acceptance() (step workflowstore.Step, commit string, accepted bool, refused string) {
	step, found := workflowstore.AcceptanceOf(d.steps, d.decision.LegionPR, d.plan(), d.pr.Repo, d.pr.Number)
	if !found {
		return step, "", false, fmt.Sprintf("no acceptance names #%d", d.pr.Number)
	}
	commit, accepted = workflowstore.AcceptedCommit(step)
	if !accepted {
		refused = fmt.Sprintf("the acceptance of #%d reads %s", d.pr.Number, orNone(step.Result))
	}
	return step, commit, accepted, refused
}

// assigneeAcceptance decides the acceptance off Legion: the assignee's acceptance of the head, or
// of an earlier commit that the worker's answer carries to the head.
func (d *decider) assigneeAcceptance() error {
	step, commit, accepted, refused := d.acceptance()
	if accepted {
		if err := d.ask(d.addPair(nil, commit)); err != nil {
			return err
		}
	}
	d.judgeAcceptance(step, commit, accepted, refused)
	return nil
}

// judgeAcceptance lists the acceptance's refusal, or counts it where it accepts the head or an
// earlier commit that the worker's answer carries there.
func (d *decider) judgeAcceptance(step workflowstore.Step, commit string, accepted bool, refused string) {
	switch {
	case refused != "":
		d.miss(KindAcceptance, "%s", refused)
	case accepted:
		d.countAcceptance(step, commit)
	}
}

func (d *decider) countAcceptance(step workflowstore.Step, commit string) {
	carried, counts := d.carry(commit)
	if !counts {
		d.miss(KindAcceptance, "%s", d.noCarry(fmt.Sprintf("the acceptance of #%d", d.pr.Number), commit))
		return
	}
	source := step.MadeBy.Kind + " " + step.MadeBy.ID
	if step.Session != "" {
		source += ", acting through " + step.Session
	}
	source += fmt.Sprintf(" (task %s, plan generation %d)", orNone(step.Task), step.Generation)
	d.count(Record{Kind: KindAcceptance, ID: step.ID, Commit: commit, Source: source,
		Detail: "role " + step.Role + ", " + step.Result, Carried: carried})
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
