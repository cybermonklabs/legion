package commentcmd

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/postref"
)

const deletedMessageReads = "No read of it gives its body again; the events of a reply's creation and of each edit of the " +
	"reply written before the delete keep the preview of it they carried."

func runDeleteMessage(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	value, err := messageArgument(x)
	if err != nil {
		return err
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return dryRun(x, field{"message", value})
	}
	id, err := resolveMessage(ctx, x, value)
	if err != nil {
		return err
	}
	var message posts.Message
	answer, err := x.Step(ctx, "delete-message", dispatchcli.StepInput{Path: map[string]string{"id": id}, Body: posts.PostAct{Actor: actor}}, &message)
	if err != nil {
		return deleteContended(postref.Missing(err, postref.Message, id), "message", id)
	}
	issue, err := messageIssue(message)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("Deleted message %s on %s. %s", message.ID, issue, deletedMessageReads)
	return x.Print(clikit.Resource, answer.Body, withRecipients(text, answer.Body))
}
