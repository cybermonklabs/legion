package api

import (
	"cmp"
	"context"
	apicontext "context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchsettings/roles"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/acpview"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	apiaccess2 "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	apichecks "github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	apiconversations "github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	apidelivery2 "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	apidocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/github"
	apigithub "github.com/sjawhar/envoy/internal/dispatch/api/github"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	apigoing2 "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	apigraph "github.com/sjawhar/envoy/internal/dispatch/api/graph"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	apiissues2 "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	apilegion "github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	apiusecases "github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/poolguard"
)

// DepsInput contains raw boot values used to construct API dependencies. A module's new field goes
// in its part, in deps_<module>.go.
type DepsInput struct {
	Store *store.Store
	// Requests is Deps.Requests. It is Store where the caller names none.
	Requests *store.Store
	Identity identity.Identity
	// IdentityCache is the process's one identity cache, which the caller also gives each
	// identity it builds (cmd/dispatch's requestIdentityFor), so a sign-in's entries and a
	// personal token's live in one cache and every writer that ends a credential drops its entry
	// there. Nil builds one on Clock, which only this server's personal tokens then use.
	IdentityCache *identity.Cache
	AgentTokens   *auth.SharedAgentTokens
	ServerURL     string
	// ServedOrigins are the other addresses the server serves beside ServerURL
	// (DISPATCH_SERVED_ORIGINS), and FormerOrigins the addresses it served before
	// (DISPATCH_FORMER_ORIGINS): Deps.Origins reads dashboard URLs of both, so a link written at a
	// former address keeps its target. Which address a request is answered at is the router's.
	ServedOrigins []string
	FormerOrigins []string
	// WhoamiOrigins is the router's list of the origins GET /api/v1/whoami and GET /api/v2/me name;
	// see Deps.WhoamiOrigins.
	WhoamiOrigins       []string
	PushPublicKey       string
	PushEndpointOrigins []string
	EnvoyURL            string
	EnvoyDirectory      func(*envoy.Client) envoy.Directory
	AgentRelay          acpview.Dial
	// EnvoyToken is the bearer the listener client sends (cmd/dispatch: ENVOY_TOKEN); empty sends
	// none.
	EnvoyToken string
	// EnvoyAccountTokenFile is the file holding Dispatch's own projected service-account token for
	// the listener's audience (cmd/dispatch: ENVOY_ACCOUNT_TOKEN_FILE), which every listener call
	// presents in EnvoyToken's place (envoy.WithAccountTokenFile); empty presents
	// EnvoyToken. It is the one credential the listener takes a send's source dispatch and role
	// mark, and the post a role publish delivers, from.
	EnvoyAccountTokenFile string
	// EnvoyGoogleAudience is the audience of the identity token the metadata server mints for
	// Dispatch's Google Cloud machine (cmd/dispatch: ENVOY_ACCOUNT_GOOGLE_AUDIENCE), which every
	// listener call presents in EnvoyToken's place (envoy.WithGoogleIdentity); empty presents none.
	// With neither it nor EnvoyAccountTokenFile, Dispatch presents no identity and refuses every
	// send and every publish for a role (envoy.ErrNoListenerIdentity): every send carries the
	// source dispatch, which the listener takes from Dispatch's identity alone, and a publish for a
	// role no live session holds whose project answers carries that source and the post it
	// delivers, so the listener keeps it and tells Dispatch the end of its copy's hour
	// (publishForRole).
	EnvoyGoogleAudience string
	// EnvoyTimeout replaces the listener client's window. Zero keeps the client's own default;
	// a test exercising a receipt timeout sets a short one rather than waiting that out.
	EnvoyTimeout time.Duration
	// EnvoyCallDeadline ends every listener call at its moment, or at no moment, in place of the
	// client's window and EnvoyTimeout (envoy.WithCallDeadline); a call's own context still ends it
	// first. The zero value keeps the window. Only a test sets it: one that holds a call at its
	// stand-in listener until a fact it waits on gives its own give-up (testwait.GiveUpAt).
	EnvoyCallDeadline clock.Deadline
	// Docs is the document service the API serves documents through, and NewDeps refuses an input
	// without one. Its caller builds it (docs.New; cmd/dispatch's newDocumentService) and shuts it
	// down (docs.Service.Shutdown) once the server is done with it. NewDeps builds none of its own:
	// nothing would hold a service it built to shut it down, and that service's compaction worker
	// (startCompactionQueue) would run for the rest of the process.
	Docs docs.API
	// RewriteDefine is Rewrite and Define; nil is none. See Deps.RewriteDefine.
	RewriteDefine            *core.RewriteDefine
	AskCompare               *core.AskCompare
	Events                   *events.Broker
	ResolveWriteDestinations core.WriteDestinationResolver
	// Files is the uploaded-file store; nil keeps files in Postgres. See Deps.Files.
	Files files.Store

	// TestHooks is the test hooks' switch; see Deps.TestHooks.
	TestHooks core.TestHooks
	// LargeFileStorage is DISPATCH_LARGE_FILE_STORAGE. See Deps.LargeFileStorage.
	LargeFileStorage string
	// InvocationsDeclared is DISPATCH_INVOCATIONS. See Deps.InvocationsDeclared.
	InvocationsDeclared bool
	// Notices is the process's one shared LISTEN hub, on which register registers the relay's
	// settle notices a waiting request reads (delivery_intent_wait.go); see Deps.Notices. Its
	// caller runs the hub after it builds the server, since a hub takes no registration once it
	// runs (pglisten.Hub).
	Notices *pglisten.Hub
	// CredentialCheck replaces how often document and live sockets resolve their caller again,
	// and how old a write's resolution may be after a late body, GitHub read or archive check
	// (Deps.CredentialCheck). Zero keeps one second; only a test process sets another
	// (cmd/dispatch: DISPATCH_TEST_CREDENTIAL_CHECK, in dispatchd-test).
	CredentialCheck time.Duration
	// RouteRosterTTL replaces the five seconds a stored listener answer serves issue reads and
	// agents lists; see Deps.RouteRosterTTL.
	RouteRosterTTL time.Duration
	// ListenerTakeoverWindow replaces the twelve-second listener take-over window; see
	// Deps.ListenerTakeoverWindow.
	ListenerTakeoverWindow time.Duration
	// DefineBound replaces the 150-second bound of one Define; see Deps.DefineBound.
	DefineBound time.Duration
	// HorizonStallAfter and HorizonWarnEvery replace the five-second stall threshold and the
	// thirty-second repeat of every event-horizon warning; see Deps.HorizonStallAfter.
	HorizonStallAfter time.Duration
	HorizonWarnEvery  time.Duration
	// Metrics is the process's metrics registry; see Deps.Metrics.
	Metrics *metrics.Registry
	// Shares is the process's ledger of each caller's database time; see Deps.Shares.
	Shares *accesslog.Shares
	// DashboardEntry is this process's dashboard entry chunk; see Deps.DashboardEntry.
	DashboardEntry string
	// BuildCommit is the commit this process was built from; see Deps.BuildCommit.
	BuildCommit string
	// DashboardAssets is the store of every dashboard build's files; see Deps.DashboardAssets.
	DashboardAssets core.DashboardAssets
	// Clock is the clock the API's timers and the listener client's window run on, and the deploy
	// routes' and every agent-state cutoff's now; see Deps.Clock. Nil is clock.Real().
	Clock clock.Clock
	// Telemetry reads the event store's views; nil reads none. See Deps.Telemetry.
	Telemetry *telemetry.Reader
	// Logger is where the server writes its lines; see Deps.Logger. Nil is the default logger as
	// it is at each line.
	Logger *slog.Logger
	apichecks.ChecksDepsInput
	apiissues2.IssuesDepsInput
	apidelivery2.DeploysDepsInput
	apidocuments.DocumentsDepsInput
	search.SearchDepsInput
	apigoing2.GoingDepsInput
	apigithub.GitHubDepsInput
	apidelivery2.DeliveryDepsInput
	apiaccess2.IdentityDepsInput
	apiaccess2.AgentsDepsInput
	apiconversations.PostsDepsInput
	apiaccess2.ProjectsDepsInput
	apigraph.GraphDepsInput
}

