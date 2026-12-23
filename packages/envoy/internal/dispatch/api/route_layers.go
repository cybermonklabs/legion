package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// routeLayer is one layer of routeLayerTable: whether it applies to a route, the wrapper
// routeLayers puts around the route's handler, and the judge judgeStep runs in its place.
type routeLayer struct {
	applies func(*apiRoute) bool
	wrap    func(*server, apiRoute, http.HandlerFunc) http.HandlerFunc
	judge   layerJudge
}

// layerJudge judges a step as its layer judges the step's call, on q, the check's read-only
// transaction: it calls the predicate the layer decides by, for caller and step, and may resolve
// the step's path, or decode body, the call's body, into step for the layers inside it. Its error
// is the check's own failure.
type layerJudge func(s *server, ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, body []byte) (layerJudgement, error)

// layerJudgement is what a layer's judge answers of a step: the zero value, or one that only marks
// the step's context (marked), where the layer lets the step through, and otherwise the one way the
// layer stops it.
type layerJudgement struct {
	// refusal is the refusal the call answers, which judgeStep answers as the step's denial.
	refusal error
	// inputRefusal is the decoder's refusal of the call's body, which judgeStep answers at-call
	// INPUT_REFUSED.
	inputRefusal error
	// unreadable is a target the call answers as not found, or one the caller cannot read, which
	// judgeStep answers at-call TARGET_NOT_READABLE.
	unreadable bool
	// unreadInHandler is a target the caller cannot read that the call reads only inside its
	// handler (targetUnreadInHandler), which judgeStep answers at-call TARGET_NOT_READABLE once the
	// route's judge has run the rules its handler runs before its first read.
	unreadInHandler bool
	// atCall is a rule the layer applies that the check cannot judge.
	atCall *ruleAtCall
	// marked is the context the judges inside the layer and the route's judge read the step on,
	// where the layer marks the call's request for the layers and the handler inside it; nil leaves
	// the context as it was.
	marked context.Context
}

