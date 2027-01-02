package commentcmd

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/postref"
)

func runCommentUpdate(ctx context.Context, x dispatchcli.Exec, args []string) error {
	value := args[0]
	if err := checkCommentID(value, true); err != nil {
		return err
	}
	body, _, err := textFlag(x, "body", true)
	if err != nil {
		return err
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return dryRun(x, field{"comment", value}, field{"body", body})
	}
	target, err := resolveCommentTarget(ctx, x, value)
	if err != nil {
		return err
	}
	var comment posts.Comment
	answer, err := x.Step(ctx, "update-comment", dispatchcli.StepInput{Path: map[string]string{"id": target.id}, Body: posts.PostEdit{Body: body, Actor: actor}}, &comment)
	if err != nil {
		return postref.Missing(err, postref.Comment, target.id)
	}
	owner, err := commentOwner(ctx, x, comment, target.document)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("Edited comment %s on %s.\n%s", comment.ID, owner, writerLine(comment.Author))
	return x.Print(clikit.Resource, answer.Body, withRecipients(text, answer.Body))
}