// NewDeps parses boot configuration once and returns API dependencies. It refuses an input with
// no document service (DepsInput.Docs).
func NewDeps(input DepsInput) (core.Deps, error) {
	issues, err := apiissues2.NewIssuesDeps(input.IssuesDepsInput)
	if err != nil {
		return core.Deps{}, err
	}
	if input.Docs == nil {
		return core.Deps{}, errors.New("api.NewDeps: Docs is required: the caller builds the document service and shuts it down once its server is done with it")
	}
	// The API reads links against this one list of origins, and so does the form of The Spec that
	// NewDeps builds where input.SpecForm is nil. A form the caller passes (DepsInput.SpecForm)
	// reads the list it was built with. The main of cmd/dispatch passes one, which it builds from
	// the document service's own list.
	origins := text.ServerOrigins(input.ServerURL, input.ServedOrigins, input.FormerOrigins)
	var pushCanonicalOrigin string
	if u, err := url.Parse(input.ServerURL); err == nil && u.Scheme != "" && u.Host != "" {
		pushCanonicalOrigin = u.Scheme + "://" + u.Host
	}
	documents, err := apidocuments.NewDocumentsDeps(input.DocumentsDepsInput, origins, input.Docs)
	if err != nil {
		return core.Deps{}, err
	}
	if input.Events == nil {
		input.Events = events.NewBroker()
	}
	var directory envoy.Directory
	if envoyURL := strings.TrimSpace(input.EnvoyURL); envoyURL != "" {
		options := []envoy.Option{envoy.WithToken(input.EnvoyToken), envoy.WithSessionCopyForm(input.PostsDepsInput.SessionCopyForm),
			envoy.WithCallDeadline(input.EnvoyCallDeadline)}
		if input.EnvoyAccountTokenFile != "" {
			options = append(options, envoy.WithAccountTokenFile(input.EnvoyAccountTokenFile))
		}
		if input.EnvoyGoogleAudience != "" {
			options = append(options, envoy.WithGoogleIdentity(input.EnvoyGoogleAudience))
		}
		if input.EnvoyTimeout > 0 {
			options = append(options, envoy.WithTimeout(input.EnvoyTimeout))
		}
		if input.Clock != nil {
			options = append(options, envoy.WithClock(input.Clock))
		}
		client := envoy.New(envoyURL, options...)
		directory = client
		if input.EnvoyDirectory != nil {
			directory = input.EnvoyDirectory(client)
		}
	}
	agents := core.AgentsDeps(input.AgentsDepsInput)
	if directory != nil && input.AgentRelay != nil {
		clk := cmp.Or(input.Clock, clock.Real())
		agents.AgentStream = acpview.New(acpview.OverRelay(input.AgentRelay, directory, clk), agents.AgentStream, clk)
	}
	gitHub, err := apigithub.NewGitHubDeps(input.GitHubDepsInput, input.Store)
	if err != nil {
		return core.Deps{}, err
	}
	identityPart := apiaccess.NewIdentityDeps(input.IdentityDepsInput)
	check := cmp.Or(input.CredentialCheck, apiaccess.DefaultCredentialCheck)
	identityCache := input.IdentityCache
	if identityCache == nil {
		identityCache = identity.NewCache(input.Clock)
	}
	deps := core.Deps{
		Store:                    input.Store,
		Requests:                 input.Requests,
		Identity:                 input.Identity,
		IdentityCache:            identityCache,
		AgentTokens:              input.AgentTokens,
		ChecksDeps:               core.ChecksDeps(input.ChecksDepsInput),
		ProjectsDeps:             core.ProjectsDeps(input.ProjectsDepsInput),
		IssuesDeps:               issues,
		DocumentsDeps:            documents,
		Origins:                  origins,
		WhoamiOrigins:            input.WhoamiOrigins,
		PushPublicKey:            input.PushPublicKey,
		PushEndpointOrigins:      input.PushEndpointOrigins,
		PushCanonicalOrigin:      pushCanonicalOrigin,
		PushFormerOrigins:        input.FormerOrigins,
		Docs:                     input.Docs,
		Embedder:                 input.Embedder,
		SearchDeps:               search.NewSearchDeps(input.SearchDepsInput),
		GoingDeps:                core.GoingDeps(input.GoingDepsInput),
		RewriteDefine:            input.RewriteDefine,
		AskCompare:               input.AskCompare,
		Envoy:                    directory,
		Events:                   input.Events,
		ResolveWriteDestinations: input.ResolveWriteDestinations,
		GithubDeps:               gitHub,
		ArchitectureDeps:         apichecks.NewArchitectureDeps(input.Store, gitHub.GitHub, input.Events, input.BuildCommit),
		DeliveryDeps:             apidelivery2.NewDeliveryDeps(input.DeliveryDepsInput),
		IdentityDeps:             identityPart,
		AgentsDeps:               agents,
		PostsDeps:                core.PostsDeps(input.PostsDepsInput),
		DeploysDeps:              core.DeploysDeps(input.DeploysDepsInput),
		Files:                    input.Files,
		LargeFileStorage:         input.LargeFileStorage,
		TestHooks:                input.TestHooks,
		InvocationsDeclared:      input.InvocationsDeclared,
		Notices:                  input.Notices,
		CredentialCheck:          check,
		RouteRosterTTL:           input.RouteRosterTTL,
		ListenerTakeoverWindow:   input.ListenerTakeoverWindow,
		DefineBound:              input.DefineBound,
		HorizonStallAfter:        input.HorizonStallAfter,
		HorizonWarnEvery:         input.HorizonWarnEvery,
		Metrics:                  input.Metrics,
		TreeLocks:                issuekit.RegisterTreeLockSeries(input.Metrics),
		Shares:                   input.Shares,
		DashboardEntry:           input.DashboardEntry,
		BuildCommit:              input.BuildCommit,
		GraphDeps:                core.GraphDeps(input.GraphDepsInput),
		DashboardAssets:          input.DashboardAssets,
		Clock:                    input.Clock,
		CheckInClockHook:         core.CheckInClockOf(input.Clock),
		Telemetry:                input.Telemetry,
		Logger:                   input.Logger,
	}
	deps.SetMergeBot(input.Store)
	return deps, nil
}

// RouteMux is what Register mounts the routes on: an *http.ServeMux in a server, and in tests a
// routing.RecordingMux, which also keeps the pattern of each. A write mounted beside the table runs
// outside keyedWrites.
type RouteMux interface {
	Handle(pattern string, handler http.Handler)
	HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request))
}

