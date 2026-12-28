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

// routeLayerTable holds the layers of routeLayers, outermost first.
func routeLayerTable() []routeLayer {
	return []routeLayer{
		// Every layer below may answer before the body is read; the answer waits for the body.
		//
		// A client that asked to be told to continue before it sends its body (Expect:
		// 100-continue) and is answered early sends none of it, and its connection closes after
		// the answer, as long as nothing reads that body: net/http sends 100 Continue at the
		// body's first read, and otherwise closes the connection once the answer begins rather
		// than wait on a body that never comes. It decides from the expect-continue reader its
		// own response keeps (go1.27's response.ecReader and reqBody), not from the request's
		// Body, so it is not that routeContext hands this layer a copy of the request: the
		// handling holds with the drain's body put on net/http's own request. What keeps the body
		// unread is the drain's guard (drainingWriter.askedContinue) and the keyed layer's
		// (answerDrainedRepeat), which TestAnEarlyAnswerToAClientWaitingToContinueAsksForNoBody
		// pins: without either, the client is told to continue and the answer waits on its body.
		{applies: routeWrites, wrap: (*server).drainBeforeAnswer, judge: (*server).judgeBodyDrain},
		{applies: everyRoute, wrap: (*server).varyOnDisplayTreesLayer, judge: (*server).judgesNothing},
		{applies: everyRoute, wrap: (*server).refuseLimitedToken, judge: (*server).judgeLimitedToken},
		{applies: everyRoute, wrap: (*server).gateCallerScopes, judge: (*server).judgeCallerScopes},
		{applies: routeWrites, wrap: (*server).refuseChangedLoginLayer, judge: (*server).judgesNothing},
		{applies: routeWrites, wrap: (*server).writeNeedsASignedInPerson, judge: (*server).judgeSignIn},
		{applies: everyRoute, wrap: (*server).gateCallerRule, judge: (*server).judgeCallerRule},
		{applies: everyRoute, wrap: (*server).asOfGate, judge: (*server).judgesNothing},
		{applies: (*apiRoute).decoded, wrap: (*server).readV2QueryLayer, judge: (*server).judgesNothing},
		{applies: everyRoute, wrap: (*server).refuseUnstorableParametersLayer, judge: (*server).judgesNothing},
		{applies: everyRoute, wrap: (*server).resolveIDPrefixes, judge: (*server).judgeIDPrefixes},
		// Just inside the prefix layer and outside every other, so a request for an ask, or for a
		// comment's create an issue, of a project its caller does not read is marked before any layer
		// or the handler reads it, and each read of it by its name answers as for a name no row has
		// (withinSeenTarget).
		{applies: everyRoute, wrap: (*server).withinSeenTarget, judge: (*server).judgeSeenTarget},
		// The sight gate of a read, just inside the prefix layer, so the row it reads is the
		// whole id the handler reads (sight.go).
		{applies: everyRoute, wrap: (*server).holdToSight, judge: (*server).judgeSight},
		{applies: routeWrites, wrap: (*server).withinProjectScope, judge: (*server).judgeProjectScope},
		// Just inside the project check, once the project the row writes is known and a
		// credential named for another project was refused it, and outside the keyed layer, so a
		// row that names the controller rule admits its project's controller there, or refuses
		// a credential that lacks the row's scopes before it claims an idempotency key
		// (gateControllerRule).
		{applies: routeUsesControllerRule, wrap: (*server).gateControllerRule, judge: (*server).judgeControllerRule},
		{applies: routeWrites, wrap: (*server).gateDelegatedWriteLayer, judge: (*server).judgeDelegatedWrite},
		// A write made for a run of the command bar: the one reader of its header, inside the
		// checks above, so a caller they refuse is told that first, and outside the keyed
		// layer and the upload's spool, so a run it refuses claims no key and costs no body
		// (withinGoingRun). A refused request whose key already holds an answer still reaches
		// the keyed layer, which answers it from that key alone and never runs its handler
		// (answerRefusedRun): so a retry after its run ended reads the write it made, and no
		// handler runs a write for a run this check did not admit. Inside the keyed layer the
		// replay would come first by itself, but a refused run would then claim its key, and
		// the same intent sent again without the header would be answered the key reused.
		{applies: routeWrites, wrap: (*server).withinGoingRunLayer, judge: (*server).judgesNothing},
		{applies: (*apiRoute).decoded, wrap: (*server).readV2BodyLayer, judge: (*server).judgeV2Body},
		{applies: (*apiRoute).decoded, wrap: (*server).refuseOwnerlessCommentAfterDecoder, judge: (*server).judgesNothing},
		{applies: (*apiRoute).decoded, wrap: (*server).gateCredentialCreationStates, judge: (*server).judgeCredentialCreationStates},
		// Just outside the authority gate, so an approve-only token's state is judged first, on the
		// body the decoder read within its bound, as the authority gate always judged it
		// (approve_policy.go).
		{applies: (*apiRoute).decoded, wrap: (*server).gateApproveOnlyStates, judge: (*server).judgeApproveOnlyStates},
		// After the decoder has read the body and outside the keyed layer, so a value the
		// credential lacks the scope for is refused before the handler runs and claims no
		// idempotency key (authorities_v2.go).
		{applies: (*apiRoute).decoded, wrap: (*server).gateV2Authorities, judge: (*server).judgeV2Authorities},
		{applies: routeUndecoded, wrap: (*server).checkOwnerlessCommentAtBodyRead, judge: (*server).judgesNothing},
		{applies: everyRoute, wrap: (*server).gateCallerRuleLate, judge: (*server).judgeCallerRuleLate},
		{applies: routeRefusesClosedOwner, wrap: (*server).refuseUploadToAClosedIssue, judge: (*server).judgeClosedOwner},
		// Just outside the keyed layer, so an approve-only token's keyed answer of an ask that is no
		// approval request is refused before the layer looks its key up, claims it or replays what
		// it holds (approve_policy.go). Every check outside this one has run before it.
		{applies: routeKeyed, wrap: (*server).gateApproveOnlyAskAnswer, judge: (*server).judgeApproveOnlyAskAnswer},
		// The decoder and the authority gate hold every route apiRoute.decoded names, a row served
		// in both versions at its /api/v1 path as at its /api/v2 path, so that path reads, gates and
		// answers the row's one declaration as /api/v2 does (R2). The keyed layer does not follow
		// them: keyedMethod keys a PUT and a DELETE on a route the rules of /api/v2 bind alone
		// (apiRoute.v2Bound), since on /api/v1 neither takes an Idempotency-Key
		// (docs/site/src/content/docs/dispatch/server/keyed-writes.md).
		{applies: routeKeyed, wrap: (*server).keyedWrites, judge: (*server).judgesNothing},
		// Just around the handler, inside the keyed layer that spools an upload's body as it
		// spools every upload's: the handler reads the upload's declared fields and its file
		// through the decoder (v2Body, v2Upload), and never r.FormValue.
		{applies: (*apiRoute).decoded, wrap: (*server).readV2UploadLayer, judge: (*server).judgeV2Upload},
		{applies: routeNamesWriteRecipients, wrap: (*server).nameWriteRecipientsLayer, judge: (*server).judgesNothing},
		{applies: routeVariesOnAsks, wrap: (*server).varyOnAsksLayer, judge: (*server).judgesNothing},
		{applies: everyRoute, wrap: (*server).answerMessageIDAsMissing, judge: (*server).judgesNothing},
		{applies: everyRoute, wrap: (*server).withinSeenDocument, judge: (*server).judgeStepTargets},
		{applies: everyRoute, wrap: (*server).reportsContextEndLayer, judge: (*server).judgesNothing},
	}
}

