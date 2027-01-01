package routes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/sync/semaphore"
	"golang.org/x/sync/singleflight"
	"golang.org/x/time/rate"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/github"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/logform"
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/pglisten"
)

// AppContext holds shared dependencies for the HTTP handlers. All fields are
// read-only after BuildAppContext returns; per-request state lives on
// *router.
type AppContext struct {
	SigningKey                     auth.SigningKeys
	WebDistDir                     string
	AssetStore                     AssetStore
	Sessions                       auth.SessionStore
	People                         auth.PeopleStore
	Identity                       identity.Identity
	Store                          *store.Store
	SignIn                         *oidc.CodeFlow
	SignInRule                     identity.SignInRule
	Passkeys                       *identity.Passkeys
	GitHubLink                     GitHubLink
	gitHubFacts                    githubapi.Facts
	principals                     auth.PrincipalStore
	InsecureCookie                 bool
	apiDeps                        core.Deps
	lifetime                       context.Context
	devSignInHost, devSignInOrigin string
	hosts                          hostOrigins
	trustedProxies                 []netip.Prefix
	eventHead                      func(context.Context) (int64, error)
	now                            func() time.Time
	cspReports, cspReportsRefused  *metrics.Counter
	conversationFrame              string
	conversationTreeOff            bool
	rumScript                      []byte
	rumIntakeURL                   url.URL
	endedV2                        endedRoutes
}

// AppContextOptions is the explicit-injection bundle startup_services.go assembles
// after deciding which storage / config sources to use. The router takes
// what it's given; selection logic stays in cmd/dispatch/startup_services.go.
type AppContextOptions struct {
	SigningKey               auth.SigningKeys
	WebDistDir               string
	AssetStore               AssetStore
	RUM                      *RUMConfig
	DashboardEntry           string
	BuildCommit              string
	Sessions                 auth.SessionStore
	People                   auth.PeopleStore
	Identity                 identity.Identity
	IdentityCache            *identity.Cache
	SignIn                   *oidc.CodeFlow
	SignInRule               identity.SignInRule
	Passkeys                 *identity.Passkeys
	GitHubLink               GitHubLink
	Store                    *store.Store
	AgentTokens              *auth.SharedAgentTokens
	ServerURL                string
	ServedOrigins            []string
	FormerOrigins            []string
	PushPublicKey            string
	PushEndpointOrigins      []string
	InsecureCookie           bool
	EnvoyURL                 string
	EnvoyToken               string
	EnvoyAccountTokenFile    string
	EnvoyGoogleAudience      string
	EnvoyCallDeadline        clock.Deadline
	Docs                     docs.API
	RewriteDefine            *core.RewriteDefine
	Events                   *events.Broker
	Notices                  *pglisten.Hub
	ResolveWriteDestinations core.WriteDestinationResolver
	App                      *auth.AppConfig
	GitHubAPIBase            string
	ResultsGitHubTokenSource githubapp.RepositoryTokenSource
	GitHubRate               *githubrate.Counter
	GitHubConditional        *githubapp.ConditionalReads
	Lifetime                 context.Context
	Files                    files.Store
	LargeFileStorage         string
	TestHooks                core.TestHooks
	InvocationsDeclared      bool
	RouteRosterTTL           time.Duration
	CredentialCheck          time.Duration
	ListenerTakeoverWindow   time.Duration
	DefineBound              time.Duration
	HorizonStallAfter        time.Duration
	HorizonWarnEvery         time.Duration
	Metrics                  *metrics.Registry
	Shares                   *accesslog.Shares
	DevSignIn                bool
	Telemetry                *telemetry.Reader
	TrustedProxyRanges       []netip.Prefix
	ConversationFrameOrigins []string
	ConversationTreeOff      bool
	// GitHubFacts is what the GitHub proxy answers from instead of GitHub: the pull requests and
	// CI that Dispatch stores from GitHub's events (githubfacts.Store). Nil reads GitHub for every
	// answer.
	GitHubFacts githubapi.Facts
	checks.ChecksDepsInput
	issues.IssuesDepsInput
	delivery.DeploysDepsInput
	documents.DocumentsDepsInput
	search.SearchDepsInput
	going.GoingDepsInput
	delivery.DeliveryDepsInput
	access.IdentityDepsInput
	access.AgentsDepsInput
	conversations.PostsDepsInput
	access.ProjectsDepsInput
}

