package usecases

import (
	"context"

	"errors"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"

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
		if err := s.findNamedTargets(ctx, q, caller.Viewer, step); err != nil {
			return requestkit.LayerJudgement{}, err
		}
		id, _ := requestkit.CanonicalUUIDSpelling(step.Path.PathValue("id"))
		viewer := refs.Viewer{Human: caller.Human, Session: caller.Session, Origins: s.Deps.Origins, Projects: caller.Viewer}
		_, allowed, err := s.markedDeleteAdmits(ctx, q, flag, id, caller.Actor, viewer)
		if errors.Is(err, requestkit.ErrStepReadsStandIn) {
			return requestkit.LayerJudgement{}, err
		}
		if allowed {
			refusal = nil
		}
	}
	return requestkit.LayerJudgement{Refusal: refusal, Marked: context.WithValue(ctx, documents.DocumentDeleteRequestFlagKey{}, flag)}, nil
}

func (s *Server) JudgeIDPrefixes(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (requestkit.LayerJudgement, error) {
	if err := s.findNamedTargets(ctx, q, caller.Viewer, step); err != nil {
		return requestkit.LayerJudgement{}, err
	}
	readable, err := requestkit.Of(s.Server).ResolveStepPrefixes(ctx, q, caller, step)
	var shared *refs.ErrPrefixAmbiguous
	if errors.As(err, &shared) && step.Route.IDs.Kind == "ask" {
		step.LeavePath(requestkit.InputNotResolvedStep("ask",
			"more than one ask has an id that starts so, and the command looks among the open asks of the session it runs in alone: give the ask's whole id"))
		return requestkit.LayerJudgement{}, requestkit.ErrStepReadsStandIn
	}
	if err != nil {
		return requestkit.LayerJudgement{Refusal: err}, nil
	}
	return requestkit.LayerJudgement{Unreadable: !readable}, nil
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
	case core.BodyJSONForAPI, core.BodyStateUnionForAPI, core.BodyKindUnionForAPI:
	default:
		return requestkit.LayerJudgement{}, nil
	}
	decoded, delivery, decodeErr, err := s.delegatedWriteRefusal(ctx, q, caller.Project.Key(), caller.Actor.ID, route, step.Path, body)
	switch {
	case decodeErr != nil:
		return requestkit.LayerJudgement{InputRefusal: decodeErr}, nil
	case err != nil:
		step.Decoded = decoded
		return requestkit.LayerJudgement{Refusal: err}, nil
	case delivery != nil:
		return requestkit.LayerJudgement{AtCall: core.RuleAtCallOf(apicode.DelegationOnlyToken,
			"the delivery names another session, and only the Envoy listener says whether this subject holds the message's role or replaced that session")}, nil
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
	case core.BodyJSONForAPI, core.BodyStateUnionForAPI, core.BodyKindUnionForAPI:
		decoded, err := MustV2Decoder(*step.Route).decodeBody(step.Path, body)
		if err != nil {
			return requestkit.LayerJudgement{InputRefusal: err}, nil
		}
		step.Decoded = decoded
	}
	return requestkit.LayerJudgement{}, nil
}

func (s *Server) JudgeV2Authorities(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (requestkit.LayerJudgement, error) {
	if len(step.Route.Authorities) == 0 && !access.AddressesSessions(step.Route.Body) {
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
	for _, name := range core.PatternWildcards(step.Route.Pattern) {
		request.SetPathValue(name, step.Path.PathValue(name))
	}
	_, err = s.authorityRefusal(ctx, q, caller.Actor, caller.Session, step.Route, request, step.Decoded)
	return requestkit.LayerJudgement{Refusal: err}, nil
}

func (*Server) JudgeV2Upload(_ context.Context, _ core.Queryer, _ core.RuleCaller, step *core.RuleStep, body []byte) (requestkit.LayerJudgement, error) {
	if step.Route.Body.Kind != core.BodyUploadForAPI {
		return requestkit.LayerJudgement{}, nil
	}
	if step.File {
		decoded, err := requestkit.DecodeFileUpload(step.Route, body)
		step.Decoded = decoded
		return requestkit.LayerJudgement{InputRefusal: err}, nil
	}
	decoded, err := MustV2Decoder(*step.Route).decodeBody(step.Path, body)
	if err != nil {
		return requestkit.LayerJudgement{InputRefusal: err}, nil
	}
	step.Decoded = decoded
	return requestkit.LayerJudgement{}, nil
}

func (s *Server) JudgeStepTargets(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (requestkit.LayerJudgement, error) {
	if core.JudgedRoutes[step.Route.Method+" "+step.Route.Pattern].ReadsTargets {
		return requestkit.LayerJudgement{}, nil
	}
	read, err := s.readStepTargets(ctx, q, caller, *step)
	if err != nil {
		return requestkit.LayerJudgement{}, err
	}
	return requestkit.LayerJudgement{Unreadable: read == access.TargetUnread, UnreadInHandler: read == access.TargetUnreadInHandler}, nil
}

func (s *Server) JudgeSeenTarget(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (requestkit.LayerJudgement, error) {
	marked, err := apiaccess.Of(s.Server).SeenStepTarget(ctx, q, step.Route, step.Path, caller.Viewer)
	return requestkit.LayerJudgement{Marked: marked}, err
}
