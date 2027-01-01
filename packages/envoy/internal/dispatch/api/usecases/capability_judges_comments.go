package usecases

import (
	"context"
	apiMoveContext "context"
	"fmt"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

var (
	_ = core.DeclareCapabilityJudge("PATCH /api/v2/comments/{id}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeCommentEdit(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("DELETE /api/v2/comments/{id}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeCommentDelete(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("PUT /api/v2/comments/{id}/state", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeCommentState(arg0, arg1, arg2, arg3)
	})
)

func (s *Server) judgeCommentEdit(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(conversations.EditCommentInput)
	writer, err := requestkit.CorrectionActorOf(ctx, q, caller.Actor, caller.Human, input.Actor, "")
	if err != nil {
		return nil, err
	}
	input.Body = pmdoc.LineFeeds(input.Body)
	prose := step.MemberSent("body")
	if prose {
		if err := conversations.EditCommentRefusal(input, false); err != nil {
			return nil, err
		}
	}
	comment, err := conversations.Of(s.Server).CorrectedComment(ctx, q, step.Path.PathValue("id"), writer, "edit")
	if err != nil {
		return nil, err
	}
	if _, err := conversationkit.Of(s.Server).CommentArtifactName(ctx, q, comment); err != nil {
		return access.MissingRowAtCall(err, conversations.AnchorDocumentAtCall())
	}
	if input.WordsRevision != nil {
		if err := refs.RefuseChangedWords(ctx, q, refs.ItemComment, comment.ID, *input.WordsRevision); err != nil {
			return nil, err
		}
	}
	if prose {
		index, err := refs.ReadItemIndex(ctx, q, refs.ItemComment, comment.ID)
		if err != nil {
			return nil, err
		}
		if _, err := refs.PlanItemIndex(index.Edited(), refs.ItemComment, comment.ID, input.Body, s.Deps.Origins, time.Now(), nil, input.CarriedEdit()); err != nil {
			return nil, conversations.CarriedBlocksRefusal(err)
		}
	}
	return requestkit.Of(s.Server).ThreadMarkAtCall(ctx, q, comment)
}

func (s *Server) judgeCommentDelete(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input, _ := step.Decoded.Body.(core.ActorInput)
	writer, err := requestkit.CorrectionActorOf(ctx, q, caller.Actor, caller.Human, input.Actor, "")
	if err != nil {
		return nil, err
	}
	comment, err := conversations.Of(s.Server).CorrectedComment(ctx, q, step.Path.PathValue("id"), writer, "delete")
	if err != nil {
		return nil, err
	}
	if _, err := conversationkit.Of(s.Server).CommentArtifactName(ctx, q, comment); err != nil {
		return access.MissingRowAtCall(err, conversations.AnchorDocumentAtCall())
	}
	if comment.Suggestion != nil && comment.Anchor != nil && comment.Suggestion.Accepted == nil {
		artifact, err := core.LoadArtifactRowByID(ctx, q, comment.Anchor.ArtifactID)
		if err != nil {
			return nil, err
		}
		if plan, err := requestkit.JudgePlanSuggestionRemoval(ctx, q, caller.Writing(writer), artifact); err != nil || plan != nil {
			return plan, err
		}
		return core.RuleAtCallOf(apicode.InvalidOp,
			"the pending suggestion is rejected out of the live document, which only the call itself writes"), nil
	}
	return requestkit.Of(s.Server).ThreadMarkAtCall(ctx, q, comment)
}

func (s *Server) judgeCommentState(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	var sent conversations.CommentStateInput
	var actor model.Actor
	switch body := step.Decoded.Body.(type) {
	case conversations.ResolveCommentStateInput:
		sent = conversations.CommentStateInput(body)
		writer, err := issuekit.IssueWriterOf(ctx, q, caller, body.Actor)
		if err != nil {
			return nil, err
		}
		actor = writer.Actor
	case conversations.CommentStateInput:
		sent = body
		var err error
		if actor, err = requestkit.CorrectionActorOf(ctx, q, caller.Actor, caller.Human, body.Actor, ""); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("PUT /api/v2/comments/{id}/state: the state body was decoded for state %s, which no state of a comment is", step.Decoded.Members["state"])
	}
	comment, err := conversationkit.Of(s.Server).LoadComment(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if unchanged, err := conversations.CommentStateUnchanged(ctx, q, comment, sent, actor); err != nil || unchanged {
		return nil, err
	}
	if err := conversations.CommentStateRefusal(comment, sent.State); err != nil {
		return nil, err
	}
	_, open, err := core.OwnerStatus(ctx, core.OwnerOf(comment.IssueKey, comment.ArtifactID), core.PooledOwnerRead(q), core.ReadsDeleted)
	if err != nil {
		return nil, err
	}
	if err := core.RefuseClosed(open, core.RefusedWhenClosed); err != nil {
		return nil, err
	}
	if sent.State == "open" {
		if err := conversations.ReopenRefusal(comment); err != nil {
			return nil, err
		}
	}
	if _, err := conversationkit.Of(s.Server).CommentArtifactName(ctx, q, comment); err != nil {
		return access.MissingRowAtCall(err, conversations.AnchorDocumentAtCall())
	}
	switch sent.State {
	case "open":
		return requestkit.Of(s.Server).ThreadMarkAtCall(ctx, q, comment)
	case "resolved":
		if comment.Anchor != nil {
			return conversationkit.ProjectMarkAtCall(), nil
		}
		return nil, nil
	case "accepted", "rejected":
		action := "accept"
		if sent.State == "rejected" {
			action = "reject"
		}
		artifact, err := conversations.SuggestionActionRefusal(ctx, q, comment, action)
		if err != nil {
			return nil, err
		}
		switch {
		case comment.Anchor == nil:
			return nil, nil
		case action == "accept":
			if _, err := documentkit.PlanDocumentWriteRefusal(ctx, q, caller.Writing(actor), artifact); err != nil {
				return nil, err
			}
			return core.RuleAtCallOf(apicode.AnchorOrphaned,
				"the suggestion's replacement is applied to the live document, which only the call itself writes"), nil
		}
		if plan, err := requestkit.JudgePlanSuggestionRemoval(ctx, q, caller.Writing(actor), artifact); err != nil || plan != nil {
			return plan, err
		}
		return core.RuleAtCallOf(apicode.AnchorOrphaned,
			"the suggestion's mark is taken out of the live document, which only the call itself writes"), nil
	}
	return nil, fmt.Errorf("PUT /api/v2/comments/{id}/state: the decoder took the state %q, which no arm of a comment's state is", sent.State)
}
