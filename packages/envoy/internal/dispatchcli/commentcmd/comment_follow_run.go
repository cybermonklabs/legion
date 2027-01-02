package commentcmd

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/postref"
)

func runCommentFollow(ctx context.Context, x dispatchcli.Exec, args []string) error {
	return setFollow(ctx, x, args[0], "follow")
}

func runCommentUnfollow(ctx context.Context, x dispatchcli.Exec, args []string) error {
	return setFollow(ctx, x, args[0], "unfollow")
}

func setFollow(ctx context.Context, x dispatchcli.Exec, reference, verb string) error {
	if x.DryRun() {
		return dryRun(x, field{"comment", reference})
	}
	id, err := x.Session(ctx)
	if err != nil {
		return err
	}
	if id.Session == "" {
		return clikit.Failure(clikit.Problem{
			Code: "SESSION_REQUIRED", Title: "The call names no session", Applied: clikit.AppliedNo,
			Detail: "host session id is required for dispatch comment " + verb,
		})
	}
	comment, err := postref.CommentThread(ctx, x, reference)
	if err != nil {
		return err
	}
	actor, err := actorOf(ctx, x)
	if err != nil {
		return err
	}
	in := dispatchcli.StepInput{Path: map[string]string{"id": comment, "session_id": id.Session}, Body: posts.PostAct{Actor: actor}}
	step, line := "set-follower", fmt.Sprintf("Following the thread of comment %s: its replies reach this session directly.", comment)
	if verb == "unfollow" {
		step = "delete-follower"
		line = fmt.Sprintf("Left the thread of comment %s: its replies no longer reach this session; a reply that mentions it still does, "+
			"the session that holds the issue's claim still gets every reply (dispatch issue release KEY ends that for later replies), "+
			"and so does a session the issue is routed to.", comment)
	}
	answer, err := x.Step(ctx, step, in, nil)
	if err != nil {
		return err
	}
	return x.Print(clikit.Resource, bodyOr(answer.Body, map[string]string{"comment": comment}), withRecipients(line, answer.Body))
}
