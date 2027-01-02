package routes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/acpview"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/github"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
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
	endedV2, goingV2               endedRoutes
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
	Store, Requests          *store.Store
	AgentTokens              *auth.SharedAgentTokens
	ServerURL                string
	ServedOrigins            []string
	FormerOrigins            []string
	PushPublicKey            string
	PushEndpointOrigins      []string
	InsecureCookie           bool
	EnvoyURL                 string
	AgentRelay               acpview.Dial
	EnvoyToken               string
	EnvoyAccountTokenFile    string
	EnvoyGoogleAudience      string
	EnvoyCallDeadline        clock.Deadline
	EnvoyDirectory           func(*envoy.Client) envoy.Directory
	Docs                     docs.API
	RewriteDefine            *core.RewriteDefine
	AskCompare               *core.AskCompare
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
	apiDeps, err := api.NewDeps(api.DepsInput{
		Store:                    opts.Store,
		Requests:                 opts.Requests,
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
		AgentRelay:               opts.AgentRelay,
		EnvoyToken:               opts.EnvoyToken,
		EnvoyAccountTokenFile:    opts.EnvoyAccountTokenFile,
		EnvoyGoogleAudience:      opts.EnvoyGoogleAudience,
		EnvoyCallDeadline:        opts.EnvoyCallDeadline,
		EnvoyDirectory:           opts.EnvoyDirectory,
		Docs:                     opts.Docs,
		RewriteDefine:            opts.RewriteDefine,
		AskCompare:               opts.AskCompare,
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
		goingV2:             newEndedRoutes(goingV2Routes),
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
