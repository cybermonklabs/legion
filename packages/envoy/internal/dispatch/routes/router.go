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

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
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
	SigningKey auth.SigningKeys
	WebDistDir string
	AssetStore AssetStore
	Sessions   auth.SessionStore
	People     auth.PeopleStore
	Identity   identity.Identity
	Store      *store.Store
	// SignIn is the sign-in issuer's authorization code flow and SignInRule who it admits: the
	// members of a Cognito pool's group, or the people of a Google Workspace domain. A nil SignIn
	// is a test/local header-identity or dev sign-in server, whose /auth/start and /auth/callback
	// answer 503.
	SignIn     *oidc.CodeFlow
	SignInRule identity.SignInRule
	// GitHubLink is AppContextOptions.GitHubLink: how a link start sends a browser to GitHub.
	GitHubLink GitHubLink
	// principals is People's durable browser principals where People keeps them
	// (auth.PrincipalStore, as peoplestore.PgPeopleStore does), and nil otherwise: a verified sign-in then
	// binds no principal (writeSignIn).
	principals auth.PrincipalStore
	// InsecureCookie drops the Secure attribute from every cookie the router sets, for browsers
	// reaching Dispatch over plain http (cmd/dispatch: DISPATCH_INSECURE_COOKIE).
	InsecureCookie  bool
	apiDeps         api.Deps
	outliving       auth.OutlivingAsk
	signInOutliving auth.SignInOutlivingAsk
	// lifetime is AppContextOptions.Lifetime, which New passes to api.Register.
	lifetime context.Context
	// devSignInHost is the dashboard origin's host:port when the dev sign-in route is mounted,
	// and empty otherwise, and devSignInOrigin that origin, scheme://host:port, the one place the
	// route sends a browser. Only BuildAppContext sets them, from DevSignInOrigin, so no caller
	// can turn the route on without the origin check.
	devSignInHost, devSignInOrigin string
	// hosts is the one table of the origins the router picks among by a request's Host:
	// AppContextOptions' ServerURL, ServedOrigins and FormerOrigins. Only BuildAppContext builds it.
	hosts hostOrigins
	// trustedProxies is AppContextOptions.TrustedProxyRanges.
	trustedProxies []netip.Prefix
	// eventHead reads the event_head GET /auth/whoami answers: nil for a context with a Store, whose
	// router reads it through the API server it registers (api.Background's EventHead, an id at or
	// below which every event is final), and, for a context with no Store, nothing, since it has no
	// event log to read (whoami then answers 503). A test sets it to answer a head of its own.
	eventHead func(context.Context) (int64, error)
	// apiV1End is AppContextOptions.APIV1End, the instant /api/v1 ends; zero is no end.
	apiV1End time.Time
	// now is the clock the router reads each request against, for the end of /api/v1 (apiV1Ended)
	// and the limit of POST /api/csp-reports (takeCSPReports): nil for time.Now, and a test's own
	// clock where it moves the time past the end or holds it still.
	now func() time.Time
	// cspReports counts the reports POST /api/csp-reports takes, by directive and format, and
	// cspReportsRefused the requests it takes none of, by reason (registerCSPReports): nil, which
	// counts nothing, where AppContextOptions.Metrics names no registry.
	cspReports, cspReportsRefused *metrics.Counter
	// conversationFrame is the enforced Content-Security-Policy of an issue's conversation page,
	// frame-ancestors and each of AppContextOptions.ConversationFrameOrigins, or "" where it names
	// none, which leaves that page with no frame protection (conversationFramePolicy).
	conversationFrame string
	// rumScript is an inert configuration element for the index shell alone; nil runs no RUM.
	rumScript []byte
	// rumIntakeURL is fixed at boot; a zero URL means RUM is off.
	rumIntakeURL url.URL
}

