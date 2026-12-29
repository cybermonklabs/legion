package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type layerJudge func(s *server, ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, body []byte) (layerJudgement, error)

type layerJudgement struct {
	refusal         error
	inputRefusal    error
	unreadable      bool
	unreadInHandler bool
	atCall          *ruleAtCall
	marked          context.Context
}

func routeUsesControllerRule(route apiRoute) bool {
	return routeWrites(route) && callerRuleAlternative(route.Caller) == controllerRule
}

func (*server) judgesNothing(context.Context, queryer, ruleCaller, *ruleStep, []byte) (layerJudgement, error) {
	return layerJudgement{}, nil
}

func (s *server) judgeBodyDrain(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, body []byte) (layerJudgement, error) {
	if limit, tooLarge := s.bodyBoundOf(step.route); int64(len(body)) > limit {
		judged, err := s.judgeLimitedToken(ctx, q, caller, step, body)
		if err != nil {
			return layerJudgement{}, err
		}
		var refusal *apiError
		if errors.As(judged.refusal, &refusal) {
			_, status := renderCode(step.route.Version, refusal.code, refusal.statusOverride)
			if bodyBoundKeepsStatus(status) {
				return judged, nil
			}
		}
		return layerJudgement{inputRefusal: tooLarge}, nil
	}
	return layerJudgement{}, nil
}

func (s *server) judgeLimitedToken(_ context.Context, _ queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: limitedCallerRefusal(limitedGateActor(caller), limitedTokenFactsOf(step.route), s.limitedTokenMessages(),
		step.route.Method, step.path)}, nil
}

func (*server) judgeCallerScopes(_ context.Context, _ queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	if step.route.Sight == sightProjectSettings {
		if err := fullMemberRefusal(projectSettingsRefusal, caller.viewer); err != nil {
			return layerJudgement{refusal: err}, nil
		}
	}
	return layerJudgement{refusal: callerScopesRefusal(caller.actor, callerKindFactsOf(step.route.Caller.Kind))}, nil
}

func (s *server) judgeCallerRule(_ context.Context, _ queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	rule := step.route.Caller
	var refusal error
	switch rule.Kind {
	case callerSignedIn, callerPerson, callerFollower:
		return layerJudgement{}, nil
	case callerBearer:
		refusal = bearerRefusal(rule)
	case callerIssueCreator:
		refusal = issueCreateScopeRefusal(issueCreateNeitherScopeText)
	default:
		return layerJudgement{}, fmt.Errorf("the capability check judges no caller rule %s, which %s %s states", callerKindName(rule.Kind), step.route.Method, step.route.Pattern)
	}
	if !callerKindFactsOf(rule.Kind).refuses(s, nil, caller.actor, caller.human) {
		return layerJudgement{}, nil
	}
	return layerJudgement{refusal: refusal}, nil
}

func (*server) judgeCallerRuleLate(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	rule := step.route.Caller
	if rule.Kind != callerFollower || actsForAnySession(caller.actor, caller.human) {
		return layerJudgement{}, nil
	}
	named, _ := step.decoded.body.(actorInput)
	if rule.writesAnotherSession(caller.actor, step.path, func() (model.Actor, error) { return sessionActorOf(ctx, q, caller.actor, named.Actor) }) {
		return layerJudgement{refusal: errorf(callerRuleRefusalCode(rule), "%s", callerKindFactsOf(rule.Kind).message)}, nil
	}
	return layerJudgement{}, nil
}

func (s *server) judgeIDPrefixes(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	if err := s.findNamedTargets(ctx, q, caller.viewer, step); err != nil {
		return layerJudgement{}, err
	}
	readable, err := s.resolveStepPrefixes(ctx, q, caller, step)
	var shared *refs.ErrPrefixAmbiguous
	if errors.As(err, &shared) && step.route.IDs.Kind == "ask" {
		step.leavePath(inputNotResolvedStep("ask",
			"more than one ask has an id that starts so, and the command looks among the open asks of the session it runs in alone: give the ask's whole id"))
		return layerJudgement{}, errStepReadsStandIn
	}
	if err != nil {
		return layerJudgement{refusal: err}, nil
	}
	return layerJudgement{unreadable: !readable}, nil
}

func (s *server) judgeSignIn(_ context.Context, _ queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	if err := deploysScopeRefusal(caller.credential, step.route.DeploysScope || step.route.CallerIntrospection, s.deploysRefusal); err != nil {
		return layerJudgement{refusal: err}, nil
	}
	if step.route.CallerIntrospection {
		return layerJudgement{}, nil
	}
	return layerJudgement{refusal: signInRefusal(caller.actor, caller.broker)}, nil
}

func (s *server) judgeProjectScope(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: s.projectScopeRefusal(ctx, q, caller.project, caller.credential, caller.readsProjects, step.route, step.path)}, nil
}

func (s *server) judgeControllerRule(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	_, err := s.controllerScopeRefusal(ctx, q, caller.actor, step.route, step.path)
	return layerJudgement{refusal: err}, nil
}

