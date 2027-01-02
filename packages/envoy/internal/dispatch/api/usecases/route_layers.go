package usecases

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *Server) JudgeCallerScopes(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (requestkit.LayerJudgement, error) {
	if step.Route.Sight == core.SightProjectSettingsForAPI {
		if err := core.FullMemberRefusal(requestkit.ProjectSettingsRefusal, caller.Viewer); err != nil {
			return requestkit.LayerJudgement{Refusal: err}, nil
		}
	}
	facts := core.CallerKindFactsOf(step.Route.Caller.Kind)
	refusal := requestkit.CallerScopesRefusal(caller.Actor, facts)
	if facts.Alternative != core.DocumentDeleteRuleForAPI {
		return requestkit.LayerJudgement{Refusal: refusal}, nil
	}
	flag := s.DocumentDeleteFlag()
	if refusal != nil {
		id, _ := requestkit.CanonicalUUIDSpelling(step.Path.PathValue("id"))
		viewer := refs.Viewer{Human: caller.Human, Session: caller.Session, Origins: s.Deps.Origins, Projects: caller.Viewer}
		_, allowed, err := s.markedDeleteAdmits(ctx, q, flag, id, caller.Actor, viewer)
		if err == nil && allowed {
			refusal = nil
		}
	}
	return requestkit.LayerJudgement{Refusal: refusal, Marked: context.WithValue(ctx, documents.DocumentDeleteRequestFlagKey{}, flag)}, nil
}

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
	if err := apiaccess.SightClassRefusal(route, caller.Viewer); err != nil {
		return requestkit.LayerJudgement{Refusal: err}, nil
	}
	if !requestkit.SightReadsPathRow(route.Sight) || (&apiaccess.Server{Server: s.Server}).HeldByTheHiddenTargetCheck(route) || apiaccess.BrowserRefusedLater(route, caller.Human) {
		return requestkit.LayerJudgement{Marked: ctx}, nil
	}
	if (&apiaccess.Server{Server: s.Server}).SightPassesUnread(route, step.Path.PathValue("key"), caller.Actor, caller.Human, caller.Viewer, true) {
		return requestkit.LayerJudgement{Marked: ctx}, nil
	}
	refusal, err := apiaccess.SightRowRefusal(ctx, q, route, step.Path, caller.Viewer)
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

// JudgeStepTargets reads the issue that a route's path names. It fails for a path that names another
// kind of object, until it judges that kind too.
func (*Server) JudgeStepTargets(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (requestkit.LayerJudgement, error) {
	segments := strings.Split(step.Route.Pattern, "/")
	for index := 1; index < len(segments); index++ {
		switch requestkit.PathObjectOf(segments[index-1], segments[index]) {
		case routing.ProjectPathNone:
		case routing.ProjectPathIssue:
			found, sees, err := core.ReadCallerRow(ctx, q, routing.ProjectPathIssue, step.Path, caller.Viewer)
			if err != nil || !found || !sees {
				return requestkit.LayerJudgement{Undecided: true}, err
			}
			held, err := core.IssueHeld(ctx, q, step.Path.PathValue("key"))
			if err != nil || !held {
				return requestkit.LayerJudgement{Undecided: true}, err
			}
		default:
			return requestkit.LayerJudgement{}, fmt.Errorf("no layer judges the object %s that %s %s names", segments[index], step.Route.Method, step.Route.Pattern)
		}
	}
	return requestkit.LayerJudgement{}, nil
}

func (s *Server) JudgeSeenTarget(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (requestkit.LayerJudgement, error) {
	marked, err := apiaccess.Of(s.Server).SeenStepTarget(ctx, q, step.Route, step.Path, caller.Viewer)
	return requestkit.LayerJudgement{Marked: marked}, err
}
