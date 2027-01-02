package commentcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addCommentUpdate(r dispatchcli.Registrar) {
	cmd := &cobra.Command{Use: "update ID", Short: "Correct a comment or an issue message you wrote.", Args: oneID("the comment's id, or a dispatch://KEY/comment/<id>, dispatch://PROJECT/artifact/<document>/comment/<id> or dispatch://KEY/message/<id> address")}
	flags := cmd.Flags()
	flags.String("body", "", "The whole replacement body")
	flags.String("body-file", "", "Read the replacement body from FILE, or - for stdin")
	cmd.MarkFlagsMutuallyExclusive("body", "body-file")
	r.Add(r.Group("comment", commentGroup), cmd, dispatchcli.Command{Tool: "dispatch_edit_comment", Run: runCommentUpdate, Guards: ownerGuard("update-comment"), Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: source,
		Description: "Correct a comment or an issue message you wrote, even on a closed issue. The edit keeps the ID, thread and anchor; for a suggestion it changes the rationale, not the replacement. For an address, the command looks the start of the id up on its owner and reads the post once first.",
		Arguments:   []clikit.Argument{{Name: "ID", Binding: "comment", Description: postIDHelp, Required: true}},
		Input:       noStdin,
		Flags:       map[string]clikit.FlagDetails{"body": {FileForm: "--body-file"}},
		Output:      "The post and its owner, the line that names in whose name it was written, then the Recipients line.",
		Fields:      commentFields,
		Errors:      "Exit 2 names a missing or invalid ID or body before any request. Exit 1 gives Dispatch's refusal, a start of an id that names no one post, or an address whose post stands on another owner.",
		Authority:   authority,
		Examples:    []clikit.Example{{Command: "dispatch comment update 01234567-0000-4000-8000-000000000001 --body 'Corrected: the retry window is 72 hours.'", Class: "fake"}},
		Marks:       clikit.Marks{Writes: true},
	}})
}