// routeLayerTable is every layer that reads, gates or refuses a route's request, in the order a
// request meets them, the outermost first, each with the condition on the route under which the
// route runs it. It is the one place that order and those conditions are written: routeLayers
// wraps a route's handler in each row that applies to the route, from the last row out, and
// judgeStep runs the judge of each such row in the table's order and then the route's judge, so a
// capability check judges a step by the layers its call meets, in their order. A row's judge calls
// the predicate its layer decides by; a layer whose refusals no step can meet names judgesNothing,
// and its row says why. A row names its layer as its wrap where the layer takes the route and the
// handler, and otherwise an adapter of that signature that calls it.
//
// The decoder's layers and the authority gate apply to every route apiRoute.decoded names, a row
// served in both versions at its /api/v1 path as at its /api/v2 path, so that path reads, gates and
// answers the row's one declaration as /api/v2 does (R2).
var routeLayerTable = []routeLayer{
	// Every layer below may answer before the body is read; the answer waits for the body.
	//
	// A client that asked to be told to continue before it sends its body (Expect:
	// 100-continue) and is answered early sends none of it, and its connection closes after the
	// answer, as long as nothing reads that body: net/http sends 100 Continue at the body's first
	// read, and otherwise closes the connection once the answer begins rather than wait on a body
	// that never comes. It decides from the expect-continue reader its own response keeps
	// (go1.27's response.ecReader and reqBody), not from the request's Body, so it is not that
	// routeContext hands this layer a copy of the request: the handling holds with the drain's
	// body put on net/http's own request. What keeps the body unread is the drain's guard
	// (drainingWriter.askedContinue) and the keyed layer's (answerDrainedRepeat), which
	// TestAnEarlyAnswerToAClientWaitingToContinueAsksForNoBody pins: without either, the client is
	// told to continue and the answer waits on its body.
	//
	// Its judge refuses a step whose body runs past the route's bound before any layer inside is
	// judged, since the drain answers such a call the bound's 413 in place of whatever a layer
	// inside answers (judgeBodyDrain).
	{applies: routeWrites, wrap: (*server).drainBeforeAnswer, judge: (*server).judgeBodyDrain},
	// One place for the whole table: every answer says its body depends on Dispatch-Trees
	// (varyOnDisplayTrees), so no cache between a browser and Dispatch hands a reader with trees an
	// answer written for a reader without them. It is outside the scope gate and the limited-token
	// gate, so a refusal by either carries the header too. The answer's other Vary, on
	// Accept-Encoding, is added outside it, where the encoding is chosen (compressAnswers).
	//
	// It adds a Vary header and refuses nothing.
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
	// Outside the scope gate and every layer inside it, so a request that sends as_of to a row
	// that holds no history, or an as_of the row cannot read, is refused before anything the row
	// does: before the row's own scopes, an id prefix's lookup, the stored-text check, the
	// project and session checks and the Idempotency-Key, none of which it reaches, so it claims
	// no key. It is inside the limited-token gate, which resolves the caller first, so the cut a
	// read-only token carries is known before as_of is read (asOfGate).
	//
	// It judges nothing a step can be asked: it reads the as_of query, which the going call never
	// sends.
	{applies: everyRoute, wrap: (*server).asOfGate, judge: (*server).judgesNothing},
	// Ahead of the keyed layer and the project and session checks, so the row's own scopes are
	// the first thing a request is held to once the limited-token gate outside it has let it
	// through: a credential that holds none is told so rather than told its write belongs to
	// another project or another session, and its refusal claims no idempotency key, so the
	// person who ticks the scope back is not answered the stored refusal under the same key. It is
	// inside the drain, so a client that asked to be told to continue is handled as it is for
	// every other early answer.
	{applies: routeNamesScopes, wrap: (*server).gateRouteScopesLayer, judge: (*server).judgeRouteScopes},
	// Just inside the route's scope gate, so a query key the route does not declare is refused
	// 400 QUERY_KEY_UNKNOWN before any lookup or write (R4).
	//
	// It judges nothing a step can be asked: it decodes the query, which the going call never
	// sends.
	{applies: (*apiRoute).decoded, wrap: (*server).readV2QueryLayer, judge: (*server).judgesNothing},
	// It judges nothing a step can be asked: the capability request's decoder refuses a U+0000 in
	// any string it holds, so no step's path value holds one.
	{applies: everyRoute, wrap: (*server).refuseUnstorableParametersLayer, judge: (*server).judgesNothing},
	// Outside the two scope checks, so it runs before them and before every handler, on a read as
	// on a write: the whole id it resolves a path prefix into is the value the project check
	// resolves and the value the handler addresses its row by, one value for both
	// (resolveIDPrefixes, project_scope.go).
	{applies: everyRoute, wrap: (*server).resolveIDPrefixes, judge: (*server).judgeIDPrefixes},
	// Just inside the prefix layer and outside every other, so a request for an ask, or for a
	// comment's create an issue, of a project its caller does not read is marked before any layer
	// or the handler reads it, and each read of it by its name answers as for a name no row has
	// (withinSeenTarget).
	{applies: everyRoute, wrap: (*server).withinSeenTarget, judge: (*server).judgeSeenTarget},
	{applies: routeReads, wrap: (*server).holdToSight, judge: (*server).judgeSight},
	// It judges nothing a step can be asked: it reads the Dispatch-Login header, which the going
	// call never sends.
	{applies: routeWrites, wrap: (*server).refuseChangedLoginLayer, judge: (*server).judgesNothing},
	// This check and the two inside it are outside the keyed layer and the upload's spool, so a
	// write to another project's object, into another session's own rows, or by a machine's
	// credential that names no person claims no idempotency key and costs no body
	// (withinProjectScope, withinSessionScope, writeNeedsASignedInPerson).
	//
	// Outermost of the three, so a machine's credential that names a service and no person, and
	// that no job entry and no personless account entry minted, is told it may make no write at
	// all rather than which session the write it tried belongs to. The project check has nothing
	// to tell it: such a token is held to no one project (broker_token.go). A job's token names a
	// service and no person too, under the project scope named or public, and an account entry's
	// token naming no person does under named; each passes this check to the two inside it,
	// recorded under its service. A caller-introspection route is no write, so every credential
	// passes this check there, a read-only token among them, which the limited-token gate further
	// out has answered on every other write (refuseLimitedToken).
	{applies: routeWrites, wrap: (*server).writeNeedsASignedInPerson, judge: (*server).judgeSignIn},
	{applies: routeWrites, wrap: (*server).withinSessionScope, judge: (*server).judgeSessionScope},
	{applies: routeWrites, wrap: (*server).holdToSight, judge: (*server).judgeSight},
	{applies: routeWrites, wrap: (*server).withinProjectScope, judge: (*server).judgeProjectScope},
	{applies: routeUsesControllerRule, wrap: (*server).gateControllerRule, judge: (*server).judgeControllerRule},
	{applies: routeWrites, wrap: (*server).gateDelegatedWriteLayer, judge: (*server).judgeDelegatedWrite},
	// A write made for a run of the command bar: the one reader of its header, inside the checks
	// above, so a caller they refuse is told that first, and outside the keyed layer and the
	// upload's spool, so a run it refuses claims no key and costs no body (withinGoingRun). A
	// refused request whose key already holds an answer still reaches the keyed layer, which
	// answers it from that key alone and never runs its handler (answerRefusedRun): so a retry
	// after its run ended reads the write it made, and no handler runs a write for a run this
	// check did not admit. Inside the keyed layer the replay would come first by itself, but a
	// refused run would then claim its key, and the same intent sent again without the header
	// would be answered the key reused.
	//
	// It judges nothing a step can be asked: a step is judged as the call made for no going run.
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
	// After the decoder has read the body and outside the keyed layer, so a value the credential
	// lacks the scope for is refused before the handler runs and claims no idempotency key
	// (authorities_v2.go).
	{applies: (*apiRoute).decoded, wrap: (*server).gateV2Authorities, judge: (*server).judgeV2Authorities},
	{applies: routeRefusesClosedOwner, wrap: (*server).refuseUploadToAClosedIssue, judge: (*server).judgeClosedOwner},
	// Just outside the keyed layer, so an approve-only token's keyed answer of an ask that is no
	// approval request is refused before the layer looks its key up, claims it or replays what it
	// holds (approve_policy.go). Every check outside this one has run before it.
	{applies: routeKeyed, wrap: (*server).gateApproveOnlyAskAnswer, judge: (*server).judgeApproveOnlyAskAnswer},
	// The keyed layer does not follow the decoder: keyedMethod keys a PUT and a DELETE on a route
	// the rules of /api/v2 bind alone (apiRoute.v2Bound), since on /api/v1 neither takes an
	// Idempotency-Key (docs/site/src/content/docs/dispatch/server/keyed-writes.md).
	//
	// It judges nothing a step can be asked: it reads the Idempotency-Key, which the going call
	// never sends.
	{applies: routeKeyed, wrap: (*server).keyedWrites, judge: (*server).judgesNothing},
	// Just around the handler, inside the keyed layer that spools an upload's body as it spools
	// every upload's: the handler reads the upload's declared fields and its file through the
	// decoder (v2Body, v2Upload), and never r.FormValue.
	{applies: (*apiRoute).decoded, wrap: (*server).readV2UploadLayer, judge: (*server).judgeV2Upload},
	// It names the write's recipients in its answer and refuses nothing.
	{applies: routeNamesWriteRecipients, wrap: (*server).nameWriteRecipientsLayer, judge: (*server).judgesNothing},
	// It adds a Vary header and refuses nothing.
	{applies: routeVariesOnAsks, wrap: (*server).varyOnAsksLayer, judge: (*server).judgesNothing},
	{applies: everyRoute, wrap: (*server).withinSeenDocument, judge: (*server).judgeStepTargets},
	// Just around the route's own handler: under test hooks, it reports a request's context that
	// ends while the handler runs (reportsContextEndLayer); on every other server it is the handler
	// itself.
	//
	// It writes a log line and refuses nothing.
	{applies: everyRoute, wrap: (*server).reportsContextEndLayer, judge: (*server).judgesNothing},
}

