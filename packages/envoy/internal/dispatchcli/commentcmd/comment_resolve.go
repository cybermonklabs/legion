package commentcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func commentResolve() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "resolve ID", Short: "Resolve a comment thread.", Args: cobra.ExactArgs(1)}
	return cmd, dispatchcli.Command{Tool: "dispatch_resolve_comment", Run: runCommentResolve, Declaration: commentDeclaration(
		"Pass the first comment to resolve its thread. A reply ID resolves only that reply, which comment reopen cannot undo. "+
			"You can resolve someone else's comment on an open issue or a project document. "+
			"Use dispatch comment reopen to reopen a thread. To close an ask itself, use dispatch ask resolve.",
		"The resolved comment, and a line that names it and its issue or document.",
		"dispatch comment resolve 01234567-0000-4000-8000-000000000001")}
}
