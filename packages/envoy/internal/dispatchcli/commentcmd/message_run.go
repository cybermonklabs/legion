package commentcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/advice"
	"github.com/sjawhar/envoy/internal/dispatchcli/postref"
)

const (
	messageTool      = "dispatch_message"
	messageIDProblem = "in_reply_to must be a full message id (uuid), a dispatch://KEY/message/<id> reference, or a block of one (dispatch://KEY/message/<id>#b-<block id>)"
	messageBlockForm = "dispatch://KEY/message/<id>#b-<block id>"
)

var pinnedBlock = regexp.MustCompile(`^(.*#b-[^@]+)@v([1-9][0-9]*)$`)

type replyTarget struct {
	id, block string
}

func runMessage(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	body, _, err := textFlag(x, "body", true)
	if err != nil {
		return err
	}
	var target *replyTarget
	if value, given := flagValue(x, "in-reply-to"); given {
		if target, err = messageTarget(value); err != nil {
			return err
		}
	}
	direct := false
	owner := ""
	if _, named := flagValue(x, "issue"); !named && target != nil && !strings.HasPrefix(optionalText(x, "in-reply-to"), "dispatch://") {
		direct = true
	} else if owner, err = issueOwner(ctx, x); err != nil {
		return err
	}
	if err := refuseImages(x); err != nil {
		return err
	}
	if x.DryRun() {
		var inReplyTo any
		if given, ok := flagValue(x, "in-reply-to"); ok {
			inReplyTo = given
		}
		var issue any
		if owner != "" {
			issue = owner
		}
		return dryRun(x, field{"issue", issue}, field{"body", body}, field{"in_reply_to", inReplyTo})
	}
	if direct {
		return replyToMessage(ctx, x, target.id, body)
	}
	key, err := issueKeyOf(ctx, x, owner)
	if err != nil {
		return err
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	post := posts.MessagePost{Body: body, Actor: actor}
	if target != nil {
		post.InReplyTo = &target.id
		if target.block != "" {
			post.InReplyToBlock = &target.block
		}
	}
	var message posts.Message
	answer, err := x.Step(ctx, "create-issue-message", dispatchcli.StepInput{Path: map[string]string{"key": key}, Body: post}, &message)
	if err != nil {
		return err
	}
	head := fmt.Sprintf("Posted message %s (dispatch://%s/message/%s)%s", message.ID, key, message.ID, notSubscribed(ctx, x, key))
	x.Written(head)
	lines := append([]string{head}, adviceLines(ctx, x, messageTool, "read-issue", key, answer.Body)...)
	return x.Print(clikit.Resource, answer.Body, withRecipients(strings.Join(lines, "\n"), answer.Body))
}

func optionalText(x dispatchcli.Exec, name string) string {
	value, _ := flagValue(x, name)
	return value
}

func messageTarget(value string) (*replyTarget, error) {
	if strings.HasPrefix(value, "dispatch://") && strings.Contains(value, "#b-") {
		if problem := replyBlockProblem("in_reply_to", postref.Message, value); problem != "" {
			return nil, clikit.Usage(problem)
		}
		ref, _ := postref.Parse(value)
		id, whole := postref.Whole(ref.ID)
		if !whole {
			return nil, clikit.Usage(messageIDProblem)
		}
		return &replyTarget{id: id, block: ref.Block}, nil
	}
	raw := value
	if strings.HasPrefix(value, "dispatch://") {
		ref, ok := postref.Parse(value)
		if !ok || ref.Kind != postref.Message || ref.Issue == "" {
			return nil, clikit.Usage(messageIDProblem)
		}
		raw = ref.ID
	}
	id, whole := postref.Whole(raw)
	if !whole {
		return nil, clikit.Usage(messageIDProblem)
	}
	return &replyTarget{id: id}, nil
}

func replyBlockProblem(field string, kind postref.Kind, value string) string {
	form := fmt.Sprintf("dispatch://KEY/%s/<id>#b-<block id>", kind)
	if m := pinnedBlock.FindStringSubmatch(value); m != nil {
		if ref, ok := postref.Parse(m[1]); ok && ref.Kind == kind {
			return fmt.Sprintf("%s %s names revision %s of the block, but a reply answers the block whatever its text becomes: drop @v%s", field, value, m[2], m[2])
		}
	}
	ref, ok := postref.Parse(value)
	if !ok || ref.Block == "" {
		return fmt.Sprintf("%s %s names no block; a block of %s reads %s", field, value, article(kind), form)
	}
	if ref.Kind == kind {
		return ""
	}
	answer := ""
	switch ref.Kind {
	case postref.Comment:
		answer = "; answer it with dispatch comment reply " + value
	case postref.Message:
		answer = "; answer it with dispatch message --in-reply-to " + value
	case postref.Ask:
		answer = "; answer it with dispatch ask reply " + value
	}
	return fmt.Sprintf("%s %s names a block of %s, but %s reply answers a block of %s (%s)%s", field, value, article(ref.Kind), article(kind), article(kind), form, answer)
}

func article(kind postref.Kind) string {
	if kind == postref.Ask {
		return "an ask"
	}
	return "a " + string(kind)
}

func replyToMessage(ctx context.Context, x dispatchcli.Exec, id, body string) error {
	session, err := hostSession(ctx, x)
	if err != nil {
		return err
	}
	attempt, err := messageAttempt(ctx, x, id, session)
	if err != nil {
		return err
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	var reply posts.Message
	answer, err := x.Step(ctx, "reply-message", dispatchcli.StepInput{
		Path:  map[string]string{"id": id},
		Query: url.Values{"follow_up": {"true"}},
		Body:  posts.MessageAnswer{Body: body, Attempt: attempt, Actor: actor},
	}, &reply)
	if err != nil {
		return err
	}
	follows := ""
	if reply.InReplyTo != nil && *reply.InReplyTo != id {
		follows = *reply.InReplyTo
	}
	return x.Print(clikit.Resource, answer.Body, withRecipients(replyText("message", id, body, reply.ID, reply.Body, reply.Duplicate, follows), answer.Body))
}

func replyText(kind, to, sent, replyID, stored string, duplicate *bool, follows string) string {
	if !sameButForLineEnds(stored, sent) {
		answered, next := "Message", "message"
		if kind == "comment" {
			answered, next = "Comment", "post"
		}
		return fmt.Sprintf("%s %s was already answered by %s %s; Dispatch kept that reply and posted nothing. Wait for their next %s rather than answering this one again.", answered, to, kind, replyID, next)
	}
	if duplicate != nil && *duplicate {
		return fmt.Sprintf("Dispatch already has this exact text in the conversation (%s %s); nothing new was posted. Send different text if you have more to say.", kind, replyID)
	}
	threaded := ""
	if follows != "" {
		threaded = ", a follow-up threaded under your reply " + follows
	}
	return fmt.Sprintf("Replied to %s %s with %s %s%s. %s", kind, to, kind, replyID, threaded, readBack(to))
}

func messageAttempt(ctx context.Context, x dispatchcli.Exec, id, session string) (int, error) {
	in := dispatchcli.StepInput{Path: map[string]string{"id": id}}
	if session != "" {
		in.Query = url.Values{"session": {session}}
	}
	var thread posts.MessageThread
	if _, err := x.Step(ctx, "read-message", in, &thread); err != nil {
		if answered(err, 403, "THREAD_FORBIDDEN") || answered(err, 400, "SESSION_REQUIRED") || postref.NotFound(err, postref.Message) {
			return 1, nil
		}
		return 0, err
	}
	var deliveries []posts.Delivery
	for _, post := range append([]posts.Message{thread.Message}, thread.Replies...) {
		if post.ID == id {
			deliveries = post.Deliveries
			break
		}
	}
	return newestAttemptThatReached(deliveries, session), nil
}

func newestAttemptThatReached(deliveries []posts.Delivery, session string) int {
	var reached, own, accepted []posts.Delivery
	for _, d := range deliveries {
		if d.SessionID == nil || *d.SessionID == "" || d.WithdrawnAt != nil {
			continue
		}
		reached = append(reached, d)
		if *d.SessionID != session {
			continue
		}
		own = append(own, d)
		if d.AcceptedAs != nil && *d.AcceptedAs == "user_turn" {
			accepted = append(accepted, d)
		}
	}
	answerable := reached
	if len(accepted) > 0 {
		answerable = accepted
	} else if len(own) > 0 {
		answerable = own
	}
	newest := 1
	for _, d := range answerable {
		newest = max(newest, d.Attempt)
	}
	return newest
}

func adviceLines(ctx context.Context, x dispatchcli.Exec, tool, issueStep, key string, body []byte) []string {
	var advised struct {
		Advice *advice.Advice `json:"advice"`
	}
	if json.Unmarshal(body, &advised) != nil || advised.Advice == nil {
		return nil
	}
	runs := advice.LegionRunsPostedIssue(ctx, x, issueStep, advice.Post{Tool: tool, Issue: key}, advised.Advice)
	return advice.Lines(tool, key, advised.Advice, advice.Options{LegionRunsIssue: runs})
}
