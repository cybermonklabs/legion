package usecases

import (
	"context"

	"errors"

	"strings"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"

	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) stepTargetsReadable(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) error {
	read, err := s.readStepTargets(ctx, q, caller, step)
	if err == nil && read != apiaccess.TargetsRead {
		return core.ErrStepTargetUnreadable
	}
	return err
}

func (s *Server) JudgeSight(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (requestkit.LayerJudgement, error) {
	route := *step.Route
	if !apiaccess.SightHoldsNoRow(route.Sight) {
		ctx = core.WithHeldViewer(ctx, caller.Viewer)
	}
	if !apiaccess.HoldsEveryCaller(route) && caller.Project.Tied() {
		apiaccess.HoldListedProject(ctx, caller.Actor.Credential, caller.Viewer, caller.Project.Key())
		return requestkit.LayerJudgement{Marked: ctx}, nil
	}
	if route.IDs != nil && route.IDs.Kind == "comment" {
		if err := s.OwnerlessRefusal(ctx, q, step.Path.PathValue("id")); err != nil {
			return requestkit.LayerJudgement{Refusal: err}, nil
		}
	}
	if err := apiaccess.SightClassRefusal(route, caller.Viewer); err != nil {
		return requestkit.LayerJudgement{Refusal: err}, nil
	}
	if !requestkit.SightReadsPathRow(route.Sight) || (&apiaccess.Server{Server: s.Server}).HeldByTheHiddenTargetCheck(route) || apiaccess.BrowserRefusedLater(route, caller.Human) {
		return requestkit.LayerJudgement{Marked: ctx}, nil
	}
	if (&apiaccess.Server{Server: s.Server}).SightPassesUnread(route, step.Path.PathValue("key"), caller.Actor, caller.Human, caller.Viewer, true) {
		return requestkit.LayerJudgement{Marked: ctx}, nil
	}
	refusal, err := apiaccess.SightRowRefusal(ctx, q, route, step.Path, caller.Actor, caller.Viewer)
	if errors.Is(refusal, core.ErrLaterPost) {
		return requestkit.LayerJudgement{AtCall: requestkit.LaterPostAtCall()}, err
	}
	return requestkit.LayerJudgement{Marked: ctx, Unreadable: refusal != nil}, err
}

func (s *Server) readStepTargets(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (apiaccess.StepTargetRead, error) {
	document := documentRowOf(*step.Route)
	segments := strings.Split(step.Route.Pattern, "/")
	for index := 1; index < len(segments); index++ {
		of := requestkit.PathObjectOf(segments[index-1], segments[index])
		if of == routing.ProjectPathNone || of == routing.ProjectPathSession && step.Route.ProjectOf != routing.ProjectPathSession {
			continue
		}
		id := step.Path.PathValue(strings.Trim(segments[index], "{}"))
		owner := step.Route.Hooks.DocumentOwner
		inModule := of == document && owner != nil
		var found, sees bool
		var err error
		if inModule {
			var project string
			project, _, err = hookResolver(owner)(ctx, q, step.Path)
			found, sees = project != "", caller.Viewer.Reads(project)
		} else {
			found, sees, err = core.ReadCallerRow(ctx, q, of, step.Path, caller.Viewer)
		}
		if err != nil {
			return apiaccess.TargetUnread, err
		}
		unread := apiaccess.TargetUnread
		if of == document && requestkit.ReadsDocumentByID(*step.Route, of) || found && !sees && step.Route.HidesRow == nil && of != document {
			unread = apiaccess.TargetUnreadInHandler
		}
		if !found || !sees {
			return unread, nil
		}
		if inModule {
			continue
		}
		held, err := s.stepTargetHeld(ctx, q, of, id)
		if err != nil || !held {
			return unread, err
		}
	}
	return apiaccess.ReadBodyProject(ctx, q, caller, step)
}

func (s *Server) stepTargetHeld(ctx context.Context, q core.Queryer, of routing.ProjectPath, value string) (bool, error) {
	switch of {
	case routing.ProjectPathIssue:
		return core.IssueHeld(ctx, q, value)
	case routing.ProjectPathProject:
		_, err := s.LoadProject(ctx, q, value)
		return requestkit.HeldUnlessNotFound(err)
	case routing.ProjectPathArtifact:
		_, err := core.LoadArtifactRowByID(ctx, q, value)
		return requestkit.HeldUnlessNotFound(err)
	case routing.ProjectPathAsk:
		return s.AskReads().In(q).Held(ctx, value)
	case routing.ProjectPathComment:
		return conversationkit.HeldV2(ctx, q, value, "comment", conversations.CommentHeldSQL)
	case routing.ProjectPathMessage:
		return conversationkit.HeldV2(ctx, q, value, "message", conversationkit.MessageHeldSQL)
	case routing.ProjectPathResult:
		return conversationkit.HeldV2(ctx, q, value, "check result", apiissues.ResultHeldSQL)
	}
	return true, nil
}