// AppContextOptions is the explicit-injection bundle startup_services.go assembles
// after deciding which storage / config sources to use. The router takes
// what it's given; selection logic stays in cmd/dispatch/startup_services.go.
type AppContextOptions struct {
	SigningKey auth.SigningKeys
	WebDistDir string
	// AssetStore holds the files every dashboard build published (internal/dispatch/dashboard's
	// Store): the static handler answers a local miss under /assets/ from it, and the API each
	// build's source maps (api.DepsInput.DashboardAssets, through apiAssets). With none, as in the
	// Go test rigs, such a miss and every source map are answered 404.
	AssetStore AssetStore
	RUM        *RUMConfig
	// DashboardEntry is the entry chunk of the dashboard build at WebDistDir, which main read
	// when it published the build (dashboard.Publish); "" when it serves none. See
	// api.DepsInput.
	DashboardEntry string
	// BuildCommit is the commit this process was built from, which main holds in its own
	// `buildCommit`; "" for a build nothing stamped. See api.DepsInput.
	BuildCommit string
	Sessions    auth.SessionStore
	People      auth.PeopleStore
	Identity    identity.Identity
	// IdentityCache is the process's one identity cache, the one main gives Identity too; the API
	// keeps personal tokens in it, and the sign-out and the sign-in callback drop a login's entries
	// from it once their writes are done. Nil has the API build one of its own (api.DepsInput).
	IdentityCache *identity.Cache
	SignIn        *oidc.CodeFlow
	SignInRule    identity.SignInRule
	// GitHubLink is how a person's browser links their GitHub account (cmd/dispatch:
	// DISPATCH_APP_CLIENT_ID, DISPATCH_GITHUB_LINK_CLIENT_SECRET, DISPATCH_GITHUB_WEB_ORIGIN and
	// DISPATCH_GITHUB_LINK_CALLBACK_URL); the zero value starts no link (authGitHubStart).
	GitHubLink  GitHubLink
	Store       *store.Store
	AgentTokens *auth.SharedAgentTokens
	// Standing answers whether a credential's person is held (cmd/dispatch: the sign-in
	// membership, where a sign-in issuer is set); nil holds nobody. See api.DepsInput.
	Standing identity.StandingReader
	CIStamps api.CIStamps
	// Admins and AccessAccounts are DISPATCH_ADMINS and DISPATCH_ACCESS_ACCOUNTS, as cmd/dispatch
	// read them. See api.DepsInput.
	Admins         []string
	AccessAccounts []api.ServiceSubject
	// NewIssueLabel and NewIssueSession configure the issue the search bar files from a person's
	// typed words (cmd/dispatch: DISPATCH_NEW_ISSUE_LABEL, DISPATCH_NEW_ISSUE_SESSION); empty
	// where the deployment configured neither. See api.DepsInput.
	NewIssueLabel   string
	NewIssueSession string
	// SpecForm is the form of The Spec main built from DISPATCH_SPEC_ROOTS (api.NewSpecForm),
	// which set the gate of Docs; nil names no root. See api.DepsInput.
	SpecForm  *api.SpecForm
	ServerURL string
	// ServedOrigins are the other addresses the server serves beside ServerURL (cmd/dispatch:
	// DISPATCH_SERVED_ORIGINS), and FormerOrigins the addresses it served before (cmd/dispatch:
	// DISPATCH_FORMER_ORIGINS), each written as weborigin.Parse returns it: the router answers a
	// request to a served address as that address, and serves no sign-in and no browser write at a
	// former address's host (hostOrigins); the API reads a dashboard link at either as a reference
	// (api.DepsInput).
	ServedOrigins  []string
	FormerOrigins  []string
	InsecureCookie bool
	EnvoyURL       string
	// EnvoyToken is the bearer every Envoy listener call sends (cmd/dispatch: ENVOY_TOKEN); empty
	// sends none.
	EnvoyToken string
	// EnvoyAccountTokenFile is the file holding Dispatch's own projected service-account token
	// every Envoy listener call presents in EnvoyToken's place (cmd/dispatch:
	// ENVOY_ACCOUNT_TOKEN_FILE); empty presents EnvoyToken.
	EnvoyAccountTokenFile string
	// EnvoyGoogleAudience is ENVOY_ACCOUNT_GOOGLE_AUDIENCE, the audience of the Google Cloud
	// machine's identity token every listener call presents in EnvoyToken's place instead
	// (cmd/dispatch); empty presents none.
	EnvoyGoogleAudience string
	// EnvoyCallDeadline is DISPATCH_TEST_ENVOY_CALL_DEADLINE, the moment every Envoy listener call
	// ends at in place of its window (cmd/dispatch); the zero value keeps the window. See
	// api.DepsInput.
	EnvoyCallDeadline clock.Deadline
	// Docs is the document service, which BuildAppContext requires (api.NewDeps refuses none):
	// its caller builds it and shuts it down once the router is done with it. See api.DepsInput.
	Docs docs.API
	// Embedder embeds a search request's query for meaning search (LEGION-549); nil turns it off.
	Embedder embed.Embedder
	// Answerer answers a going request's question (INFRA-1279); nil means no model is configured.
	// cmd/dispatch builds it (newAnswerer). See api.DepsInput.
	Answerer api.Answerer
	// AnswerModel is the model the Answerer asks (cmd/dispatch: DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT).
	// See api.Deps.AnswerModel.
	AnswerModel string
	// RewriteDefine is a person's Rewrite and Define (cmd/dispatch:
	// DISPATCH_REWRITE_DEFINE_MODEL_*); nil where their model group is unset. See
	// api.Deps.RewriteDefine.
	RewriteDefine *api.RewriteDefine
	// TestModels are the models a test request may name in its Dispatch-Test-Model header
	// (cmd/dispatch: DISPATCH_TEST_MODELS, under the test hooks); nil names none. See
	// api.Deps.TestModels.
	TestModels map[string]reviewer.Model
	Events     *events.Broker
	// Notices is the process's one shared LISTEN hub (cmd/dispatch's listenerHub), on which the
	// API registers the relay's settle notices its waiting requests read; nil hears none. It is
	// registered on when New builds the server, so its caller runs the hub after New
	// (pglisten.Hub takes no registration once it runs). See api.Deps.Notices.
	Notices                  *pglisten.Hub
	ResolveWriteDestinations api.WriteDestinationResolver
	App                      *auth.AppConfig
	GitHubAPIBase            string
	ResultsGitHubTokenSource githubapp.RepositoryTokenSource
	OIDC                     api.ServiceTokenVerifier
	// GitHubRate is the process's one count of its calls to GitHub (cmd/dispatch makes it once,
	// for the rate reading); see api.DepsInput.
	GitHubRate *githubrate.Counter
	// BrokerTokens decides a caller presenting an access token the secrets broker issued, under
	// the DPoP scheme; nil where no broker is configured. cmd/dispatch builds it
	// (brokerTokenVerifier). See api.DepsInput.
	BrokerTokens *ciphertoken.Verifier
	AgentStream  agentstream.Source
	// AgentPublisher queues a person's targeted message on its session's own subject when no store
	// of the listener's holds that session: cmd/dispatch's NATS client, its recorder under the
	// test hooks with NATS disabled, and nil otherwise. See api.Deps.AgentPublisher.
	AgentPublisher api.AgentPublisher
	// Lifetime is the process context the API's background work runs on, which New passes to
	// api.Register as its lifetime; required, since api.Register refuses a nil one.
	Lifetime context.Context
	// MergeWindowRepos is the repositories the merge window runs for, none where it does not run;
	// see api.DepsInput.
	MergeWindowRepos []string
	// MergeWindowQueueCaps is each of those repositories' queue cap, as the boot reads
	// DISPATCH_MERGE_WINDOW_QUEUE_CAPS; see api.DepsInput.
	MergeWindowQueueCaps mergewindow.QueueCaps
	// ConflictWorker is shared by the API and the merge-window evaluator.
	ConflictWorker *api.ForwardMergeWorker
	// AgentSecretsURL/AgentSecretsTokenFile configure the credential-request UI's secrets broker
	// client; empty URL means the feature is off. See api.DepsInput.
	AgentSecretsURL       string
	AgentSecretsTokenFile string
	// IssueCreateScope is DISPATCH_ISSUE_CREATE_SCOPE. See api.Deps.IssueCreateScope.
	IssueCreateScope bool
	// OutageIssueProjects is DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS. See
	// api.Deps.OutageIssueProjects.
	OutageIssueProjects []string
	// ProjectRepositoryReaders is DISPATCH_PROJECT_REPOSITORY_READERS. See
	// api.Deps.ProjectRepositoryReaders.
	ProjectRepositoryReaders []api.ServiceSubject
	ExclusionRosterReaders   map[string]string
	// SearchHedgeAfter is DISPATCH_SEARCH_HEDGE_AFTER. See api.Deps.SearchHedgeAfter.
	SearchHedgeAfter time.Duration
	// SearchItemsWorkerRuns says the process runs the search items worker. See
	// api.Deps.SearchItemsWorkerRuns.
	SearchItemsWorkerRuns bool
	// Files is the uploaded-file store main built from DISPATCH_FILE_STORE_BUCKET; nil keeps
	// files in Postgres. See api.DepsInput.
	Files files.Store
	// LargeFileStorage is DISPATCH_LARGE_FILE_STORAGE. See api.Deps.LargeFileStorage.
	LargeFileStorage string
	TestHooksEnabled bool
	// BeforeDeliveryCommit is for test processes only (cmd/dispatch:
	// DISPATCH_TEST_DELIVERY_COMMIT); see api.Deps.BeforeDeliveryCommit.
	BeforeDeliveryCommit func(ctx context.Context, postKind, postID string) error
	// RouteRosterTTL replaces how long a stored listener answer serves issue reads; zero keeps the
	// server's five seconds. See api.Deps.RouteRosterTTL.
	RouteRosterTTL time.Duration
	// CredentialCheck replaces how often the document and live sockets resolve their caller
	// again; zero keeps the server's one second. See api.Deps.CredentialCheck.
	CredentialCheck time.Duration
	// ListenerTakeoverWindow replaces how long a sender keeps trying a listener that is being
	// replaced; zero keeps the server's twelve seconds. See api.Deps.ListenerTakeoverWindow.
	ListenerTakeoverWindow time.Duration
	// DefineBound replaces how long one Define may run; zero keeps the server's 150 seconds. See
	// api.Deps.DefineBound.
	DefineBound time.Duration
	// GoingFrozenSearch is the card's frozen seeding search, a test process's alone. See
	// api.Deps.GoingFrozenSearch.
	GoingFrozenSearch *api.GoingFrozenSearch
	GoingRunEvents    *api.GoingRunEventSignal
	Decider           *api.Decider
	// HorizonStallAfter and HorizonWarnEvery replace how long a pending event-horizon
	// observation waits before the process logs its stall warning and how often each of that
	// Horizon's three warnings repeats - the stall warning, the failed-observation warning and
	// the failed-persist warning; zero keeps the horizon's own five and thirty seconds. See
	// api.Deps.HorizonStallAfter.
	HorizonStallAfter time.Duration
	HorizonWarnEvery  time.Duration
	// ListenerRosterUncached is for end-to-end test processes only (cmd/dispatch:
	// DISPATCH_TEST_ROSTER_UNCACHED); see api.DepsInput.
	ListenerRosterUncached bool
	// CIRecords is the check states settler's reader of the listener's CI record bucket
	// (cmd/dispatch: ciRecordReaders' settler reader), nil where the process has no NATS; see
	// api.Deps.CIRecords.
	CIRecords api.CIRecords
	// CheckStatesCurrentHeadExpiry is on where NATS is on and no CI reconcile pass runs
	// (cmd/dispatch: no GitHub App private key); see api.Deps.CheckStatesCurrentHeadExpiry.
	CheckStatesCurrentHeadExpiry bool
	// Metrics is the process's metrics registry (cmd/dispatch's /metrics); see api.Deps.Metrics.
	Metrics *metrics.Registry
	// AnswersLatency times the answers reads this process serves for the keyword fill's pause,
	// which cmd/dispatch gives the fill too (textversions.Config.Latency); nil times none. See
	// api.Deps.AnswersLatency.
	AnswersLatency *sessionanswers.Latency
	// DevSignIn mounts GET /auth/_dev/signin, which issues the session cookie for any person
	// named with no sign-in issuer exchange, and makes the whole router refuse a request whose Host
	// is not the dashboard origin. cmd/dispatch sets it from DISPATCH_DEV_SIGNIN behind its boot
	// fence; BuildAppContext refuses it for a non-loopback ServerURL.
	DevSignIn bool
	// APIV1End is the instant /api/v1 ends (cmd/dispatch: DISPATCH_API_V1_END); zero is no end.
	// While it is ahead each /api/v1 answer carries a Sunset header naming it, and once it has
	// passed every path under /api/v1 answers 410 API_V1_ENDED (endAPIV1).
	APIV1End time.Time
	// ParentStatusRule is DISPATCH_PARENT_STATUS_RULE_PROJECTS as the boot read it
	// (api.NewParentStatusRule); the zero value holds in no project. See api.Deps.ParentStatusRule.
	ParentStatusRule api.ParentStatusRule
	// Telemetry reads the event store's views for the Legion board and each project's Delivery and
	// Pipeline pages (cmd/dispatch: DISPATCH_CLICKHOUSE_READ_USER beside DISPATCH_CLICKHOUSE_URL);
	// nil is a deployment whose reads say telemetry is not configured. See api.Deps.Telemetry.
	Telemetry *telemetry.Reader
	// TrustedProxyRanges are the proxies whose X-Forwarded-For Dispatch trusts (cmd/dispatch:
	// DISPATCH_TRUSTED_PROXY_RANGES): the caller address every request is keyed and logged by is
	// read under them (resolveClientAddress, auth.ResolveForwardedAddress). nil trusts none, and
	// every caller keeps the address it always had.
	TrustedProxyRanges []netip.Prefix
	// ConversationFrameOrigins are the sites that may frame an issue's conversation page
	// (cmd/dispatch: DISPATCH_CONVERSATION_FRAME_ORIGINS), each an https origin written as
	// weborigin.Parse returns it: that page answers Content-Security-Policy: frame-ancestors and
	// these origins, in this order, and no X-Frame-Options. None leaves that page with no frame
	// protection; every other page refuses every frame (setPageHeaders).
	ConversationFrameOrigins []string
}

