package run

import (
	"fmt"
	"time"

	"gopkg.in/yaml.v3"
)

// Class is what a CI step is to the prepush command: a verdict it runs, the preparation a verdict
// needs, the join of work started before it, or a step outside its scope, with the reason.
type Class string

// The classes a step's `# prepush:` marker names.
const (
	ClassCheck      Class = "check"
	ClassPrepare    Class = "prepare"
	ClassCompletion Class = "completion"
	ClassOutOfScope Class = "out-of-scope"
	// ClassCIOnly is a check that reads GitHub state that exists only after the push (a pull
	// request's title, the queue's pull requests): a local run does not run it, and names it.
	ClassCIOnly Class = "ci-only"
)

// Runs reports whether a local run runs a step of this marker: a check, a preparation or a
// completion.
func (m Marker) Runs() bool {
	return m.Class == ClassCheck || m.Class == ClassPrepare || m.Class == ClassCompletion
}

// Marker is a step's classification: its class and, for an out-of-scope step, why.
type Marker struct {
	Class  Class
	Reason string
}

func (m Marker) String() string {
	if m.Reason != "" {
		return string(m.Class) + ": " + m.Reason
	}
	return string(m.Class)
}

// CIPlan is CI as its definitions read: every workflow a pull request reaches, each with its jobs
// and their steps, the local actions those steps call, and the inventory of every step's class.
type CIPlan struct {
	// Root is the tree the definitions were read from.
	Root string
	// Sources is the SHA-256 of every file read, by repository-relative slash path.
	Sources map[string]string
	// Roots are the workflows a pull request or a merge group starts, in path order.
	Roots []*Workflow
	// Workflows holds every reachable workflow by path.
	Workflows map[string]*Workflow
	// Actions holds every reachable local action by its `uses:` path.
	Actions map[string]*Action
	// Steps is the inventory: every step of every reachable workflow and local action, each once,
	// in the order the files were read.
	Steps []*Step
	// Unclassified names each step LoadWithOverlay found no class for.
	Unclassified []string
}

// Job is the job of file named id, or nil.
func (p CIPlan) Job(file, id string) *Job {
	w := p.Workflows[file]
	if w == nil {
		return nil
	}
	for _, j := range w.Jobs {
		if j.ID == id {
			return j
		}
	}
	return nil
}

// Workflow is one workflow file.
type Workflow struct {
	Path string
	Name string
	// On names the events that start it, and Triggers each event's filters.
	On       []string
	Triggers map[string]Trigger
	// Inputs are a reusable workflow's workflow_call inputs.
	Inputs   map[string]Input
	Env      map[string]string
	Defaults Defaults
	Jobs     []*Job
}

// Input is one input of a reusable workflow or a local action.
type Input struct {
	Default  string
	Required bool
	Type     string
}

// Defaults is a workflow's or a job's defaults.run.
type Defaults struct {
	Shell            string
	WorkingDirectory string
}

// Job is one job of a workflow: steps it runs, or a reusable workflow it calls.
type Job struct {
	Workflow *Workflow
	ID       string
	Name     string
	Line     int
	If       string
	Needs    []string
	RunsOn   string
	Env      map[string]string
	Defaults Defaults
	// Outputs maps each output to its expression.
	Outputs         map[string]string
	ContinueOnError string
	TimeoutMinutes  string
	// Strategy is the job's strategy block as written; a job with one is refused as incomplete.
	Strategy *yaml.Node
	// Services names the job's service containers.
	Services []string
	// Container is the job's container image, or "".
	Container string
	// Uses is the reusable workflow the job calls, With its inputs and Called that workflow.
	Uses    string
	With    map[string]string
	Secrets map[string]string
	// SecretsInherit is `secrets: inherit`.
	SecretsInherit bool
	Called         *Workflow
	Steps          []*Step
}

// Trigger is one event's filters in a workflow's `on:`.
type Trigger struct {
	Types, Branches, BranchesIgnore, Paths, PathsIgnore []string
}

// Step is one step of a job or of a local action.
type Step struct {
	// Identity is the step's unique name: <file>#<job>/<id or #index> for a job's step,
	// <file>#<id or #index> for an action's.
	Identity string
	File     string
	Line     int
	// Job is the job's id, or "" for an action's step.
	Job    string
	Index  int
	Marker Marker

	ID               string
	Name             string
	If               string
	Uses             string
	With             map[string]string
	Run              string
	Shell            string
	WorkingDirectory string
	Env              map[string]string
	ContinueOnError  string
	TimeoutMinutes   string
	// Action is the local action Uses names, expanded.
	Action *Action
}

