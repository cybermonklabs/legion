package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// These checks make the same decision for a live write and its written-rules computation.
// They inspect already-read rows and perform no write, acknowledgement or model call.
func commentCorrectionRefusal(comment *model.Comment, actor model.Actor, verb string) error {
	if !comment.Author.SameAs(actor) {
		return errorf(apicode.NotAuthor, "only the comment author may %s it", verb)
	}
	if comment.DeletedAt != nil {
		return deletedPostError(refs.ItemComment)
	}
	return nil
}

func messageCorrectionRefusal(message *model.Message, actor model.Actor, verb, past string) error {
	if !message.Author.SameAs(actor) {
		return errorf(apicode.NotAuthor, "only the message author may %s it", verb)
	}
	if message.IssueKey == nil {
		return errorf(apicode.NotAnIssueMessage, "only a message on an issue is %s: this one belongs to a conversation", past)
	}
	if message.DeletedAt != nil {
		return deletedPostError(refs.ItemMessage)
	}
	return nil
}

func askRewordActor(ask *model.Ask, actor model.Actor, asThePerson *model.Actor) (model.Actor, error) {
	if ask.State != "open" {
		return model.Actor{}, errorf(apicode.AskNotOpen, "only open asks may be edited")
	}
	if ask.Kind == "approval" {
		return model.Actor{}, errorf(apicode.AskKindFixed, "an approval ask's question and options are fixed; revise its document, then, once the human has agreed to every point in it, hand the request back with `dispatch request-approval`")
	}
	if actor.Kind == "session" && !ask.Author.SameAs(actor) {
		if asThePerson == nil {
			return model.Actor{}, errorf(apicode.NotAuthor, "only the asking session, or a credential holding the person scope, may edit an ask")
		}
		return *asThePerson, nil
	}
	return actor, nil
}

func approvalResolutionRefusal(ask *model.Ask, actor model.Actor, person bool) error {
	if ask.Kind == "approval" && actor.Kind == "session" && !person && !ask.Author.SameAs(actor) {
		return errorf(apicode.NotAuthor, "only the session that asked for an approval request, or a credential holding the person scope, may resolve or retract it")
	}
	return nil
}

func deliveryReplyActorRefusal(actor model.Actor, attempt int, body, report *string) error {
	if actor.Kind != "session" || attempt < 1 || (body == nil) == (report == nil) {
		return errorf(apicode.ReplyForbidden, "reply requires one body or error for a delivery attempt")
	}
	return nil
}

func messageReplyRecipientRefusal(actor model.Actor, message *model.Message, attempt *model.MessageDelivery, role roleHolderReply, outcome *model.SessionAnswerCommandOutcome) error {
	if attempt.SessionID != actor.ID && !role.allows(messageTarget(message.Target)) {
		return errorf(apicode.ReplyForbidden, replyForbiddenSession)
	}
	if outcome != nil && (!model.IsCommandLine(message.Body) || attempt.AcceptedAt == nil || attempt.SessionID != actor.ID) {
		return errorf(apicode.ReplyForbidden, "command_outcome requires the original session of an accepted direct command Send or Aside")
	}
	return nil
}

func commentReplyRecipientRefusal(actor model.Actor, attempt *model.CommentDelivery, role roleHolderReply) error {
	if (attempt.SessionID == nil || *attempt.SessionID != actor.ID) && !role.allows(attempt.Target) {
		return errorf(apicode.ReplyForbidden, replyForbiddenSession)
	}
	return nil
}

const definitionReplyNotTheWriter = "only the session a definition's side question went to answers it"

func definitionReplyWriterRefusal(actor model.Actor, writer, question string) error {
	if question == "" || writer != actor.ID {
		return errorf(apicode.ReplyForbidden, definitionReplyNotTheWriter)
	}
	return nil
}

func (s *server) messageReplyHolder(r *http.Request, actor model.Actor, input messageReplyInput) (roleHolderReply, error) {
	if !fitsIntegerColumn(input.Attempt) {
		return roleHolderReply{}, nil
	}
	return s.roleHolderReplyOf(r, actor, r.PathValue("id"), `
		select coalesce(m.target, ''), d.session_id
		from messages m left join message_deliveries d on d.message_id = m.id and d.attempt = $2
		where m.id = $1
	`, input.Attempt)
}

func (s *server) commentReplyHolder(r *http.Request, actor model.Actor, input commentReplyInput) (roleHolderReply, error) {
	if !fitsIntegerColumn(input.Attempt) {
		return roleHolderReply{}, nil
	}
	return s.roleHolderReplyOf(r, actor, r.PathValue("id"), `
		select m.target, d.session_id
		from comment_mentions m
		left join comment_deliveries d on d.comment_id = m.comment_id and d.target = m.target and d.attempt = $3
		where m.comment_id = $1 and m.target = coalesce($2, m.target)
		order by m.target
		limit 1
	`, input.Target, input.Attempt)
}

func commentReplyTarget(targets []string, supplied *string) (string, error) {
	if supplied == nil {
		if len(targets) != 1 {
			return "", errorf(apicode.MentionInput, "target is required when a comment has multiple mentions")
		}
		return targets[0], nil
	}
	for _, target := range targets {
		if target == *supplied {
			return target, nil
		}
	}
	return "", errorf(apicode.MentionInput, "target must name one of the comment mentions")
}

func answererRefusal(answer *model.AskAnswer, actor model.Actor) error {
	if answer != nil && model.CanonicalLogin(answer.User) != model.CanonicalLogin(actor.ID) {
		return errorf(apicode.NotAnswerer, "only the person who gave the current answer may change it")
	}
	return nil
}