// BuildAppContext bundles the shared HTTP-handler state.
func BuildAppContext(opts AppContextOptions) (*AppContext, error) {
	if opts.SigningKey.Empty() {
		return nil, fmt.Errorf("BuildAppContext: SigningKey required")
	}
	if opts.People == nil {
		return nil, fmt.Errorf("BuildAppContext: People store required")
	}
	// A people store that keeps browser principals binds one at each verified sign-in; any other,
	// a test's in-memory store among them, binds none.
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
		// DevSignInOrigin has parsed ServerURL already, so this parse cannot fail.
		parsed, _ := url.Parse(opts.ServerURL)
		devSignInHost, devSignInOrigin = host, parsed.Scheme+"://"+host
	}
	// The canonical origin is the first of the server's origins: whoami names it first, and a
	// request whose Host the table names no other origin of is answered as it.
	hosts, err := newHostOrigins(opts.ServerURL, opts.ServedOrigins, opts.FormerOrigins)
	if err != nil {
		return nil, fmt.Errorf("BuildAppContext: %w", err)
	}
	conversationFrame, err := conversationFramePolicy(opts.ConversationFrameOrigins)
	if err != nil {
		return nil, fmt.Errorf("BuildAppContext: %w", err)
	}
	// The API reads each build's source maps from the asset store (GET /api/v2/source-maps/{file}),
	// one key at a time and under a miss of its own (apiAssets); a nil store stays nil, which the API
	// reads as no store rather than as a store that fails.
	var dashboardAssets api.DashboardAssets
	if opts.AssetStore != nil {
		dashboardAssets = apiAssets{store: opts.AssetStore}
	}
	// The account link's OAuth client, which refreshes and revokes linked tokens too, exists only
	// where every setting a code exchange needs is set; the callback URL is the router's alone.
	var githubOAuth *githuboauth.Client
	if link := opts.GitHubLink; link.ClientID != "" && link.ClientSecret != "" && link.WebOrigin != "" {
		githubOAuth = githuboauth.New(link.ClientID, link.ClientSecret, link.WebOrigin, opts.GitHubAPIBase)
	}
	// A people store that locks a person's row (store.PgPeopleStore) gives the API's mints that
	// lock; any other, a test's in-memory store among them, gives none.
	peopleLocks, _ := opts.People.(api.PeopleLocks)
	apiDeps, err := api.NewDeps(api.DepsInput{
		Store:                    opts.Store,
		Identity:                 opts.Identity,
		IdentityCache:            opts.IdentityCache,
		AgentTokens:              opts.AgentTokens,
		Standing:                 opts.Standing,
		People:                   peopleLocks,
		CIStamps:                 opts.CIStamps,
		Admins:                   opts.Admins,
		AccessAccounts:           opts.AccessAccounts,
		NewIssueLabel:            opts.NewIssueLabel,
		NewIssueSession:          opts.NewIssueSession,
		SpecForm:                 opts.SpecForm,
		ServerURL:                opts.ServerURL,
		ServedOrigins:            opts.ServedOrigins,
		FormerOrigins:            opts.FormerOrigins,
		WhoamiOrigins:            hosts.origins,
		EnvoyURL:                 opts.EnvoyURL,
		EnvoyToken:               opts.EnvoyToken,
		EnvoyAccountTokenFile:    opts.EnvoyAccountTokenFile,
		EnvoyGoogleAudience:      opts.EnvoyGoogleAudience,
		EnvoyCallDeadline:        opts.EnvoyCallDeadline,
		Docs:                     opts.Docs,
		Embedder:                 opts.Embedder,
		Answerer:                 opts.Answerer,
		AnswerModel:              opts.AnswerModel,
		Decider:                  opts.Decider,
		RewriteDefine:            opts.RewriteDefine,
		TestModels:               opts.TestModels,
		Events:                   opts.Events,
		Notices:                  opts.Notices,
		ResolveWriteDestinations: opts.ResolveWriteDestinations,
		MergeWindowRepos:         opts.MergeWindowRepos,
		MergeWindowQueueCaps:     opts.MergeWindowQueueCaps,
		ConflictWorker:           opts.ConflictWorker,
		App:                      opts.App,
		GitHubAPIBase:            opts.GitHubAPIBase,
		ResultsGitHubTokenSource: opts.ResultsGitHubTokenSource,
		GitHubTokenKeys:          opts.SigningKey,
		GitHubOAuth:              githubOAuth,
		GitHubRate:               opts.GitHubRate,
		OIDC:                     opts.OIDC,
		BrokerTokens:             opts.BrokerTokens,
		AgentStream:              opts.AgentStream,
		AgentPublisher:           opts.AgentPublisher,
		AgentSecretsURL:          opts.AgentSecretsURL,
		AgentSecretsTokenFile:    opts.AgentSecretsTokenFile,
		IssueCreateScope:         opts.IssueCreateScope,
		OutageIssueProjects:      opts.OutageIssueProjects,
		ProjectRepositoryReaders: opts.ProjectRepositoryReaders,
		ExclusionRosterReaders:   opts.ExclusionRosterReaders,
		SearchHedgeAfter:         opts.SearchHedgeAfter,
		SearchItemsWorkerRuns:    opts.SearchItemsWorkerRuns,
		Files:                    opts.Files,
		LargeFileStorage:         opts.LargeFileStorage,
		TestHooksEnabled:         opts.TestHooksEnabled,
		BeforeDeliveryCommit:     opts.BeforeDeliveryCommit,
		RouteRosterTTL:           opts.RouteRosterTTL,
		CredentialCheck:          opts.CredentialCheck,
		ListenerTakeoverWindow:   opts.ListenerTakeoverWindow,
		DefineBound:              opts.DefineBound,
		GoingFrozenSearch:        opts.GoingFrozenSearch,
		GoingRunEvents:           opts.GoingRunEvents,
		HorizonStallAfter:        opts.HorizonStallAfter,
		HorizonWarnEvery:         opts.HorizonWarnEvery,
		ListenerRosterUncached:   opts.ListenerRosterUncached,
		CIRecords:                opts.CIRecords,
		Metrics:                  opts.Metrics,
		AnswersLatency:           opts.AnswersLatency,
		DashboardEntry:           opts.DashboardEntry,
		BuildCommit:              opts.BuildCommit,
		QuestionMapETagKeys:      opts.SigningKey.Derive(api.QuestionMapETagKeyInfo),
		DashboardAssets:          dashboardAssets,
		ParentStatusRule:         opts.ParentStatusRule,
		Telemetry:                opts.Telemetry,

		CheckStatesCurrentHeadExpiry: opts.CheckStatesCurrentHeadExpiry,
	})
	if err != nil {
		return nil, fmt.Errorf("BuildAppContext: %w", err)
	}
	// A context with a Store reads its head through the API server New registers (api.Background's
	// EventHead), which holds the event horizon it is read from.
	var eventHead func(context.Context) (int64, error)
	if apiDeps.Store == nil {
		eventHead = func(context.Context) (int64, error) { return 0, errNoEventLog }
	}
	cspReports, cspReportsRefused := registerCSPReports(opts.Metrics)
	var rumScript []byte
	var rumIntakeURL url.URL
	if opts.RUM != nil {
		// Marshal escapes HTML-sensitive characters even in this inert script's raw text.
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

// errNoEventLog is what a context built with no Store answers for the event log's head.
var errNoEventLog = errors.New("this server holds no store, so no event log to read the head of")

// apiAssets is the asset store as the API reads it (api.DashboardAssets): one key at a time, the
// store's miss (ErrAssetNotFound) answered as the API's own (api.ErrDashboardAssetNotFound). The
// api package cannot name ErrAssetNotFound: this package imports api, and package dashboard, whose
// Store answers that miss, imports this package. So each package keeps its one sentinel, and this
// adapter is where one becomes the other.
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

// oauthStateTTL is how long a sign-in may take between /auth/start and the issuer's callback.
const oauthStateTTL = oauthStateMaxAge * time.Second

type router struct {
	ctx *AppContext
	// retainedHeld counts the bytes of store reads held by responses in flight, and by the reads
	// abandoned requests left running, up to maxRetainedBytesHeld (serveRetainedAsset).
	retainedHeld *semaphore.Weighted
	// assets keeps what the asset store answered, for every request of the process
	// (serveRetainedAsset).
	assets *assetCache
	// eventHead is what GET /auth/whoami answers as event_head: the context's own (AppContext's
	// eventHead) when it names one, else the registered API server's (api.Background's EventHead).
	eventHead func(context.Context) (int64, error)
	// pagePolicies keeps the report-only policy of each page servePage served, by the page's
	// pageTag.
	pagePolicies pagePolicies
	// cspReportRate is the one limit of the reports POST /api/csp-reports takes from every caller
	// of the process, cspReportsPerSecond with a burst of cspReportBurst (takeCSPReports).
	cspReportRate *rate.Limiter
	// apiV1Ending is the end of /api/v1 the context names (AppContext.apiV1End) and what the router
	// writes for it, which endAPIV1 holds every path under /api/v1 to and gateAPIV1Member each single
	// read a read of several records runs.
	apiV1Ending apiV1Ending
}

// newRouter is the router mount serves ctx with: its caches empty, its report limit full and the
// end of /api/v1 written once (newAPIV1Ending).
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

// now is the time the router reads a request against: the context's clock where a test set one
// (AppContext.now), else time.Now.
func (r *router) now() time.Time {
	if r.ctx.now != nil {
		return r.ctx.now()
	}
	return time.Now()
}

// New returns an http.Handler that serves all dispatch routes, and the API server's background
// work (api.Background): its Wait returns once every keyed write's handler and every delivery a
// request left running past its answer has settled, and the delivery hub, every live socket and
// their subscriptions, and the event stream relay have ended after the process lifetime is
// cancelled. ArmExit sets the deadline for agent-stream subscription joins and queued-message
// publishes before draining HTTP. SettleDeliveries is the delivery sweep's pass
// the maintenance loop runs (api.RunMaintenanceSweep). The caller's address is resolved outside
// everything else (resolveClientAddress), so no check reads a request before it.
func New(ctx *AppContext) (http.Handler, api.Background) {
	mux := http.NewServeMux()
	r, background := mount(ctx, mux)
	// The end of /api/v1 sits outside the cookie-origin guard, so once it has passed it answers
	// every path under /api/v1, a cross-origin write's included, and until then each refusal the
	// guard writes there carries the version's headers too.
	handler := r.endAPIV1(mux, r.enforceCookieOrigin(mux))
	if ctx.devSignInHost != "" {
		handler = requireHost(ctx.devSignInHost, handler)
	}
	return r.resolveClientAddress(handler), background
}

// mount builds New's router and mounts every route the server serves on mux, the API's table
// among them (api.Register), so a mux that keeps what is mounted on it reads the server's routes
// from the mounting itself (TestAKeyedWriteNeverRunsUnkeyed).
func mount(ctx *AppContext, mux api.RouteMux) (*router, api.Background) {
	r := newRouter(ctx)
	// Each single read a read of several records runs passes the gate the router holds that read
	// to when it is sent alone (gateAPIV1Member), so a member is refused as that read is. The
	// gate goes on a copy: the context's own dependencies stay as BuildAppContext parsed them.
	deps := r.ctx.apiDeps
	deps.ReferenceReadGate = r.gateAPIV1Member
	background := api.Register(mux, r.ctx.lifetime, deps)
	r.eventHead = ctx.eventHead
	if r.eventHead == nil {
		r.eventHead = background.EventHead
	}
	// Every route the server itself answers writes one access-log line (accesslog.Handler); the
	// dashboard's own files, served by staticHandler, write none. The mounts beside the API table
	// that resolve a caller (POST /auth/logout, GET /auth/whoami, the RUM forward and the GitHub
	// proxy through r.login, and the GitHub account link's start and completion through
	// browserPrincipal) sit inside background.TimeAuth just outside their access-log line, as every
	// row of the table does, so each is observed once as its line is written. The sign-in flow
	// (/auth/start, /auth/callback and /auth/_dev/signin), the GitHub link's callback and relay, and
	// the CSP report intake (cspReportsPath) resolve no caller and are not timed.
	authStartPath.HandleFunc(mux, accesslog.HandlerFunc(authStartPath.Pattern(), r.googleSignInHere(r.authStart)))
	authCallbackPath.HandleFunc(mux, accesslog.HandlerFunc(authCallbackPath.Pattern(), r.googleSignInHere(r.authCallback)))
	authLogoutPath.HandleFunc(mux, background.TimeAuth(accesslog.HandlerFunc(authLogoutPath.Pattern(), r.authLogout)))
	githubLinkStartRoute.HandleFunc(mux, background.TimeAuth(accesslog.HandlerFunc(githubLinkStartRoute.Pattern(), r.authGitHubStart)))
	githubLinkCallbackRoute.HandleFunc(mux, accesslog.HandlerFunc(githubLinkCallbackRoute.Pattern(), r.authGitHubCallback))
	githubLinkRelayRoute.HandleFunc(mux, accesslog.HandlerFunc(githubLinkRelayRoute.Pattern(), r.authGitHubRelay))
	githubLinkCompleteRoute.HandleFunc(mux, background.TimeAuth(accesslog.HandlerFunc(githubLinkCompleteRoute.Pattern(), r.authGitHubComplete)))
	authWhoamiPath.HandleFunc(mux, background.TimeAuth(accesslog.HandlerFunc(authWhoamiPath.Pattern(), r.authWhoami)))
	cspReportsPath.HandleFunc(mux, accesslog.HandlerFunc(cspReportsPath.Pattern(), r.takeCSPReports))
	rumForwardRoute.HandleFunc(mux, background.TimeAuth(accesslog.HandlerFunc(rumForwardRoute.Pattern(), background.DecideServiceToken(r.forwardRUM))))
	// The proxy's calls to GitHub count under a kind of their own, apart from the API's rows.
	githubRESTPath.HandleFunc(mux, background.TimeAuth(accesslog.HandlerFunc(githubRESTPath.Pattern(), api.TagGitHubCalls(api.GitHubProxyCaller, r.apiGithubRest))))
	dashboardPath.HandleFunc(mux, r.staticHandler)
	if ctx.devSignInHost != "" {
		devSignInPath.HandleFunc(mux, accesslog.HandlerFunc(devSignInPath.Pattern(), r.authDevSignIn))
	}
	return r, background
}

// ───── auth ─────────────────────────────────────────────────────────────────

// authStart sends the browser to the issuer to sign in, to come back to the callback of the origin
// it started at among the canonical origin and the served addresses (hostOrigins.callbackURL). The
// sign-in in flight (its state, nonce, the page it returns to and when it lapses) travels in the
// browser's dispatch_oauth_state cookie, signed under a key derived from the current signing key
// (signOAuthState), and no process keeps it: whichever process holding that key the issuer's
// redirect reaches completes the sign-in. An issuer not yet discovered is answered 503
// SIGNIN_UNAVAILABLE, with no state cookie set.
func (r *router) authStart(w http.ResponseWriter, req *http.Request) {
	if r.ctx.SignIn == nil {
		signInUnconfigured(w)
		return
	}
	// Two separate draws of 24 bytes: 192 bits make a state or a nonce nobody can guess, and
	// nothing reads their length (verifyOAuthState checks only that each is not empty).
	state := auth.RandomToken("", 24)
	nonce := auth.RandomToken("", 24)
	authURL, err := r.ctx.SignIn.AuthURL(req.Context(), r.ctx.hosts.callbackURL(req), state, nonce)
	if err != nil {
		// AuthURL fails only while the issuer is not discovered (oidc.ErrIssuerUnavailable).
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

// authCallback completes a sign-in the issuer redirected back: it exchanges the code for the
// person's ID token and signs in only a person SignInRule admits (SignInRule.Person), keeping the
// issuer's refresh token to confirm that hourly. Under a group the person is named by the email
// their pool username carries; under a domain, by the email of a Google account of the domain,
// and the account's subject is recorded with the sign-in, which ends the address's sessions when
// another account held it (auth.PeopleStore.SignInSubject). The callback URL the exchange names is
// the one of the origin the issuer sent the browser back to (hostOrigins.callbackURL), the one
// authStart sent the issuer from that origin.
//
// The sign-in must be one this browser started: its state cookie verifies under a key of the set,
// has not lapsed, and names the state the issuer returned in the URL. Nothing records that a
// state was used, yet each completes at most once: the callback clears the cookie before anything
// else, the issuer's authorization code is single-use, and Exchange accepts only an ID token
// carrying the nonce the cookie bound the sign-in to. An exchange that meets an issuer this
// process has not discovered (another process started the sign-in), a token endpoint that
// cannot answer it (a 5xx, a 408 or a 429, an answer whose body was cut off, or no answer), or a
// key set of the issuer that cannot be read to check the ID token (each oidc.ErrIssuerUnavailable)
// is answered 503 SIGNIN_UNAVAILABLE. Every other answer of the token endpoint - a 4xx with or
// without an OAuth error, a 2xx that names an error or holds no token, a 3xx - and every other
// failure of the sign-in is answered 502.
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
	// A sign-in under another Google account than the address's row records ends every session of
	// the address (auth.PeopleStore.SignInSubject), so this process's entries for the address go
	// once the write is done. A write that failed may have landed all the same, and a drop costs
	// only a read.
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

// writeSignIn records the sign-in session verified under SignInRule for email, with the verified
// name claim and the ID token's hosted domain (SignInRule's WriteSignIn), and, where People keeps
// browser principals, binds the account the verified ID token names (identity.VerifiedPrincipal:
// its issuer and subject) in the same transaction (SignInRule's WriteVerifiedSignIn), answering
// the binding's run for the principal cookie. It answers no run where People keeps none, and for a
// token naming no issuer or subject, so such a sign-in issues a session cookie alone, and the
// person has no GitHub principal.
func (r *router) writeSignIn(ctx context.Context, email, subject string, session oidc.Session) (string, error) {
	principal, verified := identity.VerifiedPrincipal(session.Claims)
	if r.ctx.principals == nil || !verified {
		return "", r.ctx.SignInRule.WriteSignIn(ctx, r.ctx.People, email, subject, session.RefreshToken, session.Claims.Name, session.Claims.HostedDomain, r.ctx.signInOutliving)
	}
	return r.ctx.SignInRule.WriteVerifiedSignIn(ctx, r.ctx.principals, email, subject, session.RefreshToken, session.Claims.Name, session.Claims.HostedDomain, r.ctx.signInOutliving, principal)
}

// issueSession ensures the person's session generation and sets the session cookie a sign-in
// issues, answering 500 when the generation cannot be recorded. authCallback and authDevSignIn
// both mint through it, so a local dev sign-in carries exactly the cookie an issuer sign-in does.
// run is the browser principal binding the sign-in made (writeSignIn), "" for none: with one, the
// principal cookie that binds the session cookie's exact value to run is set beside it
// (auth.IssuePrincipalSession), and the session cookie itself is the shape every build reads.
//
// subject is the account a sign-in under SignInRule just recorded, empty for a rule that records
// none. After the generation is read, SignInRule.ConfirmCookie confirms the address's row still
// names subject: another account's sign-in that commits before that read has already ended the
// address's sessions and taken the address, and one that commits after it advances the
// generation past the one the cookie carries. So a cookie is issued only when the read generation
// predates any such sign-in; otherwise the answer is 409 and no cookie. A nil SignInRule (no
// sign-in issuer configured at all) has nothing to confirm.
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

// authLogout signs the browser's person out: it advances their session generation, so every
// session cookie of theirs, and every principal cookie bound to one, binds nothing. Under the
// Google rule the sign-out may keep the refresh token for membership checks alone. It drops the
// person's entries from this process's identity cache and clears both cookies.
func (r *router) authLogout(w http.ResponseWriter, req *http.Request) {
	email, ok := r.login(w, req)
	if !ok {
		return
	}
	holds := r.ctx.SignInRule != nil && r.ctx.SignInRule.Holds()
	// The sign-in is read before the sessions end, so the write after them reaches only a sign-in
	// whose sessions this sign-out ended: one that commits after the revoke keeps a live session,
	// and must keep its token too. One sign-in with a live session is still reached: one whose row
	// is written before this read and whose session generation is read after the revoke. On main the
	// sign-out forgets that token as well; sparing it needs the sign-in to read its generation in
	// the transaction that writes its row.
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
		// The sessions have ended, so a browser that leaves the sign-out now must not stop the
		// question or the write; the broker client bounds the question.
		r.keepOrForgetAfterSignOut(context.WithoutCancel(req.Context()), email, signedIn.SignedInAt)
	}
	r.ctx.apiDeps.IdentityCache.ForgetLogin(email)
	w.Header().Add("Set-Cookie", auth.ClearSessionCookie(!r.ctx.InsecureCookie))
	w.Header().Add("Set-Cookie", auth.ClearPrincipalCookie(!r.ctx.InsecureCookie))
	api.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// keepOrForgetAfterSignOut asks whether email has access that outlives the browser (an unrevoked
// dsp_ token, a live broker credential, an exchange entry or a pod account mapping naming them:
// AppContext.outliving). While they have, or the question fails, it keeps their refresh token, for
// membership checks alone, so that Google's later refusal of them still holds that access, and
// marks them signed out; otherwise it forgets the token. Either write applies only while the row
// still holds signedInAt, the sign-in the sign-out read, so a sign-in that commits while the
// question waits on the broker keeps its own token.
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

// whoamiAnswer is what GET /auth/whoami answers a signed-in person, the Go mirror of
// packages/contracts' AuthenticatedUser. Its fields are in their keys' order, which is the order the
// answer's JSON has always carried them in. Origins names the server's origins, the canonical one
// first, then the served addresses (DISPATCH_SERVED_ORIGINS) and the former addresses
// (DISPATCH_FORMER_ORIGINS), only where the server is configured with either list
// (hostOrigins.origins): so the answer of a server at one address is byte for byte what it was
// before either list existed.
type whoamiAnswer struct {
	EventHead string   `json:"event_head"`
	Kind      string   `json:"kind"`
	Login     string   `json:"login"`
	Origins   []string `json:"origins,omitempty"`
	// PrincipalKey partitions browser answers without exposing the issuer or subject.
	// A signing-key rotation changes it, which only discards answers the browser kept.
	PrincipalKey string `json:"principal_key,omitempty"`
}

// authWhoami answers the signed-in person and event_head, the decimal id at or below which every
// event is final (api.Background's EventHead), read after the sign-in check and before the answer
// is written. The page starts every read
// the event feed keeps current only once whoami has answered, and resumes its first events
// subscription from event_head, so a change committed while it loads is replayed rather than
// missed. A head it cannot answer is a 503, never a whoami without it: a page that took a missing
// head for an older server's answer would start its feed at the server's head and could miss such a
// change. EVENT_HEAD_UNAVAILABLE says only that no event id is proven final yet
// (api.ErrEventHeadUnproven: an event insert open since before every mark, with no horizon proven
// or persisted), which ends on its own and which the page asks again for as long as it lasts.
// Every other failure (the database or the horizon's pool not answering) is
// EVENT_HEAD_READ_FAILED, which the page retries a few times and then shows as an error.
func (r *router) authWhoami(w http.ResponseWriter, req *http.Request) {
	email, principal, verified, err := r.browserPrincipal(req)
	if err != nil {
		identity.WriteError(w, err)
		return
	}
	accesslog.Note(req.Context(), accesslog.KindUser, email)
	head, err := r.eventHead(req.Context())
	if err != nil {
		// A read the page's own leaving cut short says nothing of the database.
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
	answer := whoamiAnswer{EventHead: strconv.FormatInt(head, 10), Kind: "user", Login: email, Origins: r.ctx.hosts.origins}
	if verified {
		payload := strconv.Itoa(len(principal.Issuer)) + ":" + principal.Issuer + strconv.Itoa(len(principal.Subject)) + ":" + principal.Subject
		answer.PrincipalKey = r.ctx.SigningKey.SignFor("dispatch browser answer partition v1", payload)
	}
	api.WriteJSON(w, http.StatusOK, answer)
}

// apiGithubRest serves the web app's GitHub reads to a person, as the GitHub App. The App reads
// every repository it is installed on for whoever asks, and no project's access list governs a
// repository, so a restricted member, who sees only the projects whose lists name them, is refused
// 403 RESTRICTED_MEMBER, and every other person is served as before.
func (r *router) apiGithubRest(w http.ResponseWriter, req *http.Request) {
	login, ok := r.login(w, req)
	if !ok {
		return
	}
	if database := r.ctx.apiDeps.Store; database != nil {
		restricted, err := api.RestrictedMember(req.Context(), database, login)
		if err != nil {
			slog.Error("dispatch: the GitHub proxy could not read whether its caller is a restricted member", "error", err)
			writeCodeError(w, http.StatusInternalServerError, "the GitHub proxy could not read what kind of member its caller is", apicode.InternalError.Name())
			return
		}
		if restricted {
			writeCodeError(w, apicode.RestrictedMember.Status(), "the GitHub proxy is served to no restricted member", apicode.RestrictedMember.Name())
			return
		}
	}
	githubapi.ProxyREST(w, req, r.ctx.apiDeps.GitHub)
}

// login resolves the signed-in person for the browser's routes and names them in the access log.
// api.TimeSignIn adds the resolution to the request's authentication time (Background.TimeAuth).
func (r *router) login(w http.ResponseWriter, req *http.Request) (string, bool) {
	login, err := api.TimeSignIn(r.ctx.Identity, req)
	if err != nil {
		identity.WriteError(w, err)
		return "", false
	}
	accesslog.Note(req.Context(), accesslog.KindUser, login)
	return login, true
}

func signInUnconfigured(w http.ResponseWriter) {
	writeCodeError(w, http.StatusServiceUnavailable, "Google sign-in is not configured on this server (DISPATCH_SIGNIN_ISSUER, DISPATCH_SIGNIN_CLIENT_ID, DISPATCH_SIGNIN_CLIENT_SECRET, one of DISPATCH_SIGNIN_GROUP or DISPATCH_SIGNIN_DOMAIN)", "SIGNIN_UNCONFIGURED")
}

// ───── static ───────────────────────────────────────────────────────────────

// serverRoots are the path roots the server itself answers: an unmatched path under one of them
// is a real JSON 404, decided before any dashboard lookup, never the SPA shell. "/v1" is
// reserved because it is the API path typed without its "/api" prefix — an API client's mistake
// that must be answered as one.
var serverRoots = []string{"/api", "/v1", "/auth", "/ws", "/healthz"}

// unmatchedRoute is the access-log route of a request under serverRoots that no route answers.
const unmatchedRoute = "unmatched"

// assetRoots hold Vite's content-hashed build output: a file there never changes under its name,
// because a changed file is written under a new one.
var assetRoots = []string{"/assets"}

// sourceMapRoots hold the web build's hidden source maps (dist/source-maps), which the static
// handler never serves: a map is read at GET /api/v2/source-maps/{file}, by a signed-in caller,
// from the maps every build stored.
var sourceMapRoots = []string{"/source-maps"}

const (
	// pageCacheControl makes a browser revalidate a page before it runs it. A page names the
	// hashed assets of the build that wrote it, and one kept by heuristic freshness from a
	// Last-Modified would, after a deploy, ask for assets the server no longer has.
	pageCacheControl = "no-cache"
	// assetCacheControl lets a browser keep a hashed asset for a year without asking.
	assetCacheControl = "public, max-age=31536000, immutable"
)

func (r *router) staticHandler(w http.ResponseWriter, req *http.Request) {
	// Every answer here, a page, a file, a favicon or a refusal, carries nosniff, so the router
	// alone holds a browser to the type of each file it serves (cmd/dispatch sets it too).
	w.Header().Set("X-Content-Type-Options", "nosniff")
	requestedPath := req.URL.Path
	// A rooted clean holds no `..`, so every path joined under the dist directory below stays in it.
	normalized := filepath.Clean("/" + requestedPath)
	if isReservedPath(normalized, serverRoots) {
		// An unknown API path writes its access-log line too, so a client calling a route that
		// does not exist is visible beside the callers of the routes that do (writeNoRoute).
		accesslog.HandlerFunc(unmatchedRoute, writeNoRoute)(w, req)
		return
	}
	// No path of the static handler answers a source map, to any caller: a map is read at GET
	// /api/v2/source-maps/{file} alone. The dist holds source-maps/ beside assets/, and every file
	// below the dist would otherwise go to whoever asks, so /source-maps and every path below it
	// are a 404 before any file is looked for. So is every other path whose last element ends in
	// .map, in any case, before any file or the asset store is looked at: the build writes no map
	// into dist/assets, but a map left there would be published under assets/ with the build's
	// assets (dashboard.Publish) and served to anyone, from the dist or from the store, with the
	// immutable asset's Cache-Control (assetCacheControl). A page of the app is the one exception
	// (isBrowserRoute): a person's page or an issue's item can end in .map, since a login is an
	// email and .map is a domain, and the build writes no file under those paths.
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
			// A 304 keeps it, and net/http drops it from an error it answers instead (a file
			// removed after its stat), so a failure is never kept for an asset's year.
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
	// The store's key is a Postgres text parameter, which cannot carry a NUL byte or invalid UTF-8
	// (a path such as /assets/%ff.js): asking it would take a reservation and answer a store
	// failure for a name no build can hold, so such a path is a plain miss.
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

// isMissingFile reports whether os.Stat's err means no file is there: the path does not exist,
// or the path itself is one no file can have — a NUL byte in it (EINVAL), a name too long
// (ENAMETOOLONG), or a file where a directory must be (ENOTDIR). Those are a request's own
// spelling, answered as a miss; any other error (EACCES, EIO) is the filesystem failing.
func isMissingFile(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EINVAL) ||
		errors.Is(err, syscall.ENAMETOOLONG) || errors.Is(err, syscall.ENOTDIR)
}

// isRetainedAssetPath reports whether normalized names a file below an asset root: the only paths
// the asset store is asked for, never a page or an asset root itself.
func isRetainedAssetPath(normalized string) bool {
	return isReservedPath(normalized, assetRoots) && !slices.Contains(assetRoots, normalized)
}

// serveRetainedAsset answers a local asset miss — a file of another build than this process's —
// from the asset store, through the process's cache of what the store has answered (r.assets).
// It asks the store in one call for each compressed copy of the file the request accepts, best
// first, then for the file itself (acceptedAssetKeys), so a build published before it wrote copies
// costs one store call, as one that wrote them does. The cache and the read are keyed by that
// whole list, so a second request with the same list asks the store nothing. A cached object is
// served at once, with no reservation below: it is in memory whichever request holds it. On a miss
// the whole object is read under retainedAssetFetchTimeout before anything is written, so a slow
// or failed read is an uncached 502 and never a 200 carrying the immutable header; the browser's
// download of the bytes read is not bounded by that timeout. A read that instead runs out of that
// shared bound (errors.Is(err, context.DeadlineExceeded), most often because most of it was already
// spent waiting for memory-cap room) is answered the same way the cap's own refusal is, a 503, not
// a 502 store failure: the store was never actually unhealthy, only asked too late to answer in
// time.
//
// An object stays in memory until its client has read it, so the bytes misses hold at once are
// capped at maxRetainedBytesHeld. Before asking the store a miss reserves the most one object can
// hold, waiting within the same bound for earlier requests to give theirs back, so a burst of a
// stale tab's chunks is served in turn and a request that cannot reserve in time is a 503 that
// asks the store nothing. A request whose context ends because its client went away, while still
// queued for that room or while waiting for the store's answer (a navigation cancels the chunks
// still loading), logs nothing more than a debug line and writes no response, since neither the
// cap nor the store was the reason and nobody is left to answer. Once the object is read the
// request keeps only its size until its response is written or its client goes away. A request
// that stops waiting for the store's answer (its client went away, or its bound ran out) leaves
// the read running for the requests after it (readRetainedAsset), and its reservation outlives
// the request until that read ends: a client that abandons each request the moment it reaches
// the store cannot hold more store reads at once than the cap has room for.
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
	// Release reads held when the handler returns: the object's size once it is read, or nothing
	// once the reservation is handed to a read the request stopped waiting for.
	defer func() { r.retainedHeld.Release(held) }()

	answer, pending, err := r.readRetainedAsset(ctx, list, keys)
	if pending != nil {
		go func(held int64) {
			<-pending
			r.retainedHeld.Release(held)
		}(held)
		held = 0
	}
	// The read itself runs on a context no request cancels (readRetainedAsset), so a cancellation
	// is this request's own client going away.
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

// retainedAnswer is what the store answered a list of keys with: the key it held first, and the
// whole object stored under it.
type retainedAnswer struct {
	key   string
	asset []byte
}

// readRetainedAsset reads keys, joined as list, from the asset store into the cache, once however
// many requests miss that list at the same moment: the first starts the read and the rest wait for
// its answer, each within its own ctx. The read is bounded by retainedAssetFetchTimeout from its
// start and not by the first request's context, so that request's client going away fails none of
// the others. A failed read caches nothing, and the next miss asks the store again. When ctx ends
// before the read answers, it returns ctx's error and the channel the read will still answer on,
// so the caller can keep the read's reservation until it does; it returns no channel otherwise.
func (r *router) readRetainedAsset(ctx context.Context, list string, keys []string) (retainedAnswer, <-chan singleflight.Result, error) {
	read := r.assets.reads.DoChan(list, func() (any, error) {
		// A read that finished between this request's cache miss and its flight answers it.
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

// writeRetainedAsset answers a whole object the asset store holds for key, the file the browser
// asked for, in encoding, or as the file itself when encoding is empty. Its key names
// content-hashed build output, so the browser may keep it for a year. Its type is always key's:
// a compressed copy's own name would give application/octet-stream, which nosniff makes a browser
// refuse to run as a module script.
func writeRetainedAsset(w http.ResponseWriter, req *http.Request, key, encoding string, asset []byte) {
	w.Header().Set("Cache-Control", assetCacheControl)
	w.Header().Set("Content-Type", contentType(key))
	varyOnAssetEncoding(w.Header(), key)
	if encoding != "" {
		w.Header().Set("Content-Encoding", encoding)
	}
	http.ServeContent(w, req, key, time.Time{}, bytes.NewReader(asset))
}

// refuseRetainedAssetAtCap answers the shared 503 a request past its fetch bound gets, whether the
// bound ran out waiting for memory-cap room or inside the store call itself: both are the same
// "try again shortly" condition from the client's side, never a store failure to alarm an operator
// over.
func refuseRetainedAssetAtCap(w http.ResponseWriter, key string) {
	slog.Warn("dispatch: retained asset refused at the memory cap", "key", key, "cap_bytes", maxRetainedBytesHeld)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", "1")
	writeCodeError(w, http.StatusServiceUnavailable, "retained assets are at their memory cap; retry", codeAssetStoreBusy)
}

// isBrowserRoute reports whether an unmatched, non-static path should fall
// back to the SPA shell so the client router can render its own view
// (including its own not-found page). The built dashboard's asset root and
// anything that looks like a missing static asset must stay a real 404
// instead, so asset clients never get an HTML body where they expected a file.
func isBrowserRoute(normalized string) bool {
	if isReservedPath(normalized, assetRoots) {
		return false
	}
	// Issue routes carry user-controlled segments (artifact slugs, ask/comment
	// ids) that may legitimately contain a dot, so the file-extension
	// heuristic below must never apply to them. A person's page carries one
	// too, and it always holds a dot: a login is an email.
	if normalized == "/issues" || strings.HasPrefix(normalized, "/issues/") {
		return true
	}
	if strings.HasPrefix(normalized, "/people/") {
		return true
	}
	return !strings.Contains(filepath.Base(normalized), ".")
}

// isReservedPath reports whether normalized is exactly one of roots or a
// subpath of one — never a mere string-prefix match, so a root like "/api"
// does not also claim an unrelated path like "/apix".
func isReservedPath(normalized string, roots []string) bool {
	for _, root := range roots {
		if normalized == root || strings.HasPrefix(normalized, root+"/") {
			return true
		}
	}
	return false
}

// servePage serves an HTML page that the browser must revalidate, validated by its content and
// never by its modification time. The servers behind one load balancer can hold different builds
// whose pages' times say nothing about which build wrote them (a rollback serves the older file),
// so a revalidation answered by If-Modified-Since could keep one build's page in front of another
// build's assets. The page carries an ETag of its bytes and no Last-Modified, so a browser holding
// another build's page, or one cached before this, gets the page this server has. head, where
// it is not empty, goes in before the page's last </head> (the RUM configuration of the index
// shell). The page carries the page headers (setPageHeaders), set before http.ServeContent so a
// 304 keeps them too: the report-only policy of the bytes it serves, head included
// (pagePolicies), and the frame protection of the request path as the browser sent it
// (pageFramePolicy): the web app routes on that path, so the cleaned path the file lookup reads
// never chooses a page's frame protection.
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
			at = len(page) // The browser also accepts an inert script in a minimal index.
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

// pageTag is the first 16 bytes of the page's SHA-256 in lowercase hex, used on the served bytes
// for revalidation and on the compiled bytes for build identity.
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

// assetEncodings are the compressed copies the dashboard's build writes beside each JavaScript,
// CSS and SVG asset of at least 1 KiB (packages/dispatch/web/src/precompressed-assets.ts), each
// under the asset's name and its suffix, in the order Dispatch prefers them: brotli is the smaller.
var assetEncodings = []struct{ coding, suffix string }{{"br", ".br"}, {"gzip", ".gz"}}

// compressibleAsset reports whether path names a file the build writes compressed copies of:
// JavaScript, CSS or SVG, text a browser reads whole.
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

// serveAsset serves path, a file of this process's build under /assets/: as the first compressed
// copy beside it that the request accepts (acceptedAssetKeys), under path's own type, or, where
// the request accepts none or the build wrote none (a file under 1 KiB, or one that is not
// JavaScript, CSS or SVG), as serveFile serves path. Either way the answer carries the Vary a
// cache needs to keep one answer for each encoding (varyOnAssetEncoding). A copy the filesystem
// fails to open is a 500, as a failed stat of the asset itself is (staticHandler).
func serveAsset(w http.ResponseWriter, req *http.Request, path string) {
	varyOnAssetEncoding(w.Header(), path)
	keys := acceptedAssetKeys(path, req.Header.Get("Accept-Encoding"))
	// The last key is path itself, which serveFile serves.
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
			// A failure is never kept for an asset's year.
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

// varyOnAssetEncoding adds `Vary: Accept-Encoding` to the answer for asset when it is a file the
// build writes compressed copies of (compressibleAsset), so a cache between the browser and
// Dispatch keeps one answer for each encoding. The header goes by the kind of file, not by whether
// a copy exists, so a JavaScript, CSS or SVG file under 1 KiB carries it too. Any other file is
// the same bytes for every request and varies on nothing.
func varyOnAssetEncoding(header http.Header, asset string) {
	if compressibleAsset(asset) {
		header.Add("Vary", "Accept-Encoding")
	}
}

// acceptedAssetKeys lists the names a request for key, an asset, accepts, best first: for a
// compressible asset, each compressed copy the request's Accept-Encoding takes (assetEncodings),
// then key itself, always last. The key is a file path of this process's build (serveAsset) or a
// store key of another build's asset (serveRetainedAsset).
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

// assetEncodingOf is the coding of answered, one of the keys acceptedAssetKeys lists for key: the
// coding whose suffix it adds to key, or none when it is key itself.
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
		// The typeface the dashboard ships (packages/dispatch/web/src/fonts/inter).
		return "font/woff2"
	default:
		return "application/octet-stream"
	}
}

// ───── helpers ──────────────────────────────────────────────────────────────

// writeNoRoute answers the 404 a path under serverRoots that no route serves answers. A path under
// /api/v2 answers that version's no-route code and points at its own index; every other root
// answers as /api/v1 always has, and one under /api/v1 carries that version's Deprecation and Link
// to /api/v2, and Sunset while an end is set and ahead, which endAPIV1 set before the mux ran. A
// route's gate that answers as a path no route serves (googleSignInHere) writes it directly, so the
// request's one access-log line is its route's own, as every request's is.
func writeNoRoute(w http.ResponseWriter, req *http.Request) {
	code, status, hint := apicode.NotFound.V1Name(), apicode.NotFound.V1Status(), "GET /api/v1 lists every route"
	if isReservedPath(filepath.Clean("/"+req.URL.Path), apiV2Roots) {
		code, status, hint = apicode.NoRoute.Name(), apicode.NoRoute.Status(), "GET /api/v2 lists every route"
	}
	api.WriteJSON(w, status, map[string]string{
		"code":  code,
		"error": "no route for " + req.Method + " " + req.URL.Path,
		"hint":  hint,
	})
}

// googleSignInHere serves next, the sign-in's start or callback, everywhere but on a former
// address's host, at any port (hostOrigins.atFormer), where it answers the 404 a path no route
// serves answers (writeNoRoute): a sign-in started there would end at another host, and the server
// no longer serves that address.
func (r *router) googleSignInHere(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if r.ctx.hosts.atFormer(req) {
			writeNoRoute(w, req)
			return
		}
		next(w, req)
	}
}

// enforceCookieOrigin refuses an unsafe request that presents a browser's credential, a session
// cookie, unless its Origin is the origin of the request's own Host
// (hostOrigins.publicOrigin: the canonical origin or a served address), or it carries none and the
// browser says the write is same-origin: so neither another site's page nor a page on one of the
// server's addresses can write as a person signed in on another. A browser sends the credential
// with a request another site's page makes. An Authorization header usually means an agent called the route. At a
// former address's host, at any port, every such request is refused, whatever its Origin and
// Sec-Fetch-Site say (hostOrigins.atFormer): the server no longer serves that address, and a page
// there writes as no one. A document socket (opensDocumentSocket) is such a write there too, though
// its upgrade is a GET: it can carry the person's edits on the cookie, and an Authorization
// header beside the cookie does not make it an agent's here. This check refuses every such socket
// at a former address, whatever Authorization header it carries, though a broker-issued token
// beside the cookie would decide the socket in place of the cookie (api's
// refuseDocumentSocketCredential). Everywhere else it is left to the socket's own upgrade, which
// holds it to the page's origin. The RUM forward, the GitHub link start (authGitHubStart) and the
// link's completion (authGitHubComplete) likewise read only person identity, so an Authorization
// header there never skips this guard, and a link start or completion another site's page, or a
// page at another of the server's addresses, posts is refused here. A POST /api/csp-reports passes
// whatever cookie, Origin or Sec-Fetch-Site it carries, at a former address's host too: a browser
// sends a page's CSP report with or without the reader's cookie and with an Origin of its own
// choice, and the route reads no credential and writes nothing as anyone (takeCSPReports).
func (r *router) enforceCookieOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// The method and the headers are read before any cookie is parsed, as most requests are
		// safe ones that open no document socket.
		docSocket := opensDocumentSocket(req)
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

// takesCSPReport reports whether req is a CSP report, POST /api/csp-reports.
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

// sanitizeNext restricts post-login redirect targets to local paths. An
// open-redirect bug here would let a phishing site bounce victims back to
// their own page after passing through our domain.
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

// The router's own refusal codes, for the /auth routes, the dashboard's files, /api/csp-reports
// and a request that comes while the server is still starting. These refusals are outside the
// versioned API: they are this package's own and not apicode's, as SIGNIN_UNCONFIGURED,
// SIGNIN_SUPERSEDED, EVENT_HEAD_UNAVAILABLE and the dev sign-in's codes are.
const (
	// codeSigninStartFailed is a sign-in /auth/start could not open: a state cookie that could
	// not be signed.
	codeSigninStartFailed = "SIGNIN_START_FAILED"
	// codeAuthParamsInvalid is an /auth/callback that carries the issuer's error, lacks a code or
	// a state, or carries a code longer than oidc.MaxCallbackCode.
	codeAuthParamsInvalid = "AUTH_PARAMS_INVALID"
	// codeAuthStateInvalid is an /auth/callback with no state cookie, or one that does not
	// verify, has lapsed, or names another sign-in's state.
	codeAuthStateInvalid = "AUTH_STATE_INVALID"
	// codeSigninFailed is a code exchange the token endpoint answered with a 4xx, a 3xx, or a 2xx
	// that names an error or holds no token; one that meets an issuer this process has not
	// discovered, or that the endpoint could not answer (a 5xx, a 408 or a 429), is
	// SIGNIN_UNAVAILABLE (authCallback).
	codeSigninFailed = "SIGNIN_FAILED"
	// codeSigninRecordFailed is a sign-in whose person could not be recorded or read back.
	codeSigninRecordFailed = "SIGNIN_RECORD_FAILED"
	// codeSessionFailed is a session generation that could not be ensured or revoked.
	codeSessionFailed = "SESSION_FAILED"
	// codeDashboardNotBuilt is a dashboard path on a server with no dashboard build to serve.
	codeDashboardNotBuilt = "DASHBOARD_NOT_BUILT"
	// codeStaticNotFound is a file path no build holds, here or in the asset store, and every path
	// below /source-maps, which the static handler never serves (sourceMapRoots).
	codeStaticNotFound = "STATIC_NOT_FOUND"
	// codeStaticReadFailed is a dashboard file the filesystem failed to stat or read.
	codeStaticReadFailed = "STATIC_READ_FAILED"
	// codeAssetStoreUnavailable is an asset store read that failed.
	codeAssetStoreUnavailable = "ASSET_STORE_UNAVAILABLE"
	// codeAssetStoreBusy is a retained asset refused at the memory cap or past its fetch bound.
	codeAssetStoreBusy = "ASSET_STORE_BUSY"
	// codeNotReady is a request refused while the server is still starting.
	codeNotReady = "NOT_READY"
	// codeCSPReportsRateLimited is a POST /api/csp-reports whose reports the process's report
	// limit has no room for now (takeCSPReports).
	codeCSPReportsRateLimited = "CSP_REPORTS_RATE_LIMITED"
	// codeCSPReportTypeUnsupported is a POST /api/csp-reports whose Content-Type is none of
	// application/csp-report, application/json and application/reports+json.
	codeCSPReportTypeUnsupported = "CSP_REPORT_TYPE_UNSUPPORTED"
	// codeCSPReportTooLarge is a POST /api/csp-reports whose body passes 64 KiB, or holds more
	// reports than the report limit's burst, which it can never take at once.
	codeCSPReportTooLarge = "CSP_REPORT_TOO_LARGE"
	// codeCSPReportInvalid is a POST /api/csp-reports whose body does not decode as its type's
	// shape, or holds no report.
	codeCSPReportInvalid = "CSP_REPORT_INVALID"
)

// apiV2Roots is the path root of /api/v2, whose refusals the router writes under that version's
// names (writeAPIRefusal) and whose unknown paths answer NO_ROUTE.
var apiV2Roots = []string{"/api/v2"}

// RefuseWhileStarting answers an application request before the server opens its routes.
func RefuseWhileStarting(w http.ResponseWriter, _ *http.Request) {
	writeCodeError(w, http.StatusServiceUnavailable, "Dispatch is not ready to serve requests", codeNotReady)
}

func writeCodeError(w http.ResponseWriter, status int, message, code string) {
	api.WriteJSON(w, status, map[string]string{"error": message, "code": code})
}

// writeAPIRefusal answers a refusal the router writes in front of the routes with a code of the
// API's own list (apicode): under the name and status /api/v2 gives it on a path under /api/v2,
// and under /api/v1's on any other path, the /auth routes and the dashboard's among them.
func writeAPIRefusal(w http.ResponseWriter, req *http.Request, code apicode.Code, message string) {
	name, status := code.V1Name(), code.V1Status()
	if isReservedPath(filepath.Clean("/"+req.URL.Path), apiV2Roots) {
		name, status = code.Name(), code.Status()
	}
	writeCodeError(w, status, message, name)
}

// apiV1DeprecatedAt dates the Deprecation header of every /api/v1 answer (RFC 9745; R3.1 of
// dispatch://INFRA-4071/spec): 00:00Z of the day the change that added /api/v2 wrote its last
// implementing head, which its implementer sets in that round. It is a date in code because no
// build can know the day it is released: the Envoy image is built before the release job decides
// its legion-envoy version, and the server knows the commit it was built from (main's
// buildCommit), so the date can be some days before the release that carries it.
var apiV1DeprecatedAt = time.Date(2026, time.November, 28, 0, 0, 0, 0, time.UTC)

// apiV1Deprecation is the Deprecation header's value, `@` and the date's Unix seconds.
var apiV1Deprecation = "@" + strconv.FormatInt(apiV1DeprecatedAt.Unix(), 10)

// apiV1Roots is the path root of /api/v1, every path the end of /api/v1 holds (endAPIV1).
var apiV1Roots = []string{"/api/v1"}

// apiV1Index is the Link of a /api/v1 answer no route of its own names a successor for.
// It links /api/v2, which lists
// every route; a route's own answer replaces it with its successor (api's linkSuccessor).
const apiV1Index = `</api/v2>; rel="successor-version"`

// endAPIV1 holds every path under /api/v1 - a route's, an unknown one, a test hook's - to the
// version's deprecation and to its end, in front of next, which serves mux (R3.1, R3.4): each
// answer carries Deprecation and the Link to /api/v2, and, while the instant AppContext.apiV1End
// names is ahead, Sunset (RFC 8594) naming it; once it has passed (apiV1Ended), the path is
// answered 410 API_V1_ENDED, pointing to GET /api/v2 (answerAPIV1Ended), and no route runs. The
// clock is read on each request, so the end takes effect at its instant on every process with no
// restart. Every other path passes untouched.
//
// The 410 writes its access-log line, since after the end the log is where an operator sees who
// still calls /api/v1: under the route mux would have served the request by, as that route's own
// line names it, or unmatchedRoute, as the no-route answer's line does (endedRoute).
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
			accesslog.HandlerFunc(endedRoute(mux, req), r.answerAPIV1Ended)(w, req)
			return
		}
		if sunset := r.apiV1Ending.sunset; sunset != "" {
			header.Set("Sunset", sunset)
		}
		next.ServeHTTP(w, req)
	})
}

// gateAPIV1Member is the gate mount hands the API for each single read a read of several records
// runs (api.Deps.ReferenceReadGate), the hold endAPIV1 puts on that read sent alone: a read under
// /api/v1, once its end has passed (apiV1Ended), is answered the same 410 API_V1_ENDED
// (answerAPIV1Ended) and does not run; any other read runs. It writes that answer alone: no
// access-log line, since the read of several writes a member's line where one is due
// (accesslog.Member), and a member answering below 500, as this 410 does, is due none; and none of
// the version's Deprecation, Link or Sunset, since a member carries no header but Retry-After.
func (r *router) gateAPIV1Member(read http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if underAPIV1(req.URL.Path) && r.apiV1Ended() {
			r.answerAPIV1Ended(w, req)
			return
		}
		read.ServeHTTP(w, req)
	})
}

