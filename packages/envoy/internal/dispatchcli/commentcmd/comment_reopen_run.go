package commentcmd

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runCommentReopen(ctx context.Context, x dispatchcli.Exec, args []string) error {
	return runCommentState(ctx, x, args[0], posts.CommentOpen, func(c posts.Comment, owner string) string {
		return fmt.Sprintf("Reopened comment %s on %s.", c.ID, owner)
	})
}
