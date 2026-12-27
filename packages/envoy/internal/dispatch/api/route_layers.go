package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type routeLayer struct {
	applies func(*apiRoute) bool
	wrap    func(*server, apiRoute, http.HandlerFunc) http.HandlerFunc
	judge   layerJudge
}

type layerJudge func(s *server, ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, body []byte) (layerJudgement, error)

type layerJudgement struct {
	refusal         error
	inputRefusal    error
	unreadable      bool
	unreadInHandler bool
	atCall          *ruleAtCall
	marked          context.Context
}

var routeLayerTable = []routeLayer{
	{applies: routeWrites, wrap: (*server).drainBeforeAnswer, judge: (*server).judgeBodyDrain},
	{applies: everyRoute, wrap: (*server).varyOnDisplayTreesLayer, judge: (*server).judgesNothing},
	{applies: everyRoute, wrap: (*server).refuseLimitedToken, judge: (*server).judgeLimitedToken},
	{applies: routeHoldsProjectSettings, wrap: (*server).holdProjectSettingsLayer, judge: (*server).judgeProjectSettings},
	{applies: everyRoute, wrap: (*server).asOfGate, judge: (*server).judgesNothing},
	{applies: routeNeedsBrowserSignIn, wrap: (*server).gateBrowserSignInLayer, judge: (*server).judgeBrowserSignIn},
	{applies: routeNamesScopes, wrap: (*server).gateRouteScopesLayer, judge: (*server).judgeRouteScopes},
	{applies: (*apiRoute).decoded, wrap: (*server).readV2QueryLayer, judge: (*server).judgesNothing},
	{applies: everyRoute, wrap: (*server).refuseUnstorableParametersLayer, judge: (*server).judgesNothing},
	{applies: everyRoute, wrap: (*server).resolveIDPrefixes, judge: (*server).judgeIDPrefixes},
	{applies: everyRoute, wrap: (*server).withinSeenTarget, judge: (*server).judgeSeenTarget},
	{applies: routeReads, wrap: (*server).holdToSight, judge: (*server).judgeSight},
	{applies: routeWrites, wrap: (*server).refuseChangedLoginLayer, judge: (*server).judgesNothing},
	{applies: routeWrites, wrap: (*server).writeNeedsASignedInPerson, judge: (*server).judgeSignIn},
	{applies: routeWrites, wrap: (*server).withinSessionScope, judge: (*server).judgeSessionScope},
	{applies: routeWrites, wrap: (*server).holdToSight, judge: (*server).judgeSight},
	{applies: routeWrites, wrap: (*server).withinProjectScope, judge: (*server).judgeProjectScope},
	{applies: routeUsesControllerRule, wrap: (*server).gateControllerRule, judge: (*server).judgeControllerRule},
	{applies: routeWrites, wrap: (*server).gateDelegatedWriteLayer, judge: (*server).judgeDelegatedWrite},
	{applies: routeWrites, wrap: (*server).withinGoingRunLayer, judge: (*server).judgesNothing},
	{applies: (*apiRoute).decoded, wrap: (*server).readV2BodyLayer, judge: (*server).judgeV2Body},
	{applies: (*apiRoute).decoded, wrap: (*server).gateCredentialCreationStates, judge: (*server).judgeCredentialCreationStates},
	{applies: (*apiRoute).decoded, wrap: (*server).gateApproveOnlyStates, judge: (*server).judgeApproveOnlyStates},
	{applies: (*apiRoute).decoded, wrap: (*server).gateV2Authorities, judge: (*server).judgeV2Authorities},
	{applies: routeRefusesClosedOwner, wrap: (*server).refuseUploadToAClosedIssue, judge: (*server).judgeClosedOwner},
	{applies: routeKeyed, wrap: (*server).gateApproveOnlyAskAnswer, judge: (*server).judgeApproveOnlyAskAnswer},
	{applies: routeKeyed, wrap: (*server).keyedWrites, judge: (*server).judgesNothing},
	{applies: (*apiRoute).decoded, wrap: (*server).readV2UploadLayer, judge: (*server).judgeV2Upload},
	{applies: routeNamesWriteRecipients, wrap: (*server).nameWriteRecipientsLayer, judge: (*server).judgesNothing},
	{applies: routeVariesOnAsks, wrap: (*server).varyOnAsksLayer, judge: (*server).judgesNothing},
	{applies: everyRoute, wrap: (*server).withinSeenDocument, judge: (*server).judgeStepTargets},
	{applies: everyRoute, wrap: (*server).reportsContextEndLayer, judge: (*server).judgesNothing},
}

func everyRoute(*apiRoute) bool { return true }

func routeWrites(route *apiRoute) bool { return route.Method != http.MethodGet }

func routeReads(route *apiRoute) bool { return route.Method == http.MethodGet }

func routeUsesControllerRule(route *apiRoute) bool {
	return routeWrites(route) && route.OAuthAlternative == controllerRule
}

func routeNamesScopes(route *apiRoute) bool { return len(route.OAuthScopes) > 0 }

