package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"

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

// routeLayerTable holds the layers of routeLayers, outermost first.
var routeLayerTable = []routeLayer{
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
	// One place for the whole table: every answer says its body depends on Dispatch-Trees
	// (varyOnDisplayTrees), so no cache between a browser and Dispatch hands a reader with
	// trees an answer written for a reader without them. It is outside the scope gate and the
	// limited-token gate, so a refusal by either carries the header too. The answer's other Vary,
	// on Accept-Encoding, is added outside it, where the encoding is chosen (compressAnswers).
	{applies: everyRoute, wrap: (*server).varyOnDisplayTreesLayer, judge: (*server).judgesNothing},
	// Outside the scope gate and every layer inside it, so that, on routes without
	// CallerIntrospection, a read-only token on a row outside the read class, or one that carries
	// a cut on a read of kind asOfNoHistory, a results token on a row the results list does not
	// name, or an approve-only token on a row the approve list does not name, is refused before
	// anything the row does: before the row's own scopes, which would name a scope to ask for
	// where no scope makes the row its to call, or which an approve-only token would pass with its
	// person's scopes person and approve; before the sign-in check, which would tell it to sign a
	// person in; and before a Dispatch-Login check, an id prefix's lookup, the project and session
	// checks and the Idempotency-Key, none of which it reaches, so it claims no key. It is inside
	// the drain, as the scope gate is, so a client that asked to be told to continue is handled as
	// for every other early answer.
	{applies: everyRoute, wrap: (*server).refuseLimitedToken, judge: (*server).judgeLimitedToken},
	// A limited member cannot use any query, scope or target check of a settings write.
	{applies: routeHoldsProjectSettings, wrap: (*server).holdProjectSettingsLayer, judge: (*server).judgeProjectSettings},
	// Outside the scope gate and every layer inside it, so a request that sends as_of to a row
	// that holds no history, or an as_of the row cannot read, is refused before anything the row
	// does: before the row's own scopes, an id prefix's lookup, the stored-text check, the
	// project and session checks and the Idempotency-Key, none of which it reaches, so it claims
	// no key. It is inside the limited-token gate, which resolves the caller first, so the cut a
	// read-only token carries is known before as_of is read (asOfGate).
	{applies: everyRoute, wrap: (*server).asOfGate, judge: (*server).judgesNothing},
	{applies: routeNeedsBrowserSignIn, wrap: (*server).gateBrowserSignInLayer, judge: (*server).judgeBrowserSignIn},
	// Ahead of the keyed layer and the project and session checks, so the row's own
	// scopes are the first thing a request is held to once the limited-token gate outside it
	// has let it through: a credential that holds none is told so rather than told its
	// write belongs to another project or another session, and its refusal claims no
	// idempotency key, so the person who ticks the scope back is not answered the stored
	// refusal under the same key. It is inside the drain, so a client that asked to be
	// told to continue is handled as it is for every other early answer.
	{applies: routeNamesScopes, wrap: (*server).gateRouteScopesLayer, judge: (*server).judgeRouteScopes},
	// Just inside the route's scope gate, so a query key the route does not declare is
	// refused 400 QUERY_KEY_UNKNOWN before any lookup or write (R4).
	{applies: (*apiRoute).decoded, wrap: (*server).readV2QueryLayer, judge: (*server).judgesNothing},
	{applies: everyRoute, wrap: (*server).refuseUnstorableParametersLayer, judge: (*server).judgesNothing},
	// Outside the two scope checks and outside the GET test, so it runs before them and
	// before every handler, on a read as on a write: the whole id it resolves a path
	// prefix into is the value the project check resolves and the value the handler
	// addresses its row by, one value for both (resolveIDPrefixes, project_scope.go).
	{applies: everyRoute, wrap: (*server).resolveIDPrefixes, judge: (*server).judgeIDPrefixes},
	// Just inside the prefix layer and outside every other, so a request for an ask, or for a
	// comment's create an issue, of a project its caller does not read is marked before any layer
	// or the handler reads it, and each read of it by its name answers as for a name no row has
	// (withinSeenTarget).
	{applies: everyRoute, wrap: (*server).withinSeenTarget, judge: (*server).judgeSeenTarget},
	// The sight gate of a read, just inside the prefix layer, so the row it reads is the
	// whole id the handler reads (sight.go).
	{applies: routeReads, wrap: (*server).holdToSight, judge: (*server).judgeSight},
	{applies: routeWrites, wrap: (*server).refuseChangedLoginLayer, judge: (*server).judgesNothing},
	// Outermost of the three, so a machine's credential that names a service and no person,
	// and that no job entry and no personless account entry minted, is told it may make no
	// write at all rather than which session the write it tried belongs to. The project check
	// has nothing to tell it: such a token is held to no one project (broker_token.go). A
	// job's token names a service and no person too, under the project scope named or public,
	// and an account entry's token naming no person does under named; each passes this check
	// to the two inside it, recorded under its service. A read-only token, which may name a
	// service and no person as well, never reaches here except on a caller-introspection
	// route: the limited-token gate further out has answered it on every other write
	// (refuseLimitedToken).
	{applies: routeWrites, wrap: (*server).writeNeedsASignedInPerson, judge: (*server).judgeSignIn},
	{applies: routeWrites, wrap: (*server).withinSessionScope, judge: (*server).judgeSessionScope},
	// The sight gate, just outside the project check: for a caller that does not see every
	// row, a write to a row it does not see and a write to a row nobody holds get the gate's
	// one answer before the project check reads either, since that check answers a row of
	// another project and a missing row differently. The session, login and sign-in checks
	// outside answer first, as they do for a missing row (sight.go). A row the hidden-target
	// check outside holds is that check's alone (withinSeenTarget): the gate carries its viewer,
	// and both writes get the route's own answer of a missing row.
	{applies: routeWrites, wrap: (*server).holdToSight, judge: (*server).judgeSight},
	// Outside the keyed layer and the upload's spool, so a write to another project's
	// object, into another session's own rows, or by a machine's credential that names no
	// person claims no idempotency key and costs no body (withinProjectScope,
	// withinSessionScope, writeNeedsASignedInPerson).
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
	// After the project, session and login checks and before the state check, the authority
	// gate and the keyed layer: a JSON body is read once, bounded by the route's BodyLimit,
	// decoded, and put back as the bytes the keyed layer fingerprints (decode_v2.go).
	{applies: (*apiRoute).decoded, wrap: (*server).readV2BodyLayer, judge: (*server).judgeV2Body},
	{applies: (*apiRoute).decoded, wrap: (*server).gateCredentialCreationStates, judge: (*server).judgeCredentialCreationStates},
	// Just outside the authority gate, so an approve-only token's state is judged first, on the
	// body the decoder read within its bound, as the authority gate always judged it
	// (approve_policy.go).
	{applies: (*apiRoute).decoded, wrap: (*server).gateApproveOnlyStates, judge: (*server).judgeApproveOnlyStates},
	// After the decoder has read the body and outside the keyed layer, so a value the
	// credential lacks the scope for is refused before the handler runs and claims no
	// idempotency key (authorities_v2.go).
	{applies: (*apiRoute).decoded, wrap: (*server).gateV2Authorities, judge: (*server).judgeV2Authorities},
	{applies: routeRefusesClosedOwner, wrap: (*server).refuseUploadToAClosedIssue, judge: (*server).judgeClosedOwner},
	// Just outside the keyed layer, so an approve-only token's keyed answer of an ask that is no
	// approval request is refused before the layer looks its key up, claims it or replays what
	// it holds (approve_policy.go). Every check outside this one has run before it.
	{applies: routeKeyed, wrap: (*server).gateApproveOnlyAskAnswer, judge: (*server).judgesNothing},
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
	if err := s.findNamedTargets(ctx, q, caller.viewer, step); err != nil {
		return layerJudgement{}, err
	}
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

func (*server) judgeV2Upload(_ context.Context, _ queryer, _ ruleCaller, step *ruleStep, body []byte) (layerJudgement, error) {
	if step.route.Body.Kind != bodyUpload {
		return layerJudgement{}, nil
	}
	if step.file {
		decoded, err := decodeFileUpload(step.route, body)
		step.decoded = decoded
		return layerJudgement{inputRefusal: err}, nil
	}
	decoded, err := decodeV2Body(step.route, step.path, body)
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
