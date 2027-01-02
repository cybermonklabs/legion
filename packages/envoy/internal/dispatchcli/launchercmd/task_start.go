package launchercmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

const taskRoute = "/api/internal/agents/{session_id}/task"

func addTaskStart(program *clikit.Program, parent *cobra.Command, frame dispatchcli.Frame) {
	cmd := &cobra.Command{Use: "start", Short: "Read the next task assigned to this agent"}
	out := clikit.AddOutputFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, _ []string) error { return runTaskStart(cmd, frame, out) }
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Composite, Right: workerRight, Source: "dispatch",
		Description: "Read the task from Dispatch and save its assignment for task report and task wait.",
		Input:       "No arguments or stdin.", Output: "The task text with any earlier launch notice. JSON includes the assignment and text.",
		Fields:    []string{"task", "text", "/task/issue", "/task/task_key", "/task/attempt", "/task/launch", "/task/binding_id", "/task/team_run", "/task/session", "/task/at", "/task/state"},
		Errors:    "No task is ready, the launch was taken, or the launcher or Dispatch could not supply the task.",
		Authority: "The launcher supplies the session. Dispatch checks the worker's own login against the assignment.",
		Examples:  []clikit.Example{{Command: "dispatch task start", Class: "fake"}},
		Operation: "GET " + taskRoute,
	})
}
