package commentcmd

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/postref"
)

func runEditMessage(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	value, err := messageArgument(x)
	if err != nil {
		return err
	}
	body, _, err := textFlag(x, "body", true)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return dryRun(x, field{"message", value}, field{"body", body})
	}
	id, err := resolveMessage(ctx, x, value)
	if err != nil {
		return err
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	var message posts.Message
	answer, err := x.Step(ctx, "update-message", dispatchcli.StepInput{Path: map[string]string{"id": id}, Body: posts.PostEdit{Body: body, Actor: actor}}, &message)
	if err != nil {
		return postref.Missing(err, postref.Message, id)
	}
	issue, err := messageIssue(message)
	if err != nil {
		return err
	}
	return x.Print(clikit.Resource, answer.Body, withRecipients(fmt.Sprintf("Edited message %s on %s.", message.ID, issue), answer.Body))
}

func messageIssue(message posts.Message) (string, error) {
	if message.IssueKey == nil {
		return "", clikit.Failure(clikit.Problem{Code: "MESSAGE_WITHOUT_ISSUE", Applied: clikit.AppliedYes, Detail: "the corrected message names no issue"})
	}
	return *message.IssueKey, nil
}
