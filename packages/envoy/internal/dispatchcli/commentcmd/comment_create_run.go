package commentcmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

const joinedThread = "You now follow this thread: a person's replies in it reach you directly; dispatch comment unfollow %s leaves it."

func runCommentCreate(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	body, _, err := textFlag(x, "body", true)
	if err != nil {
		return err
	}
	delivery, hasDelivery, err := deliveryOf(x)
	if err != nil {
		return err
	}
	mentions, err := mentionsOf(x)
	if err != nil {
		return err
	}
	session, toAgent := flagValue(x, "session")
	owner := ""
	if toAgent {
		if strings.TrimSpace(session) == "" {
			return clikit.Usage("--session needs the bare session ID of the agent")
		}
		if !hasDelivery {
			return clikit.Usage("--delivery is required with --session: " + deliveryModes)
		}
	} else if owner, err = issueOwner(ctx, x); err != nil {
		return err
	}
	if err := refuseImages(x); err != nil {
		return err
	}
	var actor *issues.Actor
	if toAgent {
		err = actingSession(ctx, x)
	} else {
		actor, err = dispatchcli.Actor(ctx, x)
	}
	if err != nil {
		return err
	}
	if x.DryRun() {
		var issue any
		if owner != "" {
			issue = owner
		}
		return dryRun(x, field{"issue", issue}, field{"session", orNil(optional(x, "session"))}, field{"body", body}, field{"mentions", targetsOf(mentions)}, field{"delivery", orNil(optional(x, "delivery"))})
	}
	if toAgent {
		return postToAgent(ctx, x, session, posts.AgentComment{Body: body, Mentions: mentions, Delivery: delivery})
	}
	key, err := issueKeyOf(ctx, x, owner)
	if err != nil {
		return err
	}
	post := posts.CommentPost{Actor: actor}
	post.Body, post.Mentions = body, mentions
	if hasDelivery {
		post.Delivery = &delivery
	}
	return postOnIssue(ctx, x, key, post)
}

func mentionsOf(x dispatchcli.Exec) ([]posts.Mention, error) {
	targets, _ := x.Command().Flags().GetStringArray("mention")
	var mentions []posts.Mention
	seen := map[string]bool{}
	for _, target := range targets {
		kind, name, ok := strings.Cut(target, ":")
		if !ok || name == "" || (kind != "role" && kind != "session" && kind != "person") {
			return nil, clikit.Usage(fmt.Sprintf("--mention %q must be role:<name>, session:<id> or person:<login>", target))
		}
		if seen[target] {
			return nil, clikit.Usage(fmt.Sprintf("--mention %s is listed twice: list each target once", target))
		}
		seen[target] = true
		mentions = append(mentions, posts.Mention{Target: target})
	}
	return mentions, nil
}

func targetsOf(mentions []posts.Mention) any {
	if len(mentions) == 0 {
		return nil
	}
	targets := make([]string, len(mentions))
	for i, m := range mentions {
		targets[i] = m.Target
	}
	return targets
}

func postToAgent(ctx context.Context, x dispatchcli.Exec, session string, post posts.AgentComment) error {
	var comment posts.Comment
	answer, err := x.Step(ctx, agentCommentStep, dispatchcli.StepInput{Path: map[string]string{"session_id": session}, Body: post}, &comment)
	if err != nil {
		return err
	}
	thread := comment.ID
	if comment.ReplyTo != nil {
		thread = *comment.ReplyTo
	}
	text := fmt.Sprintf("Posted comment %s to session %s; %s. %s\n%s", comment.ID, session, arrivalText(comment.Deliveries, "post"), readBack(thread), writerLine(comment.Author))
	return x.Print(clikit.Resource, answer.Body, withRecipients(text, answer.Body))
}

func postOnIssue(ctx context.Context, x dispatchcli.Exec, key string, post posts.CommentPost) error {
	var comment posts.Comment
	answer, err := x.Step(ctx, "create-issue-comment", dispatchcli.StepInput{Path: map[string]string{"key": key}, Body: post}, &comment)
	if err != nil {
		return err
	}
	head := "Posted comment " + comment.ID
	if comment.Under != nil {
		head += " under " + *comment.Under
	}
	head += notSubscribed(ctx, x, key)
	x.Written(head)
	lines := []string{head}
	if comment.JoinedThread != nil {
		lines = append(lines, fmt.Sprintf(joinedThread, *comment.JoinedThread))
	}
	lines = append(lines, adviceLines(ctx, x, "dispatch_comment", "read-advice-issue", key, answer.Body)...)
	return x.Print(clikit.Resource, answer.Body, withRecipients(strings.Join(lines, "\n"), answer.Body))
}