func everyRoute(*apiRoute) bool { return true }

func routeWrites(route *apiRoute) bool { return route.Method != http.MethodGet }

func routeUndecoded(route *apiRoute) bool { return !route.decoded() }

func routeUsesControllerRule(route *apiRoute) bool {
	return routeWrites(route) && route.Caller.alternative() == controllerRule
}

func routeRefusesClosedOwner(route *apiRoute) bool { return route.RefusesClosedOwner }

func routeKeyed(route *apiRoute) bool { return keyedMethod(*route) }

func routeNamesWriteRecipients(route *apiRoute) bool { return reportsWriteRecipients(*route) }

func routeVariesOnAsks(route *apiRoute) bool { return route.VariesOnAsks }

func (*server) varyOnDisplayTreesLayer(_ apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return varyOnDisplayTrees(next)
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

func (*server) judgeCallerScopes(_ context.Context, _ queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	if step.route.Sight == sightProjectSettings {
		if err := fullMemberRefusal(projectSettingsRefusal, caller.viewer); err != nil {
			return layerJudgement{refusal: err}, nil
		}
	}
	return layerJudgement{refusal: callerScopesRefusal(caller.actor, step.route.Caller.Kind.facts())}, nil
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
		return layerJudgement{}, fmt.Errorf("the capability check judges no caller rule %s, which %s %s states", rule.Kind, step.route.Method, step.route.Pattern)
	}
	if !rule.Kind.facts().refuses(s, nil, caller.actor, caller.human) {
		return layerJudgement{}, nil
	}
	return layerJudgement{refusal: refusal}, nil
}

func (*server) judgeCallerRuleLate(_ context.Context, _ queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	rule := step.route.Caller
	if rule.Kind != callerFollower || actsForAnySession(caller.actor, caller.human) {
		return layerJudgement{}, nil
	}
	named, _ := step.decoded.body.(actorInput)
	if rule.writesAnotherSession(caller.actor, step.path, func() (model.Actor, error) { return sessionActorOf(caller.actor, named.Actor) }) {
		return layerJudgement{refusal: errorf(rule.refusalCode(), "%s", rule.Kind.facts().message)}, nil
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
