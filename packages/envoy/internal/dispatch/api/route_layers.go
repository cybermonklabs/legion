package api

import "net/http"

type routeLayer struct {
	applies func(*apiRoute) bool
	wrap    func(*server, apiRoute, http.HandlerFunc) http.HandlerFunc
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
		{applies: routeWrites, wrap: (*server).drainBeforeAnswer},
		{applies: everyRoute, wrap: (*server).varyOnDisplayTreesLayer},
		{applies: everyRoute, wrap: (*server).refuseLimitedToken},
		{applies: everyRoute, wrap: (*server).gateCallerScopes},
		{applies: routeWrites, wrap: (*server).refuseChangedLoginLayer},
		{applies: routeWrites, wrap: (*server).writeNeedsASignedInPerson},
		{applies: everyRoute, wrap: (*server).gateCallerRule},
		{applies: everyRoute, wrap: (*server).asOfGate},
		{applies: (*apiRoute).decoded, wrap: (*server).readV2QueryLayer},
		{applies: everyRoute, wrap: (*server).refuseUnstorableParametersLayer},
		{applies: everyRoute, wrap: (*server).resolveIDPrefixes},
		// Just inside the prefix layer and outside every other, so a request for an ask, or for a
		// comment's create an issue, of a project its caller does not read is marked before any layer
		// or the handler reads it, and each read of it by its name answers as for a name no row has
		// (withinSeenTarget).
		{applies: everyRoute, wrap: (*server).withinSeenTarget},
		// The sight gate of a read, just inside the prefix layer, so the row it reads is the
		// whole id the handler reads (sight.go).
		{applies: everyRoute, wrap: (*server).holdToSight},
		{applies: routeWrites, wrap: (*server).withinProjectScope},
		// Just inside the project check, once the project the row writes is known and a
		// credential named for another project was refused it, and outside the keyed layer, so a
		// row that names the controller rule admits its project's controller there, or refuses
		// a credential that lacks the row's scopes before it claims an idempotency key
		// (gateControllerRule).
		{applies: routeUsesControllerRule, wrap: (*server).gateControllerRule},
		{applies: routeWrites, wrap: (*server).gateDelegatedWriteLayer},
		// A write made for a run of the command bar: the one reader of its header, inside the
		// checks above, so a caller they refuse is told that first, and outside the keyed
		// layer and the upload's spool, so a run it refuses claims no key and costs no body
		// (withinGoingRun). A refused request whose key already holds an answer still reaches
		// the keyed layer, which answers it from that key alone and never runs its handler
		// (answerRefusedRun): so a retry after its run ended reads the write it made, and no
		// handler runs a write for a run this check did not admit. Inside the keyed layer the
		// replay would come first by itself, but a refused run would then claim its key, and
		// the same intent sent again without the header would be answered the key reused.
		{applies: routeWrites, wrap: (*server).withinGoingRunLayer},
		{applies: (*apiRoute).decoded, wrap: (*server).readV2BodyLayer},
		{applies: (*apiRoute).decoded, wrap: (*server).gateCredentialCreationStates},
		// Just outside the authority gate, so an approve-only token's state is judged first, on the
		// body the decoder read within its bound, as the authority gate always judged it
		// (approve_policy.go).
		{applies: (*apiRoute).decoded, wrap: (*server).gateApproveOnlyStates},
		// After the decoder has read the body and outside the keyed layer, so a value the
		// credential lacks the scope for is refused before the handler runs and claims no
		// idempotency key (authorities_v2.go).
		{applies: (*apiRoute).decoded, wrap: (*server).gateV2Authorities},
		{applies: everyRoute, wrap: (*server).gateCallerRuleLate},
		{applies: routeRefusesClosedOwner, wrap: (*server).refuseUploadToAClosedIssue},
		// Just outside the keyed layer, so an approve-only token's keyed answer of an ask that is no
		// approval request is refused before the layer looks its key up, claims it or replays what
		// it holds (approve_policy.go). Every check outside this one has run before it.
		{applies: routeKeyed, wrap: (*server).gateApproveOnlyAskAnswer},
		// The decoder and the authority gate hold every route apiRoute.decoded names, a row served
		// in both versions at its /api/v1 path as at its /api/v2 path, so that path reads, gates and
		// answers the row's one declaration as /api/v2 does (R2). The keyed layer does not follow
		// them: keyedMethod keys a PUT and a DELETE on a route the rules of /api/v2 bind alone
		// (apiRoute.v2Bound), since on /api/v1 neither takes an Idempotency-Key
		// (docs/site/src/content/docs/dispatch/server/keyed-writes.md).
		{applies: routeKeyed, wrap: (*server).keyedWrites},
		// Just around the handler, inside the keyed layer that spools an upload's body as it
		// spools every upload's: the handler reads the upload's declared fields and its file
		// through the decoder (v2Body, v2Upload), and never r.FormValue.
		{applies: (*apiRoute).decoded, wrap: (*server).readV2UploadLayer},
		{applies: routeNamesWriteRecipients, wrap: (*server).nameWriteRecipientsLayer},
		{applies: routeVariesOnAsks, wrap: (*server).varyOnAsksLayer},
		{applies: everyRoute, wrap: (*server).withinSeenDocument},
		{applies: everyRoute, wrap: (*server).reportsContextEndLayer},
	}
}

func everyRoute(*apiRoute) bool { return true }

func routeWrites(route *apiRoute) bool { return route.Method != http.MethodGet }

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
