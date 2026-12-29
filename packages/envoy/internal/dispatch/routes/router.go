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
	"syscall"
	"time"
	"unicode"

	"golang.org/x/sync/semaphore"
	"golang.org/x/sync/singleflight"
	"golang.org/x/time/rate"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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
	GitHubLink                     GitHubLink
	gitHubFacts                    githubapi.Facts
	principals                     auth.PrincipalStore
	InsecureCookie                 bool
	apiDeps                        api.Deps
	outliving                      auth.OutlivingAsk
	signInOutliving                auth.SignInOutlivingAsk
	lifetime                       context.Context
	devSignInHost, devSignInOrigin string
	hosts                          hostOrigins
	trustedProxies                 []netip.Prefix
	eventHead                      func(context.Context) (int64, error)
	apiV1End                       time.Time
	now                            func() time.Time
	cspReports, cspReportsRefused  *metrics.Counter
	conversationFrame              string
	rumScript                      []byte
	rumIntakeURL                   url.URL
}

// AppContextOptions is the explicit-injection bundle startup_services.go assembles
// after deciding which storage / config sources to use. The router takes
// what it's given; selection logic stays in cmd/dispatch/startup_services.go.
type AppContextOptions struct {
	SigningKey                   auth.SigningKeys
	WebDistDir                   string
	AssetStore                   AssetStore
	RUM                          *RUMConfig
	DashboardEntry               string
	BuildCommit                  string
	Sessions                     auth.SessionStore
	People                       auth.PeopleStore
	Identity                     identity.Identity
	IdentityCache                *identity.Cache
	SignIn                       *oidc.CodeFlow
	SignInRule                   identity.SignInRule
	GitHubLink                   GitHubLink
	Store                        *store.Store
	AgentTokens                  *auth.SharedAgentTokens
	Standing                     identity.StandingReader
	CIStamps                     api.CIStamps
	Admins                       []string
	AccessAccounts               []api.ServiceSubject
	PrivacyStores                api.PrivacyStores
	NewIssueLabel                string
	NewIssueSession              string
	SpecForm                     *api.SpecForm
	ServerURL                    string
	ServedOrigins                []string
	FormerOrigins                []string
	PushPublicKey                string
	PushEndpointOrigins          []string
	InsecureCookie               bool
	EnvoyURL                     string
	EnvoyToken                   string
	EnvoyAccountTokenFile        string
	EnvoyGoogleAudience          string
	EnvoyCallDeadline            clock.Deadline
	Docs                         docs.API
	Embedder                     embed.Embedder
	Answerer                     api.Answerer
	AnswerModel                  string
	RewriteDefine                *api.RewriteDefine
	TestModels                   map[string]reviewer.Model
	Events                       *events.Broker
	Notices                      *pglisten.Hub
	ResolveWriteDestinations     api.WriteDestinationResolver
	App                          *auth.AppConfig
	GitHubAPIBase                string
	ResultsGitHubTokenSource     githubapp.RepositoryTokenSource
	OIDC                         api.ServiceTokenVerifier
	GitHubRate                   *githubrate.Counter
	GitHubConditional            *githubapp.ConditionalReads
	BrokerTokens                 *ciphertoken.Verifier
	AgentStream                  agentstream.Source
	AgentPublisher               api.AgentPublisher
	Lifetime                     context.Context
	MergeWindowRepos             []string
	MergeWindowQueueCaps         mergewindow.QueueCaps
	ConflictWorker               *api.ForwardMergeWorker
	AgentSecretsURL              string
	AgentSecretsTokenFile        string
	IssueCreateScope             bool
	OutageIssueProjects          []string
	DeployRecorderRows           api.DeployRecorderRows
	ProjectRepositoryReaders     []api.ServiceSubject
	SessionMoveConsumers         []api.ServiceSubject
	ExclusionRosterReaders       map[string]string
	SearchHedgeAfter             time.Duration
	IssueStreamBound             time.Duration
	SearchAddedIssues            bool
	SearchItemsWorkerRuns        bool
	Files                        files.Store
	PodView                      api.PodReader
	LargeFileStorage             string
	TestHooksEnabled             bool
	BeforeDeliveryCommit         func(ctx context.Context, postKind, postID string) error
	BrokerTokenAdmitted          func(ctx context.Context)
	RouteRosterTTL               time.Duration
	CredentialCheck              time.Duration
	ListenerTakeoverWindow       time.Duration
	DefineBound                  time.Duration
	GoingFrozenSearch            *api.GoingFrozenSearch
	GoingRunEvents               *api.GoingRunEventSignal
	Decider                      *api.Decider
	HorizonStallAfter            time.Duration
	HorizonWarnEvery             time.Duration
	ListenerRosterUncached       bool
	StagedCI                     bool
	CIRecords                    api.CIRecords
	SafeDeleteHooks              *safedeletehooks.Switches
	CheckStatesCurrentHeadExpiry bool
	DispatchChecks               cievents.DispatchChecks
	Metrics                      *metrics.Registry
	Shares                       *accesslog.Shares
	AnswersLatency               *sessionanswers.Latency
	DevSignIn                    bool
	APIV1End                     time.Time
	ParentStatusRule             api.ParentStatusRule
	Telemetry                    *telemetry.Reader
	TrustedProxyRanges           []netip.Prefix
	ConversationFrameOrigins     []string
	// GitHubFacts is what the GitHub proxy answers from instead of GitHub: the pull requests and
	// CI that Dispatch stores from GitHub's events (githubfacts.Store). Nil reads GitHub for every
	// answer.
	GitHubFacts githubapi.Facts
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
	var dashboardAssets api.DashboardAssets
	if opts.AssetStore != nil {
		dashboardAssets = apiAssets{store: opts.AssetStore}
	}
	var githubOAuth *githuboauth.Client
	if link := opts.GitHubLink; link.ClientID != "" && link.ClientSecret != "" && link.WebOrigin != "" {
		githubOAuth = githuboauth.New(link.ClientID, link.ClientSecret, link.WebOrigin, opts.GitHubAPIBase)
	}
	peopleLocks, _ := opts.People.(api.PeopleLocks)
	apiDeps, err := api.NewDeps(api.DepsInput{
		Store:                        opts.Store,
		Identity:                     opts.Identity,
		IdentityCache:                opts.IdentityCache,
		AgentTokens:                  opts.AgentTokens,
		Standing:                     opts.Standing,
		People:                       peopleLocks,
		CIStamps:                     opts.CIStamps,
		Admins:                       opts.Admins,
		AccessAccounts:               opts.AccessAccounts,
		PrivacyStores:                opts.PrivacyStores,
		NewIssueLabel:                opts.NewIssueLabel,
		NewIssueSession:              opts.NewIssueSession,
		SpecForm:                     opts.SpecForm,
		ServerURL:                    opts.ServerURL,
		ServedOrigins:                opts.ServedOrigins,
		FormerOrigins:                opts.FormerOrigins,
		WhoamiOrigins:                hosts.origins,
		PushPublicKey:                opts.PushPublicKey,
		PushEndpointOrigins:          opts.PushEndpointOrigins,
		EnvoyURL:                     opts.EnvoyURL,
		EnvoyToken:                   opts.EnvoyToken,
		EnvoyAccountTokenFile:        opts.EnvoyAccountTokenFile,
		EnvoyGoogleAudience:          opts.EnvoyGoogleAudience,
		EnvoyCallDeadline:            opts.EnvoyCallDeadline,
		Docs:                         opts.Docs,
		Embedder:                     opts.Embedder,
		Answerer:                     opts.Answerer,
		AnswerModel:                  opts.AnswerModel,
		Decider:                      opts.Decider,
		RewriteDefine:                opts.RewriteDefine,
		TestModels:                   opts.TestModels,
		Events:                       opts.Events,
		Notices:                      opts.Notices,
		ResolveWriteDestinations:     opts.ResolveWriteDestinations,
		MergeWindowRepos:             opts.MergeWindowRepos,
		MergeWindowQueueCaps:         opts.MergeWindowQueueCaps,
		ConflictWorker:               opts.ConflictWorker,
		App:                          opts.App,
		GitHubAPIBase:                opts.GitHubAPIBase,
		ResultsGitHubTokenSource:     opts.ResultsGitHubTokenSource,
		GitHubTokenKeys:              opts.SigningKey,
		GitHubOAuth:                  githubOAuth,
		GitHubRate:                   opts.GitHubRate,
		GitHubConditional:            opts.GitHubConditional,
		OIDC:                         opts.OIDC,
		BrokerTokens:                 opts.BrokerTokens,
		AgentStream:                  opts.AgentStream,
		AgentPublisher:               opts.AgentPublisher,
		AgentSecretsURL:              opts.AgentSecretsURL,
		AgentSecretsTokenFile:        opts.AgentSecretsTokenFile,
		IssueCreateScope:             opts.IssueCreateScope,
		OutageIssueProjects:          opts.OutageIssueProjects,
		DeployRecorderRows:           opts.DeployRecorderRows,
		ProjectRepositoryReaders:     opts.ProjectRepositoryReaders,
		SessionMoveConsumers:         opts.SessionMoveConsumers,
		ExclusionRosterReaders:       opts.ExclusionRosterReaders,
		SearchHedgeAfter:             opts.SearchHedgeAfter,
		IssueStreamBound:             opts.IssueStreamBound,
		SearchAddedIssues:            opts.SearchAddedIssues,
		SearchItemsWorkerRuns:        opts.SearchItemsWorkerRuns,
		Files:                        opts.Files,
		PodView:                      opts.PodView,
		LargeFileStorage:             opts.LargeFileStorage,
		TestHooksEnabled:             opts.TestHooksEnabled,
		BeforeDeliveryCommit:         opts.BeforeDeliveryCommit,
		BrokerTokenAdmitted:          opts.BrokerTokenAdmitted,
		RouteRosterTTL:               opts.RouteRosterTTL,
		CredentialCheck:              opts.CredentialCheck,
		ListenerTakeoverWindow:       opts.ListenerTakeoverWindow,
		DefineBound:                  opts.DefineBound,
		GoingFrozenSearch:            opts.GoingFrozenSearch,
		GoingRunEvents:               opts.GoingRunEvents,
		HorizonStallAfter:            opts.HorizonStallAfter,
		HorizonWarnEvery:             opts.HorizonWarnEvery,
		ListenerRosterUncached:       opts.ListenerRosterUncached,
		StagedCI:                     opts.StagedCI,
		CIRecords:                    opts.CIRecords,
		SafeDeleteHooks:              opts.SafeDeleteHooks,
		CheckStatesCurrentHeadExpiry: opts.CheckStatesCurrentHeadExpiry,
		DispatchChecks:               opts.DispatchChecks,
		Metrics:                      opts.Metrics,
		Shares:                       opts.Shares,
		AnswersLatency:               opts.AnswersLatency,
		DashboardEntry:               opts.DashboardEntry,
		BuildCommit:                  opts.BuildCommit,
		QuestionMapETagKeys:          opts.SigningKey.Derive(api.QuestionMapETagKeyInfo),
		DashboardAssets:              dashboardAssets,
		ParentStatusRule:             opts.ParentStatusRule,
		Telemetry:                    opts.Telemetry,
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
		SigningKey:        opts.SigningKey,
		WebDistDir:        opts.WebDistDir,
		AssetStore:        opts.AssetStore,
		Sessions:          opts.Sessions,
		People:            opts.People,
		Identity:          opts.Identity,
		Store:             opts.Store,
		SignIn:            opts.SignIn,
		SignInRule:        opts.SignInRule,
		GitHubLink:        opts.GitHubLink,
		gitHubFacts:       opts.GitHubFacts,
		principals:        principals,
		InsecureCookie:    opts.InsecureCookie,
		devSignInHost:     devSignInHost,
		devSignInOrigin:   devSignInOrigin,
		hosts:             hosts,
		trustedProxies:    opts.TrustedProxyRanges,
		apiDeps:           apiDeps,
		outliving:         api.OutlivingAsk(&apiDeps),
		signInOutliving:   api.SignInOutlivingAsk(&apiDeps),
		eventHead:         eventHead,
		lifetime:          opts.Lifetime,
		apiV1End:          opts.APIV1End,
		cspReports:        cspReports,
		cspReportsRefused: cspReportsRefused,
		conversationFrame: conversationFrame,
		rumScript:         rumScript,
		rumIntakeURL:      rumIntakeURL,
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
		return nil, api.ErrDashboardAssetNotFound
	}
	return content, err
}

// APIDeps is the API's dependencies that BuildAppContext parsed and New registers the routes
// with. A pass that does what a route does outside a request (api.RunIssueAskRepair, which
// restores the approval requests a reopen restores) runs on these, so it holds every field the
// routes hold, the roots of The Spec among them.
func (ctx *AppContext) APIDeps() api.Deps {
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
func (ctx *AppContext) ConflictWorker() *api.ForwardMergeWorker {
	return ctx.apiDeps.ConflictWorker
}

const oauthStateTTL = oauthStateMaxAge * time.Second

type router struct {
	ctx           *AppContext
	noRooms       bool
	retainedHeld  *semaphore.Weighted
	assets        *assetCache
	eventHead     func(context.Context) (int64, error)
	pagePolicies  pagePolicies
	pageLogin     func(http.ResponseWriter, *http.Request, []string) (login string, signIn, ok bool)
	cspReportRate *rate.Limiter
	apiV1Ending   apiV1Ending
}

func newRouter(ctx *AppContext) *router {
	return &router{
		ctx:           ctx,
		retainedHeld:  semaphore.NewWeighted(maxRetainedBytesHeld),
		assets:        newAssetCache(maxCachedAssetBytes),
		pagePolicies:  pagePolicies{byTag: make(map[string]string)},
		cspReportRate: rate.NewLimiter(cspReportsPerSecond, cspReportBurst),
		apiV1Ending:   newAPIV1Ending(ctx.apiV1End),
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
// since no package below app imports app, or api.Register in a test of routes' own.
type APIMount func(api.RouteMux, context.Context, api.Deps) api.Background

// New returns an http.Handler for the process's roles, and the API server's background
// work (api.Background): its Wait returns once every keyed write's handler and every delivery a
// request left running past its answer has settled, and the delivery hub, every live socket and
// their subscriptions, and the event stream relay have ended after the process lifetime is
// cancelled. ArmExit sets the deadline for agent-stream subscription joins and queued-message
// publishes before draining HTTP. SettleDeliveries is the pass the worker runs under its
// delivery-resume lease (api.RunDeliveryResume). The caller's address is resolved outside
// everything else (resolveClientAddress), so no check reads a request before it. The API's routes
// are the ones mount mounts (APIMount).
func New(ctx *AppContext, mount APIMount, set roles.Set) (http.Handler, api.Background) {
	mux := http.NewServeMux()
	r, background := mountOn(ctx, mux, mount, set)
	var handler http.Handler = mux
	switch {
	case set.Has(roles.API):
		handler = r.endAPIV1(mux, r.enforceCookieOrigin(mux))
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

// MountOn mounts every route New's router serves for the roles of set on mux, the API's by mount,
// and answers the API server's background work, so a mux that keeps what is mounted on it reads
// the server's routes from the mounting itself.
func MountOn(ctx *AppContext, mux api.RouteMux, mount APIMount, set roles.Set) api.Background {
	_, background := mountOn(ctx, mux, mount, set)
	return background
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
	deps.ReferenceReadGate = r.gateAPIV1Member
	background := mount(mux, ctx.lifetime, deps)
	r.eventHead = ctx.eventHead
	if r.eventHead == nil {
		r.eventHead = background.EventHead
	}
	r.pageLogin = background.PageLogin
	authStartPath.HandleFunc(mux, accesslog.HandlerFunc(authStartPath.Pattern(), r.googleSignInHere(r.authStart), shares))
	authCallbackPath.HandleFunc(mux, accesslog.HandlerFunc(authCallbackPath.Pattern(), r.googleSignInHere(r.authCallback), shares))
	authLogoutPath.HandleFunc(mux, background.TimeAuth(accesslog.HandlerFunc(authLogoutPath.Pattern(), r.authLogout, shares)))
	githubLinkStartRoute.HandleFunc(mux, background.TimeAuth(accesslog.HandlerFunc(githubLinkStartRoute.Pattern(), r.authGitHubStart, shares)))
	githubLinkCallbackRoute.HandleFunc(mux, accesslog.HandlerFunc(githubLinkCallbackRoute.Pattern(), r.authGitHubCallback, shares))
	githubLinkRelayRoute.HandleFunc(mux, accesslog.HandlerFunc(githubLinkRelayRoute.Pattern(), r.authGitHubRelay, shares))
	githubLinkCompleteRoute.HandleFunc(mux, background.TimeAuth(accesslog.HandlerFunc(githubLinkCompleteRoute.Pattern(), r.authGitHubComplete, shares)))
	authWhoamiPath.HandleFunc(mux, background.TimeAuth(accesslog.HandlerFunc(authWhoamiPath.Pattern(), r.authWhoami, shares)))
	cspReportsPath.HandleFunc(mux, accesslog.HandlerFunc(cspReportsPath.Pattern(), r.takeCSPReports, shares))
	rumForwardRoute.HandleFunc(mux, background.TimeAuth(accesslog.HandlerFunc(rumForwardRoute.Pattern(), background.DecideServiceToken(r.forwardRUM), shares)))
	githubRESTPath.HandleFunc(mux, background.TimeAuth(accesslog.HandlerFunc(githubRESTPath.Pattern(), api.TagGitHubCalls(api.GitHubProxyCaller, r.apiGithubRest), shares)))
	dashboardPath.HandleFunc(mux, r.staticHandler)
	if ctx.devSignInHost != "" {
		devSignInPath.HandleFunc(mux, accesslog.HandlerFunc(devSignInPath.Pattern(), r.authDevSignIn, shares))
	}
	return r, background
}

func (r *router) authStart(w http.ResponseWriter, req *http.Request) {
	if r.ctx.SignIn == nil {
		signInUnconfigured(w)
		return
	}
	state := auth.RandomToken("", 24)
	nonce := auth.RandomToken("", 24)
	authURL, err := r.ctx.SignIn.AuthURL(req.Context(), r.ctx.hosts.callbackURL(req), state, nonce)
	if err != nil {
		slog.Warn("dispatch: sign-in not started: the sign-in issuer is not discovered", "error", err)
		identity.WriteError(w, fmt.Errorf("%w: %w", identity.ErrSignInUnavailable, err))
		return
	}
	value, err := signOAuthState(r.ctx.SigningKey, oauthState{
		State: state,
		Nonce: nonce,
		Next:  signInNext(req.URL.Query().Get("next")),
		Exp:   time.Now().Add(oauthStateTTL).Unix(),
	})
	if err != nil {
		writeCodeError(w, http.StatusInternalServerError, "state", codeSigninStartFailed)
		return
	}
	http.SetCookie(w, oauthStateCookieFor(value, oauthStateMaxAge, !r.ctx.InsecureCookie))
	http.Redirect(w, req, authURL, http.StatusFound)
}

func (r *router) authCallback(w http.ResponseWriter, req *http.Request) {
	if r.ctx.SignIn == nil {
		signInUnconfigured(w)
		return
	}
	code, state, err := auth.ParseCallback(req)
	if err != nil {
		writeCodeError(w, http.StatusBadRequest, err.Error(), codeAuthParamsInvalid)
		return
	}
	http.SetCookie(w, oauthStateCookieFor("", -1, !r.ctx.InsecureCookie))
	cookie, err := req.Cookie(oauthStateCookie)
	if err != nil {
		writeCodeError(w, http.StatusBadRequest, "invalid or expired state — start over at /auth/start", codeAuthStateInvalid)
		return
	}
	pending, ok := verifyOAuthState(r.ctx.SigningKey, cookie.Value, time.Now())
	if !ok || subtle.ConstantTimeCompare([]byte(state), []byte(pending.State)) != 1 {
		writeCodeError(w, http.StatusBadRequest, "invalid or expired state — start over at /auth/start", codeAuthStateInvalid)
		return
	}
	session, err := r.ctx.SignIn.Exchange(req.Context(), r.ctx.hosts.callbackURL(req), code, pending.Nonce)
	if errors.Is(err, oidc.ErrIssuerUnavailable) {
		slog.Warn("dispatch: sign-in code exchange failed: the sign-in issuer is undiscovered, could not answer, or its key set could not be read", "error", err)
		identity.WriteError(w, fmt.Errorf("%w: %w", identity.ErrSignInUnavailable, err))
		return
	}
	if err != nil {
		slog.Warn("dispatch: sign-in code exchange failed", "error", err)
		writeCodeError(w, http.StatusBadGateway, "sign-in failed: "+err.Error(), codeSigninFailed)
		return
	}
	email, err := r.ctx.SignInRule.Person(session.Claims)
	if err != nil {
		slog.Warn("dispatch: sign-in refused", append(r.ctx.SignInRule.RefusalLogFields(session.Claims), "reason", err)...)
		writeSignInRefusedPage(w, email, pending.Next, err)
		return
	}
	subject := r.ctx.SignInRule.Subject(session.Claims)
	run, err := r.writeSignIn(req.Context(), email, subject, session)
	r.ctx.apiDeps.IdentityCache.ForgetLogin(email)
	if err != nil {
		slog.Error("dispatch: record sign-in failed", "email", email, "error", err)
		writeCodeError(w, http.StatusInternalServerError, "record sign-in", codeSigninRecordFailed)
		return
	}
	if !r.issueSession(w, req, email, subject, run) {
		return
	}
	accesslog.Note(req.Context(), accesslog.KindUser, email)
	http.Redirect(w, req, sanitizeNext(pending.Next), http.StatusFound)
}

func (r *router) writeSignIn(ctx context.Context, email, subject string, session oidc.Session) (string, error) {
	principal, verified := identity.VerifiedPrincipal(session.Claims)
	if r.ctx.principals == nil || !verified {
		return "", r.ctx.SignInRule.WriteSignIn(ctx, r.ctx.People, email, subject, session.RefreshToken, session.Claims.Name, session.Claims.HostedDomain, r.ctx.signInOutliving)
	}
	return r.ctx.SignInRule.WriteVerifiedSignIn(ctx, r.ctx.principals, email, subject, session.RefreshToken, session.Claims.Name, session.Claims.HostedDomain, r.ctx.signInOutliving, principal)
}

func (r *router) issueSession(w http.ResponseWriter, req *http.Request, email, subject, run string) bool {
	generation := int64(0)
	if r.ctx.Sessions != nil {
		var err error
		generation, err = r.ctx.Sessions.EnsureSession(req.Context(), email)
		if err != nil {
			slog.Error("dispatch: ensure session generation failed", "email", email, "error", err)
			writeCodeError(w, http.StatusInternalServerError, "session generation", codeSessionFailed)
			return false
		}
	}
	if r.ctx.SignInRule != nil {
		if err := r.ctx.SignInRule.ConfirmCookie(req.Context(), r.ctx.People, email, subject); err != nil {
			if errors.Is(err, identity.ErrSignInSuperseded) {
				slog.Warn("dispatch: sign-in superseded: another Google account signed in to the address before its cookie", "email", email)
				writeCodeError(w, http.StatusConflict, "another Google account signed in to this address meanwhile; start over at /auth/start", "SIGNIN_SUPERSEDED")
				return false
			}
			slog.Error("dispatch: read the account the sign-in recorded failed", "email", email, "error", err)
			writeCodeError(w, http.StatusInternalServerError, "record sign-in", codeSigninRecordFailed)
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
	holds := r.ctx.SignInRule != nil && r.ctx.SignInRule.Holds()
	var signedIn auth.PersonMembership
	var readErr error
	if holds {
		signedIn, _, readErr = r.ctx.People.Membership(req.Context(), email)
	}
	if r.ctx.Sessions != nil {
		if err := r.ctx.Sessions.RevokeSessions(req.Context(), email); err != nil {
			r.ctx.apiDeps.IdentityCache.ForgetLogin(email)
			slog.Warn("dispatch: revoke sessions failed", "email", email, "error", err)
			writeCodeError(w, http.StatusInternalServerError, "revoke session", codeSessionFailed)
			return
		}
	}
	switch {
	case !holds:
		if err := r.ctx.People.End(req.Context(), email); err != nil {
			slog.Warn("dispatch: forget the sign-in's refresh token failed", "email", email, "error", err)
		}
	case readErr != nil:
		slog.Warn("dispatch: a sign-out could not read the person's sign-in, so their refresh token is kept as it was", "email", email, "error", readErr)
	default:
		r.keepOrForgetAfterSignOut(context.WithoutCancel(req.Context()), email, signedIn.SignedInAt)
	}
	r.ctx.apiDeps.IdentityCache.ForgetLogin(email)
	w.Header().Add("Set-Cookie", auth.ClearSessionCookie(!r.ctx.InsecureCookie))
	w.Header().Add("Set-Cookie", auth.ClearPrincipalCookie(!r.ctx.InsecureCookie))
	api.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (r *router) keepOrForgetAfterSignOut(ctx context.Context, email string, signedInAt time.Time) {
	outlives := false
	if r.ctx.outliving != nil {
		var err error
		if outlives, err = r.ctx.outliving(ctx, email); err != nil {
			slog.Warn("dispatch: a sign-out could not ask whether the person has access that outlives the browser, so their refresh token is kept", "email", email, "error", err)
			outlives = true
		}
	}
	if outlives {
		if _, err := r.ctx.People.KeepAfterSignOut(ctx, email, signedInAt); err != nil {
			slog.Warn("dispatch: keep a signed-out person's refresh token failed", "email", email, "error", err)
		}
		return
	}
	if _, err := r.ctx.People.ForgetAfterSignOut(ctx, email, signedInAt); err != nil {
		slog.Warn("dispatch: forget the sign-in's refresh token failed", "email", email, "error", err)
	}
}

type whoamiAnswer struct {
	EventHead    string   `json:"event_head"`
	Former       bool     `json:"former,omitempty"`
	Kind         string   `json:"kind"`
	Login        string   `json:"login"`
	Origins      []string `json:"origins,omitempty"`
	PrincipalKey string   `json:"principal_key,omitempty"`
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
	answer := whoamiAnswer{Former: former, Kind: "user", Login: email, Origins: r.ctx.hosts.origins}
	if signIn {
		principal, verified, err := r.principalOf(req, email)
		if err != nil {
			identity.WriteError(w, err)
			return
		}
		if verified {
			payload := strconv.Itoa(len(principal.Issuer)) + ":" + principal.Issuer + strconv.Itoa(len(principal.Subject)) + ":" + principal.Subject
			answer.PrincipalKey = r.ctx.SigningKey.SignFor("dispatch browser answer partition v1", payload)
		}
	}
	head, err := r.eventHead(req.Context())
	if err != nil {
		if req.Context().Err() == nil {
			slog.Warn("dispatch: whoami could not read the event log's head", "error", err)
		}
		if errors.Is(err, api.ErrEventHeadUnproven) {
			writeCodeError(w, http.StatusServiceUnavailable, "no event id is proven final yet; ask again", "EVENT_HEAD_UNAVAILABLE")
			return
		}
		writeCodeError(w, http.StatusServiceUnavailable, "the event log's head could not be read", "EVENT_HEAD_READ_FAILED")
		return
	}
	answer.EventHead = strconv.FormatInt(head, 10)
	api.WriteJSON(w, http.StatusOK, answer)
}

func (r *router) apiGithubRest(w http.ResponseWriter, req *http.Request) {
	login, ok := r.login(w, req)
	if !ok {
		return
	}
	if database := r.ctx.apiDeps.Store; database != nil {
		restricted, err := api.RestrictedMember(req.Context(), database, login)
		if err != nil {
			if !accesslog.ClosedByClient(w, err) {
				slog.Error("dispatch: the GitHub proxy could not read whether its caller is a restricted member", "error", docs.LoggedFault(err))
			}
			writeCodeError(w, http.StatusInternalServerError, "the GitHub proxy could not read what kind of member its caller is", apicode.InternalError.Name())
			return
		}
		if restricted {
			writeCodeError(w, apicode.RestrictedMember.Status(), "the GitHub proxy is served to no restricted member", apicode.RestrictedMember.Name())
			return
		}
	}
	githubapi.ProxyREST(w, req, r.ctx.apiDeps.GitHub, r.ctx.gitHubFacts)
}

func (r *router) login(w http.ResponseWriter, req *http.Request) (string, bool) {
	login, err := api.TimeSignIn(r.ctx.Identity, req)
	if err != nil {
		writeSignInRefusal(w, req, err)
		return "", false
	}
	accesslog.Note(req.Context(), accesslog.KindUser, login)
	return login, true
}

func signInUnconfigured(w http.ResponseWriter) {
	writeCodeError(w, http.StatusServiceUnavailable, "Google sign-in is not configured on this server (DISPATCH_SIGNIN_ISSUER, DISPATCH_SIGNIN_CLIENT_ID, DISPATCH_SIGNIN_CLIENT_SECRET, one of DISPATCH_SIGNIN_GROUP or DISPATCH_SIGNIN_DOMAIN)", "SIGNIN_UNCONFIGURED")
}

var serverRoots = []string{"/api", "/v1", "/auth", "/ws", "/healthz"}

const unmatchedRoute = "unmatched"

var assetRoots = []string{"/assets"}

var sourceMapRoots = []string{"/source-maps"}

const (
	pageCacheControl  = "no-cache"
	assetCacheControl = "public, max-age=31536000, immutable"
)

func (r *router) staticHandler(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	requestedPath := req.URL.Path
	normalized := filepath.Clean("/" + requestedPath)
	if isReservedPath(normalized, serverRoots) {
		accesslog.HandlerFunc(unmatchedRoute, writeNoRoute, r.ctx.apiDeps.Shares)(w, req)
		return
	}
	if isReservedPath(normalized, sourceMapRoots) ||
		(strings.EqualFold(filepath.Ext(normalized), ".map") && !isBrowserRoute(normalized)) {
		writeCodeError(w, http.StatusNotFound, "not found", codeStaticNotFound)
		return
	}
	if r.ctx.WebDistDir == "" {
		writeCodeError(w, http.StatusNotFound, "dashboard build not found", codeDashboardNotBuilt)
		return
	}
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
		writeCodeError(w, http.StatusInternalServerError, "stat failed", codeStaticReadFailed)
		return
	}
	if isRetainedAssetPath(normalized) && r.ctx.AssetStore != nil && text.Storable(normalized) {
		r.serveRetainedAsset(w, req, strings.TrimPrefix(normalized, "/"))
		return
	}
	if !isBrowserRoute(normalized) {
		writeCodeError(w, http.StatusNotFound, "not found", codeStaticNotFound)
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
		if errors.Is(err, context.Canceled) {
			slog.Debug("dispatch: retained asset request canceled while queued for the memory cap", "key", key)
			return
		}
		refuseRetainedAssetAtCap(w, key)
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
	if errors.Is(err, context.Canceled) {
		slog.Debug("dispatch: retained asset request canceled while the store read it", "key", key)
		return
	}
	if errors.Is(err, ErrAssetNotFound) {
		writeCodeError(w, http.StatusNotFound, "not found", codeStaticNotFound)
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		refuseRetainedAssetAtCap(w, key)
		return
	}
	if err != nil {
		slog.Error("dispatch: retained asset store failed", "key", key, "error", err)
		writeCodeError(w, http.StatusBadGateway, "retained asset store unavailable", codeAssetStoreUnavailable)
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

func refuseRetainedAssetAtCap(w http.ResponseWriter, key string) {
	slog.Warn("dispatch: retained asset refused at the memory cap", "key", key, "cap_bytes", maxRetainedBytesHeld)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", "1")
	writeCodeError(w, http.StatusServiceUnavailable, "retained assets are at their memory cap; retry", codeAssetStoreBusy)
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
		writeCodeError(w, http.StatusNotFound, "dashboard build not found", codeDashboardNotBuilt)
		return
	}
	if err != nil {
		writeCodeError(w, http.StatusInternalServerError, "read failed", codeStaticReadFailed)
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
	setPageHeaders(w.Header(), r.pagePolicies.policy(tag, page), pageFramePolicy(req.URL.EscapedPath(), r.ctx.conversationFrame))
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
			writeCodeError(w, http.StatusInternalServerError, "read failed", codeStaticReadFailed)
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
			if api.AcceptsEncoding(acceptEncoding, encoding.coding) {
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

func writeNoRoute(w http.ResponseWriter, req *http.Request) {
	code, status, hint := apicode.NotFound.V1Name(), apicode.NotFound.V1Status(), "GET /api/v1 lists every route"
	if isReservedPath(filepath.Clean("/"+req.URL.Path), apiV2Roots) {
		code, status, hint = apicode.NoRoute.Name(), apicode.NoRoute.Status(), "GET /api/v2 lists every route"
	}
	w.Header().Set("Connection", "close")
	api.WriteJSON(w, status, map[string]string{
		"code":  code,
		"error": "no route for " + req.Method + " " + req.URL.Path,
		"hint":  hint,
	})
}

func (r *router) googleSignInHere(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if r.ctx.hosts.atFormer(req) {
			writeNoRoute(w, req)
			return
		}
		next(w, req)
	}
}

func (r *router) enforceCookieOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		docSocket := opensDocumentSocket(req)
		if docSocket && r.noRooms {
			next.ServeHTTP(w, req)
			return
		}
		personRoute := docSocket || (req.Method == http.MethodPost &&
			(req.URL.Path == rumForwardPath || req.URL.Path == githubLinkStartPath || req.URL.Path == githubLinkCompletePath))
		if (!personRoute && (!unsafeMethod(req.Method) || strings.TrimSpace(req.Header.Get("Authorization")) != "" || takesCSPReport(req))) ||
			!auth.HasSessionCookie(req) {
			next.ServeHTTP(w, req)
			return
		}
		if r.ctx.hosts.atFormer(req) {
			writeAPIRefusal(w, req, apicode.OriginRefused, "invalid request origin")
			return
		}
		if docSocket {
			next.ServeHTTP(w, req)
			return
		}
		if origin := req.Header.Get("Origin"); origin != "" && origin == r.ctx.hosts.publicOrigin(req) {
			next.ServeHTTP(w, req)
			return
		}
		if req.Header.Get("Origin") == "" && req.Header.Get("Sec-Fetch-Site") == "same-origin" {
			next.ServeHTTP(w, req)
			return
		}
		writeAPIRefusal(w, req, apicode.OriginRefused, "invalid request origin")
	})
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

const (
	codeSigninStartFailed        = "SIGNIN_START_FAILED"
	codeAuthParamsInvalid        = "AUTH_PARAMS_INVALID"
	codeAuthStateInvalid         = "AUTH_STATE_INVALID"
	codeSigninFailed             = "SIGNIN_FAILED"
	codeSigninRecordFailed       = "SIGNIN_RECORD_FAILED"
	codeSessionFailed            = "SESSION_FAILED"
	codeDashboardNotBuilt        = "DASHBOARD_NOT_BUILT"
	codeStaticNotFound           = "STATIC_NOT_FOUND"
	codeStaticReadFailed         = "STATIC_READ_FAILED"
	codeAssetStoreUnavailable    = "ASSET_STORE_UNAVAILABLE"
	codeAssetStoreBusy           = "ASSET_STORE_BUSY"
	codeNotReady                 = "NOT_READY"
	codeCSPReportsRateLimited    = "CSP_REPORTS_RATE_LIMITED"
	codeCSPReportTypeUnsupported = "CSP_REPORT_TYPE_UNSUPPORTED"
	codeCSPReportTooLarge        = "CSP_REPORT_TOO_LARGE"
	codeCSPReportInvalid         = "CSP_REPORT_INVALID"
)

var apiV2Roots = []string{"/api/v2"}

// RefuseWhileStarting answers an application request before the server opens its routes.
func RefuseWhileStarting(w http.ResponseWriter, _ *http.Request) {
	writeCodeError(w, http.StatusServiceUnavailable, "Dispatch is not ready to serve requests", codeNotReady)
}

func writeCodeError(w http.ResponseWriter, status int, message, code string) {
	api.WriteJSON(w, status, map[string]string{"error": message, "code": code})
}

func writeAPIRefusal(w http.ResponseWriter, req *http.Request, code apicode.Code, message string) {
	name, status := code.V1Name(), code.V1Status()
	if isReservedPath(filepath.Clean("/"+req.URL.Path), apiV2Roots) {
		name, status = code.Name(), code.Status()
	}
	writeCodeError(w, status, message, name)
}

var apiV1DeprecatedAt = time.Date(2026, time.November, 28, 0, 0, 0, 0, time.UTC)

var apiV1Deprecation = "@" + strconv.FormatInt(apiV1DeprecatedAt.Unix(), 10)

var apiV1Roots = []string{"/api/v1"}

const apiV1Index = `</api/v2>; rel="successor-version"`

func (r *router) endAPIV1(mux *http.ServeMux, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !underAPIV1(req.URL.Path) {
			next.ServeHTTP(w, req)
			return
		}
		header := w.Header()
		header.Set("Deprecation", apiV1Deprecation)
		header.Set("Link", apiV1Index)
		if r.apiV1Ended() {
			accesslog.HandlerFunc(endedRoute(mux, req), r.answerAPIV1Ended, r.ctx.apiDeps.Shares)(w, req)
			return
		}
		if sunset := r.apiV1Ending.sunset; sunset != "" {
			header.Set("Sunset", sunset)
		}
		next.ServeHTTP(w, req)
	})
}

func (r *router) gateAPIV1Member(read http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if underAPIV1(req.URL.Path) && r.apiV1Ended() {
			r.answerAPIV1Ended(w, req)
			return
		}
		read.ServeHTTP(w, req)
	})
}

type apiV1Ending struct {
	at     time.Time
	sunset string
	ended  map[string]string
}

func newAPIV1Ending(end time.Time) apiV1Ending {
	if end.IsZero() {
		return apiV1Ending{}
	}
	return apiV1Ending{
		at:     end,
		sunset: end.UTC().Format(http.TimeFormat),
		ended: map[string]string{
			"code":  apicode.APIV1Ended.V1Name(),
			"error": "/api/v1 ended at " + end.Format(time.RFC3339Nano) + "; GET /api/v2 lists every route",
			"hint":  "GET /api/v2",
		},
	}
}

func (r *router) apiV1Ended() bool {
	at := r.apiV1Ending.at
	return !at.IsZero() && !r.now().Before(at)
}

func (r *router) answerAPIV1Ended(w http.ResponseWriter, _ *http.Request) {
	api.WriteJSON(w, apicode.APIV1Ended.V1Status(), r.apiV1Ending.ended)
}

func endedRoute(mux *http.ServeMux, req *http.Request) string {
	_, pattern := mux.Handler(req)
	if _, path, withMethod := strings.Cut(pattern, " "); withMethod {
		pattern = path
	}
	if pattern == "" || pattern == "/" {
		return unmatchedRoute
	}
	return pattern
}

func underAPIV1(path string) bool {
	return strings.HasPrefix(path, "/api/v1") && isReservedPath(filepath.Clean(path), apiV1Roots)
}

func writeSignInRefusedPage(w http.ResponseWriter, email, next string, reason error) {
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
	}
	setPageHeaders(w.Header(), unscriptedPagePolicy, framedByNone)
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