// BuildAppContext bundles the shared HTTP-handler state.
func BuildAppContext(opts AppContextOptions) (*AppContext, error) {
	if opts.SigningKey.Empty() {
		return nil, fmt.Errorf("BuildAppContext: SigningKey required")
	}
	if opts.People == nil {
		return nil, fmt.Errorf("BuildAppContext: People store required")
	}
	principals, _ := opts.People.(auth.PrincipalStore)
	if opts.SignIn != nil && opts.SignInRule == nil {
		return nil, fmt.Errorf("BuildAppContext: SignIn requires a SignInRule")
	}
	if opts.Identity == nil {
		return nil, fmt.Errorf("BuildAppContext: Identity required")
	}
	var devSignInHost, devSignInOrigin string
	if opts.DevSignIn {
		if opts.Sessions == nil {
			return nil, fmt.Errorf("BuildAppContext: DevSignIn requires a Sessions store")
		}
		host, err := DevSignInOrigin(opts.ServerURL)
		if err != nil {
			return nil, fmt.Errorf("BuildAppContext: %w", err)
		}
		parsed, _ := url.Parse(opts.ServerURL)
		devSignInHost, devSignInOrigin = host, parsed.Scheme+"://"+host
	}
	hosts, err := newHostOrigins(opts.ServerURL, opts.ServedOrigins, opts.FormerOrigins)
	if err != nil {
		return nil, fmt.Errorf("BuildAppContext: %w", err)
	}
	conversationFrame, err := conversationFramePolicy(opts.ConversationFrameOrigins)
	if err != nil {
		return nil, fmt.Errorf("BuildAppContext: %w", err)
	}
	var dashboardAssets core.DashboardAssets
	if opts.AssetStore != nil {
		dashboardAssets = apiAssets{store: opts.AssetStore}
	}
	var githubOAuth *githuboauth.Client
	if link := opts.GitHubLink; link.ClientID != "" && link.ClientSecret != "" && link.WebOrigin != "" {
		githubOAuth = githuboauth.New(link.ClientID, link.ClientSecret, link.WebOrigin, opts.GitHubAPIBase)
	}
	projects := opts.ProjectsDepsInput
	projects.WorkspaceAddress = func(email string) bool { return identity.WorkspaceAddress(opts.SignInRule, email) }
	// Only Google sign-in with a domain has outsiders: an invited email outside the Workspace, which
	// a sign-in with no registration makes a restricted member.
	domainRule, googleDomain := opts.SignInRule.(identity.DomainRule)
	googleDomain = googleDomain && opts.SignIn != nil
	projects.Outsider = func(email string) bool {
		return googleDomain && !identity.WorkspaceAddress(domainRule, email)
	}
	apiDeps, err := api.NewDeps(api.DepsInput{
		Store:                    opts.Store,
		Identity:                 opts.Identity,
		IdentityCache:            opts.IdentityCache,
		AgentTokens:              opts.AgentTokens,
		ServerURL:                opts.ServerURL,
		ServedOrigins:            opts.ServedOrigins,
		FormerOrigins:            opts.FormerOrigins,
		WhoamiOrigins:            hosts.origins,
		PushPublicKey:            opts.PushPublicKey,
		PushEndpointOrigins:      opts.PushEndpointOrigins,
		EnvoyURL:                 opts.EnvoyURL,
		EnvoyToken:               opts.EnvoyToken,
		EnvoyAccountTokenFile:    opts.EnvoyAccountTokenFile,
		EnvoyGoogleAudience:      opts.EnvoyGoogleAudience,
		EnvoyCallDeadline:        opts.EnvoyCallDeadline,
		Docs:                     opts.Docs,
		RewriteDefine:            opts.RewriteDefine,
		Events:                   opts.Events,
		Notices:                  opts.Notices,
		ResolveWriteDestinations: opts.ResolveWriteDestinations,
		Files:                    opts.Files,
		LargeFileStorage:         opts.LargeFileStorage,
		TestHooks:                opts.TestHooks,
		InvocationsDeclared:      opts.InvocationsDeclared,
		RouteRosterTTL:           opts.RouteRosterTTL,
		CredentialCheck:          opts.CredentialCheck,
		ListenerTakeoverWindow:   opts.ListenerTakeoverWindow,
		DefineBound:              opts.DefineBound,
		HorizonStallAfter:        opts.HorizonStallAfter,
		HorizonWarnEvery:         opts.HorizonWarnEvery,
		Metrics:                  opts.Metrics,
		Shares:                   opts.Shares,
		DashboardEntry:           opts.DashboardEntry,
		BuildCommit:              opts.BuildCommit,
		DashboardAssets:          dashboardAssets,
		Telemetry:                opts.Telemetry,

		ChecksDepsInput:    opts.ChecksDepsInput,
		IssuesDepsInput:    opts.IssuesDepsInput,
		DeploysDepsInput:   opts.DeploysDepsInput,
		DocumentsDepsInput: opts.DocumentsDepsInput,
		SearchDepsInput:    opts.SearchDepsInput,
		GoingDepsInput:     opts.GoingDepsInput,
		GitHubDepsInput:    github.GitHubDepsInput{App: opts.App, GitHubAPIBase: opts.GitHubAPIBase, ResultsGitHubTokenSource: opts.ResultsGitHubTokenSource, GitHubTokenKeys: opts.SigningKey, GitHubOAuth: githubOAuth, GitHubRate: opts.GitHubRate, GitHubConditional: opts.GitHubConditional},
		DeliveryDepsInput:  opts.DeliveryDepsInput,
		IdentityDepsInput:  opts.IdentityDepsInput,
		AgentsDepsInput:    opts.AgentsDepsInput,
		PostsDepsInput:     opts.PostsDepsInput,
		ProjectsDepsInput:  projects,
		GraphDepsInput:     graph.GraphDepsInput{QuestionMapETagKeys: opts.SigningKey.Derive(graph.QuestionMapETagKeyInfo)},
	})
	if err != nil {
		return nil, fmt.Errorf("BuildAppContext: %w", err)
	}
	var eventHead func(context.Context) (int64, error)
	if apiDeps.Store == nil {
		eventHead = func(context.Context) (int64, error) { return 0, errNoEventLog }
	}
	cspReports, cspReportsRefused := registerCSPReports(opts.Metrics)
	var rumScript []byte
	var rumIntakeURL url.URL
	if opts.RUM != nil {
		data, err := json.Marshal(struct {
			RUMConfig
			Proxy string `json:"proxy"`
		}{RUMConfig: *opts.RUM, Proxy: rumForwardPath})
		if err != nil {
			return nil, fmt.Errorf("BuildAppContext: could not encode RUM configuration")
		}
		rumScript = append([]byte(`<script id="dispatch-rum-config" type="application/json">`), data...)
		rumScript = append(rumScript, "</script>\n"...)
		rumIntakeURL = url.URL{Scheme: opts.RUM.IntakeOrigin.Scheme, Host: opts.RUM.IntakeOrigin.Host, Path: rumIntakePath}
	}
	return &AppContext{
		SigningKey:          opts.SigningKey,
		WebDistDir:          opts.WebDistDir,
		AssetStore:          opts.AssetStore,
		Sessions:            opts.Sessions,
		People:              opts.People,
		Identity:            opts.Identity,
		Store:               opts.Store,
		SignIn:              opts.SignIn,
		SignInRule:          opts.SignInRule,
		Passkeys:            opts.Passkeys,
		GitHubLink:          opts.GitHubLink,
		gitHubFacts:         opts.GitHubFacts,
		principals:          principals,
		InsecureCookie:      opts.InsecureCookie,
		devSignInHost:       devSignInHost,
		devSignInOrigin:     devSignInOrigin,
		hosts:               hosts,
		trustedProxies:      opts.TrustedProxyRanges,
		apiDeps:             apiDeps,
		eventHead:           eventHead,
		lifetime:            opts.Lifetime,
		cspReports:          cspReports,
		cspReportsRefused:   cspReportsRefused,
		conversationFrame:   conversationFrame,
		conversationTreeOff: opts.ConversationTreeOff,
		rumScript:           rumScript,
		rumIntakeURL:        rumIntakeURL,
		endedV2:             newEndedRoutes(EndedV2Routes),
	}, nil
}

var errNoEventLog = errors.New("this server holds no store, so no event log to read the head of")

type apiAssets struct {
	store AssetStore
}

// DashboardAsset reads key alone from the store.
func (a apiAssets) DashboardAsset(ctx context.Context, key string) ([]byte, error) {
	_, content, err := a.store.GetAsset(ctx, []string{key})
	if errors.Is(err, ErrAssetNotFound) {
		return nil, platform.ErrDashboardAssetNotFound
	}
	return content, err
}

// APIDeps is the API's dependencies that BuildAppContext parsed and New registers the routes
// with. A pass that does what a route does outside a request (usecases.RunIssueAskRepair, which
// restores the approval requests a reopen restores) runs on these, so it holds every field the
// routes hold, the roots of The Spec among them.
func (ctx *AppContext) APIDeps() core.Deps {
	return ctx.apiDeps
}

// Architecture is the shared architecture importer the HTTP routes use, so
// the server's five-minute sync ticker, the Refresh route and the sync tool
// drive one importer, and so share one flight per source instead of each
// fetching that source for itself.
func (ctx *AppContext) Architecture() *architecture.Importer {
	return ctx.apiDeps.Architecture
}

