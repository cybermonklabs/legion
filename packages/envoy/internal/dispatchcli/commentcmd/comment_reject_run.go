package commentcmd

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runCommentReject(ctx context.Context, x dispatchcli.Exec, args []string) error {
	if x.DryRun() {
		return dryRun(x, field{"comment", args[0]})
	}
	w, err := writeOnComment(ctx, x, args[0], "reject-comment", act)
	if err != nil {
		return err
	}
	return x.Print(clikit.Resource, w.answer, withRecipients(fmt.Sprintf("Rejected suggestion %s on %s: it is out of the document, and its thread is resolved.", w.comment.ID, w.label), w.answer))
}
