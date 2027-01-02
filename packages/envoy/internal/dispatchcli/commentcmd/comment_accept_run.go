package commentcmd

import (
	"bytes"
	"context"
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runCommentAccept(ctx context.Context, x dispatchcli.Exec, args []string) error {
	if x.DryRun() {
		return dryRun(x, field{"comment", args[0]})
	}
	w, err := writeOnComment(ctx, x, args[0], "accept-comment", act)
	if err != nil {
		return err
	}
	line := fmt.Sprintf("Accepted suggestion %s on %s: its replacement is in the document, as a new version, and its thread is resolved.", w.comment.ID, w.label)
	switch string(bytes.TrimSpace(w.comment.Lost)) {
	case "true":
		line += " A change made at the same time has already taken the accepted text out of the live document: read it again."
	case "null":
		line += " Dispatch could not confirm that the live document still holds the accepted text, because the document is being reloaded or holds a tree too deep to read, or because Dispatch ran out of time to check: read it again."
	}
	return x.Print(clikit.Resource, w.answer, withRecipients(line, w.answer))
}