// GitHub is the shared GitHub App client the HTTP routes use (the architecture importer, the
// REST proxy and the Settings access checks), so LEGION-567's delivery intake and reconcile sign
// their own calls as the same App rather than loading credentials a second time.
func (ctx *AppContext) GitHub() *githubapp.Client {
	return ctx.apiDeps.GitHub
}

// ConflictWorker is the client the API and the merge-window evaluator share.
func (ctx *AppContext) ConflictWorker() *core.ForwardMergeWorker {
	return ctx.apiDeps.ConflictWorker
}

const oauthStateTTL = oauthStateMaxAge * time.Second

type router struct {
	ctx             *AppContext
	noRooms         bool
	retainedHeld    *semaphore.Weighted
	assets          *assetCache
	eventHead       func(context.Context) (int64, error)
	pageScripts     pageScripts
	pageLogin       func(http.ResponseWriter, *http.Request, []string) (login string, signIn, ok bool)
	askAtCommit     func(context.Context, http.ResponseWriter, *http.Request) context.Context
	sourceMap       http.HandlerFunc
	cspReportRate   *rate.Limiter
	passkeyBegins   *passkeyLimiter
	passkeyFinishes *passkeyLimiter
}

func newRouter(ctx *AppContext) *router {
	return &router{
		ctx:             ctx,
		retainedHeld:    semaphore.NewWeighted(maxRetainedBytesHeld),
		assets:          newAssetCache(maxCachedAssetBytes),
		pageScripts:     pageScripts{byTag: make(map[string]string)},
		cspReportRate:   rate.NewLimiter(cspReportsPerSecond, cspReportBurst),
		passkeyBegins:   newPasskeyLimiter(),
		passkeyFinishes: newPasskeyLimiter(),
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

func mountOn(ctx *AppContext, mux api.RouteMux, mount APIMount, set roles.Set) (*router, api.Background) {
	r := newRouter(ctx)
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
	authStartPath.HandleFunc(mux, accesslog.HandlerFunc(authStartPath.Pattern(), r.googleSignInHere(r.authStart), shares))
	authCallbackPath.HandleFunc(mux, accesslog.HandlerFunc(authCallbackPath.Pattern(), r.googleSignInHere(r.authCallback), shares))
	authLogoutPath.HandleFunc(mux, usecases.NameCaller(background.TimeAuth(accesslog.HandlerFunc(authLogoutPath.Pattern(), r.authLogout, shares))))
	githubLinkStartRoute.HandleFunc(mux, usecases.NameCaller(background.TimeAuth(accesslog.HandlerFunc(githubLinkStartRoute.Pattern(), r.authGitHubStart, shares))))
	githubLinkCallbackRoute.HandleFunc(mux, accesslog.HandlerFunc(githubLinkCallbackRoute.Pattern(), r.authGitHubCallback, shares))
	githubLinkRelayRoute.HandleFunc(mux, accesslog.HandlerFunc(githubLinkRelayRoute.Pattern(), r.authGitHubRelay, shares))
	githubLinkCompleteRoute.HandleFunc(mux, usecases.NameCaller(background.TimeAuth(accesslog.HandlerFunc(githubLinkCompleteRoute.Pattern(), r.authGitHubComplete, shares))))
	authWhoamiPath.HandleFunc(mux, usecases.NameCaller(background.TimeAuth(accesslog.HandlerFunc(authWhoamiPath.Pattern(), r.authWhoami, shares))))
	r.mountPasskeys(mux, shares)
	cspReportsPath.HandleFunc(mux, accesslog.HandlerFunc(cspReportsPath.Pattern(), r.takeCSPReports, shares))
	rumForwardRoute.HandleFunc(mux, usecases.NameCaller(background.TimeAuth(accesslog.HandlerFunc(rumForwardRoute.Pattern(), r.forwardRUM, shares))))
	internalRUMForwardRoute.HandleFunc(mux, usecases.NameCaller(background.TimeAuth(accesslog.HandlerFunc(internalRUMForwardRoute.Pattern(), r.forwardRUM, shares))))
	githubRESTPath.HandleFunc(mux, usecases.NameCaller(background.TimeAuth(accesslog.HandlerFunc(githubRESTPath.Pattern(), api.TagGitHubCalls(githubapi.GitHubProxyCaller, r.apiGithubRest), shares))))
	dashboardPath.HandleFunc(mux, r.staticHandler)
	if ctx.devSignInHost != "" {
		devSignInPath.HandleFunc(mux, accesslog.HandlerFunc(devSignInPath.Pattern(), r.authDevSignIn, shares))
	}
	return r, background
}

func (r *router) authStart(w http.ResponseWriter, req *http.Request) {
	if r.ctx.SignIn == nil {
		signInUnconfigured(w, req)
		return
	}
	state := auth.RandomToken("", 24)
	nonce := auth.RandomToken("", 24)
	authURL, err := r.ctx.SignIn.AuthURL(req.Context(), r.ctx.hosts.callbackURL(req), state, nonce)
	if err != nil {
		if !accesslog.ClosedByClient(w, err) {
			slog.Warn("dispatch: sign-in not started: the sign-in issuer is not discovered", apirefusal.LogFields(err)...)
		}
		identity.WriteError(w, req, apirefusal.V1, fmt.Errorf("%w: %w", identity.ErrSignInUnavailable, err))
		return
	}
	value, err := signOAuthState(r.ctx.SigningKey, oauthState{
		State: state,
		Nonce: nonce,
		Next:  signInNext(req.URL.Query().Get("next")),
		Exp:   time.Now().Add(oauthStateTTL).Unix(),
	})
	if err != nil {
		apirefusal.Write(w, req, apirefusal.V1, apicode.SigninStartFailed, "state")
		return
	}
	http.SetCookie(w, oauthStateCookieFor(value, oauthStateMaxAge, !r.ctx.InsecureCookie))
	http.Redirect(w, req, authURL, http.StatusFound)
}

func init() { apirefusal.Forwards(issuerRefusalFields) }

func issuerRefusalFields(code string, err error) []any {
	fields := append([]any{"code", code, "operation", "GET /auth/callback"}, apirefusal.LogFields(err)...)
	return append(fields, auth.IssuerRefusalFields(err)...)
}

func (r *router) authCallback(w http.ResponseWriter, req *http.Request) {
	if r.ctx.SignIn == nil {
		signInUnconfigured(w, req)
		return
	}
	code, state, err := auth.ParseCallback(req)
	if err != nil {
		var issuer *auth.CallbackError
		if errors.As(err, &issuer) {
			slog.Warn("dispatch: the sign-in issuer refused the sign-in", issuerRefusalFields(apicode.AuthParamsInvalid.ServerName(), err)...)
			apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, "sign-in callback was refused by the sign-in issuer")
			return
		}
		apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, err.Error())
		return
	}
	http.SetCookie(w, oauthStateCookieFor("", -1, !r.ctx.InsecureCookie))
	cookie, err := req.Cookie(oauthStateCookie)
	if err != nil {
		apirefusal.Write(w, req, apirefusal.V1, apicode.AuthStateInvalid, "invalid or expired state — start over at /auth/start")
		return
	}
	pending, ok := verifyOAuthState(r.ctx.SigningKey, cookie.Value, time.Now())
	if !ok || subtle.ConstantTimeCompare([]byte(state), []byte(pending.State)) != 1 {
		apirefusal.Write(w, req, apirefusal.V1, apicode.AuthStateInvalid, "invalid or expired state — start over at /auth/start")
		return
	}
	session, err := r.ctx.SignIn.Exchange(req.Context(), r.ctx.hosts.callbackURL(req), code, pending.Nonce)
	clientLeft := accesslog.ClosedByClient(w, err)
	if errors.Is(err, oidc.ErrIssuerUnavailable) {
		if !clientLeft {
			slog.Warn("dispatch: sign-in code exchange failed: the sign-in issuer is undiscovered, could not answer, or its key set could not be read", issuerRefusalFields(apicode.SigninUnavailable.V1Name(), err)...)
		}
		identity.WriteError(w, req, apirefusal.V1, fmt.Errorf("%w: %w", identity.ErrSignInUnavailable, err))
		return
	}
	if err != nil {
		if !clientLeft {
			slog.Warn("dispatch: sign-in code exchange failed", issuerRefusalFields(apicode.SigninFailed.ServerName(), err)...)
		}
		apirefusal.Write(w, req, apirefusal.V1, apicode.SigninFailed, "sign-in failed: the sign-in issuer's answer could not be used")
		return
	}
	admission, err := identity.Admit(req.Context(), r.ctx.SignInRule, r.ctx.People, session.Claims)
	email := admission.Email
	if err != nil && !identity.IsRefusal(err) {
		if !accesslog.ClosedByClient(w, err) {
			slog.Error("dispatch: read the invitations of a sign-in failed", append([]any{"email", email}, apirefusal.LogFields(err)...)...)
		}
		identity.WriteError(w, req, apirefusal.V1, err)
		return
	}
	if err != nil {
		r.refuseSignIn(w, req, session.Claims, email, pending.Next, err)
		return
	}
	subject := r.ctx.SignInRule.Subject(session.Claims)
	run, err := r.writeSignIn(req.Context(), admission, subject, session)
	r.ctx.apiDeps.IdentityCache.ForgetLogin(email)
	if err != nil && identity.IsRefusal(err) {
		r.refuseSignIn(w, req, session.Claims, email, pending.Next, err)
		return
	}
	if err != nil {
		if !accesslog.ClosedByClient(w, err) {
			slog.Error("dispatch: record sign-in failed", append([]any{"email", email}, apirefusal.LogFields(err)...)...)
		}
		apirefusal.Write(w, req, apirefusal.V1, apicode.SigninRecordFailed, "record sign-in")
		return
	}
	if !r.issueSession(w, req, email, subject, run) {
		return
	}
	accesslog.Note(req.Context(), accesslog.KindUser, email)
	http.Redirect(w, req, sanitizeNext(pending.Next), http.StatusFound)
}

