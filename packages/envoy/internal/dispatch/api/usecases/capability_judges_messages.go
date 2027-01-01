package usecases

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/messages/{id}/replies", func(s *core.Server, arg0 context.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: s}).judgeMessageReply(arg0, arg1, arg2, arg3)
	}, access.JudgeReadsTargets)
)

func (s *Server) judgeMessageReply(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	if err := s.stepTargetsReadable(ctx, q, caller, step); err != nil {
		return nil, err
	}
	input := step.Decoded.Body.(conversations.MessageReplyInput)
	query, _ := step.Decoded.Query.(conversations.MessageRepliesV2Query)
	return conversationkit.JudgeOnMessageRoute(ctx, func(ctx context.Context) (*core.RuleAtCall, error) {
		reply, err := input.CommentReply(ctx, q, step.Path.PathValue("id"))
		if err != nil {
			return nil, err
		}
		return s.judgeCommentReply(ctx, q, caller, step, reply, query.FollowUp)
	})
}

// judgeCommentReply judges answerCommentDelivery.
func (s *Server) judgeCommentReply(
	ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, input conversations.CommentReplyInput, followUp bool,
) (*core.RuleAtCall, error) {
	writer, err := conversationkit.IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	actor, body := writer.Actor, input.Body != nil || input.Error == nil && !step.MemberSent("body")
	input.Body, input.Error = core.LineFeedsOf(input.Body), core.LineFeedsOf(input.Error)
	if err := conversations.CommentReplyRefusal(actor, input, body); err != nil {
		return nil, err
	}
	comment, err := conversationkit.Of(s.Server).LoadComment(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	mentions, err := (&conversations.Server{Server: s.Server}).LoadCommentMentions(ctx, q, []string{comment.ID})
	if err != nil {
		return nil, err
	}
	target, err := conversations.AnsweredTargetOf(ctx, mentions[comment.ID], input.Target)
	var attempt model.CommentDelivery
	if err == nil {
		attempt, err = conversations.AnsweredAttempt(ctx, q, conversations.AnsweredAttemptSelect, comment.ID, target, input.Attempt)
	}
	missing, err := conversations.DeferredRefusal(err)
	if err != nil {
		return nil, err
	}
	deleted, err := conversations.DeferredRefusal(conversations.DeletedPostReplyRefusal(ctx, q, comment, input, actor, core.RoleHolderReply{}))
	switch {
	case err != nil:
		return nil, err
	case deleted != nil && missing == nil && !conversations.AttemptIsFor(core.Deref(attempt.SessionID), actor.ID):
		return core.RuleAtCallOf(apicode.PostDeleted,
			"the post is deleted, and only the Envoy listener says whether this session may repeat an answer that the attempt holds"), nil
	case deleted != nil:
		return nil, deleted
	}
	var planned error
	if input.Body != nil && comment.DeletedAt == nil {
		if planned, err = s.plannedReplyRefusal(ctx, q, actor, comment, input); err != nil {
			return nil, err
		}
	}
	if missing != nil {
		return nil, missing
	}
	intentNamesActor, err := conversations.CommittedIntentNamesSession(ctx, q, attempt, actor.ID)
	if err != nil {
		return nil, err
	}
	if !conversations.AttemptIsFor(core.Deref(attempt.SessionID), actor.ID) && !intentNamesActor {
		shown, err := conversations.ShowsAttempt(core.WithHeldViewer(ctx, caller.Viewer), q, attempt)
		if err == nil && !shown {
			err = conversations.ErrAttemptMissing
		}
		if err != nil {
			return nil, err
		}
		return core.RuleAtCallOf(apicode.ReplyForbidden,
			"the attempt names another session, and only the Envoy listener says whether this one holds the message's role or replaced that session"), nil
	}
	if intentNamesActor {
		attempt.SessionID = &actor.ID
	}
	if err := conversations.CommandOutcomeRefusal(input.CommandOutcome != nil, comment, attempt, actor); err != nil {
		return nil, err
	}
	switch {
	case attempt.ReplyID != nil && followUp && body:
		answer, err := conversationkit.Of(s.Server).LoadComment(ctx, q, *attempt.ReplyID)
		if err != nil {
			return nil, err
		}
		if err := conversations.FollowUpRefusal(actor, answer, input); err != nil {
			return nil, err
		}
		if input.Body == nil {
			if err := conversations.DeletedFollowUpRefusal(comment, answer); err != nil {
				return nil, err
			}
		} else if _, resent, err := conversations.ResentFollowUp(ctx, q, comment, answer, *input.Body, actor); err != nil || resent {
			return nil, err
		}
		return nil, planned
	case attempt.ReplyID == nil && input.Error == nil:
		return nil, planned
	}
	return nil, nil
}

// plannedReplyRefusal is what planCommentReply finds against a reply: the refusal it keeps until the
// attempt takes the reply, or the one it answers at once.
func (s *Server) plannedReplyRefusal(ctx context.Context, q core.Queryer, actor model.Actor, comment model.Comment, input conversations.CommentReplyInput) (kept, err error) {
	if _, err := conversationkit.Of(s.Server).ThreadHeadOf(ctx, q, core.CommentOwner(comment), comment); err != nil {
		return conversations.DeferredRefusal(err)
	}
	if input.ReplyToBlock != nil {
		if _, _, err := conversationkit.Of(s.Server).PlanReplyBlock(ctx, q, actor, conversationkit.AnsweredComment(comment), *input.ReplyToBlock, "reply_to_block",
			apicode.InvalidComment, input.Quote, input.Occurrence); err != nil {
			return conversations.DeferredRefusal(err)
		}
	}
	return nil, core.CommentIndexRefusal(*input.Body, s.Deps.Origins)
}
