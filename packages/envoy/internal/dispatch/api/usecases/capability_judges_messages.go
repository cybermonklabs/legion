package usecases

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/messages/{id}/replies", func(s *core.Server, arg0 context.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: s}).judgeMessageReply(arg0, arg1, arg2, arg3)
	}, access.JudgeReadsTargets)
)

func (s *Server) judgeMessageReply(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(conversations.MessageReplyInput)
	if err := s.stepTargetsReadable(ctx, q, caller, step); err != nil {
		if _, unnamed := core.SessionActorOf(ctx, q, caller.Actor, input.Actor); caller.Human || unnamed != nil || !errors.Is(err, core.ErrStepTargetUnreadable) {
			return nil, err
		}
		refusal, err := core.MissingMessageRefusal(ctx, q, step.Path.PathValue("id"), err)
		if errors.Is(refusal, core.ErrLaterPost) {
			return requestkit.LaterPostAtCall(), nil
		}
		if err == nil {
			err = refusal
		}
		return nil, err
	}
	writer, err := issuekit.IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	actor := writer.Actor
	body := input.Body != nil || input.Error == nil && !step.MemberSent("body")
	if err := conversations.DeliveryReplyRefusal(actor, input.Attempt, body, input.Error != nil); err != nil {
		return nil, err
	}
	if input.Body != nil {
		text, err := conversationkit.MessageBody(*input.Body, apicode.MessageInput)
		if err != nil {
			return nil, err
		}
		input.Body = &text
	}
	input.Error = core.LineFeedsOf(input.Error)
	if err := conversations.ReplyInputRefusal(input, body); err != nil {
		return nil, err
	}
	message, err := (&conversations.Server{Server: s.Server}).DeliveredMessage(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	attempt, err := conversations.DeliveryAttemptOf(ctx, q, conversations.DeliveryAttemptSelect, message.ID, input.Attempt)
	missing, err := conversations.DeferredRefusal(err)
	if err != nil {
		return nil, err
	}
	deleted, err := conversations.DeferredRefusal(conversations.DeletedMessageReplyRefusal(ctx, q, message, input, actor, conversations.RoleHolderReply{}))
	switch {
	case err != nil:
		return nil, err
	case deleted != nil && missing == nil && !conversations.AttemptIsFor(attempt.SessionID, actor.ID):
		return core.RuleAtCallOf(apicode.PostDeleted,
			"the message is deleted, and only the Envoy listener says whether this session may repeat an answer that the attempt holds"), nil
	case deleted != nil:
		return nil, deleted
	}
	var planned error
	if input.Body != nil && message.DeletedAt == nil {
		if input.InReplyToBlock != nil {
			_, _, err := conversationkit.Of(s.Server).PlanReplyBlock(ctx, q, actor, conversationkit.AnsweredMessage(message.ID), *input.InReplyToBlock, "in_reply_to_block", apicode.InvalidMessage, input.Quote, input.Occurrence)
			if planned, err = conversations.DeferredRefusal(err); err != nil {
				return nil, err
			}
		}
		if planned == nil {
			if err := conversationkit.MessageIndexRefusal(*input.Body, s.Deps.Origins); err != nil {
				return nil, err
			}
		}
	}
	if missing != nil {
		return nil, missing
	}
	intentNamesActor, err := conversations.PendingIntentNamesSession(ctx, q, message, attempt, input.Attempt, actor.ID)
	if err != nil {
		return nil, err
	}
	if !conversations.AttemptIsFor(attempt.SessionID, actor.ID) && !intentNamesActor {
		return core.RuleAtCallOf(apicode.ReplyForbidden,
			"the attempt names another session, and only the Envoy listener says whether this one holds the message's role or replaced that session"), nil
	}
	if err := conversations.ReplierRefusal(attempt, actor, conversations.RoleHolderReply{}, conversationkit.MessageTarget(message.Target), intentNamesActor); err != nil {
		return nil, err
	}
	if intentNamesActor {
		attempt.SessionID = actor.ID
	}
	if err := conversations.CommandOutcomeRefusal(input.CommandOutcome != nil, message, attempt, actor); err != nil {
		return nil, err
	}
	query, _ := step.Decoded.Query.(conversations.MessageRepliesV2Query)
	switch {
	case attempt.ReplyID != nil:
		if err := conversations.FollowUpBlockRefusal(query.FollowUp, input.InReplyToBlock, message.ID); err != nil {
			return nil, err
		}
		answer, err := conversationkit.Of(s.Server).LoadMessage(ctx, q, conversations.MessageIssueKey(message), *attempt.ReplyID)
		if err != nil {
			return nil, err
		}
		if err := conversations.CommandOutcomeFollowUpRefusal(input.CommandOutcome != nil && query.FollowUp && body, answer, actor); err != nil {
			return nil, err
		}
		if body && query.FollowUp {
			if input.Body != nil {
				if _, err := conversations.PostedUnderAnswer(ctx, q, answer, actor, *input.Body); !errors.Is(err, pgx.ErrNoRows) {
					return nil, err
				}
			}
			return nil, conversationkit.WithdrawnMessageRefusal(message.DeletedAt != nil || answer.DeletedAt != nil)
		}
	case input.Error != nil:
	default:
		return nil, planned
	}
	return nil, nil
}