// refuseSignIn writes the sign-in's refusal: its log line, with the rule's fields and the reason's
// word, and the 403 page.
func (r *router) refuseSignIn(w http.ResponseWriter, req *http.Request, claims oidc.Claims, email, next string, err error) {
	slog.Warn("dispatch: sign-in refused", append(r.ctx.SignInRule.RefusalLogFields(claims), "reason", identity.RefusalReason(err))...)
	writeSignInRefusedPage(w, req.Host, email, next, err)
}

// writeSignIn records the sign-in admission names: through the rule where the rule admitted it, or
// settled under the person's invitation where an invitation did (identity.WriteInvitedSignIn).
func (r *router) writeSignIn(ctx context.Context, admission identity.Admission, subject string, session oidc.Session) (string, error) {
	email := admission.Email
	principal, verified := identity.VerifiedPrincipal(session.Claims)
	if admission.Invited {
		var bound *auth.Principal
		if r.ctx.principals != nil && verified {
			bound = &principal
		}
		return identity.WriteInvitedSignIn(ctx, r.ctx.People, email, subject, session.RefreshToken, session.Claims.Name, bound)
	}
	if r.ctx.principals == nil || !verified {
		return "", r.ctx.SignInRule.WriteSignIn(ctx, r.ctx.People, email, subject, session.RefreshToken, session.Claims.Name)
	}
	return r.ctx.SignInRule.WriteVerifiedSignIn(ctx, r.ctx.principals, email, subject, session.RefreshToken, session.Claims.Name, principal)
}

func (r *router) issueSession(w http.ResponseWriter, req *http.Request, email, subject, run string) bool {
	generation := int64(0)
	if r.ctx.Sessions != nil {
		var err error
		generation, err = r.ctx.Sessions.EnsureSession(req.Context(), email)
		if err != nil {
			if !accesslog.ClosedByClient(w, err) {
				slog.Error("dispatch: ensure session generation failed", append([]any{"email", email}, apirefusal.LogFields(err)...)...)
			}
			apirefusal.Write(w, req, apirefusal.V1, apicode.SessionFailed, "session generation")
			return false
		}
	}
	if r.ctx.SignInRule != nil {
		if err := r.ctx.SignInRule.ConfirmCookie(req.Context(), r.ctx.People, email, subject); err != nil {
			if errors.Is(err, identity.ErrSignInSuperseded) {
				slog.Warn("dispatch: sign-in superseded: another Google account signed in to the address before its cookie", "email", email)
				apirefusal.Write(w, req, apirefusal.V1, apicode.SigninSuperseded, "another Google account signed in to this address meanwhile; start over at /auth/start")
				return false
			}
			if !accesslog.ClosedByClient(w, err) {
				slog.Error("dispatch: read the account the sign-in recorded failed", append([]any{"email", email}, apirefusal.LogFields(err)...)...)
			}
			apirefusal.Write(w, req, apirefusal.V1, apicode.SigninRecordFailed, "record sign-in")
			return false
		}
	}
	if run == "" {
		w.Header().Add("Set-Cookie", auth.IssueSessionCookie(email, generation, r.ctx.SigningKey, !r.ctx.InsecureCookie))
		return true
	}
	session, principal := auth.IssuePrincipalSession(email, generation, run, r.ctx.SigningKey, !r.ctx.InsecureCookie)
	w.Header().Add("Set-Cookie", session)
	w.Header().Add("Set-Cookie", principal)
	return true
}

