package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

type layerJudge func(s *server, ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (conversations.LayerJudgement, error)

func routeUsesControllerRule(route core.ApiRoute) bool {
	return routeWrites(route) && callerRuleAlternative(route.Caller) == core.ControllerRuleForAPI
}

func (*server) judgesNothing(context.Context, core.Queryer, core.RuleCaller, *core.RuleStep, []byte) (conversations.LayerJudgement, error) {
	return conversations.LayerJudgement{}, nil
}

func (s *server) judgeBodyDrain(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (conversations.LayerJudgement, error) {
	if limit, tooLarge := s.bodyBoundOf(step.Route); int64(len(body)) > limit {
		judged, err := s.judgeLimitedToken(ctx, q, caller, step, body)
		if err != nil {
			return conversations.LayerJudgement{}, err
		}
		var refusal *apicode.Refused
		if errors.As(judged.Refusal, &refusal) {
			_, status, _, _ := apirefusal.RenderCode(step.Route.RefusalFormForAPI(), refusal.Code, refusal.StatusOverride)
			if bodyBoundKeepsStatus(status) {
				return judged, nil
			}
		}
		return conversations.LayerJudgement{InputRefusal: tooLarge}, nil
	}
	return conversations.LayerJudgement{}, nil
}

func (s *server) judgeLimitedToken(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	return conversations.LayerJudgement{Refusal: core.LimitedCallerRefusal(limitedGateActor(caller), core.LimitedTokenFactsOf(step.Route), s.LimitedTokenMessages(),
		step.Route.Method, step.Path)}, nil
}

func (*server) judgeCallerScopes(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	if step.Route.Sight == core.SightProjectSettingsForAPI {
		if err := core.FullMemberRefusal(projectSettingsRefusal, caller.Viewer); err != nil {
			return conversations.LayerJudgement{Refusal: err}, nil
		}
	}
	return conversations.LayerJudgement{Refusal: callerScopesRefusal(caller.Actor, core.CallerKindFactsOf(step.Route.Caller.Kind))}, nil
}

func (s *server) judgeCallerRule(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	rule := step.Route.Caller
	var refusal error
	switch rule.Kind {
	case core.CallerSignedInForAPI, core.CallerPersonForAPI, core.CallerFollowerForAPI:
		return conversations.LayerJudgement{}, nil
	case core.CallerBearerForAPI:
		refusal = core.BearerRefusal(rule)
	case core.CallerIssueCreatorForAPI:
		refusal = core.IssueCreateScopeRefusal(core.IssueCreateNeitherScopeText)
	default:
		return conversations.LayerJudgement{}, fmt.Errorf("the capability check judges no caller rule %s, which %s %s states", callerKindName(rule.Kind), step.Route.Method, step.Route.Pattern)
	}
	if !core.CallerKindFactsOf(rule.Kind).Refuses(s.Server, nil, caller.Actor, caller.Human) {
		return conversations.LayerJudgement{}, nil
	}
	return conversations.LayerJudgement{Refusal: refusal}, nil
}

func (*server) judgeCallerRuleLate(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	rule := step.Route.Caller
	if rule.Kind != core.CallerFollowerForAPI || core.ActsForAnySession(caller.Actor, caller.Human) {
		return conversations.LayerJudgement{}, nil
	}
	named, _ := step.Decoded.Body.(core.ActorInput)
	if rule.WritesAnotherSession(caller.Actor, step.Path, func() (model.Actor, error) { return core.SessionActorOf(ctx, q, caller.Actor, named.Actor) }) {
		return conversations.LayerJudgement{Refusal: core.Errorf(core.CallerRuleRefusalCode(rule), "%s", core.CallerKindFactsOf(rule.Kind).Message)}, nil
	}
	return conversations.LayerJudgement{}, nil
}

func (s *server) judgeIDPrefixes(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	if err := s.findNamedTargets(ctx, q, caller.Viewer, step); err != nil {
		return conversations.LayerJudgement{}, err
	}
	readable, err := s.resolveStepPrefixes(ctx, q, caller, step)
	var shared *refs.ErrPrefixAmbiguous
	if errors.As(err, &shared) && step.Route.IDs.Kind == "ask" {
		step.LeavePath(inputNotResolvedStep("ask",
			"more than one ask has an id that starts so, and the command looks among the open asks of the session it runs in alone: give the ask's whole id"))
		return conversations.LayerJudgement{}, errStepReadsStandIn
	}
	if err != nil {
		return conversations.LayerJudgement{Refusal: err}, nil
	}
	return conversations.LayerJudgement{Unreadable: !readable}, nil
}

func (s *server) judgeSignIn(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	if err := core.DeploysScopeRefusal(caller.Credential, step.Route.DeploysScope || step.Route.CallerIntrospection, s.DeploysRefusal); err != nil {
		return conversations.LayerJudgement{Refusal: err}, nil
	}
	if step.Route.CallerIntrospection {
		return conversations.LayerJudgement{}, nil
	}
	return conversations.LayerJudgement{Refusal: core.SignInRefusal(caller.Actor, caller.Broker)}, nil
}

func (s *server) judgeProjectScope(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	return conversations.LayerJudgement{Refusal: s.projectScopeRefusal(ctx, q, caller.Project, caller.Credential, caller.ReadsProjects, step.Route, step.Path)}, nil
}

func (s *server) judgeControllerRule(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	_, err := s.controllerScopeRefusal(ctx, q, caller.Actor, step.Route, step.Path)
	return conversations.LayerJudgement{Refusal: err}, nil
}

func (s *server) judgeDelegatedWrite(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (conversations.LayerJudgement, error) {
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

func (*server) judgeV2Body(_ context.Context, _ core.Queryer, _ core.RuleCaller, step *core.RuleStep, body []byte) (conversations.LayerJudgement, error) {
	if step.Decoded != nil {
		return conversations.LayerJudgement{}, nil
	}
	step.Decoded = &core.V2Request{}
	switch step.Route.Body.Kind {
	case core.BodyJSONForAPI, core.BodyStateUnionForAPI, core.BodyKindUnionForAPI:
		decoded, err := mustV2Decoder(*step.Route).decodeBody(step.Path, body)
		if err != nil {
			return conversations.LayerJudgement{InputRefusal: err}, nil
		}
		step.Decoded = decoded
	}
	return conversations.LayerJudgement{}, nil
}

func (*server) judgeCredentialCreationStates(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	return conversations.LayerJudgement{Refusal: credentialCreationStateRefusal(caller.Credential, step.Route, step.Decoded)}, nil
}

func (*server) judgeApproveOnlyStates(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	return conversations.LayerJudgement{Refusal: approveOnlyStateRefusal(caller.Credential, step.Route, step.Decoded)}, nil
}

func (s *server) judgeV2Authorities(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	if len(step.Route.Authorities) == 0 && !core.AddressesSessions(step.Route.Body) {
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

func (s *server) judgeClosedOwner(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	readable, err := s.closedOwnerRefusal(ctx, q, caller.ReadsProjects, step.Route, step.Path)
	if err != nil {
		return conversations.LayerJudgement{Refusal: err}, nil
	}
	return conversations.LayerJudgement{Unreadable: !readable}, nil
}

// judgeApproveOnlyAskAnswer judges a call with no Idempotency-Key as one with it: the handler then
// refuses what the gate leaves to it.
func (s *server) judgeApproveOnlyAskAnswer(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	if !step.Route.ApproveApprovalAsks || caller.Credential == nil || !caller.Credential.ApproveOnly {
		return conversations.LayerJudgement{}, nil
	}
	found, sees, err := core.ReadCallerRow(ctx, q, core.ProjectPathAskForAPI, step.Path, caller.Viewer)
	if err != nil || !found || !sees {
		return conversations.LayerJudgement{Unreadable: true}, err
	}
	kind, err := askKind(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return conversations.LayerJudgement{}, err
	}
	return conversations.LayerJudgement{Refusal: asking.RefuseApproveOnly(kind)}, nil
}

func (*server) judgeV2Upload(_ context.Context, _ core.Queryer, _ core.RuleCaller, step *core.RuleStep, body []byte) (conversations.LayerJudgement, error) {
	if step.Route.Body.Kind != core.BodyUploadForAPI {
		return conversations.LayerJudgement{}, nil
	}
	if step.File {
		decoded, err := decodeFileUpload(step.Route, body)
		step.Decoded = decoded
		return conversations.LayerJudgement{InputRefusal: err}, nil
	}
	decoded, err := mustV2Decoder(*step.Route).decodeBody(step.Path, body)
	if err != nil {
		return conversations.LayerJudgement{InputRefusal: err}, nil
	}
	step.Decoded = decoded
	return conversations.LayerJudgement{}, nil
}

// decodeFileUpload reads the members of a step whose call sends them as the fields of a multipart
// form, beside its file.
func decodeFileUpload(route *core.ApiRoute, data []byte) (*core.V2Request, error) {
	decoded := &core.V2Request{BodyRead: true}
	if err := json.Unmarshal(data, &decoded.Members); err != nil {
		return nil, fmt.Errorf("read the members of an upload: %w", err)
	}
	fields := make(map[string][]string, len(decoded.Members))
	for name, value := range decoded.Members {
		text := string(value)
		_ = json.Unmarshal(value, &text)
		fields[name] = []string{text}
	}
	var err error
	decoded.Body, err = decodeUploadForm(reflect.TypeOf(route.Body.Type), fields)
	return decoded, err
}

func (s *server) judgeStepTargets(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	if core.JudgedRoutes[step.Route.Method+" "+step.Route.Pattern].ReadsTargets {
		return conversations.LayerJudgement{}, nil
	}
	read, err := s.readStepTargets(ctx, q, caller, *step)
	if err != nil {
		return conversations.LayerJudgement{}, err
	}
	return conversations.LayerJudgement{Unreadable: read == core.TargetUnread, UnreadInHandler: read == core.TargetUnreadInHandler}, nil
}

func (s *server) judgeSeenTarget(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	marked, err := s.seenStepTarget(ctx, q, step.Route, step.Path, caller.Viewer)
	return conversations.LayerJudgement{Marked: marked}, err
}
