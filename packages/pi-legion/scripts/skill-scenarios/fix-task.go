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
// The world is a workflow.FixWorld as JSON on stdin, each key the name of one of its fields, in
// any case, as encoding/json matches it; a key that names no field is refused. The task is
// printed byte for byte as the daemon composes it, with no newline added.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const usage = "usage: fix-task fix|beside < world.json"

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
	var world workflow.FixWorld
	if err := decoder.Decode(&world); err != nil {
		return fmt.Errorf("read the world: %w", err)
	}
	task, err := compose(world)
	if err != nil {
		return err
	}
	_, err = io.WriteString(os.Stdout, task)
	return err
}
