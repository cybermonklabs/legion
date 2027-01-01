package usecases

import (
	"context"

	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func (*Server) JudgesNothing(context.Context, core.Queryer, core.RuleCaller, *core.RuleStep, []byte) (conversations.LayerJudgement, error) {
	return conversations.LayerJudgement{}, nil
}

func (s *Server) JudgeBodyDrain(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (conversations.LayerJudgement, error) {
	if limit, tooLarge := requestkit.Of(s.Server).BodyBoundOf(step.Route); int64(len(body)) > limit {
		judged, err := s.JudgeLimitedToken(ctx, q, caller, step, body)
		if err != nil {
			return conversations.LayerJudgement{}, err
		}
		var refusal *apicode.Refused
		if errors.As(judged.Refusal, &refusal) {
			_, status, _, _ := apirefusal.RenderCode(step.Route.RefusalFormForAPI(), refusal.Code, refusal.StatusOverride)
			if requestkit.BodyBoundKeepsStatus(status) {
				return judged, nil
			}
		}
		return conversations.LayerJudgement{InputRefusal: tooLarge}, nil
	}
	return conversations.LayerJudgement{}, nil
}

func (s *Server) JudgeLimitedToken(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	return conversations.LayerJudgement{Refusal: core.LimitedCallerRefusal(requestkit.LimitedGateActor(caller), core.LimitedTokenFactsOf(step.Route), s.LimitedTokenMessages(),
		step.Route.Method, step.Path)}, nil
}

func (*Server) JudgeCallerScopes(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	if step.Route.Sight == core.SightProjectSettingsForAPI {
		if err := core.FullMemberRefusal(requestkit.ProjectSettingsRefusal, caller.Viewer); err != nil {
			return conversations.LayerJudgement{Refusal: err}, nil
		}
	}
	return conversations.LayerJudgement{Refusal: requestkit.CallerScopesRefusal(caller.Actor, core.CallerKindFactsOf(step.Route.Caller.Kind))}, nil
}

func (s *Server) JudgeCallerRule(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	rule := step.Route.Caller
	var refusal error
	switch rule.Kind {
	case core.CallerSignedInForAPI, core.CallerPersonForAPI, core.CallerFollowerForAPI, core.CallerIssueCloserForAPI:
		return conversations.LayerJudgement{}, nil
	case core.CallerBearerForAPI:
		refusal = core.BearerRefusal(rule)
	case core.CallerIssueCreatorForAPI:
		refusal = core.IssueCreateScopeRefusal(core.IssueCreateNeitherScopeText)
	default:
		return conversations.LayerJudgement{}, fmt.Errorf("the capability check judges no caller rule %s, which %s %s states", requestkit.CallerKindName(rule.Kind), step.Route.Method, step.Route.Pattern)
	}
	if !core.CallerKindFactsOf(rule.Kind).Refuses(s.Server, nil, caller.Actor, caller.Human) {
		return conversations.LayerJudgement{}, nil
	}
	return conversations.LayerJudgement{Refusal: refusal}, nil
}

func (*Server) JudgeCallerRuleLate(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	rule := step.Route.Caller
	if rule.Kind == core.CallerIssueCloserForAPI {
		var input core.IssueCloseInput
		if step.Decoded != nil {
			input, _ = step.Decoded.Body.(core.IssueCloseInput)
		}
		if core.IssueCloserRefuses(caller, step.Path.PathValue("key"), input) {
			return conversations.LayerJudgement{Refusal: core.Errorf(core.CallerRuleRefusalCode(rule), "%s", core.CallerKindFactsOf(rule.Kind).Message)}, nil
		}
		return conversations.LayerJudgement{}, nil
	}
	if rule.Kind != core.CallerFollowerForAPI || core.ActsForAnySession(caller.Actor, caller.Human) {
		return conversations.LayerJudgement{}, nil
	}
	named, _ := step.Decoded.Body.(core.ActorInput)
	if core.WritesAnotherSession(rule, caller.Actor, step.Path, func() (model.Actor, error) { return core.SessionActorOf(ctx, q, caller.Actor, named.Actor) }) {
		return conversations.LayerJudgement{Refusal: core.Errorf(core.CallerRuleRefusalCode(rule), "%s", core.CallerKindFactsOf(rule.Kind).Message)}, nil
	}
	return conversations.LayerJudgement{}, nil
}

func (s *Server) JudgeIDPrefixes(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	if err := s.findNamedTargets(ctx, q, caller.Viewer, step); err != nil {
		return conversations.LayerJudgement{}, err
	}
	readable, err := requestkit.Of(s.Server).ResolveStepPrefixes(ctx, q, caller, step)
	var shared *refs.ErrPrefixAmbiguous
	if errors.As(err, &shared) && step.Route.IDs.Kind == "ask" {
		step.LeavePath(requestkit.InputNotResolvedStep("ask",
			"more than one ask has an id that starts so, and the command looks among the open asks of the session it runs in alone: give the ask's whole id"))
		return conversations.LayerJudgement{}, requestkit.ErrStepReadsStandIn
	}
	if err != nil {
		return conversations.LayerJudgement{Refusal: err}, nil
	}
	return conversations.LayerJudgement{Unreadable: !readable}, nil
}

func (s *Server) JudgeSignIn(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	if err := core.DeploysScopeRefusal(caller.Credential, step.Route.DeploysScope || step.Route.CallerIntrospection, s.DeploysRefusal); err != nil {
		return conversations.LayerJudgement{Refusal: err}, nil
	}
	if step.Route.CallerIntrospection {
		return conversations.LayerJudgement{}, nil
	}
	return conversations.LayerJudgement{Refusal: core.SignInRefusal(caller.Actor, caller.Broker)}, nil
}

func (s *Server) JudgeProjectScope(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	return conversations.LayerJudgement{Refusal: s.projectScopeRefusal(ctx, q, caller.Project, caller.Credential, caller.ReadsProjects, step.Route, step.Path)}, nil
}

func (s *Server) JudgeControllerRule(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	_, err := s.controllerScopeRefusal(ctx, q, caller.Actor, step.Route, step.Path)
	return conversations.LayerJudgement{Refusal: err}, nil
}

func (s *Server) JudgeDelegatedWrite(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (conversations.LayerJudgement, error) {
	route := step.Route
	if !route.Decoded() || !caller.Delegated() || route.Delegation == "" {
		return conversations.LayerJudgement{}, nil
	}
	switch route.Body.Kind {
	case core.BodyJSONForAPI, core.BodyStateUnionForAPI, core.BodyKindUnionForAPI:
	default:
		return conversations.LayerJudgement{}, nil
	}
	decoded, delivery, decodeErr, err := s.delegatedWriteRefusal(ctx, q, caller.Project.Key(), caller.Actor.ID, route, step.Path, body)
	switch {
	case decodeErr != nil:
		return conversations.LayerJudgement{InputRefusal: decodeErr}, nil
	case err != nil:
		step.Decoded = decoded
		return conversations.LayerJudgement{Refusal: err}, nil
	case delivery != nil:
		return conversations.LayerJudgement{AtCall: core.RuleAtCallOf(apicode.DelegationOnlyToken,
			"the delivery names another session, and only the Envoy listener says whether this subject holds the message's role or replaced that session")}, nil
	}
	step.Decoded = decoded
	return conversations.LayerJudgement{}, nil
}

func (*Server) JudgeV2Body(_ context.Context, _ core.Queryer, _ core.RuleCaller, step *core.RuleStep, body []byte) (conversations.LayerJudgement, error) {
	if step.Decoded != nil {
		return conversations.LayerJudgement{}, nil
	}
	step.Decoded = &core.V2Request{}
	switch step.Route.Body.Kind {
	case core.BodyJSONForAPI, core.BodyStateUnionForAPI, core.BodyKindUnionForAPI:
		decoded, err := MustV2Decoder(*step.Route).decodeBody(step.Path, body)
		if err != nil {
			return conversations.LayerJudgement{InputRefusal: err}, nil
		}
		step.Decoded = decoded
	}
	return conversations.LayerJudgement{}, nil
}

func (*Server) JudgeCredentialCreationStates(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	return conversations.LayerJudgement{Refusal: requestkit.CredentialCreationStateRefusal(caller.Credential, step.Route, step.Decoded)}, nil
}

func (*Server) JudgeApproveOnlyStates(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	return conversations.LayerJudgement{Refusal: requestkit.ApproveOnlyStateRefusal(caller.Credential, step.Route, step.Decoded)}, nil
}

func (s *Server) JudgeV2Authorities(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	if len(step.Route.Authorities) == 0 && !access.AddressesSessions(step.Route.Body) {
		return conversations.LayerJudgement{}, nil
	}
	target := step.SentPath
	if target == "" {
		target = step.Route.Pattern
	}
	request, err := http.NewRequestWithContext(ctx, step.Route.Method, target, nil)
	if err != nil {
		return conversations.LayerJudgement{}, err
	}
	for _, name := range core.PatternWildcards(step.Route.Pattern) {
		request.SetPathValue(name, step.Path.PathValue(name))
	}
	_, err = s.authorityRefusal(ctx, q, caller.Actor, caller.Session, step.Route, request, step.Decoded)
	return conversations.LayerJudgement{Refusal: err}, nil
}

func (s *Server) JudgeClosedOwner(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	readable, err := requestkit.Of(s.Server).ClosedOwnerRefusal(ctx, q, caller.ReadsProjects, step.Route, step.Path)
	if err != nil {
		return conversations.LayerJudgement{Refusal: err}, nil
	}
	return conversations.LayerJudgement{Unreadable: !readable}, nil
}

// JudgeApproveOnlyAskAnswer judges a call with no Idempotency-Key as one with it: the handler then
// refuses what the gate leaves to it.
func (s *Server) JudgeApproveOnlyAskAnswer(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	if !step.Route.ApproveApprovalAsks || caller.Credential == nil || !caller.Credential.ApproveOnly {
		return conversations.LayerJudgement{}, nil
	}
	found, sees, err := core.ReadCallerRow(ctx, q, core.ProjectPathAskForAPI, step.Path, caller.Viewer)
	if err != nil || !found || !sees {
		return conversations.LayerJudgement{Unreadable: true}, err
	}
	kind, err := requestkit.AskKind(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return conversations.LayerJudgement{}, err
	}
	return conversations.LayerJudgement{Refusal: asking.RefuseApproveOnly(kind)}, nil
}

func (*Server) JudgeV2Upload(_ context.Context, _ core.Queryer, _ core.RuleCaller, step *core.RuleStep, body []byte) (conversations.LayerJudgement, error) {
	if step.Route.Body.Kind != core.BodyUploadForAPI {
		return conversations.LayerJudgement{}, nil
	}
	if step.File {
		decoded, err := requestkit.DecodeFileUpload(step.Route, body)
		step.Decoded = decoded
		return conversations.LayerJudgement{InputRefusal: err}, nil
	}
	decoded, err := MustV2Decoder(*step.Route).decodeBody(step.Path, body)
	if err != nil {
		return conversations.LayerJudgement{InputRefusal: err}, nil
	}
	step.Decoded = decoded
	return conversations.LayerJudgement{}, nil
}

func (s *Server) JudgeStepTargets(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	if core.JudgedRoutes[step.Route.Method+" "+step.Route.Pattern].ReadsTargets {
		return conversations.LayerJudgement{}, nil
	}
	read, err := s.readStepTargets(ctx, q, caller, *step)
	if err != nil {
		return conversations.LayerJudgement{}, err
	}
	return conversations.LayerJudgement{Unreadable: read == access.TargetUnread, UnreadInHandler: read == access.TargetUnreadInHandler}, nil
}

func (s *Server) JudgeSeenTarget(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	marked, err := apiaccess.Of(s.Server).SeenStepTarget(ctx, q, step.Route, step.Path, caller.Viewer)
	return conversations.LayerJudgement{Marked: marked}, err
}
