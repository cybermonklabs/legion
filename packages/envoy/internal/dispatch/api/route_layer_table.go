package api

import (
	apicontext "context"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess2 "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apigoing2 "github.com/sjawhar/envoy/internal/dispatch/api/going"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	apilegion "github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// routeLayers is the part of routeHandler's chain that decides what one route answers: the
// route's handler inside every layer that reads, gates or refuses its request, from the decoder
// out to the Dispatch-Trees Vary and, for a write, the drain. It leaves out what routeHandler puts
// around it, which reads a request's transport rather than what it asks: the request context's
// transaction mark and its broker token's decision, compression, the ETag of a tagged read's
// answer, the access-log line, the Link of a /api/v1 route and the mount. A read of several records
// (reference_reads.go) runs each record's single read through this part alone, under the mount of
// that read's route and on the context the read of several made, so each record is answered by
// the layers and the handler that answer its single read.
func (s *server) routeLayers(route core.ApiRoute) http.HandlerFunc {
	return s.throughLayers(routeLayerTable(), route)
}

func (s *server) answers(route core.ApiRoute) http.HandlerFunc {
	if route.HasCases() {
		return s.switchHandler(route)
	}
	return s.routeLayers(route)
}

func (s *server) throughLayers(layers []routeLayer, route core.ApiRoute) http.HandlerFunc {
	handler := requestkit.Of(s.Server).RouteOwnHandler(route.Handler)
	if route.Deadline != 0 {
		handler = withReadBound(route.Deadline, handler)
	}
	if heldToRefusals(route) {
		handler = withinHandlerScope(handler)
	}
	for _, layer := range layers {
		if layer.applies(route) {
			handler = layer.wrap(s, route, handler)
		}
	}
	layered := handler
	return func(w http.ResponseWriter, r *http.Request) {
		layered(w, r.WithContext(s.Deps.WorkflowContext(r.Context())))
	}
}

type credentialLayer int

const (
	credentialNone credentialLayer = iota
	credentialGate
	credentialRule
	credentialNarrow
)

type routeLayer struct {
	applies func(core.ApiRoute) bool
	wrap    func(*server, core.ApiRoute, http.HandlerFunc) http.HandlerFunc
	judge   layerJudge
	reads   credentialLayer
}

func routeLayerTable() []routeLayer {
	return []routeLayer{
		{applies: everyRoute, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			if !route.OnRequestPool {
				return s.OffRequestPool(next)
			}
			return s.OnRequestPool(next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		{applies: everyRoute, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return usecases.Of(s.Server).WithinSeenDocument(route, handler)
		}, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return usecases.Of(s.Server).JudgeStepTargets(ctx, q, caller, step, arg4)
		}},
		{applies: func(route core.ApiRoute) bool { return route.VariesOnAsks }, wrap: func(_ *server, _ core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return requestkit.VaryOnAsks(next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		{applies: core.ReportsWriteRecipients, wrap: func(s *server, _ core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return s.NameWriteRecipients(next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		// Just around the handler, inside the keyed layer that spools an upload's body as it
		// spools every upload's: the handler reads the upload's declared fields and its file
		// through the decoder (v2Body, v2Upload), and never r.FormValue.
		{applies: core.ApiRoute.Decoded, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return usecases.Of(s.Server).ReadV2Upload(usecases.MustV2Decoder(route), next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, step *core.RuleStep, body []byte) (requestkit.LayerJudgement, error) {
			return usecases.Of(s.Server).JudgeV2Upload(arg0, arg1, arg2, step, body)
		}},
		{applies: requestkit.RouteWrites, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			var decoder *usecases.V2Decoder
			if route.Decoded() {
				decoder = usecases.MustV2Decoder(route)
			}
			return s.writeAttempts(route.Method, route.Pattern, SendAgain, decoder, next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		{applies: requestkit.RouteWrites, wrap: func(s *server, _ core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return usecases.Of(s.Server).WithWriteCredentialCheck(next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		{applies: usecases.KeyedMethod, wrap: func(s *server, mounted core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return usecases.Of(s.Server).KeyedWrites(mounted, handler)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		// Just outside the keyed layer, so an approve-only token's keyed answer of an ask that is no
		// approval request is refused before the layer looks its key up, claims it or replays what
		// it holds (approve_policy.go). Every check outside this one has run before it.
		{applies: usecases.KeyedMethod, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return requestkit.Of(s.Server).GateApproveOnlyAskAnswer(route, next)
		}, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgeApproveOnlyAskAnswer(ctx, q, caller, step, arg4)
		}},
		{applies: conversations.AnswersDelivery, wrap: func(s *server, arg0 core.ApiRoute, arg1 http.HandlerFunc) http.HandlerFunc {
			return (&conversations.Server{Server: s.Server}).GateDeliveryAnswer(arg0, arg1)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return (&conversations.Server{Server: s.Server}).JudgeDeliveryAnswer(arg0, arg1, arg2, arg3, arg4)
		}},
		{applies: func(route core.ApiRoute) bool { return route.RefusesClosedOwner }, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return requestkit.Of(s.Server).RefuseUploadToAClosedIssue(route, handler)
		}, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgeClosedOwner(ctx, q, caller, step, arg4)
		}},
		{applies: everyRoute, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return usecases.Of(s.Server).GateCallerRuleLate(route, next)
		}, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgeCallerRuleLate(ctx, q, caller, step, arg4)
		}},
		// After the decoder has read the body and outside the keyed layer, so a value the
		// credential lacks the scope for is refused before the handler runs and claims no
		// idempotency key (authorities_v2.go).
		{applies: core.ApiRoute.Decoded, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return usecases.Of(s.Server).GateV2Authorities(route, handler)
		}, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return usecases.Of(s.Server).JudgeV2Authorities(ctx, q, caller, step, arg4)
		}},
		// Just outside the authority gate, so an approve-only token's state is judged first, on the
		// body the decoder read within its bound, as the authority gate always judged it
		// (approve_policy.go).
		{applies: core.ApiRoute.Decoded, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return requestkit.Of(s.Server).GateApproveOnlyStates(route, next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgeApproveOnlyStates(arg0, arg1, caller, step, arg4)
		}},
		{applies: core.ApiRoute.Decoded, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return requestkit.Of(s.Server).GateCredentialCreationStates(route, next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgeCredentialCreationStates(arg0, arg1, caller, step, arg4)
		}},
		{applies: core.ApiRoute.Decoded, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return usecases.Of(s.Server).ReadV2Body(usecases.MustV2Decoder(route), next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, step *core.RuleStep, body []byte) (requestkit.LayerJudgement, error) {
			return usecases.Of(s.Server).JudgeV2Body(arg0, arg1, arg2, step, body)
		}},
		// A write made for a run of the command bar: the one reader of its header, inside the
		// checks below, so a caller they refuse is told that first, and outside the keyed
		// layer and the upload's spool, so a run it refuses claims no key and costs no body unless
		// the route reads it to authorize the request before that lookup (WithinGoingRun).
		// A refused request whose key already holds an answer still reaches
		// the keyed layer, which answers it from that key, or from the decision its route keeps
		// under it (KeepsDecision), and never runs its handler
		// (answerRefusedRun): so a retry after its run ended reads the write it made, and no
		// handler runs a write for a run this check did not admit. Inside the keyed layer the
		// replay would come first by itself, but a refused run would then claim its key, and
		// the same intent sent again without the header would be answered the key reused.
		{applies: requestkit.RouteWrites, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return apigoing2.Of(s.Server).WithinGoingRun(next, usecases.KeyedMethod(route), route.KeepsDecision)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		{applies: func(route core.ApiRoute) bool { return route.AuthorizeBeforeRun != nil }, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			authorize := requestkit.AuthorizeKeyedBeforeRun(route.AuthorizeBeforeRun, next)
			if !route.Decoded() || route.Body.Kind != routing.BodyJSON {
				return authorize
			}
			withBody := usecases.Of(s.Server).ReadV2Body(usecases.MustV2Decoder(route), authorize)
			return func(w http.ResponseWriter, r *http.Request) {
				_, keyed, err := core.RequestKeyHeader(r)
				if len(r.Header.Values(contracts.GoingRunHeader)) == 0 || !keyed || err != nil {
					next(w, r)
					return
				}
				if writer, _, err := s.ResolveRequestWriter(r, nil); err == nil && writer.ProvesProjectDaemon(writer.CallerProject.Key()) {
					next(w, r)
					return
				}
				withBody(w, r)
			}
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		{applies: requestkit.RouteWrites, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			var decoder *usecases.V2Decoder
			if route.Decoded() {
				decoder = usecases.MustV2Decoder(route)
			}
			return usecases.Of(s.Server).GateDelegatedWrite(route, decoder, next)
		}, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (requestkit.LayerJudgement, error) {
			return usecases.Of(s.Server).JudgeDelegatedWrite(ctx, q, caller, step, body)
		}},
		{applies: requestkit.RouteUsesControllerRule, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return usecases.Of(s.Server).GateControllerRule(route, handler)
		}, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return usecases.Of(s.Server).JudgeControllerRule(ctx, q, caller, step, arg4)
		}},
		{applies: requestkit.RouteWrites, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return apilegion.Of(s.Server).FenceDaemonWrites(route, handler)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		{applies: requestkit.RouteWrites, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return usecases.Of(s.Server).WithinProjectScope(route, handler)
		}, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return usecases.Of(s.Server).JudgeProjectScope(ctx, q, caller, step, arg4)
		}},
		// The sight gate, just inside the prefix layer, so the row it reads is the whole id the
		// handler reads (sight.go).
		{applies: everyRoute, wrap: (*server).holdToSight, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return usecases.Of(s.Server).JudgeSight(ctx, q, caller, step, arg4)
		}},
		// Just inside the prefix layer and outside every other, so a request for an ask, or for a
		// comment's create an issue, of a project its caller does not read is marked before any layer
		// or the handler reads it, and each read of it by its name answers as for a name no row has
		// (WithinSeenTarget).
		{applies: everyRoute, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return apiaccess2.Of(s.Server).WithinSeenTarget(route, handler)
		}, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return usecases.Of(s.Server).JudgeSeenTarget(ctx, q, caller, step, arg4)
		}},
		{applies: everyRoute, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return usecases.Of(s.Server).ResolveIDPrefixes(route, handler)
		}, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return usecases.Of(s.Server).JudgeIDPrefixes(ctx, q, caller, step, arg4)
		}},
		{applies: apiaccess2.FullMembersOnly, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return apiaccess2.Of(s.Server).HoldToFullMembers(route, handler)
		}, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return usecases.Of(s.Server).JudgeFullMembersOnly(ctx, q, caller, step, arg4)
		}},
		{applies: everyRoute, wrap: (*server).hideAgentOrigins, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		{applies: everyRoute, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			if route.HumaReads {
				return apiaccess2.Of(s.Server).RefuseUnstorableInput(route.Pattern, next)
			}
			return apiaccess2.Of(s.Server).RefuseUnstorableParameters(route.Pattern, next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		{applies: core.ApiRoute.Decoded, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return usecases.Of(s.Server).ReadV2Query(usecases.MustV2Decoder(route), next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		{applies: everyRoute, wrap: (*server).asOfGate, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		{reads: credentialRule, applies: everyRoute, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return usecases.Of(s.Server).GateCallerRule(route, next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgeCallerRule(arg0, arg1, caller, step, arg4)
		}},
		{reads: credentialGate, applies: requestkit.RouteWrites, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return requestkit.Of(s.Server).WriteNeedsASignedInPerson(route, handler)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgeSignIn(arg0, arg1, caller, step, arg4)
		}},
		{reads: credentialGate, applies: requestkit.RouteWrites, wrap: func(s *server, _ core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return s.refuseChangedLogin(next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		{reads: credentialGate, applies: everyRoute, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return requestkit.Of(s.Server).GateCallerScopes(route, next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgeCallerScopes(arg0, arg1, caller, step, arg4)
		}},
		{applies: func(route core.ApiRoute) bool { return route.Judge != nil && route.Decoded() }, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return apiissues.Of(s.Server).HoldJudgeToQueries(route.Judge, usecases.MustV2Decoder(route).ReadQuery, next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		{reads: credentialNarrow, applies: everyRoute, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return s.RefuseLimitedToken(route, next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgeLimitedToken(arg0, arg1, caller, step, arg4)
		}},
		{applies: everyRoute, wrap: func(_ *server, _ core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return requestkit.VaryOnDisplayTrees(next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		// Every layer above may answer before the body is read; the answer waits for the body.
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
		{applies: requestkit.RouteWrites, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return requestkit.Of(s.Server).DrainBeforeAnswer(route, handler)
		}, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgeBodyDrain(ctx, q, caller, step, body)
		}},
		{applies: everyRoute, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return requestkit.Of(s.Server).WithRouteOwnerRules(route, handler)
		}, judge: func(s *server, ctx apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgeOwnerRules(ctx, arg1, arg2, step, arg4)
		}},
	}
}

func everyRoute(core.ApiRoute) bool { return true }

func (s *server) refuseChangedLogin(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pressed := r.Header.Values(contracts.DispatchLoginHeader)
		if len(pressed) == 0 {
			handler(w, r)
			return
		}
		actor, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		page := core.PageCaller{Caller: actor, Human: human}
		login := strings.TrimSpace(pressed[0])
		if actor.Credential.Holds(model.ScopePerson) && pressesOnAPage(page) && len(pressed) == 1 && login != "" &&
			page.Person().ID == model.CanonicalLogin(login) {
			handler(w, r)
			return
		}
		core.WriteError(w, r, apicode.LoginChanged, fmt.Sprintf(
			"this write was pressed by %q and its request is not signed in as them: nothing ran; it goes only as the person who pressed it",
			login))
	}
}

// pressesOnAPage is whether page's credential is one a page presents: the browser's sign-in, or a
// personal token.
func pressesOnAPage(page core.PageCaller) bool {
	return page.Human || page.Caller.Credential.TokenID != ""
}
