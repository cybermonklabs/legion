package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func stepList() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "list", Short: "List an issue's steps.", Args: cobra.NoArgs}
	cmd.Flags().String("issue", "", readsIssueHelp)
	projectPageFlags(cmd, "tasks")
	return cmd, dispatchcli.Command{Tool: "dispatch_steps", Run: runStepList, Declaration: clikit.Declaration{
		Kind: clikit.List, Source: "dispatch",
		Description: "Read an issue's planned tasks and recorded Legion runs, one page of tasks at a time, including on closed issues. " +
			"The task total includes tasks that have not run. The report names the newest run's experiment and variant if available. " +
			"Tasks in the newest plan come first in plan order. Other tasks follow in the order they first ran. " +
			"A task line lists dependencies and planned steps with their state in that plan run. " +
			"A step is not started, running or marked with its latest result within that plan run. " +
			"For dependencies, `[]` means none and `-` means the plan did not record them. " +
			"Each run shows the step, kind, role, type, attempt, agent claim, last model, start, end and result. " +
			"Kind is step, retro or merge. Step numbers start at 1. A retrospective or merge uses step 0. " +
			"Attempts count from 1 for each task, step and kind. The last model to answer appears as provider/model. " +
			"Completed runs show passed, failed or stopped. An active run shows running for its end and result. " +
			"The `set` field shows the configured model. The `answered` field lists models, call counts and percentages. " +
			"That field shows `running` for an active run, `unknown` for unknown counts, or `none` if no model answered. " +
			"When known, the run shows its role profile, pull request and task head at the start and end. " +
			"Each commit prints as its first 10 characters. A CI fix ends with `fix of <check>`. Read its check ID as a JSON string if it is quoted. " +
			"A missing field shows `-`. An issue with no plan and no runs shows 0 steps in 0 tasks.",
		Input: "None. The command does not read stdin.",
		Output: "A line that counts the steps and tasks of the page, the newest run's experiment, then each task line and its runs. " +
			"A last line gives the offset of the next page when the issue has more tasks. " +
			"--json prints the page's tasks as {\"issue\", \"items\", \"total\"}, total counting every task of the issue; with --all, every task of the issue.",
		Fields:    []string{"task", "needs", "planned", "steps", "document"},
		Errors:    "Dispatch refused the read, for example ISSUE_NOT_FOUND for a missing issue, or could not be reached.",
		Authority: "Uses the caller's Dispatch credential and reads only issues it can see.",
		Examples: []clikit.Example{
			{Command: "dispatch step list --issue DSP-42", Class: "fake"},
			{Command: "dispatch step list --issue DSP-42 --all --json", Class: "fake"},
		},
	}}
}
