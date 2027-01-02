package commentcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/postref"
)

const (
	followingLine = "Following the thread of comment %s: its replies reach this session directly."
	leftLine      = "Left the thread of comment %s: its replies no longer reach this session; a reply that mentions it still does, the session that holds the issue's claim still gets every reply (dispatch issue release KEY ends that for later replies), and so does a session the issue is routed to."
	noSession     = "dispatch comment %s acts for the calling session, and this call acts for no session: run it in an agent's session, whose host plugin sets DISPATCH_SESSION_ID, or set DISPATCH_SESSION_ID to the id of your own session"
)

var followSteps = postref.Steps{Issue: "read-missing-comment-owner"}

func runCommentFollow(ctx context.Context, x dispatchcli.Exec, args []string) error {
	return setCommentFollow(ctx, x, args[0], true)
}

func runCommentUnfollow(ctx context.Context, x dispatchcli.Exec, args []string) error {
	return setCommentFollow(ctx, x, args[0], false)
}

func setCommentFollow(ctx context.Context, x dispatchcli.Exec, value string, follow bool) error {
	verb := "unfollow"
	if follow {
		verb = "follow"
	}
	if err := checkThread("ID", value); err != nil {
		return err
	}
	identity, err := x.Session(ctx)
	if err != nil {
		return err
	}
	if identity.Session == "" {
		return clikit.Failure(clikit.Problem{Code: "NO_SESSION", Applied: clikit.AppliedNo, Detail: fmt.Sprintf(noSession, verb)})
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return dryRun(x, field{"comment", value})
	}
	id, err := postref.CommentThread(ctx, x, value, followSteps)
	if err != nil {
		return err
	}
	path := map[string]string{"id": id, "session_id": identity.Session}
	if follow {
		var follower posts.CommentThreadFollower
		answer, err := x.Step(ctx, "set-comment-follower", dispatchcli.StepInput{Path: path, Body: posts.PostAct{Actor: actor}}, &follower)
		if err != nil {
			return postref.Missing(err, postref.Comment, id)
		}
		return printFollow(x, fmt.Sprintf(followingLine, id), answer.Body)
	}
	answer, err := x.Step(ctx, "delete-comment-follower", dispatchcli.StepInput{Path: path, Body: posts.PostAct{Actor: actor}}, nil)
	if err != nil {
		return postref.Missing(err, postref.Comment, id)
	}
	body := answer.Body
	if len(body) == 0 {
		if body, err = json.Marshal(posts.CommentThreadLeft{}); err != nil {
			return err
		}
	}
	return printFollow(x, fmt.Sprintf(leftLine, id), body)
}

func printFollow(x dispatchcli.Exec, line string, body []byte) error {
	x.Written(line)
	return x.Print(clikit.Resource, body, withRecipients(line, body))
}

func checkThread(argument, value string) error {
	if value == "" {
		return clikit.Usage(argument + " is empty, so the call names no comment: a variable that gives it may be empty or unset")
	}
	if !strings.HasPrefix(value, "dispatch://") {
		if _, whole := postref.Whole(value); whole || postref.IsStart(value) {
			return nil
		}
		return clikit.Usage(postref.CommentProblem)
	}
	ref, ok := postref.Parse(value)
	if !ok || ref.Kind != postref.Comment || ref.Block != "" {
		return clikit.Usage(postref.CommentProblem)
	}
	return nil
}
