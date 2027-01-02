package commentcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addCommentDelete(r dispatchcli.Registrar) {
	cmd := &cobra.Command{Use: "delete ID", Short: "Delete a comment or an issue message you wrote.", Args: oneID("the comment's id, or a dispatch://KEY/comment/<id>, dispatch://PROJECT/artifact/<document>/comment/<id> or dispatch://KEY/message/<id> address")}
	r.Add(r.Group("comment", commentGroup), cmd, dispatchcli.Command{Tool: "dispatch_delete_comment", Run: runCommentDelete, Guards: ownerGuard("delete-comment"), Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: source,
		Description: "Delete a comment or an issue message you wrote. No read gives its body again. For an address, the command looks the start of the id up on its owner and reads the post once first.",
		Arguments:   []clikit.Argument{{Name: "ID", Binding: "comment", Description: postIDHelp, Required: true}},
		Input:       "None. The command does not read stdin.",
		Output:      "The deleted post and its owner, what no read gives again, the line that names in whose name it was written, then the Recipients line.",
		Fields:      commentFields,
		Errors:      "Exit 2 names a missing or invalid ID before any request. Exit 1 gives Dispatch's refusal, DELETE_CONTENDED with the advice to run the same command again, a start of an id that names no one post, or an address whose post stands on another owner.",
		Authority:   authority,
		Examples:    []clikit.Example{{Command: "dispatch comment delete 01234567-0000-4000-8000-000000000001", Class: "fake"}},
		Marks:       clikit.Marks{Writes: true},
	}})
}