func (r *router) authLogout(w http.ResponseWriter, req *http.Request) {
	email, ok := r.login(w, req)
	if !ok {
		return
	}
	if r.ctx.Sessions != nil {
		if err := r.ctx.Sessions.RevokeSessions(req.Context(), email); err != nil {
			r.ctx.apiDeps.IdentityCache.ForgetLogin(email)
			if !accesslog.ClosedByClient(w, err) {
				slog.Warn("dispatch: revoke sessions failed", append([]any{"email", email}, apirefusal.LogFields(err)...)...)
			}
			apirefusal.Write(w, req, apirefusal.V1, apicode.SessionFailed, "revoke session")
			return
		}
	}
	if err := r.ctx.People.End(req.Context(), email); err != nil && !accesslog.ClosedByClient(w, err) {
		slog.Warn("dispatch: forget the sign-in's refresh token failed", apirefusal.LogFields(err)...)
	}
	r.ctx.apiDeps.IdentityCache.ForgetLogin(email)
	w.Header().Add("Set-Cookie", auth.ClearSessionCookie(!r.ctx.InsecureCookie))
	w.Header().Add("Set-Cookie", auth.ClearPrincipalCookie(!r.ctx.InsecureCookie))
	core.WriteJSON(w, http.StatusOK, okAnswer{OK: true})
}

type okAnswer struct {
	OK bool `json:"ok"`
}

type whoamiAnswer struct {
	ConversationTreeOff bool     `json:"conversation_tree_off,omitempty"`
	EventHead           string   `json:"event_head"`
	Former              bool     `json:"former,omitempty"`
	Kind                string   `json:"kind"`
	Login               string   `json:"login"`
	Origins             []string `json:"origins,omitempty"`
	PrincipalKey        string   `json:"principal_key,omitempty"`
}

func (r *router) authWhoami(w http.ResponseWriter, req *http.Request) {
	former := r.ctx.hosts.atFormer(req)
	var formerHostOrigins []string
	if former {
		formerHostOrigins = r.ctx.hosts.origins[:1]
	}
	email, signIn, ok := r.pageLogin(w, req, formerHostOrigins)
	if !ok {
		return
	}
	answer := whoamiAnswer{ConversationTreeOff: r.ctx.conversationTreeOff, Former: former, Kind: "user", Login: email, Origins: r.ctx.hosts.origins}
	if signIn {
		principal, verified, err := r.principalOf(req, email)
		if err != nil {
			core.WriteSignInRefusal(w, req, routeRefusalForm(req), err)
			return
		}
		if verified {
			payload := strconv.Itoa(len(principal.Issuer)) + ":" + principal.Issuer + strconv.Itoa(len(principal.Subject)) + ":" + principal.Subject
			answer.PrincipalKey = r.ctx.SigningKey.SignFor("dispatch browser answer partition v1", payload)
		}
	}
	head, err := r.eventHead(req.Context())
	if err != nil {
		if !accesslog.ClosedByClient(w, err) {
			slog.Warn("dispatch: whoami could not read the event log's head", apirefusal.LogFields(err)...)
		}
		if errors.Is(err, access.ErrEventHeadUnproven) {
			apirefusal.Write(w, req, apirefusal.V1, apicode.EventHeadUnavailable, "no event id is proven final yet; ask again")
			return
		}
		apirefusal.Write(w, req, apirefusal.V1, apicode.EventHeadReadFailed, "the event log's head could not be read")
		return
	}
	answer.EventHead = strconv.FormatInt(head, 10)
	core.WriteJSON(w, http.StatusOK, answer)
}

func (r *router) apiGithubRest(w http.ResponseWriter, req *http.Request) {
	login, ok := r.login(w, req)
	if !ok {
		return
	}
	var caller githubapi.Reader
	if database := r.ctx.apiDeps.Store; database != nil {
		reader, err := api.ReadGitHubReader(req.Context(), database, login)
		if err != nil {
			if !accesslog.ClosedByClient(w, err) {
				slog.Error("dispatch: the GitHub proxy could not read what its caller sees", apirefusal.LogFields(err)...)
			}
			apirefusal.Write(w, req, routeRefusalForm(req), apicode.InternalError, "the GitHub proxy could not read what kind of member its caller is")
			return
		}
		if reader.Restricted() {
			apirefusal.Write(w, req, routeRefusalForm(req), apicode.RestrictedMember, "the GitHub proxy is served to no restricted member")
			return
		}
		if !reader.SeesEverything() {
			caller = reader
		}
	}
	githubapi.ProxyREST(w, req, r.ctx.apiDeps.GitHub, r.ctx.gitHubFacts, caller)
}

func (r *router) login(w http.ResponseWriter, req *http.Request) (string, bool) {
	login, err := access.TimeSignIn(r.ctx.Identity, req)
	if err != nil {
		core.ForgetEndedCaller(req.Context(), w.Header(), err)
		core.WriteSignInRefusal(w, req, routeRefusalForm(req), err)
		return "", false
	}
	accesslog.Note(req.Context(), accesslog.KindUser, login)
	core.HoldSignedInPerson(req.Context(), login)
	return login, true
}

func signInUnconfigured(w http.ResponseWriter, req *http.Request) {
	apirefusal.Write(w, req, apirefusal.V1, apicode.SigninUnconfigured, "Google sign-in is not configured on this server (DISPATCH_SIGNIN_ISSUER, DISPATCH_SIGNIN_CLIENT_ID, DISPATCH_SIGNIN_CLIENT_SECRET, one of DISPATCH_SIGNIN_GROUP or DISPATCH_SIGNIN_DOMAIN)")
}

var serverRoots = []string{"/api", "/v1", "/auth", "/ws", "/healthz"}

const unmatchedRoute = "unmatched"

var addressWords = sync.OnceValue(func() *logform.Words {
	patterns := text.PagePatterns()
	for _, route := range api.DeclaredRoutes() {
		patterns = append(patterns, route.Pattern)
	}
	return logform.WordsOf(patterns...)
})

var assetRoots = []string{"/assets"}

const retainedAssetRoute = "/assets/"

var sourceMapRoots = []string{"/source-maps"}

const (
	pageCacheControl  = "no-cache"
	assetCacheControl = "public, max-age=31536000, immutable"
)