// Register mounts the routes of Deps.ProcessRoles on mux. Each native-workspace route is
// declared in a file of its own, route_<path>+<method>.go (routeDecl in routes_table.go for
// /api/v1, and routeRow via declareRow for /api/v2, routes_versions.go); the same table answers
// GET /api/v1 and GET /api/v2, each with the routes of its own version.
//
// Every route is marked so the shared pool can refuse a second connection to a handler that
// already holds one of its transactions (poolguard.ErrNestedAcquire): one caller, one connection is
// what keeps the pool from deadlocking, and a handler that breaks it fails here instead of in
// production.
//
// Every route refuses a path or query parameter holding U+0000 or a byte that is not UTF-8 before
// its handler runs (refuseUnstorableParameters), as core.DecodeJSON refuses a U+0000 in a body.
//
// Of the routes not declared with NoRequestKey, every POST and PATCH route, and every PUT and
// DELETE route the rules of /api/v2 bind (apiRoute.V2Bound: neither a test hook nor a row marked
// Undecoded), takes an Idempotency-Key, and a repeat under one is answered from the key
// rather than run again (keyedWrites, keyedMethod, request_keys.go). Every write route - a POST,
// PATCH, PUT or DELETE - that names its presser in Dispatch-Login runs only as that person
// (refuseChangedLogin).
//
// Every route apiRoute.decoded names - a routeRow's mount outside the INFRA-979 tree, at /api/v2
// and, for a row served in both versions, at /api/v1 too - reads its query and its body through
// one decoder, from the types its row declares, and holds each value its row gives an authority to
// that authority before its handler runs (decode_v2.go, authorities_v2.go).
//
// Every route outside the read class (routeDecl.Read) but the caller-introspection routes,
// and GET /ws/live, answers a read-only token 403 READ_ONLY_TOKEN. A read-only token that carries a
// cut is answered as of its cut on every row of kind answers (asOfGate); GET /api/v1/whoami and
// GET /api/v2/me name its cut, caller-introspection routes answer with no cut, and the reads of
// several records leave each member's route to answer the token. Every other read and GET
// /ws/live answer it 403 AS_OF_TOKEN_NOT_SERVED. Every route that states neither
// ResultsScope (RouteRow.ResultsScope) nor CallerIntrospection
// answers a results token 403 RESULTS_ONLY_TOKEN, and every route that the approve list does not
// name (apiRoute.ApproveOnly) and that states no CallerIntrospection an approve-only token 403
// APPROVE_ONLY_TOKEN. These refusals come before anything else the route does
// (refuseLimitedToken). GET /ws/doc/{room} answers each of those broker-issued tokens as GET
// /ws/live does, admits a personal token that holds person, a read-only one included, and
// refuses one that holds no person (refuseDocumentSocketCredential).
//
// The server holds the delivery hub (LEGION-690), which starts its goroutines on the first
// subscription and runs them until lifetime ends, and mounts GET /ws/live beside the document
// websocket. Both run under DecideBrokerToken. The document socket separately restricts the
// credentials it admits (DocumentSocketHandler). The server also holds the event stream relay,
// which every events subscription reads and which starts on the first of them, also on lifetime.
// Deps.Notices wakes it. lifetime is the process's own context, cancelled when the server is
// shutting down (server.lifetime says what else it ends).
// With Deps.TestHooks on and a Store, the server also holds the test hooks' listening
// connection (test_hooks_fanout.go), started here, also on lifetime. The returned Background's
// Stop and Wait are shutdown's one stop and one join of the work the server counts (Background
// says when shutdown calls each).
//
// Register panics when lifetime is nil: the hub, the relay and the test hooks' listener would run
// on no context that ever ends, so they would outlive the process's shutdown, or the test that
// built the server, and the returned wait would block for ever once an events subscription had
// started the relay, or at once under the test hooks.
func Register(mux RouteMux, lifetime context.Context, deps core.Deps) Background {
	return register(mux, lifetime, deps).background()
}

// background is the Background of s, which Register answers.
func (s *server) background() Background {
	return Background{
		Wait:                      s.waitBackground,
		Stop:                      s.stopAdmission,
		Running:                   s.running,
		ListenAgent:               (&apigoing.Server{Server: s.Server}).ListenAgentAtItsDirectory,
		ArmExit:                   s.NatsExit.Arm,
		SettleDeliveries:          (&conversations.Server{Server: s.Server}).SettleOwedDeliveries,
		EventHead:                 (&apiaccess.Server{Server: s.Server}).EventFeedHead,
		PageLogin:                 (&apiaccess.Server{Server: s.Server}).PageLogin,
		EventHorizon:              s.Horizon,
		RunRankOrders:             (&apiissues.Server{Server: s.Server}).RunRankOrders,
		RunCheckStates:            (&apidelivery.Server{Server: s.Server}).RunCheckStates,
		PostSystemMessage:         (&conversations.Server{Server: s.Server}).PostSystemMessage,
		OwnSubjectEvents:          s.OwnSubjectEvents,
		Undelivered:               undeliveredWriter{server: s},
		RelayIntent:               (&conversations.Server{Server: s.Server}).RelayIntent,
		TimeAuth:                  requestkit.Of(s.Server).TimeAuth,
		SourceMap:                 s.routeHandler(platform.SourceMapRoute(s.Server)),
		AskAtCommit:               apiusecases.Of(s.Server).AskAtLinkCommit,
		RunGitHubSnippetEvictions: (&github.Server{Server: s.Server}).RunGitHubSnippetEvictions,
		PrepareOpenAPI:            s.prepareOpenAPI,
		WrapWriteMount:            s.wrapWriteMount,
		RunChangePlanner: func(ctx context.Context) {
			s.Detached.Go(func() { apigoing.Of(s.Server).RunChangePlanner(ctx) })
		},
		DeclaredRoutes: s.declared,
		Mux:            s.mux,
		Server:         s.Server,
		Chain:          s.operationChain,
		Request:        s.requestValue,
		WarmCommentLists: func() {
			s.Detached.Go(func() {
				(&conversations.Server{Server: s.Server}).WarmCommentLists(s.Lifetime, conversations.CommentListWarm)
			})
		},
		StartHorizonObserver:     (&platform.Server{Server: s.Server}).StartHorizonObserver,
		StartSocketAccessRefresh: apiaccess.Of(s.Server).StartSocketAccessRefresh,
	}
}