func (s *server) judgeDelegatedWrite(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, body []byte) (layerJudgement, error) {
	route := step.route
	if !route.decoded() || !caller.delegated() || route.Delegation == "" {
		return layerJudgement{}, nil
	}
	switch route.Body.Kind {
	case bodyJSON, bodyStateUnion, bodyKindUnion:
	default:
		return layerJudgement{}, nil
	}
	decoded, delivery, decodeErr, err := s.delegatedWriteRefusal(ctx, q, caller.project, caller.actor.ID, route, step.path, body)
	switch {
	case decodeErr != nil:
		return layerJudgement{inputRefusal: decodeErr}, nil
	case err != nil:
		step.decoded = decoded
		return layerJudgement{refusal: err}, nil
	case delivery != nil:
		return layerJudgement{atCall: ruleAtCallOf(apicode.DelegationOnlyToken,
			"the delivery names another session, and only the Envoy listener says whether this subject holds the message's role or replaced that session")}, nil
	}
	step.decoded = decoded
	return layerJudgement{}, nil
}

func (*server) judgeV2Body(_ context.Context, _ queryer, _ ruleCaller, step *ruleStep, body []byte) (layerJudgement, error) {
	if step.decoded != nil {
		return layerJudgement{}, nil
	}
	step.decoded = &v2Request{}
	switch step.route.Body.Kind {
	case bodyJSON, bodyStateUnion, bodyKindUnion:
		decoded, err := mustV2Decoder(*step.route).decodeBody(step.path, body)
		if err != nil {
			return layerJudgement{inputRefusal: err}, nil
		}
		step.decoded = decoded
	}
	return layerJudgement{}, nil
}

func (s *server) judgeOwnerlessComment(ctx context.Context, q queryer, _ ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	if !writesAComment(*step.route) {
		return layerJudgement{}, nil
	}
	return layerJudgement{refusal: s.ownerlessRefusal(ctx, q, step.path.PathValue("id"))}, nil
}

func (*server) judgeCredentialCreationStates(_ context.Context, _ queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: credentialCreationStateRefusal(caller.credential, step.route, step.decoded)}, nil
}

func (*server) judgeApproveOnlyStates(_ context.Context, _ queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: approveOnlyStateRefusal(caller.credential, step.route, step.decoded)}, nil
}

func (s *server) judgeV2Authorities(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	if len(step.route.Authorities) == 0 && !addressesSessions(step.route.Body) {
		return layerJudgement{}, nil
	}
	target := step.sentPath
	if target == "" {
		target = step.route.Pattern
	}
	request, err := http.NewRequestWithContext(ctx, step.route.Method, target, nil)
	if err != nil {
		return layerJudgement{}, err
	}
	for _, name := range PatternWildcards(step.route.Pattern) {
		request.SetPathValue(name, step.path.PathValue(name))
	}
	_, err = s.authorityRefusal(ctx, q, caller.actor, caller.session, step.route, request, step.decoded)
	return layerJudgement{refusal: err}, nil
}

func (s *server) judgeClosedOwner(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	readable, err := s.closedOwnerRefusal(ctx, q, caller.readsProjects, step.route, step.path)
	if err != nil {
		return layerJudgement{refusal: err}, nil
	}
	return layerJudgement{unreadable: !readable}, nil
}

// judgeApproveOnlyAskAnswer judges a call with no Idempotency-Key as one with it: the handler then
// refuses what the gate leaves to it.
func (s *server) judgeApproveOnlyAskAnswer(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	if !step.route.ApproveApprovalAsks || caller.credential == nil || !caller.credential.ApproveOnly {
		return layerJudgement{}, nil
	}
	found, sees, err := readCallerRow(ctx, q, projectPathAsk, step.path, caller.viewer)
	if err != nil || !found || !sees {
		return layerJudgement{unreadable: true}, err
	}
	kind, err := askKind(ctx, q, step.path.PathValue("id"))
	if err != nil {
		return layerJudgement{}, err
	}
	return layerJudgement{refusal: approveOnlyAnswerRefusal(true, kind)}, nil
}

func (*server) judgeV2Upload(_ context.Context, _ queryer, _ ruleCaller, step *ruleStep, body []byte) (layerJudgement, error) {
	if step.route.Body.Kind != bodyUpload {
		return layerJudgement{}, nil
	}
	if step.file {
		decoded, err := decodeFileUpload(step.route, body)
		step.decoded = decoded
		return layerJudgement{inputRefusal: err}, nil
	}
	decoded, err := mustV2Decoder(*step.route).decodeBody(step.path, body)
	if err != nil {
		return layerJudgement{inputRefusal: err}, nil
	}
	step.decoded = decoded
	return layerJudgement{}, nil
}

// decodeFileUpload reads the members of a step whose call sends them as the fields of a multipart
// form, beside its file.
func decodeFileUpload(route *apiRoute, data []byte) (*v2Request, error) {
	decoded := &v2Request{bodyRead: true}
	if err := json.Unmarshal(data, &decoded.members); err != nil {
		return nil, fmt.Errorf("read the members of an upload: %w", err)
	}
	fields := make(map[string][]string, len(decoded.members))
	for name, value := range decoded.members {
		text := string(value)
		_ = json.Unmarshal(value, &text)
		fields[name] = []string{text}
	}
	var err error
	decoded.body, err = decodeUploadForm(reflect.TypeOf(route.Body.Type), fields)
	return decoded, err
}

func (s *server) judgeStepTargets(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	if judgedRoutes[step.route.Method+" "+step.route.Pattern].readsTargets {
		return layerJudgement{}, nil
	}
	read, err := s.readStepTargets(ctx, q, caller, *step)
	if err != nil {
		return layerJudgement{}, err
	}
	return layerJudgement{unreadable: read == targetUnread, unreadInHandler: read == targetUnreadInHandler}, nil
}

func (s *server) judgeSeenTarget(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	marked, err := s.seenStepTarget(ctx, q, step.route, step.path, caller.viewer)
	return layerJudgement{marked: marked}, err
}