func (r *router) staticHandler(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	requestedPath := req.URL.Path
	normalized := filepath.Clean("/" + requestedPath)
	if underAPIV1(req) || underAPI(req, problemRoots) || isReservedPath(normalized, serverRoots) {
		accesslog.Unserved(unmatchedRoute, addressWords(), r.writeNoRoute, r.ctx.apiDeps.Shares)(w, req)
		return
	}
	if platform.NamesSourceMap(req) {
		r.sourceMap(w, req)
		return
	}
	if isReservedPath(normalized, sourceMapRoots) ||
		(strings.EqualFold(filepath.Ext(normalized), ".map") && !isBrowserRoute(normalized)) {
		apirefusal.Write(w, req, apirefusal.V1, apicode.StaticNotFound, "not found")
		return
	}
	if r.ctx.WebDistDir == "" {
		apirefusal.Write(w, req, apirefusal.V1, apicode.DashboardNotBuilt, "dashboard build not found")
		return
	}
	setWorkerPolicy(w.Header(), req.Host, normalized)
	if normalized == "/" {
		normalized = "/index.html"
	}
	if normalized == "/favicon.ico" {
		faviconPath := filepath.Join(r.ctx.WebDistDir, "favicon.svg")
		if info, err := os.Stat(faviconPath); err == nil && !info.IsDir() {
			serveFile(w, req, faviconPath)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	candidate := filepath.Join(r.ctx.WebDistDir, normalized)
	info, err := os.Stat(candidate)
	if err == nil && !info.IsDir() {
		if normalized == "/index.html" {
			r.servePage(w, req, candidate, r.ctx.rumScript)
			return
		}
		if filepath.Ext(candidate) == ".html" {
			r.servePage(w, req, candidate, nil)
			return
		}
		if isReservedPath(normalized, assetRoots) {
			w.Header().Set("Cache-Control", assetCacheControl)
			serveAsset(w, req, candidate)
			return
		}
		serveFile(w, req, candidate)
		return
	}
	if err != nil && !isMissingFile(err) {
		apirefusal.Write(w, req, apirefusal.V1, apicode.StaticReadFailed, "stat failed")
		return
	}
	if isRetainedAssetPath(normalized) && r.ctx.AssetStore != nil && text.Storable(normalized) {
		accesslog.HandlerFunc(retainedAssetRoute, func(w http.ResponseWriter, req *http.Request) {
			r.serveRetainedAsset(w, req, strings.TrimPrefix(normalized, "/"))
		}, r.ctx.apiDeps.Shares)(w, req)
		return
	}
	if !isBrowserRoute(normalized) {
		apirefusal.Write(w, req, apirefusal.V1, apicode.StaticNotFound, "not found")
		return
	}
	r.servePage(w, req, filepath.Join(r.ctx.WebDistDir, "index.html"), r.ctx.rumScript)
}

func isMissingFile(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EINVAL) ||
		errors.Is(err, syscall.ENAMETOOLONG) || errors.Is(err, syscall.ENOTDIR)
}

func isRetainedAssetPath(normalized string) bool {
	return isReservedPath(normalized, assetRoots) && !slices.Contains(assetRoots, normalized)
}

func (r *router) serveRetainedAsset(w http.ResponseWriter, req *http.Request, key string) {
	keys := acceptedAssetKeys(key, req.Header.Get("Accept-Encoding"))
	list := strings.Join(keys, "\x00")
	if answered, asset, ok := r.assets.lookup(list, keys); ok {
		writeRetainedAsset(w, req, key, assetEncodingOf(key, answered), asset)
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), retainedAssetFetchTimeout)
	defer cancel()
	if err := r.retainedHeld.Acquire(ctx, MaxRetainedAssetSize); err != nil {
		refuseRetainedAssetAtCap(w, req, key, err)
		return
	}
	held := MaxRetainedAssetSize
	defer func() { r.retainedHeld.Release(held) }()

	answer, pending, err := r.readRetainedAsset(ctx, list, keys)
	if pending != nil {
		go func(held int64) {
			<-pending
			r.retainedHeld.Release(held)
		}(held)
		held = 0
	}
	if errors.Is(err, ErrAssetNotFound) {
		apirefusal.Write(w, req, apirefusal.V1, apicode.StaticNotFound, "not found")
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		refuseRetainedAssetAtCap(w, req, key, err)
		return
	}
	if err != nil {
		if pending == nil || !accesslog.ClosedByClient(w, err) {
			slog.Error("dispatch: retained asset store failed", append([]any{"key", key}, apirefusal.LogFields(err)...)...)
		}
		apirefusal.Write(w, req, apirefusal.V1, apicode.AssetStoreUnavailable, "retained asset store unavailable")
		return
	}
	r.retainedHeld.Release(held - int64(len(answer.asset)))
	held = int64(len(answer.asset))
	writeRetainedAsset(w, req, key, assetEncodingOf(key, answer.key), answer.asset)
}

type retainedAnswer struct {
	key   string
	asset []byte
}

func (r *router) readRetainedAsset(ctx context.Context, list string, keys []string) (retainedAnswer, <-chan singleflight.Result, error) {
	read := r.assets.reads.DoChan(list, func() (any, error) {
		if answered, asset, ok := r.assets.lookup(list, keys); ok {
			return retainedAnswer{key: answered, asset: asset}, nil
		}
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), retainedAssetFetchTimeout)
		defer cancel()
		answered, asset, err := r.ctx.AssetStore.GetAsset(readCtx, keys)
		if err != nil {
			return nil, err
		}
		r.assets.Put(assetCacheKey{keys: list, answered: answered}, asset)
		return retainedAnswer{key: answered, asset: asset}, nil
	})
	select {
	case result := <-read:
		if result.Err != nil {
			return retainedAnswer{}, nil, result.Err
		}
		return result.Val.(retainedAnswer), nil, nil
	case <-ctx.Done():
		return retainedAnswer{}, read, ctx.Err()
	}
}

func writeRetainedAsset(w http.ResponseWriter, req *http.Request, key, encoding string, asset []byte) {
	w.Header().Set("Cache-Control", assetCacheControl)
	w.Header().Set("Content-Type", contentType(key))
	varyOnAssetEncoding(w.Header(), key)
	if encoding != "" {
		w.Header().Set("Content-Encoding", encoding)
	}
	http.ServeContent(w, req, key, time.Time{}, bytes.NewReader(asset))
}

func refuseRetainedAssetAtCap(w http.ResponseWriter, req *http.Request, key string, err error) {
	if !accesslog.ClosedByClient(w, err) {
		slog.Warn("dispatch: retained asset refused at the memory cap", "key", key, "cap_bytes", maxRetainedBytesHeld)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", "1")
	apirefusal.Write(w, req, apirefusal.V1, apicode.AssetStoreBusy, "retained assets are at their memory cap; retry")
}

func isBrowserRoute(normalized string) bool {
	if isReservedPath(normalized, assetRoots) {
		return false
	}
	if normalized == "/issues" || strings.HasPrefix(normalized, "/issues/") {
		return true
	}
	if strings.HasPrefix(normalized, "/people/") {
		return true
	}
	return !strings.Contains(filepath.Base(normalized), ".")
}

func isReservedPath(normalized string, roots []string) bool {
	for _, root := range roots {
		if normalized == root || strings.HasPrefix(normalized, root+"/") {
			return true
		}
	}
	return false
}

func (r *router) servePage(w http.ResponseWriter, req *http.Request, path string, head []byte) {
	page, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		apirefusal.Write(w, req, apirefusal.V1, apicode.DashboardNotBuilt, "dashboard build not found")
		return
	}
	if err != nil {
		apirefusal.Write(w, req, apirefusal.V1, apicode.StaticReadFailed, "read failed")
		return
	}
	if len(head) != 0 {
		at := bytes.LastIndex(page, []byte("</head>"))
		if at < 0 {
			at = len(page)
		}
		page = slices.Insert(page, at, head...)
	}
	tag := pageTag(page)
	setPageHeaders(w.Header(), req.Host, r.pageScripts.sources(tag, page), pageFramePolicy(req.URL.EscapedPath(), r.ctx.conversationFrame))
	w.Header().Set("Content-Type", contentType(path))
	w.Header().Set("Cache-Control", pageCacheControl)
	w.Header().Set("ETag", `"`+tag+`"`)
	http.ServeContent(w, req, path, time.Time{}, bytes.NewReader(page))
}