// everyRoute applies a layer to every route.
func everyRoute(*apiRoute) bool { return true }

// routeWrites applies a layer to a write: a route of any method but GET.
func routeWrites(route *apiRoute) bool { return route.Method != http.MethodGet }

func routeReads(route *apiRoute) bool { return route.Method == http.MethodGet }

func routeUsesControllerRule(route *apiRoute) bool {
	return routeWrites(route) && route.OAuthAlternative == controllerRule
}

// routeNamesScopes applies a layer to a route that names the scopes every request to it needs.
func routeNamesScopes(route *apiRoute) bool { return len(route.OAuthScopes) > 0 }

// routeRefusesClosedOwner applies a layer to a route that refuses a write to a closed issue.
func routeRefusesClosedOwner(route *apiRoute) bool { return route.RefusesClosedOwner }

// routeKeyed applies a layer to a route that takes an Idempotency-Key (keyedMethod).
func routeKeyed(route *apiRoute) bool { return keyedMethod(*route) }

// routeNamesWriteRecipients applies a layer to a route whose answer names the write's recipients
// (reportsWriteRecipients).
func routeNamesWriteRecipients(route *apiRoute) bool { return reportsWriteRecipients(*route) }

// routeVariesOnAsks applies a layer to a route whose answer depends on Dispatch-Asks.
func routeVariesOnAsks(route *apiRoute) bool { return route.VariesOnAsks }