// Background is the work a registered server does beside answering its requests, for the process
// that serves it to drive, and what the operations of modules are mounted with in a process with
// the api role. They register on Mux, so that a going run reaches an operation as it reaches a row
// of the table. Chain is the layers that each row of the table has, around the handler that Huma's
// policy layer gives, for the operation of facts at the version served, which the composition that
// the server registered with holds. Request is what the handler of an operation reads of r.
// DeclaredRoutes is the address of each route of the server, those operations among them, and of each
// route that Dispatch mounts beside them.
//
// Shutdown calls ArmExit first, lets HTTP drain, then calls Stop, which refuses new work, then Wait,
// which joins the work in flight, and closes the pools last.
type Background struct {
	Wait    func()
	Stop    func()
	Running func() map[string]int
	// ListenAgent binds the private socket the worker supervisor uses.
	ListenAgent func(runtime string) (*apigoing.AgentListener, error)
	ArmExit     func(time.Time)
	// SettleDeliveries is one pass of the delivery sweep (settleOwedDeliveries): it settles the
	// owed attempts nothing can send any more and sends none, since the outbox's relay sends every
	// delivery. RunDeliveryResume runs it under a lease of its own.
	SettleDeliveries func(context.Context) error
	// EventHead is the event_head GET /auth/whoami answers (eventFeedHead): an id at or below which
	// every event is already final, which a page resumes its first events subscription from.
	EventHead func(context.Context) (int64, error)
	// PageLogin is the person GET /auth/whoami answers, as the page's admission resolves the
	// request's credential (pageLogin): the sign-in, or the credential its Authorization header
	// presents, which must act for a person. signIn says the credential is the browser's sign-in.
	// A refusal is written, and ok is false. Only a missing sign-in can include formerHostOrigins.
	PageLogin func(w http.ResponseWriter, r *http.Request, formerHostOrigins []string) (login string, signIn, ok bool)
	// EventHorizon answers the server's one events.Horizon (core.Server.Horizon),
	// built on the first call: the safe horizon every reader that pages the event log by a global
	// id cursor reads up to. The suggestion outcome sweep takes it (RunSuggestionOutcomeSweep) so
	// it trails that horizon as the live event feed does, rather than observing on a Horizon of
	// its own: one per process is what lets its readers share an observation. Only a server
	// registered with a Store has an event log to answer for.
	EventHorizon func() *events.Horizon
	// WrapWriteMount serves handler as every write of the route table is served: it runs again after a
	// conflict in Postgres that stored nothing (writeAttempts). A write mounted beside the table takes
	// it, and says with AnswersConflict which error it answers. The WRITE_CONFLICT that ends its attempts
	// tells the person to do what remedy says: SendAgain where the same request can still work.
	WrapWriteMount func(method, pattern, remedy string, handler http.HandlerFunc) http.HandlerFunc
	RunRankOrders  func(context.Context, <-chan struct{})
	// RunCheckStates is the check states settler's loop (RunCheckStates, api/delivery/check_states.go), which
	// each process whose roles include worker runs on its own reservation of the lease pool and its
	// listener hub's wake on CheckStatesOwedChannel, until ctx ends: it publishes one
	// check.state_changed event for each change of the state of a `before_merge` check at an open
	// head, or at a head an open pull request has left, and of the results or the failed CI runs
	// that the state names.
	RunCheckStates func(ctx context.Context, leases duty.Leases, wake <-chan struct{})
	// PostSystemMessage posts message on its issue under its own id (model.SystemMessage) as a
	// comment written by actor, a system actor of Dispatch's own, through the writer by which an
	// issue write leaves a comment (postSystemMessage, queueIssueCommentAs), and answers the
	// comment's id; a post made again under the same id writes no second comment. Dispatch's outbox
	// posts the note about the events that an older build noted as undelivered to a role with it
	// (internal/dispatch/outbox, postUndeliveredNotes).
	PostSystemMessage func(ctx context.Context, actor model.Actor, message model.SystemMessage) (string, error)

	OwnSubjectEvents func(ctx context.Context, events []model.Event) (map[int64]model.Event, error)
	// Undelivered queues the comment about end, a send to a role that ended undelivered in tx, a
	// transaction that the caller opened (queueUndelivered). It locks the issue or the document that
	// the comment goes to, and the caller commits tx through the model.CommitComment it answers, so
	// the end and its comment are stored together or not at all. It answers nil where no comment
	// tells of the end, and the caller then commits tx itself: where the post, its mention or its
	// document is gone, or another attempt of it for the role is on its way or arrived, and, with one
	// Error line, where the event's row or its document is gone or the event is of neither an issue
	// nor a document. The relay calls it for the posts it ends, and Dispatch's outbox for the ends it
	// writes (outbox.Deps.Undelivered).
	Undelivered rolesend.UndeliveredWriter
	// RelayIntent relays one delivery intent (model.DeliveryIntent) that a write of this API
	// committed: it sends the intent's post to its addressee through the Envoy listener, and
	// settles the intent and its attempt on the answer in a transaction whose last statement before
	// its commit is the fence's lock of the outbox's publisher hold. The outbox calls it for each
	// intent it relays, with the intent's turn on its chain (outbox.Deps.Intents).
	RelayIntent model.RelayFunc
	// TimeAuth wraps a handler mounted beside the API route table that resolves a caller (the
	// /auth routes that resolve one, the RUM forward and the GitHub proxy) so each request carries
	// an authentication-time accumulator observed once the handler
	// returns, on the server's envoy_dispatch_auth_duration_seconds histogram (TimeAuth). A
	// request whose handler neither resolves a credential (TimeSignIn) nor names the one it
	// refuses (NameCredential) records nothing.
	TimeAuth func(http.HandlerFunc) http.HandlerFunc
	// SourceMap answers the requests that platform.NamesSourceMap accepts, behind the gates of an API read.
	SourceMap   http.HandlerFunc
	AskAtCommit func(ctx context.Context, w http.ResponseWriter, aboutToResolve *http.Request) context.Context
	// RunGitHubSnippetEvictions removes the GitHub snippet route's hot copies of each repository
	// whose durable invalidation generation moved, on each signal of wake, until ctx ends
	// (runGitHubSnippetEvictions). cmd/dispatch gives it the shared listener's wake on
	// github.AuthorityChannel.
	RunGitHubSnippetEvictions func(ctx context.Context, wake <-chan struct{})
	// PrepareOpenAPI renders and caches the documents of /api/v2 and /api/internal before serving starts.
	// A server that does not call it waits to render until the first document request.
	PrepareOpenAPI func() error
	// RunChangePlanner starts planning the queued command-bar runs and carrying out the approved
	// ones, until ctx ends (going.Server.RunChangePlanner). Wait joins it.
	RunChangePlanner func(ctx context.Context)
	// WarmCommentLists starts the paced build of the comment lists a starting process keeps for
	// readers (warmCommentLists). The process calls it once, as it starts serving.
	WarmCommentLists func()
	DeclaredRoutes   []MountedRoute
	Mux              RouteMux
	// Server is the server itself, for the operations whose handlers are still in a package under api.
	Server  *core.Server
	Chain   func(facts routing.OperationFacts) func(http.Handler) http.Handler
	Request func(r *http.Request) *routing.Request
	// StartHorizonObserver registers the gauge of the safe horizon's lag and starts the loop that
	// observes the horizon for it, which ends with the server's lifetime (startHorizonObserver).
	// Only a process whose roles open the horizon's pool calls it, once, on a server registered
	// with a Store and a metrics registry.
	StartHorizonObserver func()
	// StartSocketAccessRefresh starts the loop that asks, every socketAccessRefreshInterval while a
	// live socket is open, whether anything is restricted. Where something was at the check before, it
	// has each socket read its reader again before it asks, so a check that gets no answer holds
	// nothing up, and where the answer changed, it does so after it. It ends with the server's
	// lifetime. Each process that serves live sockets calls it once, on a server registered with a
	// Store.
	StartSocketAccessRefresh func()
}

func (s *server) stopAdmission() {
	s.joinRelay()
	for _, counted := range s.backgroundKinds() {
		counted.work.Stop()
	}
}

func (s *server) joinRelay() { s.RelayJoin.Go(s.EventRelay.Wait) }

func (s *server) waitBackground() {
	s.joinRelay()
	kinds := s.backgroundKinds()
	var passed []any
	for _, counted := range kinds {
		if !counted.passable || counted.work.WaitContext(s.NatsExit.Ctx) == nil {
			continue
		}
		if count := counted.work.Running(); count != 0 {
			passed = append(passed, counted.kind, count)
		}
	}
	if len(passed) != 0 {
		s.Log().Warn(backgroundExitWarning, passed...)
	}
	for _, counted := range kinds {
		if !counted.passable {
			counted.work.Wait()
		}
	}
}

const backgroundExitWarning = "dispatch: stopped waiting for agent-stream work at the exit deadline"

type countedWork struct {
	kind     string
	work     *duty.Work
	passable bool
}

func (s *server) backgroundKinds() []countedWork {
	kinds := []countedWork{
		{kind: "listeners", work: &s.AgentListeners},
		{kind: "detached", work: &s.Detached},
		{kind: "sockets", work: &s.LiveSockets.Serving},
		{kind: "socket_handlers", work: &s.SocketHandlers},
		{kind: "subscriptions", work: &s.Subscriptions},
		{kind: "agent_subscriptions", work: &s.AgentSubscriptions, passable: true},
		{kind: "interrupts", work: &s.AgentInterrupts, passable: true},
		{kind: "hub", work: &s.DeliveryHub.Running},
		{kind: "relay", work: &s.RelayJoin},
		{kind: "fetches", work: &s.GithubSnippets.Running},
		{kind: "workers", work: &s.ReadWork},
		{kind: "horizon", work: &s.HorizonObserver},
		{kind: "socket_access", work: &s.SocketAccessRefresh},
	}
	return append(kinds, s.testHookKinds()...)
}

func (s *server) running() map[string]int {
	counts := map[string]int{}
	for _, counted := range s.backgroundKinds() {
		if count := counted.work.Running(); count != 0 {
			counts[counted.kind] = count
		}
	}
	return counts
}

// register is Register, answering the server it mounted, whose delivery hub and event stream
// relay a test waits out before its database closes. It is also called with an empty Deps, so it
// must stay cheap and must not dial or read the nil Store: whatever reaches the database or the
// network starts later, from a handler, the relay's first subscriber or the hub's, or on a
// goroutine of its own, as the event log's boot mark does (TakeBootMark), for a server that has a
// Store. The test hooks' listener is one of those: it needs Deps.TestHooks on and a Store and
// dials on a goroutine of its own, since a process has to be listening before another process
// calls a hook.
func register(mux RouteMux, lifetime context.Context, deps core.Deps) *server {
	return registerWith(mux, lifetime, deps, core.PackageRegistries())
}