// Display is how a refusal names the step: its job (if any) and its name, id or index.
func (s *Step) Display() string {
	label := s.Name
	if label == "" {
		label = s.ID
	}
	if label == "" {
		label = fmt.Sprintf("#%d", s.Index)
	}
	if s.Job == "" {
		return label
	}
	return s.Job + "/" + label
}

// Action is one local composite action.
type Action struct {
	Path    string
	File    string
	Name    string
	Inputs  map[string]Input
	Outputs map[string]string
	Steps   []*Step
}

// CISelection is what the run checks and the context it reads: the branch head H, the fetched
// target T, their merge base M, the checked merge C and its tree, and the pull request event
// built over them. Contexts is the base every expression of the run reads.
type CISelection struct {
	Head, TargetRef, Target, MergeBase, Merge, TreeID string
	// Event and Action are github.event_name and the payload's action; PullRequest is the pull
	// request's number, 0 before one exists, and Labels its labels.
	Event, Action string
	PullRequest   int
	Labels        []string
	Contexts      Contexts `json:"-"`
}

// Filters is what the changes job's paths filter decided, and what the run read from it.
type Filters struct {
	// Verdicts is the paths filter's own output for each filter, before any lane term.
	Verdicts map[string]string
	// Changes is the changes job's outputs as CI's expressions compute them.
	Changes map[string]string
	// Rewritten names each changes output the lane rewrite read as its raw filter verdict.
	Rewritten map[string]string
	// Generation is "" when the filters were computed, else why they fell open (every filter
	// selecting everything), which leaves the run's verdict incomplete.
	Generation string
}

// The statuses of a step's result.
const (
	StepPassed        = "passed"
	StepFailed        = "failed"
	StepNotApplicable = "not applicable"
	StepIncomplete    = "incomplete"
	// StepCIOnly is a check that reads GitHub state that exists only after the push: CI alone
	// judges it, so the run names it and passes nothing for it.
	StepCIOnly = "CI-only"
	// StepSelected is a step a select-only run's conditions select, which it does not run.
	StepSelected = "selected"
)

// StepResult is one step's result: what it is, where CI defines it, the command it ran and how
// it ended.
type StepResult struct {
	Identity string `json:"identity"`
	// Index is the step's place in its job's steps, from 0, or -1 for a step of a local action:
	// CI's record of the job numbers its steps from 1, "Set up job" first.
	Index    int    `json:"index"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Job      string `json:"job"`
	Name     string `json:"name"`
	Class    string `json:"class"`
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"`
	Advisory bool   `json:"advisory,omitempty"`
	// SelectedBy is "ci" when CI's own conditions select the step, "lane" when only the lane
	// rewrite does.
	SelectedBy string            `json:"selected_by,omitempty"`
	Command    string            `json:"command,omitempty"`
	Dir        string            `json:"dir,omitempty"`
	ExitCode   *int              `json:"exit_code,omitempty"`
	Started    time.Time         `json:"started,omitzero"`
	Finished   time.Time         `json:"finished,omitzero"`
	Seconds    float64           `json:"seconds,omitempty"`
	Log        string            `json:"log,omitempty"`
	Tools      map[string]string `json:"tools,omitempty"`
}

// CIResult is one run: its inputs, every step's result and the verdict.
type CIResult struct {
	Selection CISelection  `json:"selection"`
	Filters   Filters      `json:"filters"`
	Steps     []StepResult `json:"steps"`
	Started   time.Time    `json:"started"`
	Finished  time.Time    `json:"finished"`
	// Verdict is passed, failed or incomplete; Reasons say why it is not passed.
	Verdict string   `json:"verdict"`
	Reasons []string `json:"reasons,omitempty"`
	// Notes say what the run could not read that decides no verdict, and Logs where its step
	// logs are.
	Notes []string `json:"notes,omitempty"`
	Logs  string   `json:"logs,omitempty"`
	// HostTools is the version of each host prerequisite the run's steps used.
	HostTools map[string]string `json:"host_tools,omitempty"`
}
