package commentcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func commentFollow() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "follow ID", Short: "Follow a comment thread from this session.", Args: cobra.ExactArgs(1)}
	d := commentDeclaration(
		"Follow the thread of a comment so that a person's later replies in it reach this session directly. "+
			"It needs a session. To follow an ask, use dispatch ask follow.",
		"The answer of the follow, and a line that names the thread.",
		"dispatch comment follow 01234567-0000-4000-8000-000000000001")
	d.Authority = "Acts for the calling session, which must be known."
	return cmd, dispatchcli.Command{Tool: "dispatch_follow", Run: runCommentFollow, Declaration: d}
}

func commentUnfollow() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "unfollow ID", Short: "Leave a comment thread from this session.", Args: cobra.ExactArgs(1)}
	d := commentDeclaration(
		"Leave the thread of a comment so that its replies no longer reach this session. "+
			"A reply that mentions the session still does, and so does each reply to the session that holds the issue's claim or the issue's route. "+
			"To leave an ask, use dispatch ask unfollow.",
		"The answer of the unfollow, and a line that names the thread and what still reaches the session.",
		"dispatch comment unfollow 01234567-0000-4000-8000-000000000001")
	d.Authority = "Acts for the calling session, which must be known."
	return cmd, dispatchcli.Command{Tool: "dispatch_unfollow", Run: runCommentUnfollow, Declaration: d}
}
