// Fix-task is the skill-scenario rig's one reading of the tasks the Legion daemon gives in a world
// of fix-judge (rig.sh fix_prompt and beside_prompt): each is composed by the daemon module it is
// built in, the label's own (workflow.FixTask, workflow.BesideFixTask), for the world the request
// names, so the rig types no word of a task. It belongs to no module: rig.sh runs it with
// `go run -overlay` as a main inside the label's checkout's packages/daemon, the one place the
// daemon's internal packages can be imported from, as daemon-pane.ts runs daemon-pane.go. A label
// whose daemon module has neither function builds no task, and its run fails, naming them.
//
//	fix < world.json     prints the task the start of fix 1 tells the implementer
//	beside < world.json  prints the task the start of the step after the fix's tells its worker
//	                     while the fix runs, on the implementer's report
//
// The world is a fixWorld as JSON on stdin; a field it does not name is refused. The task is
// printed byte for byte as the daemon composes it, with no newline added.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const usage = "usage: fix-task fix|beside < world.json"

// fixWorld is the request: workflow.FixWorld, with the project's default steps as the words of a
// `default_steps` entry (plan.ParseSteps).
type fixWorld struct {
	Issue       string `json:"issue"`
	Title       string `json:"title"`
	Repository  string `json:"repository"`
	Generation  uint64 `json:"generation"`
	Workspace   string `json:"workspace"`
	Steps       string `json:"steps"`
	PullRequest int    `json:"pullRequest"`
	Check       string `json:"check"`
	Head        string `json:"head"`
	Case        string `json:"case"`
	Job         string `json:"job"`
	Page        string `json:"page"`
	Implemented int    `json:"implemented"`
}

func main() {
	compose := map[string]func(workflow.FixWorld) (string, error){"fix": workflow.FixTask, "beside": workflow.BesideFixTask}
	if len(os.Args) != 2 || compose[os.Args[1]] == nil {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err := printTask(compose[os.Args[1]]); err != nil {
		fmt.Fprintf(os.Stderr, "fix-task %s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
}

// printTask reads the world on stdin and prints the task compose gives it.
func printTask(compose func(workflow.FixWorld) (string, error)) error {
	decoder := json.NewDecoder(os.Stdin)
	decoder.DisallowUnknownFields()
	var req fixWorld
	if err := decoder.Decode(&req); err != nil {
		return fmt.Errorf("read the world: %w", err)
	}
	steps, err := plan.ParseSteps(req.Steps)
	if err != nil {
		return err
	}
	task, err := compose(workflow.FixWorld{Issue: req.Issue, Title: req.Title, Repository: req.Repository, Generation: req.Generation,
		Workspace: req.Workspace, Steps: steps, PullRequest: req.PullRequest, Check: req.Check, Head: req.Head, Case: req.Case,
		Job: req.Job, Page: req.Page, Implemented: req.Implemented})
	if err != nil {
		return err
	}
	_, err = io.WriteString(os.Stdout, task)
	return err
}
