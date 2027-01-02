package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func checkCreate() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "create", Short: "Create a check that serves statements.", Args: cobra.NoArgs}
	details := map[string]clikit.FlagDetails{}
	addNodeIssueFlag(cmd)
	cmd.Flags().StringArray("serves", nil, "A dispatch://requirement/<uuid> the check proves; repeat it for each one")
	cmd.Flags().String("under", "", "The source the check stands under, when not the first statement it serves: "+nodeSources[checkNode])
	addNodeTextFlags(cmd, "", "What the check does and what it shows", details)
	addCheckFieldFlags(cmd, "", details)
	d := nodeDeclaration(
		"Propose one check that proves statements of an issue's spec. "+
			"--serves names each statement it proves; the check stands under the first one, "+
			"unless --under names another source on this issue: "+nodeSourceHelp+", or a statement it serves. "+
			"A before_merge check, the default --when, needs --negative-control, the change that must make the check fail: "+
			"without it Dispatch refuses with 400 NEGATIVE_CONTROL_REQUIRED.",
		"Reads stdin when one of --text-file and --negative-control-file is -; only one of them may read it.",
		"Exit 2 before any request: a --serves that is no dispatch://requirement/<uuid> or names one twice, a malformed --under, --under a statement that --serves does not name, "+
			"a missing --text or --serves, a before_merge check with no --negative-control, or a value that a flag does not take. "+
			"Exit 1 with Dispatch's code and the next step in hint, such as NODE_NEEDS_SOURCE, NEGATIVE_CONTROL_REQUIRED or ISSUE_CLOSED.",
		[]string{"dispatch check create --issue INFRA-3469 --serves dispatch://requirement/f2e8b70e-c7da-4f0a-9ebc-ec88aaa47e62 --text 'Verify that the queue keeps a message for 72 hours.' --negative-control 'Reduce the retention period to 24 hours.'"},
		details)
	return cmd, dispatchcli.Command{Tool: "dispatch_check", Run: runCheckCreate, Declaration: d}
}
