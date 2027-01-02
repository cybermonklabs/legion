package commentcmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
	"github.com/sjawhar/envoy/internal/dispatchcli/postref"
)

const (
	deliveryRequired   = "comment %s is a post to an agent, so a reply needs --delivery btw, aside or steer: say how that agent receives it"
	deliveryNotAllowed = "--delivery applies only to a reply to a post to an agent"
	wholeIDProblem     = "ID must be a comment's whole id, or a dispatch://KEY/comment/<id> or dispatch://PROJECT/artifact/<document>/comment/<id> address that holds the whole id, with #b-<block id> for a passage"
)

var commentSteps = postref.Steps{Document: docref.Steps{Artifact: "read-comment-artifact"}}

func runCommentReply(ctx context.Context, x dispatchcli.Exec, args []string) error {
	body, _, err := textFlag(x, "body", true)
	if err != nil {
		return err
	}
	delivery, hasDelivery, err := deliveryOf(x)
	if err != nil {
		return err
	}
	id, block, err := replyID(args[0], hasDelivery)
	if err != nil {
		return err
	}
	mentions, err := mentionsOf(x)
	if err != nil {
		return err
	}
	if err := refuseImages(x); err != nil {
		return err
	}
	if err := actingSession(ctx, x); err != nil {
		return err
	}
	if x.DryRun() {
		return dryRun(x, field{"reply_to", args[0]}, field{"body", body}, field{"mentions", targetsOf(mentions)}, field{"delivery", orNil(optional(x, "delivery"))})
	}
	if hasDelivery {
		if err := requireAgentRoute(ctx, x); err != nil {
			return err
		}
	}
	read, err := repliedComment(ctx, x, args[0], id, hasDelivery)
	if err != nil {
		return err
	}
	id = read.ID
	var replyBlock *string
	if block != "" {
		replyBlock = &block
	}
	if read.DirectSessionID != nil && *read.DirectSessionID != "" {
		if !hasDelivery {
			return clikit.Failure(clikit.Problem{Code: "DELIVERY_REQUIRED", Applied: clikit.AppliedNo, Detail: fmt.Sprintf(deliveryRequired, id)})
		}
		return postToAgent(ctx, x, *read.DirectSessionID, posts.AgentComment{Body: body, ReplyTo: &id, ReplyToBlock: replyBlock, Mentions: mentions, Delivery: delivery})
	}
	if hasDelivery {
		return clikit.Failure(clikit.Problem{Code: "DELIVERY_NOT_ALLOWED", Applied: clikit.AppliedNo, Detail: deliveryNotAllowed})
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	post := posts.CommentPost{Actor: actor}
	post.Body, post.ReplyTo, post.ReplyToBlock, post.Mentions = body, &id, replyBlock, mentions
	switch {
	case read.IssueKey != nil && *read.IssueKey != "":
		return postOnIssue(ctx, x, *read.IssueKey, post)
	case read.ArtifactID != nil && *read.ArtifactID != "":
		return postOnDocument(ctx, x, *read.ArtifactID, post)
	}
	return clikit.Failure(clikit.Problem{Code: "COMMENT_WITHOUT_OWNER", Applied: clikit.AppliedNo, Detail: "comment " + id + " names no issue, document or agent, so nothing was posted"})
}

func repliedComment(ctx context.Context, x dispatchcli.Exec, value, id string, hasDelivery bool) (posts.Comment, error) {
	if strings.HasPrefix(value, "dispatch://") && !hasDelivery {
		resolved, err := postref.CommentID(ctx, x, value, commentSteps)
		if err != nil {
			return posts.Comment{}, err
		}
		if resolved.Comment != nil {
			return *resolved.Comment, nil
		}
		id = resolved.ID
	}
	session, err := hostSession(ctx, x)
	if err != nil {
		return posts.Comment{}, err
	}
	in := dispatchcli.StepInput{Path: map[string]string{"id": id}, Query: posts.ThreadReadQuery{Session: session}.Values()}
	var read posts.CommentThread
	if _, err := x.Step(ctx, "read-comment", in, &read); err != nil {
		return posts.Comment{}, postref.Missing(err, postref.Comment, id)
	}
	return read.Comment, nil
}

func replyID(value string, needWhole bool) (string, string, error) {
	if !strings.HasPrefix(value, "dispatch://") {
		if id, ok := postref.Whole(value); ok {
			return id, "", nil
		}
		return "", "", clikit.Usage(wholeIDProblem)
	}
	if strings.Contains(value, "#b-") {
		if problem := replyBlockProblem("ID", postref.Comment, value); problem != "" {
			return "", "", clikit.Usage(problem)
		}
	}
	ref, ok := postref.Parse(value)
	if !ok || ref.Kind != postref.Comment {
		return "", "", clikit.Usage(wholeIDProblem)
	}
	if id, whole := postref.Whole(ref.ID); whole {
		return id, ref.Block, nil
	}
	if needWhole {
		return "", "", clikit.Usage("with --delivery, " + wholeIDProblem)
	}
	return ref.ID, ref.Block, postref.CheckStart(postref.Comment, ref.ID)
}

func postOnDocument(ctx context.Context, x dispatchcli.Exec, document string, post posts.CommentPost) error {
	var comment posts.Comment
	answer, err := x.Step(ctx, "create-document-comment", dispatchcli.StepInput{Path: map[string]string{"id": document}, Body: post}, &comment)
	if err != nil {
		return err
	}
	text := "Posted comment " + comment.ID
	x.Written(text)
	if comment.JoinedThread != nil {
		text += "\n" + fmt.Sprintf(joinedThread, *comment.JoinedThread)
	}
	return x.Print(clikit.Resource, answer.Body, withRecipients(text, answer.Body))
}
