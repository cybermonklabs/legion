package routes

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"
	"golang.org/x/time/rate"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/logform"
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/workloadsession"
)

//carry:part app_context.go

//carry:part signin.go

type routeMux interface {
	api.RouteMux
	Handler(*http.Request) (http.Handler, string)
}

type router struct {
	ctx           *AppContext
	served        routeMux
	noRooms       bool
	retainedHeld  *semaphore.Weighted
	assets        *assetCache
	eventHead     func(context.Context) (int64, error)
	pageScripts   pageScripts
	pageLogin     func(http.ResponseWriter, *http.Request, []string) (login string, signIn, ok bool)
	askAtCommit   func(context.Context, http.ResponseWriter, *http.Request) context.Context
	sourceMap     http.HandlerFunc
	cspReportRate *rate.Limiter
}

func newRouter(ctx *AppContext) *router {
	return &router{
		ctx:           ctx,
		retainedHeld:  semaphore.NewWeighted(maxRetainedBytesHeld),
		assets:        newAssetCache(maxCachedAssetBytes),
		pageScripts:   pageScripts{byTag: make(map[string]string)},
		cspReportRate: rate.NewLimiter(cspReportsPerSecond, cspReportBurst),
	}
}

func (r *router) now() time.Time {
	if r.ctx.now != nil {
		return r.ctx.now()
	}
	return time.Now()
}

// APIMount mounts the API's routes on a mux and answers the API server's background work: the
// composition of the modules (app.MountAPI) in a process, which package routes cannot import,
// since no package below app imports app, or api.Register in a test that composes no modules.
type APIMount func(api.RouteMux, context.Context, core.Deps) api.Background

// New returns an http.Handler for the process's roles, and the API server's background
// work (api.Background): its Wait returns once every keyed write's handler and every delivery a
// request left running past its answer has settled, and the delivery hub, every live socket and
// their subscriptions, and the event stream relay have ended after the process lifetime is
// cancelled. ArmExit sets the deadline for agent-stream subscription joins and queued-message
// publishes before draining HTTP. SettleDeliveries is the pass the worker runs under its
// delivery-resume lease (conversations.RunDeliveryResume). The caller's address is resolved outside
// everything else (resolveClientAddress), so no check reads a request before it. The API's routes
// are the ones mount mounts (APIMount).
func New(ctx *AppContext, mount APIMount, set roles.Set) (http.Handler, api.Background) {
	mux := http.NewServeMux()
	r, background := mountOn(ctx, mux, mount, set)
	var handler http.Handler = mux
	switch {
	case set.Has(roles.API):
		handler = deprecateAPIV1(r.enforceCookieOrigin(mux))
		if ctx.devSignInHost != "" {
			handler = requireHost(ctx.devSignInHost, handler)
		}
	case set.Has(roles.Rooms):
		docSocket := r.enforceCookieOrigin(mux)
		if ctx.devSignInHost != "" {
			docSocket = requireHost(ctx.devSignInHost, docSocket)
		}
		handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if _, pattern := mux.Handler(req); pattern != "" {
				docSocket.ServeHTTP(w, req)
				return
			}
			mux.ServeHTTP(w, req)
		})
	}
	return r.resolveClientAddress(handler), background
}

