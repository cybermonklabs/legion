package commentcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addCommentReply(r dispatchcli.Registrar) {
	cmd := &cobra.Command{Use: "reply ID", Short: "Reply to a comment in its own conversation.", Args: func(_ *cobra.Command, args []string) error {
		if len(args) != 1 {
			return clikit.Usage("Give one ID: the comment's whole id, or a dispatch://KEY/comment/<id> address.")
		}
		return nil
	}}
	flags := cmd.Flags()
	flags.String("body", "", "The reply")
	flags.String("body-file", "", "Read the reply from FILE, or - for stdin")
	flags.StringArray("mention", nil, "A role:<name>, session:<id> or person:<login> target; repeat for more")
	flags.String("delivery", "", "How the agent of a post to an agent receives the reply: btw, aside or steer")
	flags.StringArray("image", nil, "A picture to attach; repeat for more")
	cmd.MarkFlagsMutuallyExclusive("body", "body-file")
	r.Add(r.Group("comment", commentGroup), cmd, dispatchcli.Command{Tool: "dispatch_comment", Run: runCommentReply, Guards: commentGuards(), Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: source,
		Description: "Reply to a comment where it stands: on its issue, on its project document, or, for a post to an agent, in that agent's conversation. The command reads the comment once first. A reply to a post to an agent needs --delivery; a reply to any other post takes none.",
		Arguments:   []clikit.Argument{{Name: "ID", Binding: "reply_to", Description: "The comment's whole id, or a dispatch://KEY/comment/<id> or dispatch://PROJECT/artifact/<document>/comment/<id> address, with #b-<block id> for a passage.", Required: true}},
		Input:       noStdin,
		Flags:       map[string]clikit.FlagDetails{"body": {FileForm: "--body-file"}, "delivery": {Values: []string{"btw", "aside", "steer"}}},
		Output:      "The reply, whether the session follows its owner, the advice of the write, or for a post to an agent how its delivery went and the writer; then the Recipients line.",
		Errors:      "Exit 2 names a missing or invalid flag or ID before any request. Exit 1 gives Dispatch's refusal, DELIVERY_REQUIRED or DELIVERY_NOT_ALLOWED after the one read and before any write, SERVER_LACKS_OPERATION from the route check, or an --image, which this build does not upload.",
		Authority:   authority,
		Examples: []clikit.Example{
			{Command: "dispatch comment reply 01234567-0000-4000-8000-000000000001 --body 'The report includes all replicas.'", Class: "fake"},
			{Command: "dispatch comment reply 01234567-0000-4000-8000-000000000002 --delivery btw --body 'Done: the rota is written.'", Class: "fake"},
		},
		Marks: clikit.Marks{Writes: true},
	}})
}
