package commentcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func commentAccept() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "accept ID", Short: "Accept a suggestion and resolve its thread.", Args: cobra.ExactArgs(1)}
	return cmd, dispatchcli.Command{Tool: "dispatch_accept_suggestion", Run: runCommentAccept, Declaration: commentDeclaration(
		"Apply the suggested replacement and resolve its thread. Dispatch saves a new document version named after the suggestion. "+
			"A successful accept can warn that the replacement is missing or unconfirmed. Reread the document instead of accepting again.",
		"The accepted suggestion, and a line that names it and its issue or document.",
		"dispatch comment accept 01234567-0000-4000-8000-000000000001")}
}
