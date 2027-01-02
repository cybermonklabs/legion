package launchercmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

const waitRoute = "/api/v2/issues/{key}/workflow/waits/{id}"

func addTaskWait(program *clikit.Program, parent *cobra.Command, frame dispatchcli.Frame) {
	cmd := &cobra.Command{Use: "wait", Short: "Save what the current task is waiting for"}
	out := clikit.AddOutputFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, _ []string) error { return runTaskWait(cmd, frame, out) }
	inputFlags(cmd, "body", "JSON with waiting_on, wake_at and own_job")
	cmd.Flags().String("waiting-on", "", "What the task is waiting for")
	cmd.Flags().String("wake-at", "", "The wait deadline in RFC 3339 format")
	cmd.Flags().Bool("own-job", false, "The wait is for this agent's own job")
	cmd.Flags().Bool("no-own-job", false, "The wait is for something other than this agent's job")
	cmd.Flags().Bool("dry-run", false, "Check the invocation without saving or sending")
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Resource, Right: workerRight, Source: "dispatch",
		Description: "Save a wait for the started launch, notify the launcher and send the wait to Dispatch once.",
		Input:       "Give --body JSON or --body-file PATH, or give --waiting-on TEXT --wake-at TIME with --own-job or --no-own-job.",
		Output:      "Dispatch's wait receipt on stdout. A pending wait prints its key and end-of-turn guidance on stderr and exits 0.",
		Fields:      []string{"id", "key", "kind", "state", "task_wait", "deadline", "/task_wait/waiting_on", "/task_wait/wake_at", "/task_wait/own_job"},
		Errors:      "The wait or task is invalid, the request cannot be saved, or the launcher or Dispatch refuses the wait.",
		Authority:   "The launcher names the calling session. Dispatch checks the worker's own login for the assignment.",
		Flags:       map[string]clikit.FlagDetails{"body": {FileForm: "body-file"}},
		Examples:    []clikit.Example{{Command: "dispatch task wait --waiting-on 'the build' --wake-at 2030-01-01T00:00:00Z --own-job", Class: "fake"}},
		Marks:       clikit.Marks{Writes: true, Idempotent: true}, Operation: "PUT " + waitRoute,
	})
}
