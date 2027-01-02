package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func statementCreate() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "create", Short: "Create a spec statement.", Args: cobra.NoArgs}
	details := map[string]clikit.FlagDetails{}
	addNodeIssueFlag(cmd)
	cmd.Flags().String("under", "", "The source the statement stands under: "+nodeSources[requirementNode])
	addNodeTextFlags(cmd, "", "The statement: one decision, in the person's terms", details)
	cmd.Flags().StringArray("informed-by", nil, "An ask, comment, message or constraint of this issue, other than the source, that informed the statement; repeat it for each one")
	addNodeTextFlags(cmd, firstCheckPrefix, "Propose the statement's first check in the same write: what the check does and what it shows", details)
	addCheckFieldFlags(cmd, firstCheckPrefix, details)
	d := nodeDeclaration(
		"Propose one statement of an issue's spec, under the exchange with a person that decided it. "+
			"--under names that source on this issue: "+nodeSourceHelp+". "+
			"Dispatch refuses any other parent with 400 NODE_NEEDS_SOURCE: ask the person first with dispatch ask create, then write the statement under the answer. "+
			"Name with --informed-by each other ask, comment, message or constraint of the issue that also informed the statement; it never replaces --under. "+
			"With --check-text and the other --check-<flag> flags, each a flag of dispatch check create, propose its first check in the same write; a refused check writes no statement. "+
			"The stored kind, the document block and the API fields keep the name requirement.",
		"Reads stdin when one of --text-file, --check-text-file and --check-negative-control-file is -; only one of them may read it.",
		"Exit 2 before any request: a malformed --under or --informed-by, a missing --text or --under, a first check with no --check-text, "+
			"a before_merge first check with no --check-negative-control, or a --check-<flag> value that the flag does not take. "+
			"Exit 1 with Dispatch's code and the next step in hint, such as NODE_NEEDS_SOURCE, NEGATIVE_CONTROL_REQUIRED, INFORMED_BY_UNREADABLE or ISSUE_CLOSED.",
		[]string{"dispatch statement create --issue INFRA-3469 --under dispatch://INFRA-3469/ask/f2e8b70e-c7da-4f0a-9ebc-ec88aaa47e62 --text 'The queue keeps each message for 72 hours.'"},
		details)
	return cmd, dispatchcli.Command{Tool: "dispatch_requirement", Run: runStatementCreate, Declaration: d}
}