// The adapters below give routeLayerTable each layer that takes something other than the route
// and the handler, with what it takes read from the route. Each of the decoder's layers builds the
// route's decoder from the route (mustV2Decoder), since a row's wrap is given the route alone.

func (*server) varyOnDisplayTreesLayer(_ apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return varyOnDisplayTrees(next)
}

func (s *server) gateRouteScopesLayer(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return s.gateRouteScopes(route, next)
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

// gateDelegatedWriteLayer gives gateDelegatedWrite the route's decoder on a route the decoder
// reads, and none on another, which reads a delegated write's body as /api/v1 wrote it.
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

// judgesNothing is the judge of a layer whose refusals no step can meet; its row says why.
func (*server) judgesNothing(context.Context, queryer, ruleCaller, *ruleStep, []byte) (layerJudgement, error) {
	return layerJudgement{}, nil
}

// judgeBodyDrain is drainBeforeAnswer's judge: a body past the route's bound (bodyBoundOf) is
// refused with the bound's refusal, which judgeStep answers at-call INPUT_REFUSED. The one answer
// the drain does not replace, a 401, no step's call gets: the check refuses a caller that does not
// resolve before it plans a step (postCapabilityCheck).
func (s *server) judgeBodyDrain(_ context.Context, _ queryer, _ ruleCaller, step *ruleStep, body []byte) (layerJudgement, error) {
	if limit, tooLarge := s.bodyBoundOf(step.route); int64(len(body)) > limit {
		return layerJudgement{inputRefusal: tooLarge}, nil
	}
	return layerJudgement{}, nil
}

// judgeLimitedToken is refuseLimitedToken's judge.
func (s *server) judgeLimitedToken(_ context.Context, _ queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: limitedTokenRefusal(caller.credential, limitedTokenFactsOf(step.route), s.limitedTokenMessages())}, nil
}

// judgeRouteScopes is gateRouteScopes' judge.
func (*server) judgeRouteScopes(_ context.Context, _ queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: routeScopeGateRefusal(caller.actor, step.route)}, nil
}

// judgeIDPrefixes is resolveIDPrefixes' judge: it resolves each id prefix of step's path into
// the whole id the layers inside it and the route's judge read.
func (s *server) judgeIDPrefixes(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	readable, err := s.resolveStepPrefixes(ctx, q, caller, step)
	if err != nil {
		return layerJudgement{refusal: err}, nil
	}
	return layerJudgement{unreadable: !readable}, nil
}

// judgeSignIn is writeNeedsASignedInPerson's judge.
func (*server) judgeSignIn(_ context.Context, _ queryer, caller ruleCaller, _ *ruleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: signInRefusal(caller.actor, caller.broker)}, nil
}