func routeRefusesClosedOwner(route *apiRoute) bool { return route.RefusesClosedOwner }

func routeKeyed(route *apiRoute) bool { return keyedMethod(*route) }

func routeNamesWriteRecipients(route *apiRoute) bool { return reportsWriteRecipients(*route) }

func routeVariesOnAsks(route *apiRoute) bool { return route.VariesOnAsks }

func routeHoldsProjectSettings(route *apiRoute) bool { return route.Sight == sightProjectSettings }

func routeNeedsBrowserSignIn(route *apiRoute) bool { return route.Auth == authBrowser }

func (*server) varyOnDisplayTreesLayer(_ apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return varyOnDisplayTrees(next)
}

func (s *server) gateRouteScopesLayer(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return s.gateRouteScopes(route, next)
}

func (s *server) gateBrowserSignInLayer(_ apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return s.gateBrowserSignIn(next)
}

const projectSettingsRefusal = "limited members cannot change project settings"

func (s *server) holdProjectSettingsLayer(_ apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return s.holdOpenViewer(projectSettingsRefusal, next)
}

func (s *server) readV2QueryLayer(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return s.readV2Query(mustV2Decoder(route), next)
}

func (s *server) refuseUnstorableParametersLayer(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return s.refuseUnstorableParameters(route.Pattern, next)
}

func (s *server) refuseChangedLoginLayer(_ apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return s.refuseChangedLogin(next)
}

func (s *server) gateDelegatedWriteLayer(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	var decoder *v2Decoder
	if route.decoded() {
		decoder = mustV2Decoder(route)
	}
	return s.gateDelegatedWrite(route, decoder, next)
}

func (s *server) withinGoingRunLayer(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return s.withinGoingRun(next, keyedMethod(route))
}

func (s *server) readV2BodyLayer(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return s.readV2Body(mustV2Decoder(route), next)
}

func (s *server) readV2UploadLayer(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return s.readV2Upload(mustV2Decoder(route), next)
}

func (s *server) nameWriteRecipientsLayer(_ apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return s.nameWriteRecipients(next)
}

func (*server) varyOnAsksLayer(_ apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return varyOnAsks(next)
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

func (*server) judgeProjectSettings(_ context.Context, _ queryer, caller ruleCaller, _ *ruleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: fullMemberRefusal(projectSettingsRefusal, caller.viewer)}, nil
}

func (*server) judgeRouteScopes(_ context.Context, _ queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: routeScopeGateRefusal(caller.actor, step.route)}, nil
}

func (*server) judgeBrowserSignIn(_ context.Context, _ queryer, caller ruleCaller, _ *ruleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: browserSignInRefusal(caller.human)}, nil
}

func (s *server) judgeIDPrefixes(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	readable, err := s.resolveStepPrefixes(ctx, q, caller, step)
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

func (*server) judgeSessionScope(_ context.Context, _ queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: sessionScopeRefusal(caller.session, step.route, step.path)}, nil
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
		decoded, err := decodeV2Body(step.route, step.path, body)
		if err != nil {
			return layerJudgement{inputRefusal: err}, nil
		}
		step.decoded = decoded
	}
	return layerJudgement{}, nil
}

func (*server) judgeCredentialCreationStates(_ context.Context, _ queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: credentialCreationStateRefusal(caller.credential, step.route, step.decoded)}, nil
}

func (*server) judgeApproveOnlyStates(_ context.Context, _ queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: approveOnlyStateRefusal(caller.credential, step.route, step.decoded)}, nil
}

func (s *server) judgeV2Authorities(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	_, err := s.authorityRefusal(ctx, q, caller.actor, caller.session, step.route, step.path, step.decoded)
	return layerJudgement{refusal: err}, nil
}

func (s *server) judgeClosedOwner(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	readable, err := s.closedOwnerRefusal(ctx, q, caller.readsProjects, step.route, step.path)
	if err != nil {
		return layerJudgement{refusal: err}, nil
	}
	return layerJudgement{unreadable: !readable}, nil
}

func (s *server) judgeApproveOnlyAskAnswer(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	readable, err := s.approveOnlyAskAnswerRefusal(ctx, q, caller.credential, caller.readsProjects, false, step.route, step.path)
	if err != nil {
		return layerJudgement{refusal: err}, nil
	}
	return layerJudgement{unreadable: !readable}, nil
}

func (*server) judgeV2Upload(_ context.Context, _ queryer, _ ruleCaller, step *ruleStep, body []byte) (layerJudgement, error) {
	if step.route.Body.Kind != bodyUpload {
		return layerJudgement{}, nil
	}
	decoded, err := decodeV2Body(step.route, step.path, body)
	if err != nil {
		return layerJudgement{inputRefusal: err}, nil
	}
	step.decoded = decoded
	return layerJudgement{}, nil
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

func (*server) judgeSeenTarget(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	marked, err := seenStepTarget(ctx, q, step.route, step.path, caller.viewer)
	return layerJudgement{marked: marked}, err
}
