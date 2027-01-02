package projectcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func checkDelete() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "delete NODE", Short: "Delete a check.", Args: cobra.ExactArgs(1)}
	addNodeIssueFlag(cmd)
	addNodeRevisionFlag(cmd)
	d := nodeDeclaration(
		"Delete one check of an issue's spec. "+
			"A session deletes only a proposal it wrote that a person never accepted; for any other check Dispatch refuses with DELETE_NOT_PERMITTED, and a person rejects it in the issue's Conversation tab.",
		"None. The command does not read stdin.",
		"Exit 2 before any request: a NODE that is no dispatch://check/<uuid>, or no issue. "+
			"Exit 1 with Dispatch's code and the next step in hint, such as DELETE_NOT_PERMITTED, NODE_CHANGED or ISSUE_CLOSED.",
		[]string{"dispatch check delete dispatch://check/f2e8b70e-c7da-4f0a-9ebc-ec88aaa47e62 --issue INFRA-3469"},
		nil)
	d.Arguments = nodeArgument(checkNode, "delete")
	d.RefusedFlags = refusedNodeFlags(cmd, "check update", append([]string{"text", "text-file", "serves", "under"}, checkFieldFlagNames("")...)...)
	return cmd, dispatchcli.Command{Tool: "dispatch_check", Run: runCheckDelete, Declaration: d}
}
