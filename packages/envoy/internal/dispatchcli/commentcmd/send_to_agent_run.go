package commentcmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runSendToAgent(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	session, _ := flagValue(x, "session")
	if strings.TrimSpace(session) == "" {
		return clikit.Usage("--session is required: the bare session ID of the agent")
	}
	body, _, err := textFlag(x, "body", true)
	if err != nil {
		return err
	}
	if body == "" {
		return clikit.Usage("--body must not be empty")
	}
	delivery, given, err := deliveryOf(x)
	if err != nil {
		return err
	}
	if !given {
		return clikit.Usage("--delivery is required: " + deliveryModes)
	}
	inReplyTo := optional(x, "in-reply-to")
	if err := actingSession(ctx, x); err != nil {
		return err
	}
	if x.DryRun() {
		return dryRun(x, field{"session", session}, field{"body", body}, field{"delivery", delivery}, field{"in_reply_to", orNil(inReplyTo)})
	}
	var message posts.Message
	answer, err := x.Step(ctx, "create-agent-message", dispatchcli.StepInput{
		Path: map[string]string{"session_id": session},
		Body: posts.AgentMessage{Body: body, Delivery: delivery, InReplyTo: inReplyTo},
	}, &message)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("Sent message %s to session %s; %s. %s", message.ID, session, arrivalText(message.Deliveries, "message"), readBack(message.ID))
	return x.Print(clikit.Resource, answer.Body, withRecipients(text, answer.Body))
}
