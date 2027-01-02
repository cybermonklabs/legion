package projectcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func statementDelete() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "delete NODE", Short: "Delete a spec statement.", Args: cobra.ExactArgs(1)}
	addNodeIssueFlag(cmd)
	addNodeRevisionFlag(cmd)
	d := nodeDeclaration(
		"Delete one statement of an issue's spec. "+
			"A session deletes only a proposal it wrote that a person never accepted; for any other statement Dispatch refuses with DELETE_NOT_PERMITTED, and a person rejects it in the issue's Conversation tab. "+
			"Dispatch refuses with REQUIREMENT_HAS_CHECKS while a check serves this statement alone.",
		"None. The command does not read stdin.",
		"Exit 2 before any request: a NODE that is no dispatch://requirement/<uuid>, or no issue. "+
			"Exit 1 with Dispatch's code and the next step in hint, such as DELETE_NOT_PERMITTED, REQUIREMENT_HAS_CHECKS, NODE_CHANGED or ISSUE_CLOSED.",
		[]string{"dispatch statement delete dispatch://requirement/f2e8b70e-c7da-4f0a-9ebc-ec88aaa47e62 --issue INFRA-3469"},
		nil)
	d.Arguments = nodeArgument(requirementNode, "delete")
	d.RefusedFlags = refusedNodeFlags(cmd, "statement update", "text", "text-file", "under", "informed-by")
	return cmd, dispatchcli.Command{Tool: "dispatch_requirement", Run: runStatementDelete, Declaration: d}
}
