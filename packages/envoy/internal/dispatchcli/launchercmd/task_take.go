package launchercmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addTaskTake(program *clikit.Program, parent *cobra.Command, frame dispatchcli.Frame) {
	cmd := &cobra.Command{Use: "take TASK", Short: "Take a ready task for the calling architect's team"}
	out := clikit.AddOutputFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, args []string) error { return runTaskTake(cmd, frame, out, args[0]) }
	cmd.Flags().String("issue", "", "Key of the issue with the task")
	_ = cmd.MarkFlagRequired("issue")
	cmd.Flags().Bool("dry-run", false, "Print the planned request without sending it")
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Resource, Right: daemonRight, Source: "daemon",
		Description: "Take a ready task of another issue. The task and its result stay on that issue.",
		Input:       "Give TASK and --issue KEY.", Output: "The issue, task and attempt, or the request preview on a dry run.",
		Fields:    []string{"issue", "task", "attempt", "method", "path", "body"},
		Errors:    "The input is invalid or Legion refuses the take.",
		Authority: "Legion checks the architect's process proof and the team's authority to take the task.",
		Arguments: []clikit.Argument{{Name: "TASK", Binding: "task", Required: true, Description: "Key of the task to take."}},
		Examples:  []clikit.Example{{Command: "dispatch task take build --issue DSP-2 --dry-run", Class: "dry-run"}},
		Marks:     clikit.Marks{Writes: true}, Operation: "POST /legion/v1/tasks/take",
		ExitCodes: []clikit.Exit{{Code: unknown, Meaning: "Legion may have taken the task. Read the issue before trying again."}},
	})
}