func registerWith(mux RouteMux, lifetime context.Context, deps core.Deps, registries core.RouteRegistries) *server {
	if lifetime == nil {
		panic("api.Register: the lifetime parameter is required: it is the context that ends the delivery hub, the event stream relay and every live socket (a test passes t.Context())")
	}
	if splitting := requestkit.IndexesSplittingReaders(store.MeaningGraphKinds, searchkit.SearchRowNodeKinds, graphstore.Visibilities(), requestkit.RowVisibilityAdmitted); len(splitting) > 0 {
		panic("api.Register: the search indexes would hold rows that only some readers of their project may read: " + strings.Join(splitting, "; "))
	}
	deps.Requests = cmp.Or(deps.Requests, deps.Store)
	set := deps.ProcessRoles
	if set == 0 {
		set = roles.All
	}
	memory := memorybudget.Limit()
	s := &server{Server: &core.Server{
		Deps: deps, Lifetime: lifetime, Telemetry: deps.Telemetry,
		ListAnswers:  requestkit.NewListAnswerCache(memorybudget.Share(memory, requestkit.ListAnswerCacheBytes, memorybudget.Ceiling)),
		CommentLists: apiconversations.NewCommentLists(memory),
		Rosters: core.RosterCache{
			Ttl: cmp.Or(deps.RouteRosterTTL, core.RouteRosterTTL), SilenceTTL: core.RouteRosterSilenceTTL,
		},
		ServerRouteState: core.ServerRouteState{RouteRegistries: registries},
	}}
	apigoing2.RegisterGoingRunEvents(s.Server, deps)
	s.BrokerTokenCheck = (&apiaccess.Server{Server: s.Server}).BrokerTokenStillLive
	s.NearestAsks = searchkit.NewNearestAsks(s.Server)
	s.NameSteps = apiusecases.Of(s.Server).WithOtherInvocationSteps
	apiissues2.RegisterIssueMapsState(s.Server)
	apigraph.RegisterQuestionsState(s.Server, deps)
	apidelivery2.RegisterCheckStatesState(s.Server)
	s.NatsExit.Ctx, s.NatsExit.Expire = context.WithCancel(context.Background())
	s.GithubSnippets.Exit = s.NatsExit.Ctx
	s.SourceMapReads = semaphore.NewWeighted(platform.MaxSourceMapReads)
	search.RegisterSearchState(s.Server, deps)
	s.LiveKinds = map[string]core.LiveKind{
		apiaccess.LiveEventsView: {Resumes: true, Start: (&apiaccess.Server{Server: s.Server}).StartEventsView},
		apiaccess.LiveAgentView:  {Start: (&apiaccess.Server{Server: s.Server}).StartAgentView},
	}
	s.EscapeNoticeParties = text.EscapeNoticeParties
	if set.Has(roles.API) {
		requestkit.Of(s.Server).TakeBootMark()
	}
	s.EventRelay = requestkit.NewEventStreamRelay(s.Server, lifetime)
	// The relay's settle notices the waiting requests of this process read (R5,
	// delivery_intent_wait.go): one handler for the channel the relay's settle notifies and one
	// callback for each new connection of the hub, registered here, before cmd/dispatch runs the
	// hub - a registration made after Run panics (pglisten.Hub). Neither blocks: each signals the
	// waiters it names and returns.
	if deps.Notices != nil {
		s.SettleNotices = requestkit.NewSettleNotices()
		deps.Notices.Handle(model.DeliverySettledChannel, s.SettleNotices.Settled)
		deps.Notices.OnConnected(s.SettleNotices.Connected)
		invalidate := func(string) { s.SocketAccess.Invalidate() }
		deps.Notices.Handle(store.AccessChangedChannel, invalidate)
		s.AccessWake = deps.Notices.Wake(store.AccessChangedChannel)
		// A tie any process writes may make a session another person's, so the sessions this
		// process remembers tying are tied again on their next proof (sessionRecords).
		deps.Notices.Handle(events.SessionAccessChannel, func(string) {
			s.SocketAccess.Invalidate()
			s.SessionRecords.Forget()
		})
		deps.Notices.OnConnected(s.SocketAccess.Invalidate)
		deps.Notices.OnConnected(s.SessionRecords.Forget)
	}
	s.LegionFenceChecks, s.LegionFenceRaises = requestkit.RegisterLegionFenceMetrics(deps.Metrics)
	s.wireDeliveryCommitHook()
	apidocuments.RegisterDocumentsState(s.Server, deps)
	s.AuthSeconds = requestkit.RegisterAuthSeconds(deps.Metrics)
	search.RegisterSearchMetrics(s.Server, deps)
	apidelivery2.RegisterDeliveryAcceptState(s.Server, deps)
	apiaccess.RegisterAgentsState(s.Server, deps)
	registerWriteAttempts(s, deps)
	s.registerInstruments(deps.Metrics)
	s.DeliveryHub = requestkit.NewDeliveryHub(s.Server, lifetime, requestkit.HubClockOf{Clock: s.Clock()})
	if deps.Notices != nil && set.Has(roles.API) {
		deps.Notices.Handle(events.EventsChannel, func(string) { s.EventRelay.Wake() })
		s.DeliveryHub.Listen(deps.Notices)
	}
	s.startTestHooks(lifetime)
	s.OpenAPIV2Handler, s.OpenAPIInternalHandler = s.getOpenAPIV2, s.getOpenAPIInternal
	routes, brokerRoutes := s.routesWithBrokerReplays()
	s.BrokerRoutes = brokerRoutes
	s.declared = mountedRoutes(routes)
	s.operations = operationsByName(routes)
	s.ResultsRefusal = resultsOnlyRefusal(routes)
	s.DeploysRefusal = deploysOnlyRefusal(routes)
	s.ApproveRefusal = requestkit.ApproveOnlyRefusalFor(routes)
	s.ReadOnlyRefusal = readOnlyRefusalFor(routes)
	s.PublisherRefusal = legionPublisherRefusalFor(routes)
	checked := slices.Concat(routes, []core.ApiRoute{platform.SourceMapRoute(s.Server)})
	if refused := apiusecases.CallerRuleRefusals(core.RoutesAndEntries(checked), core.SocketMounts); len(refused) > 0 {
		panic("api.Register: the route table holds a route whose caller rule cannot be mounted: " + strings.Join(refused, "; "))
	}
	if set.Has(roles.API) {
		s.mountRouteTable(mux, routes, checked)
	}
	if set.Has(roles.Rooms) {
		s.mountDocumentSocket(mux)
	}
	if set.Has(roles.API) {
		// arch: receives id=web-live at="Dispatch server"
		liveSocketPath.Handle(mux, s.liveSocketHandler((&apiaccess.Server{Server: s.Server}).ServeLiveSocket))
	}
	return s
}

