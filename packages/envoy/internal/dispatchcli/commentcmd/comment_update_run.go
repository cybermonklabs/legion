package commentcmd

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runCommentUpdate(ctx context.Context, x dispatchcli.Exec, args []string) error {
	body, _, err := text(x, "body", true)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return dryRun(x, field{"comment", args[0]}, field{"body", body})
	}
	w, err := writeOnComment(ctx, x, args[0], "update-comment", func(a *posts.PostAct) any {
		return posts.PostEdit{Body: body, Actor: a.Actor}
	})
	if err != nil {
		return err
	}
	return x.Print(clikit.Resource, w.answer, withRecipients(fmt.Sprintf("Edited comment %s on %s.", w.comment.ID, w.label), w.answer))
}
