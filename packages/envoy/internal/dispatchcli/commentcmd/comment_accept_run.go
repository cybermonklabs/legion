package commentcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runCommentAccept(ctx context.Context, x dispatchcli.Exec, args []string) error {
	return runCommentState(ctx, x, args[0], posts.CommentAccepted, func(c posts.Comment, owner string) string {
		return fmt.Sprintf("Accepted suggestion %s on %s: its replacement is in the document, as a new version, and its thread is resolved.%s", c.ID, owner, acceptedTextLine(c.Lost))
	})
}

func acceptedTextLine(lost json.RawMessage) string {
	switch string(bytes.TrimSpace(lost)) {
	case "true":
		return " A change made at the same time has already taken the accepted text out of the live document: read it again."
	case "null":
		return " Dispatch could not confirm that the live document still holds the accepted text, because the document is being reloaded or holds a tree too deep to read, or because Dispatch ran out of time to check: read it again."
	}
	return ""
}
