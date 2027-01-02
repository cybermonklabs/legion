package commentcmd

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/postref"
)

func runCommentDelete(ctx context.Context, x dispatchcli.Exec, args []string) error {
	if x.DryRun() {
		return dryRun(x, field{"comment", args[0]})
	}
	w, err := writeOnComment(ctx, x, args[0], "delete-comment", act)
	if err != nil {
		id := args[0]
		if r, ok := postref.Parse(id); ok {
			id = r.ID
		}
		return contended(err, "comment", id, "dispatch comment delete")
	}
	return x.Print(clikit.Resource, w.answer, withRecipients(fmt.Sprintf("Deleted comment %s on %s. %s", w.comment.ID, w.label, deletedCommentReads), w.answer))
}