func pageTag(page []byte) string {
	sum := sha256.Sum256(page)
	return hex.EncodeToString(sum[:16])
}

// DashboardBuild names the dashboard build (processes.Instance): the pageTag of the compiled
// index.html, independent of any runtime configuration. It is "" when there is no readable index.
func DashboardBuild(webDistDir string) string {
	if webDistDir == "" {
		return ""
	}
	page, err := os.ReadFile(filepath.Join(webDistDir, "index.html"))
	if err != nil {
		return ""
	}
	return pageTag(page)
}

var assetEncodings = []struct{ coding, suffix string }{{"br", ".br"}, {"gzip", ".gz"}}

func compressibleAsset(path string) bool {
	switch filepath.Ext(path) {
	case ".js", ".css", ".svg":
		return true
	}
	return false
}

// CompressedCopyOf reports whether key names a compressed copy the build writes beside an asset
// (assetEncodings), and returns the key of that asset. A copy is named for its asset, not for its
// own bytes, and two compressors write different bytes for one asset, so two builds that share an
// asset can hold different copies of it under one key (dashboard.Publish).
func CompressedCopyOf(key string) (asset string, ok bool) {
	for _, encoding := range assetEncodings {
		if asset, ok := strings.CutSuffix(key, encoding.suffix); ok && compressibleAsset(asset) {
			return asset, true
		}
	}
	return "", false
}

func serveAsset(w http.ResponseWriter, req *http.Request, path string) {
	varyOnAssetEncoding(w.Header(), path)
	keys := acceptedAssetKeys(path, req.Header.Get("Accept-Encoding"))
	for _, copied := range keys[:len(keys)-1] {
		file, err := os.Open(copied)
		if isMissingFile(err) {
			continue
		}
		var info fs.FileInfo
		if err == nil {
			defer file.Close()
			info, err = file.Stat()
		}
		if err != nil {
			w.Header().Del("Cache-Control")
			apirefusal.Write(w, req, apirefusal.V1, apicode.StaticReadFailed, "read failed")
			return
		}
		w.Header().Set("Content-Type", contentType(path))
		w.Header().Set("Content-Encoding", assetEncodingOf(path, copied))
		http.ServeContent(w, req, path, info.ModTime(), file)
		return
	}
	serveFile(w, req, path)
}

func varyOnAssetEncoding(header http.Header, asset string) {
	if compressibleAsset(asset) {
		header.Add("Vary", "Accept-Encoding")
	}
}

func acceptedAssetKeys(key, acceptEncoding string) []string {
	keys := make([]string, 0, len(assetEncodings)+1)
	if compressibleAsset(key) {
		for _, encoding := range assetEncodings {
			if core.AcceptsEncoding(acceptEncoding, encoding.coding) {
				keys = append(keys, key+encoding.suffix)
			}
		}
	}
	return append(keys, key)
}

func assetEncodingOf(key, answered string) string {
	suffix, _ := strings.CutPrefix(answered, key)
	for _, encoding := range assetEncodings {
		if suffix == encoding.suffix {
			return encoding.coding
		}
	}
	return ""
}

func serveFile(w http.ResponseWriter, req *http.Request, path string) {
	w.Header().Set("Content-Type", contentType(path))
	http.ServeFile(w, req, path)
}

func contentType(path string) string {
	switch filepath.Ext(path) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".txt":
		return "text/plain; charset=utf-8"
	case ".png":
		return "image/png"
	case ".json":
		return "application/json; charset=utf-8"
	case ".webmanifest":
		return "application/manifest+json"
	case ".woff2":
		return "font/woff2"
	default:
		return "application/octet-stream"
	}
}

func (r *router) writeNoRoute(w http.ResponseWriter, req *http.Request) {
	form := routeRefusalForm(req)
	call := req.Method + " " + req.URL.Path
	code, message, hint := apicode.NotFound, "no route for "+call, "GET /api/v2 lists every route"
	successor, endedV2 := r.ctx.endedV2.successorOf(req)
	endedV1 := underAPIV1(req) && !awaitsAPIV1Route(req)
	switch {
	case endedV2:
		code = apicode.APIRouteEnded
		message, hint = endedV2Refusal(call, successor)
	case underAPI(req, internalRoots):
		code, hint = apicode.NoRoute, "GET "+requestkit.OpenAPIInternalPath+" describes every call"
	case form.Names() == apirefusal.V2:
		code = apicode.NoRoute
	case endedV1:
		code, message, hint = apicode.APIV1Ended, fmt.Sprintf(apiV1EndedMessage, call), "GET /api/v2"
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

func (r *router) googleSignInHere(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if r.ctx.hosts.atFormer(req) {
			r.writeNoRoute(w, req)
			return
		}
		next(w, req)
	}
}

// personPosts are the posts that read only a person's sign-in, so a bearer token beside the cookie does
// not excuse them from the origin rule.
var personPosts = []string{rumForwardPath, api.RUMForward.Pattern, githubLinkStartPath, githubLinkCompletePath}

func (r *router) enforceCookieOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if isPasskeyCeremony(req) {
			next.ServeHTTP(w, req)
			return
		}
		docSocket := opensDocumentSocket(req)
		if docSocket && r.noRooms {
			next.ServeHTTP(w, req)
			return
		}
		personRoute := docSocket || (req.Method == http.MethodPost && slices.Contains(personPosts, req.URL.Path))
		if (!personRoute && (!unsafeMethod(req.Method) || strings.TrimSpace(req.Header.Get("Authorization")) != "" || takesCSPReport(req))) ||
			(!auth.HasSessionCookie(req) && !identity.HasIAPAssertion(req)) {
			next.ServeHTTP(w, req)
			return
		}
		if r.ctx.hosts.atFormer(req) {
			apirefusal.Write(w, req, routeRefusalForm(req), apicode.OriginRefused, "invalid request origin")
			return
		}
		if docSocket {
			next.ServeHTTP(w, req)
			return
		}
		if !r.sameBrowserOrigin(req) {
			apirefusal.Write(w, req, routeRefusalForm(req), apicode.OriginRefused, "invalid request origin")
			return
		}
		next.ServeHTTP(w, req)
	})
}

func (r *router) sameBrowserOrigin(req *http.Request) bool {
	if origin := req.Header.Get("Origin"); origin != "" {
		return origin == r.ctx.hosts.publicOrigin(req)
	}
	return req.Header.Get("Sec-Fetch-Site") == "same-origin"
}