func (s *server) mountRouteTable(mux RouteMux, routes, checked []core.ApiRoute) {
	if refused := s.startRefusals(checked); len(refused) > 0 {
		panic(strings.Join(refused, "; "))
	}
	table := slices.DeleteFunc(slices.Clone(routes), func(route core.ApiRoute) bool { return route.Ref.NamesOperation() })
	rows, leftOut := composedRows(s.Deps.Routes, table)
	if len(leftOut) > 0 {
		panic("api.Register: the composition leaves out a route of the route table: " + strings.Join(leftOut, "; "))
	}
	servedV1, servedV2 := requestkit.ServedAt(core.ApiV1, routes), requestkit.ServedAt(core.ApiV2, routes)
	apigoing2.RegisterGoingState(s.Server, slices.Concat(servedV1, servedV2))
	s.RouteIndex = routeIndexEntries(servedV1)
	s.RouteIndexV2 = requestkit.RouteIndexV2Entries(servedV2)
	s.V2Routes = servedV2
	s.openAPI = ServedOpenAPI{
		root: core.VersionPrefix(core.ApiV2), render: renderV2OpenAPIDocument, join: s.Deps.JoinOpenAPI,
		routes: s.servedOpenAPIRoutes(requestkit.ServedAt(core.ApiV2, table)), invocationsDeclared: s.Deps.InvocationsDeclared,
	}
	s.openAPIInternal = ServedOpenAPI{
		root: core.InternalPrefix, render: renderInternalOpenAPIDocument, join: s.Deps.JoinOpenAPI,
		routes: requestkit.ServedInternally(table), invocationsDeclared: s.Deps.InvocationsDeclared,
	}
	// The single reads GET /api/v2/reference-reads answers, each behind its own route's layers
	// (reference_reads.go); a read it names that the server does not hold refuses the table.
	s.ReferenceReads = referenceReadsMux(s, routes)
	served := servedMux{RouteMux: mux, agentReads: apigoing2.RegisterGoingAgentReads(s.Server), goingWrites: apigoing2.RegisterGoingWrites(s.Server)}
	s.mux = served
	for _, route := range rows {
		// arch: receives id=web-projects at="Dispatch server"
		// arch: receives id=web-search at="Dispatch server"
		// arch: receives id=web-inbox at="Dispatch server"
		// arch: receives id=web-architecture at="Dispatch server"
		// arch: receives id=web-settings at="Dispatch server"
		// arch: receives id=web-push-subscription at="Dispatch server"
		// arch: receives id=web-writing at="Dispatch server"
		// arch: receives id=web-going at="Dispatch server"
		// arch: receives id=agent-dispatch-work at="Dispatch server"
		// arch: receives id=daemon-dispatch-read at="Dispatch server"
		// arch: receives id=daemon-dispatch-write at="Dispatch server"
		// arch: receives id=daemon-dispatch-replies at="Dispatch server"
		// arch: receives id=broker-dispatch-proxy at="Dispatch server"
		// arch: receives id=broker-dispatch-check at="Dispatch server"
		served.HandleFunc(route.Method+" "+route.Pattern, s.routeHandler(route))
	}
	for _, route := range routes {
		if route.Ref.NamesOperation() && route.Handler != nil {
			route.Handler = s.withRequestValue(route.Handler)
			served.HandleFunc(route.Method+" "+route.Pattern, s.routeHandler(route))
		}
	}
}

func (s *server) mountDocumentSocket(mux RouteMux) {
	if websocket, ok := s.Deps.Docs.(apidocuments.DocumentSocket); ok {
		// arch: receives id=web-document-edit at="Dispatch server"
		documentSocketPath.Handle(mux, apiusecases.Of(s.Server).DocumentSocketHandler(websocket))
	}
}

func (s *server) startRefusals(routes []core.ApiRoute) []string {
	var refused []string
	refuse := func(words string, faults []string) {
		if len(faults) > 0 {
			refused = append(refused, words+strings.Join(faults, "; "))
		}
	}
	registries := s.Registries()
	refuse("api.Register: a module's default policy sets what only a route's own declaration states: ",
		slices.Concat(requestkit.DefaultRefusals(registries.Api.Module, registries.Api.Defaults),
			requestkit.DefaultRefusals(registries.V1Legacy.Module, registries.V1Legacy.Defaults)))
	refuse("api.Register: the route table holds a route whose cases the server cannot tell apart or serve: ", s.caseFaults(routes))
	refuse("api.Register: the route table holds an internal address that breaks its row: ", requestkit.InternalAddressFaults(routes))
	routes = core.RoutesAndEntries(routes)
	// A route that states no sight class is one nobody has read for what it answers a caller
	// that does not see its rows, so the table is refused rather than mounted with such a
	// caller served by nothing anyone decided (routeDecl.Sight, sight.go).
	refuse("api.Register: the route table holds a route whose sight class the gate cannot hold: ", apiusecases.SightClassRefusals(routes))
	refuse("api.Register: the route table holds a mutating row the project-scope check cannot decide: ", apiusecases.Of(s.Server).UndecidableWrites(routes))
	refuse("api.Register: the route table names the controller rule where it may not stand: ", requestkit.ControllerRuleFaults(routes))
	refuse("api.Register: the route table has invalid read classes or caller-introspection marks: ", readClassRefusals(routes))
	refuse("api.Register: the route table holds a row with no request and response shape: ", requestkit.ShapelessRoutes(routes))
	refuse("api.Register: the route table holds a route whose id the prefix layer cannot decide: ", undecidedIDRoutes(routes))
	refuse("api.Register: the route table holds a route whose request declarations the decoder cannot read: ", apiusecases.UndecodableRoutes(routes))
	refuse("api.Register: the route table holds a route that states TargetsPathIssue and is no comment create: ", requestkit.MisplacedIssueTargets(routes))
	refuse("api.Register: the route table holds a write that doesn't say what its kept answer names (KeptAnswer): ", unstatedKeptAnswers(routes))
	refuse("api.Register: the route table holds a write whose kept answer names an issue or a project and that answers from a record too: ", recoveredNamingWrites(routes))
	return refused
}

func (s *server) routeHandler(route core.ApiRoute) http.HandlerFunc {
	handler := s.answers(route)
	if !route.HasCases() {
		handler = apiusecases.Of(s.Server).AddInvocationStepsToRefusals(route, handler)
	}
	// The row's request context is made once, with its transaction tracking and its calls to
	// GitHub tagged as the API's (routeContext).
	handler = requestkit.Of(s.Server).DecideServiceToken(requestkit.Of(s.Server).DecideBrokerToken(routeContext(handler)))
	if route.Method != http.MethodGet {
		handler = apiusecases.Of(s.Server).TrackWriteCredential(handler)
	}
	if route.StatusChangeForm {
		handler = requestkit.AddChangedToRefusals(handler)
	}
	// The access-log line is outermost but for the authentication time (TimeAuth), the mount and
	// the writers that answer nothing themselves - on /api/v1 the Link writer (LinkSuccessor), and
	// the caller's (NameCaller) - so it records what every layer answered - a keyed replay, a
	// refused login, an early answer the drain held - and the caller the first of them resolved.
	// Compression sits just inside it, with nothing between them but the conditional-read layer,
	// so every one of those answers is compressed for a caller that
	// takes gzip and the line counts the bytes that went on the wire. The two websockets register
	// mounts beside the table carry no compressed answer: the upgrade is not a body, and the frames
	// after it are the socket's (CompressAnswers). The route and its version are put on the request
	// before any of them, so every layer that refuses answers for the version, and the code behind
	// reads the route rather than the path (withMountedRoute).
	served := requestkit.CompressAnswers(handler)
	if route.TagsItsAnswers() {
		// Just outside compression, so the ETag of a tagged read's JSON answer - each /api/v2
		// read's, and each /api/v1 read's whose row names TaggedAtV1 - is the hash of the bytes
		// sent, one tag for each content coding (RFC 9110 §8.8.3.3), and inside the access-log
		// line, so the line records the 304 a reader holding that tag is answered
		// (conditional_reads.go).
		served = requestkit.TagAnswers(served)
	}
	served = accesslog.HandlerFuncOn(route.Pattern, served, s.Clock(), s.Deps.Logger, s.Deps.Shares)
	// Just outside the access-log line, so the request's time on authentication is observed once,
	// however many layers inside resolved its caller: as its line is written (TimeAuth), or, for an
	// event stream, as its admission ends (observeAndClearAuthTime).
	served = requestkit.Of(s.Server).TimeAuth(served)
	if route.Version == core.ApiV1 {
		// Outermost of the writers but the caller's, so the Link it sets when the status is
		// written follows every layer's answer - a refusal before the handler, a keyed replay, the
		// handler's own - and reads whatever value the handler resolved for it (v1_successor.go).
		served = requestkit.LinkSuccessor(route, served)
	}
	return withMountedRoute(route, core.LoneCRWarner{Callers: &s.LoneCRCallers, Clock: s.Clock()}, apiusecases.NameCaller(served))
}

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
	if route.DryRunKey != "" {
		return s.writeOrDryRun(route)
	}
	return s.routeLayers(route)
}

