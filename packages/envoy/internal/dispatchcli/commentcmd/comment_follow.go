package commentcmd

import (
	"context"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

const (
	threadArgument  = "The comment's whole id, the start of its id with at least 8 hex characters, or a dispatch://KEY/comment/<id> or dispatch://PROJECT/artifact/<document>/comment/<id> address. Any comment of the thread names the thread."
	followAuthority = "Uses the caller's Dispatch credential and acts for the calling session only; Dispatch refuses a credential that acts for another session."
	followErrors    = "Exit 2 names a missing or invalid ID before any request. Exit 1 gives NO_SESSION for a call that acts for no session, before any request, or Dispatch's refusal, such as COMMENT_NOT_FOUND, ASK_THREAD for a comment in an ask's thread, or THREAD_ROOTLESS."
)

func addCommentFollow(r dispatchcli.Registrar) {
	cmd := &cobra.Command{Use: "follow ID", Short: "Follow a comment thread, so its replies reach this session.", Args: oneThread}
	r.Add(r.Group("comment", commentGroup), cmd, dispatchcli.Command{Tool: "dispatch_follow", Run: runCommentFollow, Guards: passGuards("set-ask-follower", "set-comment-follower"), Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: source,
		Description: "Follow the thread of a comment for the calling session, so that a person's later replies in it reach the session directly. A start of an id or an address is read once first to find the whole id.",
		Arguments:   []clikit.Argument{{Name: "ID", Binding: "comment", Description: threadArgument, Required: true}},
		Input:       noStdin,
		Output:      "The line that the session follows the thread, then the Recipients line. --json prints Dispatch's answer whole: the session, its title, how the thread reaches it and write_recipients.",
		Fields:      []string{"session_id", "title", "how", "write_recipients"},
		Errors:      followErrors,
		Authority:   followAuthority,
		Examples:    []clikit.Example{{Command: "dispatch comment follow 01942af2-2000-7000-8000-000000000043", Class: "fake"}},
		Marks:       clikit.Marks{Writes: true, Idempotent: true},
	}})
}

func addCommentUnfollow(r dispatchcli.Registrar) {
	cmd := &cobra.Command{Use: "unfollow ID", Short: "Leave a comment thread, so its replies no longer reach this session.", Args: oneThread}
	r.Add(r.Group("comment", commentGroup), cmd, dispatchcli.Command{Tool: "dispatch_unfollow", Run: runCommentUnfollow, Guards: passGuards("delete-ask-follower", "delete-comment-follower"), Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: source,
		Description: "Leave the thread of a comment for the calling session. A reply that mentions the session still reaches it, and so do the replies to an issue whose claim the session holds or to which the issue is routed. A start of an id or an address is read once first to find the whole id.",
		Arguments:   []clikit.Argument{{Name: "ID", Binding: "comment", Description: threadArgument, Required: true}},
		Input:       noStdin,
		Output:      "The line that the session left the thread and what still reaches it, then the Recipients line. --json prints Dispatch's answer whole, or {\"value\":null} when Dispatch answers 204 with no body.",
		Fields:      []string{"value", "write_recipients"},
		Errors:      followErrors,
		Authority:   followAuthority,
		Examples:    []clikit.Example{{Command: "dispatch comment unfollow 01942af2-2000-7000-8000-000000000043", Class: "fake"}},
		Marks:       clikit.Marks{Writes: true, Idempotent: true},
	}})
}

func oneThread(_ *cobra.Command, args []string) error {
	if len(args) != 1 {
		return clikit.Usage("Give one ID: a comment's whole id, the start of its id, or a dispatch://KEY/comment/<id> address.")
	}
	return nil
}

func passGuards(steps ...string) map[string]dispatchcli.Guard {
	guards := make(map[string]dispatchcli.Guard, len(steps))
	for _, step := range steps {
		guards[step] = func(context.Context, dispatchcli.Exec, dispatchcli.StepInput) error { return nil }
	}
	return guards
}
