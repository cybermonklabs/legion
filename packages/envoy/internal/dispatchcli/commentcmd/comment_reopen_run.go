package commentcmd

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runCommentReopen(ctx context.Context, x dispatchcli.Exec, args []string) error {
	if x.DryRun() {
		return dryRun(x, field{"comment", args[0]})
	}
	w, err := writeOnComment(ctx, x, args[0], "reopen-comment", act)
	if err != nil {
		return err
	}
	return x.Print(clikit.Resource, w.answer, withRecipients(fmt.Sprintf("Reopened comment %s on %s.", w.comment.ID, w.label), w.answer))
}