func (s *server) writeOrDryRun(route core.ApiRoute) http.HandlerFunc {
	trial := route.ForDryRuns()
	write := s.routeLayers(route)
	dryRun := withMountedRoute(trial, core.LoneCRWarner{Callers: &s.LoneCRCallers, Clock: s.Clock()}, s.routeLayers(trial))
	return func(w http.ResponseWriter, r *http.Request) {
		if route.AsksDryRun(r) {
			dryRun(w, r)
			return
		}
		write(w, r)
	}
}

func (s *server) throughLayers(layers []routeLayer, route core.ApiRoute) http.HandlerFunc {
	handler := requestkit.Of(s.Server).RouteOwnHandler(route.Handler)
	if route.Deadline != 0 {
		handler = withReadBound(route.Deadline, handler)
	}
	if heldToRefusals(route) {
		handler = withinHandlerScope(handler)
	}
	outermost := -1
	for at, layer := range layers {
		if layer.viewer == viewerBeforeBody {
			outermost = at
		}
	}
	again := http.HandlerFunc(core.HandOnCaller)
	for at, layer := range layers {
		if layer.applies(route) {
			handler = layer.wrap(s, route, handler)
			if layer.viewer == viewerBeforeBody {
				ask := layer.again
				if ask == nil {
					ask = layer.wrap
				}
				again = ask(s, route, again)
			}
		}
		if at == outermost && requestkit.RouteWrites(route) {
			handler = s.KeepCallerPass(route, again, func(w http.ResponseWriter, r *http.Request) {
				s.WriteHandlerError(w, r, requestkit.ShortIDNotFound(*route.IDs, r))
			}, handler)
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

type viewerLayer int

const (
	viewerNone viewerLayer = iota
	viewerBeforeBody
	viewerAfterBody
	viewerRepeated
)

type routeLayer struct {
	viewer  viewerLayer
	applies func(core.ApiRoute) bool
	wrap    func(*server, core.ApiRoute, http.HandlerFunc) http.HandlerFunc
	again   func(*server, core.ApiRoute, http.HandlerFunc) http.HandlerFunc
	judge   layerJudge
	reads   credentialLayer
}

func routeLayerTable() []routeLayer {
	return []routeLayer{
		{viewer: viewerAfterBody, applies: everyRoute, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			if !route.OnRequestPool {
				return s.OffRequestPool(next)
			}
			return s.OnRequestPool(next)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		{viewer: viewerAfterBody, applies: everyRoute, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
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
		{viewer: viewerAfterBody, applies: usecases.KeyedMethod, wrap: func(s *server, mounted core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return usecases.Of(s.Server).KeyedWrites(mounted, handler)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgesNothing(arg0, arg1, arg2, arg3, arg4)
		}},
		// Just outside the keyed layer, so an approve-only token's keyed answer of an ask that is no
		// approval request is refused before the layer looks its key up, claims it or replays what
		// it holds (approve_policy.go). Every check outside this one has run before it.
		{viewer: viewerBeforeBody, applies: usecases.KeyedMethod, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return requestkit.Of(s.Server).GateApproveOnlyAskAnswer(route, next)
		}, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgeApproveOnlyAskAnswer(ctx, q, caller, step, arg4)
		}},
		{applies: conversations.AnswersDelivery, wrap: func(s *server, arg0 core.ApiRoute, arg1 http.HandlerFunc) http.HandlerFunc {
			return (&conversations.Server{Server: s.Server}).GateDeliveryAnswer(arg0, arg1)
		}, judge: func(s *server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return (&conversations.Server{Server: s.Server}).JudgeDeliveryAnswer(arg0, arg1, arg2, arg3, arg4)
		}},
		{viewer: viewerBeforeBody, applies: func(route core.ApiRoute) bool { return route.RefusesClosedOwner }, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return requestkit.Of(s.Server).RefuseUploadToAClosedIssue(route, handler)
		}, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return requestkit.Of(s.Server).JudgeClosedOwner(ctx, q, caller, step, arg4)
		}},
		{viewer: viewerRepeated, applies: everyRoute, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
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
		{viewer: viewerBeforeBody, applies: requestkit.RouteWrites, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return usecases.Of(s.Server).WithinProjectScope(route, handler)
		}, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return usecases.Of(s.Server).JudgeProjectScope(ctx, q, caller, step, arg4)
		}},
		// The sight gate, just inside the prefix layer, so the row it reads is the whole id the
		// handler reads (sight.go).
		{viewer: viewerBeforeBody, applies: everyRoute, wrap: (*server).holdToSight, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return usecases.Of(s.Server).JudgeSight(ctx, q, caller, step, arg4)
		}},
		// Just inside the prefix layer and outside every other, so a request for an ask, or for a
		// comment's create an issue, of a project its caller does not read is marked before any layer
		// or the handler reads it, and each read of it by its name answers as for a name no row has
		// (WithinSeenTarget).
		{viewer: viewerBeforeBody, applies: everyRoute, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return apiaccess2.Of(s.Server).WithinSeenTarget(route, handler)
		}, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return usecases.Of(s.Server).JudgeSeenTarget(ctx, q, caller, step, arg4)
		}},
		{viewer: viewerBeforeBody, applies: everyRoute, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
			return usecases.Of(s.Server).ResolveIDPrefixes(route, handler)
		}, judge: func(s *server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
			return usecases.Of(s.Server).JudgeIDPrefixes(ctx, q, caller, step, arg4)
		}},
		{viewer: viewerBeforeBody, applies: apiaccess2.FullMembersOnly, wrap: func(s *server, route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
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
		{reads: credentialGate, viewer: viewerBeforeBody, applies: everyRoute, again: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return requestkit.Of(s.Server).HoldProjectSettings(route, next)
		}, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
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

func (s *server) liveSocketHandler(open http.HandlerFunc) http.Handler {
	serve := func(w http.ResponseWriter, r *http.Request) {
		open(w, core.ObserveAndClearAuthTime(r))
	}
	admitted := s.RefuseLimitedToken(core.SocketRoute(core.LiveSocketPattern), requestkit.TrackTransactions(apiusecases.Of(s.Server).SocketGate(core.LiveSocketPattern,
		apiaccess.CarryViewer(s.liveSocketViewer, apiusecases.Of(s.Server).WriteSocketRefusal,
			apiaccess.Of(s.Server).RefuseUnstorableParameters(core.LiveSocketPattern, serve)))))
	return apiusecases.NameCaller(accesslog.HandlerOn(core.LiveSocketPattern, requestkit.Of(s.Server).TrackBrokerSocketKept(awaitLiveUpgrade(apiusecases.Of(s.Server).WhileCallerResolves(
		s.CallerStillResolves, nil, requestkit.Of(s.Server).TimeAuth(requestkit.Of(s.Server).DecideBrokerToken(admitted))))), s.Clock(), s.Deps.Logger, s.Deps.Shares))
}

// liveSocketViewer reads what the live socket's caller may see (CarryViewer). The
// caller gate in front of it has resolved the caller (socketGate), so it signals the resolution
// (liveUpgradeResolved), so the socket's checks start, and then reads the admitted caller's viewer
// (liveSocketViewerOf). An upgrade the caller gate refuses signals nothing and ends its checks'
// wait with its request. A check that closes the socket while that read waits cancels it with the
// socket's context (WhileCallerResolves), and the upgrade answers what the check found, not the read
// it cut (WriteSocketRefusal). With no check's end held, as when the client went away, the read's
// own error stands.
func (s *server) liveSocketViewer(r *http.Request) (*http.Request, error) {
	liveUpgradeResolved(r)
	return (&apiaccess.Server{Server: s.Server}).LiveSocketViewerOf(r)
}

// awaitLiveUpgrade puts a fresh LiveUpgradeResolvedKey channel on each live socket's request,
// outside WhileCallerResolves, so the checks' copy of the request carries it.
func awaitLiveUpgrade(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(context.WithValue(r.Context(), requestkit.LiveUpgradeResolvedKey{}, make(chan struct{}))))
	}
}

// liveUpgradeResolved closes the LiveUpgradeResolvedKey channel r carries, where it carries one.
// It runs once for each upgrade (liveSocketViewer): a second close would panic.
func liveUpgradeResolved(r *http.Request) {
	if resolved, ok := r.Context().Value(requestkit.LiveUpgradeResolvedKey{}).(chan struct{}); ok {
		close(resolved)
	}
}

