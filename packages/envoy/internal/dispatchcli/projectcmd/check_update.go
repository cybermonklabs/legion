package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func checkUpdate() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "update NODE", Short: "Change a check.", Args: cobra.ExactArgs(1)}
	details := map[string]clikit.FlagDetails{}
	addNodeIssueFlag(cmd)
	cmd.Flags().StringArray("serves", nil, "Replace the list of statements the check proves with these dispatch://requirement/<uuid>; repeat it for each one")
	cmd.Flags().String("under", "", "Move the check under another source: "+nodeSources[checkNode])
	addNodeTextFlags(cmd, "", "The check's new words: what it does and what it shows", details)
	addCheckFieldFlags(cmd, "", details)
	addNodeRevisionFlag(cmd)
	d := nodeDeclaration(
		"Change one check of an issue's spec: its --text, its fields, its --serves list, or its source with --under. "+
			"Give --revision when you change the words or a field a person wrote.",
		"Reads stdin when one of --text-file and --negative-control-file is -; only one of them may read it.",
		"Exit 2 before any request: a NODE that is no dispatch://check/<uuid>, a --serves that is no dispatch://requirement/<uuid> or names one twice, a malformed --under, "+
			"--under a statement that --serves leaves out, no edit, or a value that a flag does not take. "+
			"Exit 1 with Dispatch's code and the next step in hint, such as NODE_CHANGED, NODE_GONE, NODE_NEEDS_SOURCE or ISSUE_CLOSED.",
		[]string{"dispatch check update dispatch://check/f2e8b70e-c7da-4f0a-9ebc-ec88aaa47e62 --issue INFRA-3469 --text 'The queue keeps each message for 72 hours.'"},
		details)
	d.Arguments = nodeArgument(checkNode, "change")
	d.RefusedFlags = map[string]string{"delete": "check delete"}
	return cmd, dispatchcli.Command{Tool: "dispatch_check", Run: runCheckUpdate, Declaration: d}
}
