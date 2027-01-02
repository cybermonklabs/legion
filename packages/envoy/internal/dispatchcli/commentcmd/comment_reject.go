package commentcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func commentReject() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "reject ID", Short: "Reject a suggestion and resolve its thread.", Args: cobra.ExactArgs(1)}
	return cmd, dispatchcli.Command{Tool: "dispatch_reject_suggestion", Run: runCommentReject, Declaration: commentDeclaration(
		"Reject the suggested replacement and resolve its thread. The document keeps the original text.",
		"The rejected suggestion, and a line that names it and its issue or document.",
		"dispatch comment reject 01234567-0000-4000-8000-000000000001")}
}