// judgeSessionScope is withinSessionScope's judge.
func (*server) judgeSessionScope(_ context.Context, _ queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: sessionScopeRefusal(caller.session, step.route, step.path)}, nil
}

// judgeProjectScope is withinProjectScope's judge.
func (s *server) judgeProjectScope(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: s.projectScopeRefusal(ctx, q, caller.project, caller.credential, caller.readsProjects, step.route, step.path)}, nil
}

func (s *server) judgeControllerRule(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	_, err := s.controllerScopeRefusal(ctx, q, caller.actor, step.route, step.path)
	return layerJudgement{refusal: err}, nil
}

// judgeDelegatedWrite is gateDelegatedWrite's judge. On a route the decoder reads, the delegation's
// layer reads and decodes a delegated write's JSON body itself, before the body layer, which then
// reads nothing (readV2Body, judgeV2Body).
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
		return layerJudgement{refusal: err}, nil
	case delivery != nil:
		return layerJudgement{atCall: ruleAtCallOf(apicode.DelegationOnlyToken,
			"the delivery names another session, and only the Envoy listener says whether this subject holds the message's role or replaced that session")}, nil
	}
	step.decoded = decoded
	return layerJudgement{}, nil
}

// judgeV2Body is readV2Body's judge: it decodes a JSON body the delegation's layer has not, and
// gives a route whose body is no JSON body an empty decoded request, which the gates inside it read.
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

// judgeCredentialCreationStates is gateCredentialCreationStates' judge.
func (*server) judgeCredentialCreationStates(_ context.Context, _ queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: credentialCreationStateRefusal(caller.credential, step.route, step.decoded)}, nil
}

// judgeApproveOnlyStates is gateApproveOnlyStates' judge.
func (*server) judgeApproveOnlyStates(_ context.Context, _ queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: approveOnlyStateRefusal(caller.credential, step.route, step.decoded)}, nil
}

// judgeV2Authorities is gateV2Authorities' judge.
func (s *server) judgeV2Authorities(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	_, err := s.authorityRefusal(ctx, q, caller.actor, caller.session, step.route, step.path, step.decoded)
	return layerJudgement{refusal: err}, nil
}

// judgeClosedOwner is refuseUploadToAClosedIssue's judge.
func (s *server) judgeClosedOwner(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	readable, err := s.closedOwnerRefusal(ctx, q, caller.readsProjects, step.route, step.path)
	if err != nil {
		return layerJudgement{refusal: err}, nil
	}
	return layerJudgement{unreadable: !readable}, nil
}

// judgeApproveOnlyAskAnswer is gateApproveOnlyAskAnswer's judge: the gate's own decision
// (approveOnlyAskAnswerRefusal), its read of whether the caller reads the ask among it. The going
// call sends no Idempotency-Key (GoingCaller.Do), so the step is judged as the unkeyed request it
// is, which the decision lets through before it reads anything.
func (s *server) judgeApproveOnlyAskAnswer(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	readable, err := s.approveOnlyAskAnswerRefusal(ctx, q, caller.actor, false, step.route, step.path)
	if err != nil {
		return layerJudgement{refusal: err}, nil
	}
	return layerJudgement{unreadable: !readable}, nil
}

// judgeV2Upload is readV2Upload's judge: it decodes an upload's body, and judges no other route.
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

// judgeStepTargets is withinSeenDocument's judge: the read of step's targets where the route's
// handler first reads them (readStepTargets), whose hidden-document rule is the layer's. The judge
// of a route declared with judgeReadsTargets reads them itself, after the rules its handler runs
// first.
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

// judgeSeenTarget is withinSeenTarget's judge: the step's context marked as the layer marks the
// call's request (seenStepTarget), for the caller read as the layer reads it (rowReader), so the
// judges inside it and the route's judge answer a target the caller does not see as the call's
// layers and handler do.
func (*server) judgeSeenTarget(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	viewer, err := caller.rowViewer(ctx, q)
	if err != nil {
		return layerJudgement{}, err
	}
	marked, err := seenStepTarget(ctx, q, step.route, step.path, viewer)
	return layerJudgement{marked: marked}, err
}
