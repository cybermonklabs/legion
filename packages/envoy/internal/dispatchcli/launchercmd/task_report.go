package launchercmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

const reportRoute = "/api/v2/issues/{key}/runs/{run}/reports"

func addTaskReport(program *clikit.Program, parent *cobra.Command, frame dispatchcli.Frame) {
	cmd := &cobra.Command{Use: "report", Short: "Save and submit the current task's report"}
	out := clikit.AddOutputFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, _ []string) error { return runTaskReport(cmd, frame, out) }
	addReportFlags(cmd)
	parent.AddCommand(cmd)
	program.Declare(cmd, reportDeclaration("dispatch task report --body-file report.json"))
}

func addReportFlags(cmd *cobra.Command) {
	inputFlags(cmd, "body", "Report JSON")
	cmd.Flags().Bool("dry-run", false, "Check the invocation without saving or sending")
}

func reportDeclaration(example string) clikit.Declaration {
	return clikit.Declaration{
		Kind: clikit.Resource, Right: workerRight, Source: "dispatch",
		Description: "Save this launch's report, then submit it once. If Dispatch does not confirm it, the launcher can send the saved request again.",
		Input:       "Give --body JSON or --body-file PATH. Use - to read stdin.",
		Output:      "Dispatch's receipt on stdout. A pending report prints its key and end-of-turn guidance on stderr and exits 0.",
		Fields:      []string{"id", "issue", "run", "launch", "session", "handoff_id", "handoff_version", "status", "reason", "notice", "received_at", "summary", "verdict", "commit", "body", "return_to", "failed_tasks", "/failed_tasks/-", "pull_request", "/pull_request/repository", "/pull_request/number", "/pull_request/repository_id", "/pull_request/pull_id", "/pull_request/merge_commit", "rating", "rating_reason"},
		Errors:      "The launcher identity, task or report is invalid, the report cannot be saved, or Dispatch refuses it.",
		Authority:   "Dispatch admits the worker's own login for the started launch.",
		Flags:       map[string]clikit.FlagDetails{"body": {FileForm: "body-file"}},
		Examples:    []clikit.Example{{Command: example, Class: "fake"}},
		Marks:       clikit.Marks{Writes: true, Idempotent: true}, Operation: "PUT " + reportRoute,
	}
}
