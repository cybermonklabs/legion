package commentcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func followerList() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "list", Short: "List the followers of a comment thread or the subscribers of an issue.", Args: cobra.NoArgs}
	cmd.Flags().String("comment", "", "A comment of the thread: "+commentIDHelp)
	cmd.Flags().String("issue", "", "An issue key. Without --comment and --issue, LEGION_ISSUE names the issue.")
	return cmd, dispatchcli.Command{Tool: "dispatch_followers", Run: runFollowerList, Declaration: clikit.Declaration{
		Kind: clikit.List, Source: source, Input: noInput,
		Description: "List comment thread followers with --comment or issue subscribers with --issue. Choose one. " +
			"After a count, each comment follower row gives the session ID, reason, and title. " +
			"It gives the first reason that applies: explicit (followed), writer (commented), document (credited), or spec (credited). " +
			"Spec credit applies only to issues with no route or session claim. A session that left the thread stays out until it rejoins. " +
			"This list excludes delivery through a claim, route, or mention. " +
			"With a session claim, a person's reply skips sessions listed only for document credit. " +
			"The command refuses comments under asks. Read the ask's followers with the API path in the refusal. " +
			"For an issue, each row gives the session ID, state, and title, most recently seen first. " +
			"The state is live, unresponsive, stopped, or - if unknown. A missing title prints as -. " +
			"The mark (unsubscribe requested) after the title shows an open request to end that session's subscription. " +
			"Omit both flags in a Legion session to use its issue.",
		Output:    "A count line, then one line for each follower or subscriber.",
		Errors:    "Dispatch refused the read, the comment or issue was not found, or Dispatch did not answer.",
		Authority: "Reads what the caller may see.",
		Examples: []clikit.Example{
			{Command: "dispatch follower list --comment 01234567-0000-4000-8000-000000000001", Class: "fake"},
			{Command: "dispatch follower list --issue DSP-1", Class: "fake"},
		},
	}}
}