func mountOn(ctx *AppContext, mux routeMux, mount APIMount, set roles.Set) (*router, api.Background) {
	r := newRouter(ctx)
	r.served = mux
	r.noRooms = !set.Has(roles.Rooms)
	deps := ctx.apiDeps
	deps.ProcessRoles = set
	if !set.Has(roles.API) {
		return r, mount(mux, ctx.lifetime, deps)
	}
	shares := deps.Shares
	background := mount(mux, ctx.lifetime, deps)
	r.eventHead = ctx.eventHead
	if r.eventHead == nil {
		r.eventHead = background.EventHead
	}
	r.pageLogin = background.PageLogin
	r.askAtCommit = background.AskAtCommit
	r.sourceMap = background.SourceMap
	authStartPath.HandleFunc(mux, accesslog.HandlerFunc(authStartPath.Pattern(), r.googleSignInHere(signInRefusalPages(signInToAskedPage).answering(r.authStart)), shares))
	authCallbackPath.HandleFunc(mux, accesslog.HandlerFunc(authCallbackPath.Pattern(), r.googleSignInHere(signInRefusalPages(r.signInToPendingPage).answering(r.authCallback)), shares))
	write := func(pattern, remedy string, handler http.HandlerFunc) http.HandlerFunc {
		return background.TimeAuth(accesslog.HandlerFunc(pattern, background.WrapWriteMount(http.MethodPost, pattern, remedy, handler), shares))
	}
	authLogoutPath.HandleFunc(mux, usecases.NameCaller(write(authLogoutPath.Pattern(), api.SendAgain, r.authLogout)))
	githubLinkStartRoute.HandleFunc(mux, usecases.NameCaller(write(githubLinkStartRoute.Pattern(), api.SendAgain, githubLinkRefusalPages().answering(r.authGitHubStart))))
	githubLinkCallbackRoute.HandleFunc(mux, accesslog.HandlerFunc(githubLinkCallbackRoute.Pattern(), githubLinkRefusalPages().answering(r.authGitHubCallback), shares))
	githubLinkRelayRoute.HandleFunc(mux, accesslog.HandlerFunc(githubLinkRelayRoute.Pattern(), r.authGitHubRelay, shares))
	githubLinkCompleteRoute.HandleFunc(mux, usecases.NameCaller(r.endingGitHubLinkFlow(write(githubLinkCompleteRoute.Pattern(), "start again in Settings", r.authGitHubComplete))))
	authWhoamiPath.HandleFunc(mux, usecases.NameCaller(background.TimeAuth(accesslog.HandlerFunc(authWhoamiPath.Pattern(), r.authWhoami, shares))))
	cspReportsPath.HandleFunc(mux, accesslog.HandlerFunc(cspReportsPath.Pattern(), r.takeCSPReports, shares))
	rumForwardRoute.HandleFunc(mux, usecases.NameCaller(background.TimeAuth(accesslog.HandlerFunc(rumForwardRoute.Pattern(), r.forwardRUM, shares))))
	internalRUMForwardRoute.HandleFunc(mux, usecases.NameCaller(background.TimeAuth(accesslog.HandlerFunc(internalRUMForwardRoute.Pattern(), r.forwardRUM, shares))))
	githubRESTPath.HandleFunc(mux, usecases.NameCaller(background.TimeAuth(accesslog.HandlerFunc(githubRESTPath.Pattern(), api.TagGitHubCalls(githubapi.GitHubProxyCaller, r.apiGithubRest), shares))))
	dashboardPath.HandleFunc(mux, r.staticHandler)
	if ctx.devSignInHost != "" {
		devSignInPath.HandleFunc(mux, accesslog.HandlerFunc(devSignInPath.Pattern(), r.authDevSignIn, shares))
	}
	off := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		apirefusal.Write(w, req, apirefusal.V1, apicode.FeatureOff, "workload sessions are off: DISPATCH_WORKLOAD_ISSUERS names no issuer")
	})
	register, release := off, off
	if deps.Workloads != nil {
		assignments := &workloadsession.Routes{Config: deps.Workloads.Config(), Store: deps.Workloads.Store(), Logger: slog.Default(),
			TiedElsewhere: core.WorkloadSessionTiedElsewhere(deps.Store.Pool),
			Caller: func(w http.ResponseWriter, req *http.Request) (string, bool) {
				token, present := auth.BearerToken(req)
				if !present || token == "" || deps.OIDC == nil {
					apirefusal.Write(w, req, apirefusal.V1, apicode.Unauthorized, "send the owner's own service-account token as a bearer")
					return "", false
				}
				issuer, claims, err := deps.OIDC.VerifyClaims(req.Context(), token)
				switch {
				case errors.Is(err, oidc.ErrIssuerUnavailable):
					apirefusal.Write(w, req, apirefusal.V1, apicode.OIDCIssuerUnavailable, "the service-account token issuer cannot be reached; try again in a minute")
					return "", false
				case err != nil:
					apirefusal.Write(w, req, apirefusal.V1, apicode.OIDCTokenInvalid, "service-account token rejected ("+oidc.Reason(err)+")")
					return "", false
				case issuer == "":
					return claims.Subject, true
				}
				return issuer + "/" + claims.Subject, true
			}}
		register, release = assignments.Register, assignments.Release
	}
	sessionAssignmentsPath.HandleFunc(mux, accesslog.HandlerFunc(sessionAssignmentsPath.Pattern(), register, shares))
	sessionAssignmentsReleasePath.HandleFunc(mux, accesslog.HandlerFunc(sessionAssignmentsReleasePath.Pattern(), release, shares))
	return r, background
}