// routeContext is the request context of a row of the route table, made in one copy of the
// request: transaction tracking, as TrackTransactions marks it, and every call to GitHub the row
// makes tagged as the API's (GitHubCaller), as TagGitHubCalls tags it. The results read tags its
// own calls narrower (ResultsCaller, deriveCIResults).
func routeContext(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := githubrate.WithCaller(store.WithTurnRequest(poolguard.WithTransactionTracking(delivery.WithStoreReadBudget(r.Context()))), core.GitHubCaller)
		handler(w, r.WithContext(webcaps.WithRequest(ctx, r)))
	}
}

// TagGitHubCalls tags the request's calls to GitHub as kind's (githubrate.WithCaller): the
// handler's own, those of the keyed layer's run of it, which keeps the request's values past its
// cancel, and those of an architecture sync a route starts, whose flight keeps its starter's
// values. The route table's rows take GitHubCaller with their transaction tracking
// (routeContext); the routes package's GitHub proxy, which is no row, takes
// githubapi.GitHubProxyCaller alone.
func TagGitHubCalls(kind string, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(githubrate.WithCaller(r.Context(), kind)))
	}
}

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

func legionPublisherRefusalFor(routes []core.ApiRoute) string {
	var listed []string
	for _, route := range routes {
		if route.PublisherReads {
			listed = append(listed, route.Method+" "+route.Pattern)
		}
	}
	return "this credential is Legion's staging publisher token, which must be read-only and may call only " +
		strings.Join(listed, ", ") + " (repo=" + apidelivery.LegionPublisherStagingRepo + ", by=" + apidelivery.LegionPublisherStagingBy + ")" +
		requestkit.CallerIntrospectionRefusalSuffix(routes)
}

func deploysOnlyRefusal(routes []core.ApiRoute) string {
	var listed []string
	for _, route := range routes {
		if route.DeploysScope {
			listed = append(listed, route.Method+" "+route.Pattern)
		}
	}
	return "this request's credential is a deploys token, which may call only the routes Dispatch's deploys list names (" +
		strings.Join(listed, ", ") + ")" + requestkit.CallerIntrospectionRefusalSuffix(routes)
}

// resultsOnlyRefusal is the message of every 403 RESULTS_ONLY_TOKEN refuseLimitedToken answers:
// the routes that state ResultsScope, in words, in the order routes() mounts them (by pattern and
// then method), followed by the mounted caller-introspection routes (CallerIntrospectionRefusalSuffix).
// It is built once from the rows of the route table (register), so it names every such route a
// running Dispatch mounts, and no other.
func resultsOnlyRefusal(routes []core.ApiRoute) string {
	var listed []string
	for _, route := range routes {
		if route.ResultsScope {
			listed = append(listed, route.Method+" "+route.Pattern)
		}
	}
	return "this request's credential is a results token, which may call only the routes Dispatch's results list names (" +
		strings.Join(listed, ", ") + ")" + requestkit.CallerIntrospectionRefusalSuffix(routes)
}

func readOnlyRefusalFor(routes []core.ApiRoute) string {
	var refused []string
	for _, route := range routes {
		if route.Method == http.MethodGet && route.Read.Writes == routing.ReadWritesNothing && route.Read.RefuseReadOnly {
			refused = append(refused, route.Method+" "+route.Pattern)
		}
	}
	message := "this request's credential is a read-only token, which may call only the GET routes Dispatch classes as reads"
	if len(refused) > 0 {
		message += " (all but " + strings.Join(refused, ", ") + ")"
	}
	return message + requestkit.CallerIntrospectionRefusalSuffix(routes)
}

func withoutAsOf(r *http.Request) *http.Request {
	pairs := slices.DeleteFunc(strings.Split(r.URL.RawQuery, "&"), func(pair string) bool {
		name, _, _ := strings.Cut(pair, "=")
		key, err := url.QueryUnescape(name)
		return err == nil && key == core.AsOfParameter
	})
	target := *r.URL
	target.RawQuery = strings.Join(pairs, "&")
	r = r.WithContext(r.Context())
	r.URL = &target
	return r
}

const undecodableAsOf = "as_of: the query names as_of and does not decode (%v): send a query in which each pair decodes"

func readsAtItsCut(credential *model.Credential) bool {
	return credential != nil && credential.ReadOnly && !credential.Cut.IsZero()
}

type credentialReader func(http.ResponseWriter, *http.Request) (*model.Credential, bool)

func resolvedCredential(_ http.ResponseWriter, r *http.Request) (*model.Credential, bool) {
	return core.ResolvedCredential(r.Context()), true
}

func (s *server) asOfGate(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	if core.CallerKindFactsOf(route.Caller.Kind).NoCredential {
		return s.asOfGateOf(route, resolvedCredential, next)
	}
	return s.asOfGateOf(route, s.AdmittedCredential, next)
}

func (s *server) asOfGateOf(route core.ApiRoute, credentialOf credentialReader, next http.HandlerFunc) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	absent := route.AbsentFields
	answers := route.Read.AsOf == routing.AsOfAnswers
	queryDecoded := route.Decoded()
	notServed := core.AsOfParameter + ": " + name + " holds no history; it answers the present only"
	return func(w http.ResponseWriter, r *http.Request) {
		credential, ok := credentialOf(w, r)
		if !ok {
			return
		}
		if readsAtItsCut(credential) {
			if answers {
				if queryDecoded {
					r = withoutAsOf(r)
				}
				requestkit.ServeAtCut(w, r, name, absent, asof.CutAt(credential.Cut), accesslog.CutFromToken, next)
				return
			}
			next(w, r)
			return
		}
		// A decoded row's decoder refuses a key its query does not declare, as_of among them, so
		// the gate reads as_of only where the row answers it.
		if queryDecoded && !answers {
			next(w, r)
			return
		}
		// A pair names as_of only where the raw query holds as_of, or a percent-escape that can
		// decode to it, so a query that holds neither is not parsed here.
		if raw := r.URL.RawQuery; !strings.Contains(raw, core.AsOfParameter) && !strings.Contains(raw, "%") {
			next(w, r)
			return
		}
		query, undecodable := url.ParseQuery(r.URL.RawQuery)
		values, sent := query[core.AsOfParameter]
		if undecodable != nil && !sent {
			sent = graph.QueryNames(r.URL.RawQuery, core.AsOfParameter)
		}
		if !sent {
			next(w, r)
			return
		}
		if !answers {
			core.WriteError(w, r, apicode.AsOfNotServed, notServed)
			return
		}
		if undecodable != nil {
			core.WriteError(w, r, apicode.InvalidAsOf, fmt.Sprintf(undecodableAsOf, undecodable))
			return
		}
		if len(values) > 1 {
			core.WriteError(w, r, apicode.InvalidAsOf, fmt.Sprintf(
				"as_of is in the request %d times: send one as_of", len(values)))
			return
		}
		cut, err := asof.ParseCut(values[0])
		if err != nil {
			core.WriteError(w, r, apicode.InvalidAsOf, err.Error())
			return
		}
		// The database's present time, read once a request. The context carries no cut yet, so
		// the store sends the statement as it is written.
		var now time.Time
		if err := s.Deps.Store.Pool.QueryRow(r.Context(), apiaccess.SelectNowQuery).Scan(&now); err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("read the database's present time to check as_of: %w", err))
			return
		}
		if cut.Time().After(now) {
			core.WriteError(w, r, apicode.InvalidAsOf, fmt.Sprintf(
				"as_of %s is later than the database's present time, %s: a read at a past time answers only a time that is past",
				cut, core.CutText(now)))
			return
		}
		if _, decided := r.Context().Value(core.ResolvedCallerKey{}).(core.ResolvedCaller); !decided {
			r = s.WithResolvedCaller(r)
		}
		requestkit.ServeAtCut(w, r, name, absent, cut, accesslog.CutFromAsOf, next)
	}
}
