package run

import (
	"fmt"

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
)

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
	// On names the events that start it.
	On []string
	// Inputs and Secrets are a reusable workflow's workflow_call inputs and secrets.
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
	// Strategy is the job's strategy block as written: its matrix is expanded at run time.
	Strategy *yaml.Node
	// Services names the job's service containers.
	Services []string
	// Container is the job's container image, or "".
	Container string
	// Uses is the reusable workflow the job calls, With its inputs and Called that workflow.
	Uses    string
	With    map[string]string
	Secrets map[string]string
	Called  *Workflow
	Steps   []*Step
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
