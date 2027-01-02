package commentcmd

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/postref"
)

const deletedCommentReads = "No read of it gives its body again; the events of a reply's creation and of each edit of the " +
	"reply written before the delete keep the preview of it they carried, and the document's events written before the " +
	"delete keep the name an accepted suggestion gave its version."

func runCommentDelete(ctx context.Context, x dispatchcli.Exec, args []string) error {
	value := args[0]
	if err := checkCommentID(value, true); err != nil {
		return err
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return dryRun(x, field{"comment", value})
	}
	target, err := resolveCommentTarget(ctx, x, value)
	if err != nil {
		return err
	}
	var comment posts.Comment
	answer, err := x.Step(ctx, "delete-comment", dispatchcli.StepInput{Path: map[string]string{"id": target.id}, Body: posts.PostAct{Actor: actor}}, &comment)
	if err != nil {
		err = postref.Missing(err, postref.Comment, target.id)
		if answered(err, 409, "DELETE_CONTENDED") {
			err = postref.WithClause(err, fmt.Sprintf("%s %s stands: run the same dispatch comment delete command again", target.kind, target.id))
		}
		return err
	}
	owner, err := commentOwner(ctx, x, comment, target.document)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("Deleted comment %s on %s. %s\n%s", comment.ID, owner, deletedCommentReads, writerLine(comment.Author))
	return x.Print(clikit.Resource, answer.Body, withRecipients(text, answer.Body))
}
