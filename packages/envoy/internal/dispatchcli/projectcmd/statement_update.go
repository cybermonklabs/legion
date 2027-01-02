package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func statementUpdate() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "update NODE", Short: "Change a spec statement.", Args: cobra.ExactArgs(1)}
	details := map[string]clikit.FlagDetails{}
	addNodeIssueFlag(cmd)
	addNodeTextFlags(cmd, "", "The statement's new words", details)
	cmd.Flags().String("under", "", "Move the statement under another source: "+nodeSources[requirementNode])
	cmd.Flags().StringArray("informed-by", nil, "Replace the whole informed-by list with these asks, comments, messages or constraints of the issue; needs --revision")
	addNodeRevisionFlag(cmd)
	d := nodeDeclaration(
		"Change one statement of an issue's spec: its --text, its --informed-by list, or its source with --under. "+
			"A change of the informed-by list replaces the whole list and needs --revision: dispatch read KEY --view conversation prints the node's revision beside its present list. "+
			"A change of the informed-by list alone leaves an accepted statement accepted. "+
			"Propose a first check of a new statement with dispatch statement create, and a check of this one with dispatch check create --serves NODE.",
		"Reads stdin when --text-file is -.",
		"Exit 2 before any request: a NODE that is no dispatch://requirement/<uuid>, a malformed --under or --informed-by, no edit, or --informed-by with no --revision. "+
			"Exit 1 with Dispatch's code and the next step in hint, such as NODE_CHANGED, NODE_GONE, NODE_NEEDS_SOURCE or ISSUE_CLOSED.",
		[]string{"dispatch statement update dispatch://requirement/f2e8b70e-c7da-4f0a-9ebc-ec88aaa47e62 --issue INFRA-3469 --text 'The queue keeps each message for 72 hours.'"},
		details)
	d.Arguments = nodeArgument(requirementNode, "change")
	d.RefusedFlags = refusedNodeFlags(cmd, "statement create", append([]string{firstCheckPrefix + "text", firstCheckPrefix + "text-file"}, checkFieldFlagNames(firstCheckPrefix)...)...)
	d.RefusedFlags["delete"] = "statement delete"
	return cmd, dispatchcli.Command{Tool: "dispatch_requirement", Run: runStatementUpdate, Declaration: d}
}