func takesCSPReport(req *http.Request) bool {
	return req.Method == http.MethodPost && req.URL.Path == cspReportsRoute
}

func unsafeMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func opensDocumentSocket(req *http.Request) bool {
	return req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/ws/doc/")
}

func sanitizeNext(raw string) string {
	if raw == "" || strings.Contains(raw, "\\") || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return "/"
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || !strings.HasPrefix(parsed.Path, "/") || strings.HasPrefix(parsed.Path, "//") {
		return "/"
	}
	path, err := url.PathUnescape(parsed.EscapedPath())
	if err != nil || strings.Contains(path, "\\") || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return "/"
	}
	return raw
}

func oauthStateCookieFor(value string, maxAge int, secure bool) *http.Cookie {
	return &http.Cookie{
		Name:     oauthStateCookie,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	}
}

var (
	problemRoots  = []string{"/api/v2", core.InternalPrefix}
	internalRoots = []string{core.InternalPrefix}
)

func routeRefusalForm(req *http.Request) apirefusal.Form {
	if underAPI(req, problemRoots) {
		return apirefusal.V2Problem
	}
	return apirefusal.V1
}

func underAPI(req *http.Request, roots []string) bool {
	return namesRoot(filepath.Clean("/"+req.URL.EscapedPath()), roots)
}

func namesRoot(escapedPath string, roots []string) bool {
	segments := strings.SplitN(escapedPath, "/", 4)
	if len(segments) < 3 {
		return false
	}
	first, firstErr := url.PathUnescape(segments[1])
	second, secondErr := url.PathUnescape(segments[2])
	return firstErr == nil && secondErr == nil && slices.Contains(roots, "/"+first+"/"+second)
}

// RefuseWhileStarting answers an application request before the server opens its routes, and after
// a stop has closed them.
func RefuseWhileStarting(w http.ResponseWriter, req *http.Request) {
	apirefusal.Write(w, req, routeRefusalForm(req), apicode.NotReady, "Dispatch is not ready to serve requests")
}

var apiV1DeprecatedAt = time.Date(2026, time.November, 28, 0, 0, 0, 0, time.UTC)

var apiV1Deprecation = "@" + strconv.FormatInt(apiV1DeprecatedAt.Unix(), 10)

var apiV1Roots = []string{"/api/v1"}

const apiV1Index = `</api/v2>; rel="successor-version"`

const apiV1EndedMessage = "Dispatch does not serve %s. " +
	"If you typed this path or a script holds it, use its /api/v2 route: GET /api/v2 lists every route. " +
	"If a dispatch command chose it, or if dispatch api refuses /api/v2, your dispatch command is old. " +
	storedNothing + " " + getTheNewestCommand

const storedNothing = "This request stored nothing."

const getTheNewestCommand = "To get the newest command, in a Legion pod too, leave the installed plugin as it is and run: `d=$(mktemp -d /tmp/dispatch.XXXXXX); echo {} | tee $d/package.json; bun add --cwd $d --ignore-scripts @sjawhar/pi-dispatch@latest; find $d/node_modules/@sjawhar/pi-dispatch/bin/dispatch`. " +
	"If the last line is a path, call that path in place of dispatch from now on, and send this request again with it (a path that you typed: at its new route). " +
	"Never update a plugin that comes with an image or a dotfiles checkout (~/.omp/plugins is then a link), as in a Legion pod. " +
	"Only if a person installed it by hand, update it too; new sessions use it. " +
	"In Oh My Pi: omp plugin install @sjawhar/pi-envoy @sjawhar/pi-dispatch. " +
	"In Claude Code: claude plugin marketplace update legion-plugins, then npm_config_allow_remote=all claude plugin update claude-envoy@legion-plugins."

const endedPageMessage = "Dispatch was updated and no longer takes this request, so Retry will not help. " +
	"Copy any text you typed, then reload the page (in the Dispatch app: close it and open it again). " +
	"If your change is not there, make it again. If this message is still there, discard it."

func deprecateAPIV1(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if underAPIV1(req) {
			w.Header().Set("Deprecation", apiV1Deprecation)
			w.Header().Set("Link", apiV1Index)
		}
		next.ServeHTTP(w, req)
	})
}

// AwaitedAPIV1Routes are the /api/v1 routes that clients call before any build serves them. Until one
// does, their addresses answer 404 "no route for", which those clients send again; a 410 ends the call.
var AwaitedAPIV1Routes = []string{
	"GET /api/v1/agents/{session_id}/comments",
	"POST /api/v1/agents/{session_id}/comments",
	"PUT /api/v1/comments/{id}/deliveries/{attempt}/state",
	"POST /api/v1/comments/{id}/direct-replies",
}

var awaitedAPIV1 = func() *http.ServeMux {
	mux := http.NewServeMux()
	for _, route := range AwaitedAPIV1Routes {
		mux.Handle(route, http.NotFoundHandler())
	}
	return mux
}()

func awaitsAPIV1Route(req *http.Request) bool {
	_, pattern := awaitedAPIV1.Handler(req)
	return pattern != ""
}

func underAPIV1(req *http.Request) bool {
	return strings.HasPrefix(req.URL.Path, "/api/v1") && underAPI(req, apiV1Roots)
}

func writeSignInRefusedPage(w http.ResponseWriter, host, email, next string, reason error) {
	message := "This sign-in does not name a person by email. Sign in again, or with a different account."
	switch {
	case errors.Is(reason, identity.ErrNotMember):
		message = html.EscapeString(email) + " is not in the group that may use Dispatch. Ask an administrator to add you, then sign in again."
	case errors.Is(reason, identity.ErrNotInDomain):
		message = html.EscapeString(email) + " is not in the domain that may use Dispatch. Sign in with your Google Workspace account."
	case errors.Is(reason, identity.ErrEmailNotVerified):
		message = html.EscapeString(email) + ": email not verified. Google has not verified this account's email address, so Dispatch cannot name you by it."
	case errors.Is(reason, identity.ErrNoEmail):
		message = "No email: this sign-in carries no email address Dispatch can name you by. Sign in with your Google Workspace account."
	case errors.Is(reason, identity.ErrNotInvited):
		message = html.EscapeString(email) + " is not invited to Dispatch. Ask a project's owner to add this email to the project's access list, or sign in with a different account."
	case errors.Is(reason, identity.ErrInvitedFullMember):
		message = html.EscapeString(email) + " is a full member of Dispatch, and a sign-in by invitation makes no full member a limited one. Ask an administrator to register this email as a full member."
	}
	setPageHeaders(w.Header(), host, "", framedByNone)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprintf(w, `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Dispatch: sign-in refused</title></head>
<body style="font-family:system-ui,sans-serif;max-width:40rem;margin:4rem auto;padding:0 1rem">
<h1>Sign-in refused</h1>
<p>%s</p>
<p><a href="%s">Sign in with a different account</a></p>
</body></html>
`, message, html.EscapeString("/auth/start?next="+url.QueryEscape(next)))
}
