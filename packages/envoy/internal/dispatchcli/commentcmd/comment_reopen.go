package commentcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func commentReopen() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "reopen ID", Short: "Reopen a resolved comment thread.", Args: cobra.ExactArgs(1)}
	return cmd, dispatchcli.Command{Tool: "dispatch_reopen_comment", Run: runCommentReopen, Declaration: commentDeclaration(
		"Reopen a resolved comment thread on an open issue or a project document. You need not be its author. "+
			"Pass the first comment in the thread. Dispatch refuses replies and comments under asks.",
		"The reopened comment, and a line that names it and its issue or document.",
		"dispatch comment reopen 01234567-0000-4000-8000-000000000001")}
}