// apiV1Ending is the end of /api/v1 that AppContext.apiV1End names (at, zero for none) and what
// the router writes for it, each written once from the setting so a request formats nothing:
// sunset, the Sunset header's IMF-fixdate, which is UTC, and ended, the 410's body, which names
// the end as the setting gave it. Both are empty where no end is set.
type apiV1Ending struct {
	at     time.Time
	sunset string
	ended  map[string]string
}

// newAPIV1Ending is the ending of /api/v1 at end, zero for none.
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

// apiV1Ended reports whether /api/v1 has ended: an end is set and the router's clock, read on
// each call, stands at or past it. endAPIV1 and gateAPIV1Member decide by it alone.
func (r *router) apiV1Ended() bool {
	at := r.apiV1Ending.at
	return !at.IsZero() && !r.now().Before(at)
}

// answerAPIV1Ended writes the 410 API_V1_ENDED of a path under /api/v1 whose end has passed: the
// one answer endAPIV1 writes a request and gateAPIV1Member a member, so the two cannot differ.
func (r *router) answerAPIV1Ended(w http.ResponseWriter, _ *http.Request) {
	api.WriteJSON(w, apicode.APIV1Ended.V1Status(), r.apiV1Ending.ended)
}

// endedRoute is the access-log route of a request the end of /api/v1 answers: the path pattern of
// the route mux matches it to, which is the route its line would have named had the route run, or
// unmatchedRoute where only the catch-all matches - a path no route answers, a method its route
// does not serve. An unclean path is named by the route its cleaned path matches, the pattern
// mux.Handler answers for the redirect it would make.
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

// underAPIV1 reports whether path is /api/v1 or a path below it once cleaned, as staticHandler
// reads a path's root. A path that does not begin /api/v1 is none: one that cleans to such a path
// is unclean, and the mux redirects it to the clean path, which this then holds.
func underAPIV1(path string) bool {
	return strings.HasPrefix(path, "/api/v1") && isReservedPath(filepath.Clean(path), apiV1Roots)
}

// writeSignInRefusedPage answers the sign-in callback, a top-level browser navigation back from
// the issuer where JSON would be unreadable, for a person the issuer vouched for but Dispatch does
// not admit, with the reason: one outside the group or the domain, or whose email Google has not
// verified, each named by email; a Google sign-in that carries no email; or a sign-in that names
// nobody by email. The page carries the page headers (setPageHeaders): it holds no script, so its
// report-only policy names no hash source (unscriptedPagePolicy), and no site may frame it.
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
