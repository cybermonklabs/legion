package usecases

import (
	"context"
	"encoding/json"
	"errors"

	"net/http"

	"strings"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) JudgeIDPrefixes(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (requestkit.LayerJudgement, error) {
	readable, err := requestkit.Of(s.Server).ResolveStepPrefixes(ctx, q, caller, step)
	if err != nil {
		return requestkit.LayerJudgement{Refusal: err}, nil
	}
	return requestkit.LayerJudgement{Undecided: !readable}, nil
}

func (s *Server) JudgeFullMembersOnly(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (requestkit.LayerJudgement, error) {
	return requestkit.LayerJudgement{Refusal: apiaccess.FullMembersOnlyRefusal(*step.Route, caller.Viewer)}, nil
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
	return requestkit.LayerJudgement{Marked: ctx, Undecided: refusal != nil}, err
}

func (s *Server) JudgeProjectScope(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (requestkit.LayerJudgement, error) {
	return requestkit.LayerJudgement{Refusal: s.projectScopeRefusal(ctx, q, caller.Project, caller.Credential, caller.ReadsProjects, step.Route, step.Path)}, nil
}

func (s *Server) JudgeControllerRule(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (requestkit.LayerJudgement, error) {
	_, err := s.controllerScopeRefusal(ctx, q, caller.Actor, step.Route, step.Path)
	return requestkit.LayerJudgement{Refusal: err}, nil
}

func (s *Server) JudgeDelegatedWrite(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (requestkit.LayerJudgement, error) {
	route := step.Route
	if !route.Decoded() || !caller.Delegated() || route.Delegation == "" {
		return requestkit.LayerJudgement{}, nil
	}
	switch route.Body.Kind {
	case routing.BodyJSON, routing.BodyStateUnion, routing.BodyKindUnion:
	default:
		return requestkit.LayerJudgement{}, nil
	}
	decoded, delivery, decodeErr, err := s.delegatedWriteRefusal(ctx, q, caller.Project.Key(), caller.Actor.ID, route, step.Path, body)
	switch {
	case decodeErr != nil:
		return requestkit.LayerJudgement{Refusal: decodeErr}, nil
	case err != nil:
		step.Decoded = decoded
		return requestkit.LayerJudgement{Refusal: err}, nil
	case delivery != nil:
		return requestkit.LayerJudgement{Undecided: true}, nil
	}
	step.Decoded = decoded
	return requestkit.LayerJudgement{}, nil
}

func (*Server) JudgeV2Body(_ context.Context, _ core.Queryer, _ core.RuleCaller, step *core.RuleStep, body []byte) (requestkit.LayerJudgement, error) {
	if step.Decoded != nil {
		return requestkit.LayerJudgement{}, nil
	}
	step.Decoded = &core.V2Request{}
	switch step.Route.Body.Kind {
	case routing.BodyJSON, routing.BodyStateUnion, routing.BodyKindUnion:
		decoded, err := MustV2Decoder(*step.Route).decodeBody(step.Path, body)
		if err != nil {
			return requestkit.LayerJudgement{Refusal: err}, nil
		}
		step.Decoded = decoded
	}
	return requestkit.LayerJudgement{}, nil
}

func (s *Server) JudgeV2Authorities(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (requestkit.LayerJudgement, error) {
	if len(step.Route.Authorities) == 0 && !apiaccess.AddressesSessions(step.Route.Body) {
		return requestkit.LayerJudgement{}, nil
	}
	target := step.SentPath
	if target == "" {
		target = step.Route.Pattern
	}
	request, err := http.NewRequestWithContext(ctx, step.Route.Method, target, nil)
	if err != nil {
		return requestkit.LayerJudgement{}, err
	}
	for _, name := range routing.PatternWildcards(step.Route.Pattern) {
		request.SetPathValue(name, step.Path.PathValue(name))
	}
	_, err = s.authorityRefusal(ctx, q, caller.Actor, caller.Session, step.Route, request, step.Decoded)
	return requestkit.LayerJudgement{Refusal: err}, nil
}

func (*Server) JudgeV2Upload(_ context.Context, _ core.Queryer, _ core.RuleCaller, step *core.RuleStep, body []byte) (requestkit.LayerJudgement, error) {
	if step.Route.Body.Kind != routing.BodyUpload {
		return requestkit.LayerJudgement{}, nil
	}
	decoded, err := MustV2Decoder(*step.Route).decodeBody(step.Path, body)
	if err != nil {
		return requestkit.LayerJudgement{Refusal: err}, nil
	}
	step.Decoded = decoded
	return requestkit.LayerJudgement{}, nil
}

func (s *Server) JudgeStepTargets(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (requestkit.LayerJudgement, error) {
	readable, err := s.stepTargetsReadable(ctx, q, caller, step)
	return requestkit.LayerJudgement{Undecided: !readable}, err
}

func (s *Server) stepTargetsReadable(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep) (bool, error) {
	segments := strings.Split(step.Route.Pattern, "/")
	for index := 1; index < len(segments); index++ {
		of := requestkit.PathObjectOf(segments[index-1], segments[index])
		if of == routing.ProjectPathNone || of == routing.ProjectPathSession && step.Route.ProjectOf != routing.ProjectPathSession {
			continue
		}
		found, sees, err := core.ReadCallerRow(ctx, q, of, step.Path, caller.Viewer)
		if err != nil || !found || !sees {
			return false, err
		}
		held, err := s.stepTargetHeld(ctx, q, of, step.Path.PathValue(strings.Trim(segments[index], "{}")))
		if err != nil || !held {
			return false, err
		}
	}
	return bodyProjectReadable(ctx, q, caller, step)
}

func bodyProjectReadable(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep) (bool, error) {
	if step.Route.Scope != routing.ScopeProjectInBody || step.Decoded == nil {
		return true, nil
	}
	var body struct {
		Project string `json:"project"`
	}
	if json.Unmarshal(step.Decoded.Raw, &body) != nil {
		return true, nil
	}
	project := strings.TrimSpace(body.Project)
	if project == "" {
		return true, nil
	}
	found, sees, err := core.ReadCallerRow(ctx, q, routing.ProjectPathProject, core.StepPath{"key": project}, caller.Viewer)
	return found && sees, err
}

func (s *Server) stepTargetHeld(ctx context.Context, q core.Queryer, of routing.ProjectPath, value string) (bool, error) {
	switch of {
	case routing.ProjectPathIssue:
		return core.IssueHeld(ctx, q, value)
	case routing.ProjectPathProject:
		_, err := s.LoadProject(ctx, q, value)
		return heldUnlessNotFound(err)
	case routing.ProjectPathArtifact:
		_, err := core.LoadArtifactRowByID(ctx, q, value)
		return heldUnlessNotFound(err)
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

func heldUnlessNotFound(err error) (bool, error) {
	var refusal *apicode.Refused
	if errors.As(err, &refusal) && refusal.Code.Status() == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}

func (s *Server) JudgeSeenTarget(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (requestkit.LayerJudgement, error) {
	marked, err := apiaccess.Of(s.Server).SeenStepTarget(ctx, q, step.Route, step.Path, caller.Viewer)
	return requestkit.LayerJudgement{Marked: marked}, err
}