//carry:part signin.go

func failMount(w http.ResponseWriter, req *http.Request, err error, message string, code apicode.Code, logged string, args ...any) {
	if !core.AnswersConflict(req, err) && !accesslog.ClosedByClient(w, err) {
		slog.Error(logged, append(args, apirefusal.LogFields(err)...)...)
	}
	apirefusal.Write(w, req, apirefusal.V1, code, message)
}

//carry:part signin.go

//carry:part github_proxy.go

//carry:part signin.go

var serverRoots = []string{"/api", "/v1", "/auth", "/ws", "/healthz"}

const unmatchedRoute = "unmatched"

var addressWords = sync.OnceValue(func() *logform.Words {
	patterns := text.PagePatterns()
	for _, route := range api.DeclaredRoutes() {
		patterns = append(patterns, route.Pattern)
	}
	for route := range EndedV2Routes {
		_, pattern, _ := strings.Cut(route, " ")
		patterns = append(patterns, pattern)
	}
	return logform.WordsOf(patterns...)
})

//carry:part dashboard_files.go

func (r *router) writeNoRoute(w http.ResponseWriter, req *http.Request) {
	form := routing.FormOfPath(req)
	call := req.Method + " " + req.URL.Path
	code, message, hint := apicode.NotFound, "no route for "+call, "GET /api/v2 lists every route"
	successor, endedV2 := r.ctx.endedV2.successorOf(req)
	endedV1 := underAPIV1(req)
	switch {
	case endedV2:
		code = apicode.APIRouteEnded
		message, hint = endedV2Refusal(call, successor)
	case underAPI(req, core.InternalPrefix):
		code, hint = apicode.NoRoute, "GET "+requestkit.OpenAPIInternalPath+" describes every call"
	case form.Names() == apirefusal.V2:
		code = apicode.NoRoute
	case endedV1:
		code, message, hint = apicode.APIV1Ended, apiV1EndedRefusal(call, r.successorOfV1(req)), "GET /api/v2"
	}
	if (endedV1 || endedV2) && webcaps.RequestNamesPageBuild(req) {
		message, hint = endedPageMessage, message
	}
	w.Header().Set("Connection", "close")
	w.Header().Set("Cache-Control", "no-store")
	apirefusal.WriteBody(w, req, form, code, 0, func(name string) any {
		return hintedBody{Code: name, Error: message, Hint: hint}
	})
}

type hintedBody struct {
	Code  string `json:"code"`
	Error string `json:"error"`
	Hint  string `json:"hint"`
}

//carry:part signin.go

//carry:part cookie_origin.go

//carry:part signin.go

func underAPI(req *http.Request, root string) bool {
	return routing.UnderRoot(routing.CleanedPath(req), root)
}

// RefuseWhileStarting answers an application request before the server opens its routes, and after
// a stop has closed them.
func RefuseWhileStarting(w http.ResponseWriter, req *http.Request) {
	apirefusal.Write(w, req, routing.FormOfPath(req), apicode.NotReady, "Dispatch is not ready to serve requests")
}

//carry:part api_v1_ended.go

//carry:part signin.go
