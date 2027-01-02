package commentcmd

import (
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/wholelist"
	"github.com/spf13/cobra"
)

const (
	followerGroup        = "List the sessions that follow a comment thread or an issue."
	subscriberLimit      = 50
	subscriberLimitMax   = 200
	followerListFlagRule = "Name exactly one of comment and issue: comment for the sessions that follow a comment thread, issue for the sessions subscribed to an issue."
)

func addFollowerList(r dispatchcli.Registrar) {
	cmd := &cobra.Command{Use: "list", Short: "List the sessions that follow a comment thread, or that an issue reaches.", Args: cobra.NoArgs}
	flags := cmd.Flags()
	flags.String("comment", "", "A comment of the thread: its whole id, the start of its id, or a dispatch://KEY/comment/<id> address")
	flags.String("issue", "", "The issue: a key such as DSP-42, or an owner/repo#n reference; LEGION_ISSUE by default")
	flags.Int("limit", subscriberLimit, fmt.Sprintf("Maximum subscribers of an issue in one page, from 1 to %d", subscriberLimitMax))
	flags.Int("offset", 0, "Skip this many subscribers of an issue")
	flags.Bool("all", false, fmt.Sprintf("Read every subscriber of an issue, in pages of %d, and print them with their total", wholelist.PageSize))
	r.Add(r.Group("follower", followerGroup), cmd, dispatchcli.Command{Tool: "dispatch_followers", Run: runFollowerList, Declaration: clikit.Declaration{
		Kind: clikit.List, Source: source,
		Description: "List the sessions that a comment thread reaches, with how it reaches each, or the sessions subscribed to an issue's topics and those with an open unsubscribe request on it. The thread's followers come in one answer. An issue's subscribers come one page at a time, newest heartbeat first, or all of them with --all, sorted the same way. The command acts for no session.",
		Input:       noStdin,
		Output:      "For --comment, the line Thread of comment ID: N followers, then one line for each follower: session, how, title or -. For an issue, the line KEY: N subscribers with the total, then one line for each subscriber: session, state or -, title or -, and (unsubscribe requested) where it is; Next page: offset N. when more remain. --json prints an issue's page as Dispatch answers it, and {items, total} for --all and for --comment, each row as Dispatch sent it.",
		Fields:      []string{"session_id", "title", "how", "live", "state", "last_seen", "topics", "removable", "unsubscribe_requested", "via"},
		Errors:      "Exit 2 names a missing, empty or invalid flag before any request: both or neither of --comment and --issue with no LEGION_ISSUE, --limit or --offset with --comment or --all, or a --limit outside 1 to 200. Exit 1 gives ISSUE_NOT_FOUND or AMBIGUOUS_ISSUE_REF for an external reference, LIST_KEPT_CHANGING when --all saw the list change during each of its readings, or Dispatch's refusal, such as COMMENT_NOT_FOUND or ISSUE_NOT_FOUND.",
		Authority:   "Uses the caller's Dispatch credential; Dispatch lists only the sessions that the caller may see.",
		Examples: []clikit.Example{
			{Command: "dispatch follower list --comment 01942af2-2000-7000-8000-000000000043", Class: "fake"},
			{Command: "dispatch follower list --issue DSP-42", Class: "fake"},
			{Command: "dispatch follower list --issue DSP-42 --all", Class: "fake"},
		},
	}})
}
