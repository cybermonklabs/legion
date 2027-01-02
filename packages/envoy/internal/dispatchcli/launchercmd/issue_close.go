package launchercmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addIssueClose(program *clikit.Program, parent *cobra.Command, frame dispatchcli.Frame) {
	cmd := &cobra.Command{Use: "close KEY", Short: "Ask Legion to close an issue you own"}
	out := clikit.AddOutputFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, args []string) error { return runIssueClose(cmd, frame, out, args[0]) }
	inputFlags(cmd, "reason", "Reason for closing the issue")
	cmd.Flags().Bool("dry-run", false, "Print the planned request without sending it")
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Resource, Right: daemonRight, Source: "daemon",
		Description: "Ask Legion to close an issue after its work is merged and its required checks pass.",
		Input:       "Give KEY and --reason TEXT or --reason-file PATH. Use - for stdin.",
		Output:      "Legion's empty acknowledgement object, or the request preview on a dry run.",
		Fields:      []string{"method", "path", "body"},
		Errors:      "The issue or reason is invalid, or Legion cannot close the issue.",
		Authority:   "Legion checks the architect's process proof and ownership of the issue.",
		Flags:       map[string]clikit.FlagDetails{"reason": {FileForm: "reason-file"}},
		Arguments:   []clikit.Argument{{Name: "KEY", Binding: "issue", Required: true, Description: "Key of the issue to close."}},
		Examples:    []clikit.Example{{Command: "dispatch issue close DSP-3 --reason 'Work shipped' --dry-run", Class: "dry-run"}},
		Marks:       clikit.Marks{Writes: true}, Operation: "POST /legion/v1/roots/close",
		ExitCodes: []clikit.Exit{{Code: unknown, Meaning: "Legion may have accepted the close. Read the issue before trying again."}},
	})
}
