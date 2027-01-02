package commentcmd

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runCommentReject(ctx context.Context, x dispatchcli.Exec, args []string) error {
	return runCommentState(ctx, x, args[0], posts.CommentRejected, func(c posts.Comment, owner string) string {
		return fmt.Sprintf("Rejected suggestion %s on %s: it is out of the document, and its thread is resolved.", c.ID, owner)
	})
}
