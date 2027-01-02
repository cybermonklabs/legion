package commentcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func commentDelete() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "delete ID", Short: "Delete a comment or suggestion you wrote.", Args: cobra.ExactArgs(1)}
	d := commentDeclaration(
		"Delete a comment or suggestion you wrote, even on a closed issue. "+
			"Use dispatch comment update for a correction. Use dispatch comment resolve for addressed feedback. "+
			"The thread keeps the comment ID and replies. Reads, including history, show the deletion and omit the body and block text. "+
			"Deletion does not erase stored bodies. Earlier events may still show previews of the deleted text. Search stops matching it. "+
			"Dispatch marks pending mention sends as failed and removes pending replacements from live documents. "+
			"Accepted replacements stay. A suggestion in a retired document stays visible there. Dispatch writes no new version of that document. "+
			"If you get DELETE_CONTENDED, nothing changed. Run the same command again.",
		"The deleted comment, and a line that names it and its issue or document.",
		"dispatch comment delete 01234567-0000-4000-8000-000000000001")
	d.Errors = "Dispatch refused the delete (DELETE_CONTENDED: nothing changed, run the same command again), the comment was not found, or Dispatch did not answer."
	return cmd, dispatchcli.Command{Tool: "dispatch_delete_comment", Run: runCommentDelete, Declaration: d}
}
