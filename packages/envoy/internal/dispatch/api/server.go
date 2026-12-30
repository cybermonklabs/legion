package api

import (
	"cmp"
	"context"

	"errors"
	"fmt"

	"log/slog"
	"net/http"
	"net/url"

	"slices"

	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/github"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"

	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/errorlines"

	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/text"

	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
	"github.com/sjawhar/envoy/internal/metrics"

	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/poolguard"
)

// defaultCredentialCheck is CredentialCheck when DepsInput leaves it zero: one second
// (defaultSocketCheckBound says what that gives a sign-in and a personal token). A broker token's
// live socket and document socket close later: the answer each check reuses holds until its
// introspection's send plus the validity the broker stated (ciphertoken.ValidFor, at most eight
// seconds), and that send comes no later than the revoke. The check at that answer's end asks the
// broker again (ciphertoken.Verifier.LiveKeptUntil) and waits for it at most one second more: a
// not-live answer closes the socket as a revoke, and no answer by then closes it for a reopen,
// which asks the broker afresh (brokerTokenStillLive). So it closes within about eight seconds of
// the revoke when the broker answers at once, and at most about nine seconds after it. An upgrade
// the live socket's sight gate holds in its viewer read is checked so too, since its checks run
// from its resolution on, beside that read (liveSocketViewer): the gate's wait adds nothing to
// either figure.
const defaultCredentialCheck = time.Second

// defaultSocketCheckBound is how long one check of a socket's credential, and one read of a
// document socket's project, may take before the socket closes for a reopen (whileCallerResolves,
// startBoundedCheck). It bounds how long a sign-in's or a personal token's sockets outlive its
// revocation on another process. No answer read after the revocation admits the credential, and
// an answer read before it serves no check once identity.IdentityCacheTTL, five seconds, has
// passed since its read began, kept or joined: identity.Cache.join reads again for a caller whose
// joined answer is that old, and refuses one whose second answer is too. The check after that
// falls within defaultCredentialCheck, one second, and ends within this bound, three seconds: so
// the socket closes within nine seconds of the revocation, which leaves a second of the ten for
// the close to reach the page. An entry, a statement and the broker's answer come well inside it;
// what does not is a pool or a lock holding the database back, or a sign-in's check that renews
// its person's membership with the sign-in issuer, which a process does for a person at most once
// an hour after a renewal that succeeded (identity.MembershipMaxAge) and which may take up to that
// refresh's own bound (identity.Membership.Confirm). Such a check closes the socket for a reopen
// rather than keep it open on a membership not yet judged again. The reopened upgrade waits for
// the same refresh, which Membership.Confirm shares per person, under its own request's time: no
// check of a socket starts before its upgrade has resolved its caller (whileCallerResolves). Each
// runs from that resolution on, beside the reads the upgrade's gate makes after it: the live
// socket's viewer read (liveSocketViewer) and the document socket's viewer and room reads
// (documentSocketViewer, seenDocumentSocket), so the gate's wait adds nothing to the nine seconds.
const defaultSocketCheckBound = 3 * time.Second

// DepsInput contains raw boot values used to construct API dependencies. A module's new field goes
// in its part, in deps_<module>.go.
type DepsInput struct {
	Store    *store.Store
	Identity identity.Identity
	// IdentityCache is the process's one identity cache, which the caller also gives each
	// identity it builds (cmd/dispatch's requestIdentityFor), so a sign-in's entries and a
	// personal token's live in one cache and every writer that ends a credential drops its entry
	// there. Nil builds one on Clock, which only this server's personal tokens then use.
	IdentityCache *identity.Cache
	// IdentityCacheOff builds the server with no identity cache, whatever IdentityCache holds:
	// each request on a personal token runs its lookup. Only a test sets it, to count the
	// statements a cache saves (TestRepeatedRequestsOnOneCredentialRunNoIdentityStatement's
	// negative control); a deployment leaves it false.
	IdentityCacheOff bool
	AgentTokens      *auth.SharedAgentTokens
	ServerURL        string
	// ServedOrigins are the other addresses the server serves beside ServerURL
	// (DISPATCH_SERVED_ORIGINS), and FormerOrigins the addresses it served before
	// (DISPATCH_FORMER_ORIGINS): Deps.Origins reads dashboard URLs of both, so a link written at a
	// former address keeps its target. Which address a request is answered at is the router's.
	ServedOrigins []string
	FormerOrigins []string
	// WhoamiOrigins is the router's list of the origins GET /api/v1/whoami names; see
	// Deps.WhoamiOrigins.
	WhoamiOrigins       []string
	PushPublicKey       string
	PushEndpointOrigins []string
	EnvoyURL            string
	// EnvoyToken is the bearer the listener client sends (cmd/dispatch: ENVOY_TOKEN); empty sends
	// none.
	EnvoyToken string
	// EnvoyAccountTokenFile is the file holding Dispatch's own projected service-account token for
	// the listener's audience (cmd/dispatch: ENVOY_ACCOUNT_TOKEN_FILE), which every listener call
	// reads and presents in EnvoyToken's place (envoy.WithAccountTokenFile); empty presents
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
	RewriteDefine *core.RewriteDefine
	// TestModels are the models the Dispatch-Test-Model header may name; see Deps.TestModels.
	TestModels               map[string]reviewer.Model
	Events                   *events.Broker
	ResolveWriteDestinations core.WriteDestinationResolver
	// Files is the uploaded-file store; nil keeps files in Postgres. See Deps.Files.
	Files files.Store
	// LargeFileStorage is DISPATCH_LARGE_FILE_STORAGE. See Deps.LargeFileStorage.
	LargeFileStorage string
	TestHooksEnabled bool
	// InvocationsDeclared is DISPATCH_INVOCATIONS. See Deps.InvocationsDeclared.
	InvocationsDeclared bool
	// SafeDeleteHooks are the safe delete's test switches; see Deps.SafeDeleteHooks.
	SafeDeleteHooks *safedeletehooks.Switches
	// BeforeDeliveryCommit is for test processes only (cmd/dispatch:
	// DISPATCH_TEST_DELIVERY_COMMIT); see Deps.BeforeDeliveryCommit.
	BeforeDeliveryCommit func(ctx context.Context, postKind, postID string) error
	// Notices is the process's one shared LISTEN hub, on which register registers the relay's
	// settle notices a waiting request reads (delivery_intent_wait.go); see Deps.Notices. Its
	// caller runs the hub after it builds the server, since a hub takes no registration once it
	// runs (pglisten.Hub).
	Notices *pglisten.Hub
	// CredentialCheck replaces how often the document and live sockets resolve their caller again
	// (Deps.CredentialCheck). Zero keeps one second; only a test process sets another
	// (cmd/dispatch: DISPATCH_TEST_CREDENTIAL_CHECK, under the test hooks).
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
	// ListenerRosterUncached is for end-to-end test processes only; see
	// Deps.ListenerRosterUncached.
	ListenerRosterUncached bool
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
	Logger     *slog.Logger
	ErrorLines *slog.Logger
	ChecksDepsInput
	IssuesDepsInput
	DeploysDepsInput
	DocumentsDepsInput
	SearchDepsInput
	GoingDepsInput
	GitHubDepsInput
	DeliveryDepsInput
	IdentityDepsInput
	AgentsDepsInput
	PostsDepsInput
	ProjectsDepsInput
	GraphDepsInput
}

// NewDeps parses boot configuration once and returns API dependencies. It refuses an input with
// no document service (DepsInput.Docs).
func NewDeps(input DepsInput) (core.Deps, error) {
	issues, err := newIssuesDeps(input.IssuesDepsInput)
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
	documents, err := newDocumentsDeps(input.DocumentsDepsInput, origins, input.Docs)
	if err != nil {
		return core.Deps{}, err
	}
	if input.Events == nil {
		input.Events = events.NewBroker()
	}
	var directory envoy.Directory
	if envoyURL := strings.TrimSpace(input.EnvoyURL); envoyURL != "" {
		options := []envoy.Option{envoy.WithToken(input.EnvoyToken)}
		if input.EnvoyAccountTokenFile != "" {
			options = append(options, envoy.WithAccountTokenFile(input.EnvoyAccountTokenFile))
		}
		if input.EnvoyGoogleAudience != "" {
			options = append(options, envoy.WithGoogleIdentity(input.EnvoyGoogleAudience))
		}
		if input.EnvoyTimeout > 0 {
			options = append(options, envoy.WithTimeout(input.EnvoyTimeout))
		}
		if !input.EnvoyCallDeadline.IsZero() {
			options = append(options, envoy.WithCallDeadline(input.EnvoyCallDeadline))
		}
		if input.Clock != nil {
			options = append(options, envoy.WithClock(input.Clock))
		}
		directory = envoy.New(envoyURL, options...)
	}
	gitHub, err := newGitHubDeps(input.GitHubDepsInput, input.Store)
	if err != nil {
		return core.Deps{}, err
	}
	identityPart := newIdentityDeps(input.IdentityDepsInput)
	check := cmp.Or(input.CredentialCheck, defaultCredentialCheck)
	identityCache := input.IdentityCache
	switch {
	case input.IdentityCacheOff:
		identityCache = nil
	case identityCache == nil:
		identityCache = identity.NewCache(input.Clock)
	}
	deps := core.Deps{
		Store:                    input.Store,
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
		SearchDeps:               newSearchDeps(input.SearchDepsInput),
		GoingDeps:                core.GoingDeps(input.GoingDepsInput),
		RewriteDefine:            input.RewriteDefine,
		TestModels:               input.TestModels,
		Envoy:                    directory,
		Events:                   input.Events,
		ResolveWriteDestinations: input.ResolveWriteDestinations,
		GithubDeps:               gitHub,
		ArchitectureDeps:         newArchitectureDeps(input.Store, gitHub.GitHub, input.Events, input.BuildCommit),
		DeliveryDeps:             newDeliveryDeps(input.DeliveryDepsInput),
		IdentityDeps:             identityPart,
		AgentsDeps:               core.AgentsDeps(input.AgentsDepsInput),
		PostsDeps:                core.PostsDeps(input.PostsDepsInput),
		DeploysDeps:              core.DeploysDeps(input.DeploysDepsInput),
		Files:                    input.Files,
		LargeFileStorage:         input.LargeFileStorage,
		TestHooksEnabled:         input.TestHooksEnabled,
		InvocationsDeclared:      input.InvocationsDeclared,
		SafeDeleteHooks:          input.SafeDeleteHooks,
		BeforeDeliveryCommit:     input.BeforeDeliveryCommit,
		Notices:                  input.Notices,
		CredentialCheck:          check,
		RouteRosterTTL:           input.RouteRosterTTL,
		ListenerTakeoverWindow:   input.ListenerTakeoverWindow,
		DefineBound:              input.DefineBound,
		HorizonStallAfter:        input.HorizonStallAfter,
		HorizonWarnEvery:         input.HorizonWarnEvery,
		ListenerRosterUncached:   input.ListenerRosterUncached,
		Metrics:                  input.Metrics,
		Shares:                   input.Shares,
		DashboardEntry:           input.DashboardEntry,
		BuildCommit:              input.BuildCommit,
		GraphDeps:                core.GraphDeps(input.GraphDepsInput),
		DashboardAssets:          input.DashboardAssets,
		Clock:                    input.Clock,
		Telemetry:                input.Telemetry,
		Logger:                   input.Logger,
		ErrorLines:               input.ErrorLines,
	}
	deps.SetMergeBot(input.Store)
	return deps, nil
}

// RouteMux is what Register mounts the routes on: an *http.ServeMux in a server, and in the routes
// package's TestAKeyedWriteNeverRunsUnkeyed one that also keeps the pattern of each, so the test
// reads every route the router mounts from the mounting itself rather than from a list kept beside
// it, and finds a write mounted beside the table, which runs outside keyedWrites.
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
// its handler runs (refuseUnstorableParameters), as decodeJSON refuses a U+0000 in a body.
//
// Of the routes not declared with NoRequestKey, every POST and PATCH route, and every PUT and
// DELETE route the rules of /api/v2 bind (apiRoute.v2Bound: neither a test hook nor a row marked
// OfINFRA979), takes an Idempotency-Key, and a repeat under one is answered from the key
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
// ResultsScope (routeDecl.ResultsScope), which no /api/v2 row states, nor CallerIntrospection
// answers a results token 403 RESULTS_ONLY_TOKEN, and every route that the approve list does not
// name (apiRoute.ApproveOnly) and that states no CallerIntrospection an approve-only token 403
// APPROVE_ONLY_TOKEN. These refusals come before anything else the route does
// (refuseLimitedToken). GET /ws/doc/{room} answers each of those broker-issued tokens as GET
// /ws/live does, admits a personal token that holds person, a read-only one included, and
// refuses one that holds no person (refuseDocumentSocketCredential).
//
// The server holds the delivery hub (LEGION-690), which starts its goroutines on the first
// subscription and runs them until lifetime ends, and mounts GET /ws/live beside the document
// websocket. Both run under decideBrokerToken. The document socket separately restricts the
// credentials it admits (documentSocketHandler). The server also holds the event stream relay,
// which every events subscription reads and which starts its own listening connection on the
// first of them, also on lifetime. lifetime is the process's own context, cancelled when the
// server is shutting down (server.lifetime says what else it ends).
// With Deps.TestHooksEnabled and a Store, the server also holds the test hooks' listening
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
		ListenAgent:               s.listenAgentAtItsDirectory,
		ArmExit:                   s.NatsExit.Arm,
		SettleDeliveries:          s.settleOwedDeliveries,
		EventHead:                 s.eventFeedHead,
		PageLogin:                 s.pageLogin,
		EventHorizon:              s.Horizon,
		RunRankOrders:             s.runRankOrders,
		RunCheckStates:            s.runCheckStates,
		PostSystemMessage:         s.postSystemMessage,
		QueueUndelivered:          s.queueUndelivered,
		RelayIntent:               s.relayIntent,
		TimeAuth:                  s.timeAuth,
		RunGitHubSnippetEvictions: (&github.Server{Server: s.Server}).RunGitHubSnippetEvictions,
		PrepareOpenAPI:            s.openAPI.load,
		WarmCommentLists: func() {
			s.Detached.Go(func() { s.warmCommentLists(s.Lifetime, commentListWarm) })
		},
		StartHorizonObserver: s.startHorizonObserver,
	}
}

// Background is the work a registered server does beside answering its requests, for the process
// that serves it to drive.
type Background struct {
	// Wait is shutdown's one join of every kind of work the server counts (Running names them).
	// It waits for the agent subscriptions and the agent interrupts, which wait on the agent
	// stream's NATS connection, until the exit deadline (ArmExit), and there logs one WARN that
	// names each of those two kinds still running with its count. It waits for every other kind,
	// the event-feed subscriptions among them, with no bound. Shutdown calls it after Stop, and
	// closes the database pools once it returns.
	Wait func()
	Stop func()
	// Running counts the work still running of each kind Wait joins, leaving out a kind with
	// none, so shutdown can name what it stopped waiting for.
	Running func() map[string]int
	// ListenAgent binds the private socket the worker supervisor uses.
	ListenAgent func(runtime string) (*core.AgentListener, error)
	// ArmExit starts the absolute exit deadline: Wait's bound for the agent subscriptions and the
	// agent interrupts, and the end of every queued publish and every shared GitHub snippet fetch,
	// also one a request still waits on. Call it once, before draining HTTP.
	ArmExit func(time.Time)
	// SettleDeliveries is one pass of the delivery sweep (settleOwedDeliveries): it settles the
	// owed attempts nothing can send any more and sends none, since the outbox's relay sends every
	// delivery (dispatch://INFRA-7343). RunDeliveryResume runs it under a lease of its own.
	SettleDeliveries func(context.Context) error
	// EventHead is the event_head GET /auth/whoami answers (eventFeedHead): an id at or below which
	// every event is already final, which a page resumes its first events subscription from.
	EventHead func(context.Context) (int64, error)
	// PageLogin is the person GET /auth/whoami answers, as the page's admission resolves the
	// request's credential (pageLogin): the sign-in, or the credential its Authorization header
	// presents, which must act for a person. signIn says the credential is the browser's sign-in.
	// A refusal is written, and ok is false. Only a missing sign-in can include formerHostOrigins.
	PageLogin func(w http.ResponseWriter, r *http.Request, formerHostOrigins []string) (login string, signIn, ok bool)
	// EventHorizon answers the server's one events.Horizon (horizon(), event_stream_relay.go),
	// built on the first call: the safe horizon every reader that pages the event log by a global
	// id cursor reads up to. The suggestion outcome sweep takes it (RunSuggestionOutcomeSweep) so
	// it trails that horizon as the live event feed does, rather than observing on a Horizon of
	// its own: one per process is what lets its readers share an observation. Only a server
	// registered with a Store has an event log to answer for.
	EventHorizon  func() *events.Horizon
	RunRankOrders func(context.Context, <-chan struct{})
	// RunCheckStates is the check states settler's loop (runCheckStates, check_states.go), which
	// each process whose roles include worker runs on its own reservation of the lease pool and its
	// listener hub's wake on CheckStatesOwedChannel, until ctx ends: it publishes one
	// check.state_changed event for each change of the state of a `before_merge` check at an open
	// head, or at a head an open pull request has left, and of the results or the failed CI runs
	// that the state names.
	RunCheckStates func(ctx context.Context, leases duty.Leases, wake <-chan struct{})
	// PostSystemMessage posts message on its issue under its own id (model.SystemMessage), written
	// by actor, a system actor of Dispatch's own, through the one writer every issue message goes
	// through (postSystemMessage, createStoredMessage), and answers the message's id; a post made
	// again under the same id writes no second message. Dispatch's outbox posts the message about
	// the events that an older build noted as undelivered to a role with it
	// (internal/dispatch/outbox, postUndeliveredNotes).
	PostSystemMessage func(ctx context.Context, actor model.Actor, message model.SystemMessage) (string, error)
	// QueueUndelivered queues the comment about end, a send to a role that ended undelivered in tx, a
	// transaction that the caller opened (queueUndelivered). It locks the issue or the document that
	// the comment goes to, and the caller commits tx through the model.CommitComment it answers, so
	// the end and its comment are stored together or not at all. It answers nil where no comment
	// tells of the end, and the caller then commits tx itself: where the post, its mention or its
	// document is gone, or another attempt of it for the role is on its way or arrived, and, with one
	// Error line, where the event's row or its document is gone or the event is of neither an issue
	// nor a document. The relay calls it for the posts it ends, and Dispatch's outbox for the ends it
	// writes (outbox.Deps.QueueUndelivered).
	QueueUndelivered func(ctx context.Context, tx pgx.Tx, end rolesend.End) (model.CommitComment, error)
	// RelayIntent relays one delivery intent (model.DeliveryIntent) that a write of this API
	// committed: it sends the intent's post to its addressee through the Envoy listener, and
	// settles the intent and its attempt on the answer in a transaction whose last statement before
	// its commit is the fence's lock of the outbox's publisher hold. The outbox calls it for each
	// intent it relays, with the intent's turn on its chain (outbox.Deps.Intents).
	RelayIntent model.RelayFunc
	// TimeAuth wraps a handler mounted beside the API route table that resolves a caller (the
	// /auth routes that resolve one, the RUM forward and the GitHub proxy) so each request carries
	// an authentication-time accumulator observed once the handler
	// returns, on the server's envoy_dispatch_auth_duration_seconds histogram (timeAuth). A
	// request whose handler resolves no credential (TimeSignIn) records nothing.
	TimeAuth func(http.HandlerFunc) http.HandlerFunc
	// RunGitHubSnippetEvictions removes the GitHub snippet route's hot copies of each repository
	// whose durable invalidation generation moved, on each signal of wake, until ctx ends
	// (runGitHubSnippetEvictions). cmd/dispatch gives it the shared listener's wake on
	// store.GitHubAuthorityChannel.
	RunGitHubSnippetEvictions func(ctx context.Context, wake <-chan struct{})
	// PrepareOpenAPI renders and caches the mounted /api/v2 document before serving starts.
	// A server that does not call it waits to render until the first document request.
	PrepareOpenAPI func() error
	// WarmCommentLists starts the paced build of the comment lists a starting process keeps for
	// readers (warmCommentLists). The process calls it once, as it starts serving.
	WarmCommentLists func()
	// StartHorizonObserver registers the gauge of the safe horizon's lag and starts the loop that
	// observes the horizon for it, which ends with the server's lifetime (startHorizonObserver).
	// Only a process whose roles open the horizon's pool calls it, once, on a server registered
	// with a Store and a metrics registry.
	StartHorizonObserver func()
}

func (s *server) stopAdmission() {
	for _, counted := range s.backgroundKinds() {
		counted.work.Stop()
	}
}

func (s *server) waitBackground() {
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
		{kind: "relay", work: &s.EventRelay.Running},
		{kind: "fetches", work: &s.GithubSnippets.Running},
		{kind: "workers", work: &s.ReadWork},
		{kind: "horizon", work: &s.HorizonObserver},
	}
	if s.TestHooks != nil {
		kinds = append(kinds, countedWork{kind: "test_hooks", work: &s.TestHooks.Running})
	}
	return kinds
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
// goroutine of its own, as the event log's boot mark does (takeBootMark), for a server that has a
// Store. The test hooks' listener is one of those: it needs Deps.TestHooksEnabled and a Store and
// dials on a goroutine of its own, since a process has to be listening before another process
// calls a hook.
func register(mux RouteMux, lifetime context.Context, deps core.Deps) *server {
	return registerWith(mux, lifetime, deps, core.PackageRegistries())
}

func registerWith(mux RouteMux, lifetime context.Context, deps core.Deps, registries core.RouteRegistries) *server {
	if lifetime == nil {
		panic("api.Register: the lifetime parameter is required: it is the context that ends the delivery hub, the event stream relay and every live socket (a test passes t.Context())")
	}
	if splitting := indexesSplittingReaders(core.SearchRowNodeKinds, graphstore.Visibilities(), rowVisibilityAdmitted); len(splitting) > 0 {
		panic("api.Register: the search indexes would hold rows that only some readers of their project may read: " + strings.Join(splitting, "; "))
	}
	set := deps.ProcessRoles
	if set == 0 {
		set = roles.All
	}
	memory := memorybudget.Limit()
	s := &server{Server: &core.Server{
		Deps: deps, Lifetime: lifetime, Telemetry: deps.Telemetry,
		ListAnswers:  newListAnswerCache(memorybudget.Share(memory, listAnswerCacheBytes, memorybudget.Ceiling)),
		CommentLists: newCommentLists(memory),
		Rosters: core.RosterCache{
			Ttl: cmp.Or(deps.RouteRosterTTL, core.RouteRosterTTL), SilenceTTL: core.RouteRosterSilenceTTL,
		},
		ServerRouteState: core.ServerRouteState{RouteRegistries: registries},
	}}
	registerGoingRunEvents(s, deps)
	s.BrokerTokenCheck = s.brokerTokenStillLive
	registerIssueMapsState(s)
	registerQuestionsState(s, deps)
	registerCheckStatesState(s)
	s.NatsExit.Ctx, s.NatsExit.Expire = context.WithCancel(context.Background())
	s.GithubSnippets.Exit = s.NatsExit.Ctx
	s.SourceMapReads = semaphore.NewWeighted(maxSourceMapReads)
	registerSearchState(s, deps)
	s.LiveKinds = map[string]core.LiveKind{
		liveEventsView: {Resumes: true, Start: s.startEventsView},
		liveAgentView:  {Start: s.startAgentView},
	}
	s.EventRelay = newEventStreamRelay(s, lifetime)
	s.EscapeNoticeParties = text.EscapeNoticeParties
	if set.Has(roles.API) {
		s.takeBootMark()
	}
	// The relay's settle notices the waiting requests of this process read (R5,
	// delivery_intent_wait.go): one handler for the channel the relay's settle notifies and one
	// callback for each new connection of the hub, registered here, before cmd/dispatch runs the
	// hub - a registration made after Run panics (pglisten.Hub). Neither blocks: each signals the
	// waiters it names and returns.
	if deps.Notices != nil {
		s.SettleNotices = newSettleNotices()
		deps.Notices.Handle(model.DeliverySettledChannel, s.SettleNotices.Settled)
		deps.Notices.OnConnected(s.SettleNotices.Connected)
		invalidate := func(string) { s.SocketAccess.Invalidate() }
		deps.Notices.Handle(store.AccessChangedChannel, invalidate)
		// A tie any process writes may make a session another person's, so the sessions this
		// process remembers tying are tied again on their next proof (sessionRecords).
		deps.Notices.Handle(events.SessionAccessChannel, func(string) {
			s.SocketAccess.Invalidate()
			s.SessionRecords.Forget()
		})
		deps.Notices.OnConnected(s.SocketAccess.Invalidate)
		deps.Notices.OnConnected(s.SessionRecords.Forget)
	}
	// A test process's hold or rollback of every delivery write (Deps.BeforeDeliveryCommit) is
	// the server's own seam, with the write's transaction dropped: the setting that sets it names
	// the post alone, and the seam's other callers are this package's tests, which read the
	// transaction.
	if deps.BeforeDeliveryCommit != nil {
		hook := deps.BeforeDeliveryCommit
		s.BeforeDeliveryCommit = func(ctx context.Context, _ pgx.Tx, write core.DeliveryWrite) error {
			return hook(ctx, write.PostKind, write.PostID)
		}
	}
	registerDocumentsState(s, deps)
	registerResultsMetrics(s, deps)
	s.AuthSeconds = registerAuthSeconds(deps.Metrics)
	registerSearchMetrics(s, deps)
	registerDeliveryAcceptState(s, deps)
	registerAgentsState(s, deps)
	s.registerInstruments(deps.Metrics)
	s.DeliveryHub = newDeliveryHub(s, lifetime, hubClockOf{s.Clock()})
	if deps.TestHooksEnabled && deps.Store != nil {
		s.TestHooks = startTestHookFanout(s, lifetime)
	}
	s.OpenAPIV2Handler = s.getOpenAPIV2
	routes := s.routes()
	s.ResultsRefusal = resultsOnlyRefusal(routes)
	s.DeploysRefusal = deploysOnlyRefusal(routes)
	s.ApproveRefusal = approveOnlyRefusalFor(routes)
	s.ReadOnlyRefusal = readOnlyRefusalFor(routes)
	s.PublisherRefusal = legionPublisherRefusalFor(routes)
	if refused := callerRuleRefusals(routes, core.SocketMounts); len(refused) > 0 {
		panic("api.Register: the route table holds a route whose caller rule cannot be mounted: " + strings.Join(refused, "; "))
	}
	if set.Has(roles.API) {
		s.mountRouteTable(mux, routes)
	}
	if set.Has(roles.Rooms) {
		s.mountDocumentSocket(mux)
	}
	if set.Has(roles.API) {
		liveSocketPath.Handle(mux, s.liveSocketHandler(s.serveLiveSocket))
	}
	return s
}

func (s *server) mountRouteTable(mux RouteMux, routes []core.ApiRoute) {
	if refused := s.startRefusals(routes); len(refused) > 0 {
		panic(strings.Join(refused, "; "))
	}
	if refused := sightClassRefusals(routes); len(refused) > 0 {
		// A route that states no sight class is one nobody has read for what it answers a caller
		// that does not see its rows, so the table is refused rather than mounted with such a
		// caller served by nothing anyone decided (routeDecl.Sight, sight.go).
		panic("api.Register: the route table holds a route whose sight class the gate cannot hold: " + strings.Join(refused, "; "))
	}
	composed := composedRoutes(s.Deps.Routes, routes)
	registerGoingState(s, composed)
	s.RouteIndex = routeIndexEntries(servedAt(core.ApiV1, composed))
	v2Routes := servedAt(core.ApiV2, routes)
	composedV2 := servedAt(core.ApiV2, composed)
	s.RouteIndexV2 = routeIndexV2Entries(composedV2)
	s.openAPI.routes, s.CapabilityRoutes = v2Routes, composedV2
	s.openAPI.invocationsDeclared = s.Deps.InvocationsDeclared
	// The single reads GET /api/v2/reference-reads answers, each behind its own route's layers
	// (reference_reads.go); a read it names that the table does not hold refuses the table.
	s.ReferenceReads = referenceReadsMux(s, routes)
	agentReads := registerGoingAgentReads(s)
	goingWrites := registerGoingWrites(s)
	for _, route := range routes {
		handler := s.routeHandler(route)
		mux.HandleFunc(route.Method+" "+route.Pattern, handler)
		registerGoingAgentRead(agentReads, route, handler)
		registerGoingWrite(goingWrites, route, handler)
	}
}

func (s *server) mountDocumentSocket(mux RouteMux) {
	if websocket, ok := s.Deps.Docs.(documentSocket); ok {
		documentSocketPath.Handle(mux, s.documentSocketHandler(websocket))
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
		slices.Concat(defaultRefusals(registries.Api.Module, registries.Api.Defaults),
			defaultRefusals(registries.V1Legacy.Module, registries.V1Legacy.Defaults)))
	refuse("api.Register: the route table holds a mutating row the project-scope check cannot decide: ", s.undecidableWrites(routes))
	refuse("api.Register: the route table names the controller rule where it may not stand: ", controllerRuleFaults(routes))
	refuse("api.Register: the route table has invalid read classes or caller-introspection marks: ", readClassRefusals(routes))
	refuse("api.Register: the route table holds a row with no request and response shape: ", shapelessRoutes(routes))
	refuse("api.Register: the route table holds a route whose id the prefix layer cannot decide: ", undecidedIDRoutes(routes))
	refuse("api.Register: the route table holds a route whose request declarations the decoder cannot read: ", undecodableRoutes(routes))
	refuse("api.Register: the route table holds a route that states TargetsPathIssue and is no comment create: ", misplacedIssueTargets(routes))
	return refused
}

func (s *server) routeHandler(route core.ApiRoute) http.HandlerFunc {
	handler := s.routeLayers(route)
	handler = s.addInvocationStepsToRefusals(route, handler)
	// The row's request context is made once, with its transaction tracking and its calls to
	// GitHub tagged as the API's (routeContext).
	handler = s.decideServiceToken(s.decideBrokerToken(routeContext(handler)))
	if route.StatusChangeForm {
		handler = addChangedToRefusals(handler)
	}
	// The access-log line is outermost but for the authentication time (timeAuth), the mount and,
	// on /api/v1, the Link writer (linkSuccessor), none of which answers anything itself, so it
	// records what every layer answered - a keyed replay, a refused login, an early answer the
	// drain held - and the caller the first of them resolved. Compression sits just inside it,
	// with nothing between them but the conditional-read layer and the answers read's timing
	// below, so every one of those answers is compressed for a caller that takes gzip and the line
	// counts the bytes that went on the wire. The two websockets register mounts beside the table
	// carry no compressed answer: the upgrade is not a body, and the frames after it are the
	// socket's (compressAnswers). The route and its version are put on the request before any of
	// them, so every layer that refuses answers for the version, and the code behind reads the
	// route rather than the path (withMountedRoute).
	served := compressAnswers(handler)
	if route.TagsItsAnswers() {
		// Just outside compression, so the ETag of a tagged read's JSON answer - each /api/v2
		// read's, and each /api/v1 read's whose row names TaggedAtV1 - is the hash of the bytes
		// sent, one tag for each content coding (RFC 9110 §8.8.3.3), and inside the access-log
		// line, so the line records the 304 a reader holding that tag is answered
		// (conditional_reads.go).
		served = tagAnswers(served)
	}
	if route.AnswersLatency && s.Deps.AnswersLatency != nil {
		// Just inside the access-log line, so the time of an answers read the keyword fill
		// pauses on is the time the line records for it, every layer of the chain included. The
		// line is timed on the server's clock, which a test hands the Latency too, so the two read
		// one clock.
		served = timedAnswersReads(s.Deps.AnswersLatency, served)
	}
	served = accesslog.HandlerFuncOn(route.Pattern, served, s.Clock(), s.Deps.Logger, s.Deps.Shares)
	// Just outside the access-log line, so the request's time on authentication is observed as
	// its line is written, once, however many layers inside resolved its caller (timeAuth).
	served = s.timeAuth(served)
	if route.Version == core.ApiV1 {
		// Outermost of the writers, so the Link it sets when the status is written follows every
		// layer's answer - a refusal before the handler, a keyed replay, the handler's own - and
		// reads whatever value the handler resolved for it (v1_successor.go).
		served = linkSuccessor(route, served)
	}
	return s.withErrorLines(withMountedRoute(route, core.LoneCRWarner{Callers: &s.LoneCRCallers, Clock: s.Clock()}, served))
}

func (s *server) withErrorLines(next http.HandlerFunc) http.HandlerFunc {
	if s.Deps.ErrorLines == nil {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r.WithContext(errorlines.WithLogger(r.Context(), s.Deps.ErrorLines)))
	}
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

func (s *server) throughLayers(layers []routeLayer, route core.ApiRoute) http.HandlerFunc {
	handler := s.routeOwnHandler(route)
	for _, layer := range layers {
		if layer.applies(route) {
			handler = layer.wrap(s, route, handler)
		}
	}
	return handler
}

type routeLayer struct {
	applies func(core.ApiRoute) bool
	wrap    func(*server, core.ApiRoute, http.HandlerFunc) http.HandlerFunc
	judge   layerJudge
}

func routeLayerTable() []routeLayer {
	return []routeLayer{
		{applies: everyRoute, wrap: (*server).withinSeenDocument, judge: (*server).judgeStepTargets},
		{applies: everyRoute, wrap: (*server).answerMessageIDAsMissing, judge: (*server).judgesNothing},
		{applies: func(route core.ApiRoute) bool { return route.VariesOnAsks }, wrap: func(_ *server, _ core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return varyOnAsks(next)
		}, judge: (*server).judgesNothing},
		{applies: core.ReportsWriteRecipients, wrap: func(s *server, _ core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return s.NameWriteRecipients(next)
		}, judge: (*server).judgesNothing},
		// Just around the handler, inside the keyed layer that spools an upload's body as it
		// spools every upload's: the handler reads the upload's declared fields and its file
		// through the decoder (v2Body, v2Upload), and never r.FormValue.
		{applies: core.ApiRoute.Decoded, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return s.readV2Upload(mustV2Decoder(route), next)
		}, judge: (*server).judgeV2Upload},
		{applies: core.KeyedMethod, wrap: (*server).keyedWrites, judge: (*server).judgesNothing},
		// Just outside the keyed layer, so an approve-only token's keyed answer of an ask that is no
		// approval request is refused before the layer looks its key up, claims it or replays what
		// it holds (approve_policy.go). Every check outside this one has run before it.
		{applies: core.KeyedMethod, wrap: (*server).gateApproveOnlyAskAnswer, judge: (*server).judgeApproveOnlyAskAnswer},
		{applies: func(route core.ApiRoute) bool { return route.RefusesClosedOwner }, wrap: (*server).refuseUploadToAClosedIssue, judge: (*server).judgeClosedOwner},
		{applies: everyRoute, wrap: (*server).gateCallerRuleLate, judge: (*server).judgeCallerRuleLate},
		{applies: func(route core.ApiRoute) bool { return !route.Decoded() }, wrap: (*server).checkOwnerlessCommentAtBodyRead, judge: (*server).judgesNothing},
		// After the decoder has read the body and outside the keyed layer, so a value the
		// credential lacks the scope for is refused before the handler runs and claims no
		// idempotency key (authorities_v2.go).
		{applies: core.ApiRoute.Decoded, wrap: (*server).gateV2Authorities, judge: (*server).judgeV2Authorities},
		// Just outside the authority gate, so an approve-only token's state is judged first, on the
		// body the decoder read within its bound, as the authority gate always judged it
		// (approve_policy.go).
		{applies: core.ApiRoute.Decoded, wrap: (*server).gateApproveOnlyStates, judge: (*server).judgeApproveOnlyStates},
		{applies: core.ApiRoute.Decoded, wrap: (*server).gateCredentialCreationStates, judge: (*server).judgeCredentialCreationStates},
		{applies: core.ApiRoute.Decoded, wrap: (*server).refuseOwnerlessCommentAfterDecoder, judge: (*server).judgeOwnerlessComment},
		{applies: core.ApiRoute.Decoded, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return s.readV2Body(mustV2Decoder(route), next)
		}, judge: (*server).judgeV2Body},
		// A write made for a run of the command bar: the one reader of its header, inside the
		// checks below, so a caller they refuse is told that first, and outside the keyed
		// layer and the upload's spool, so a run it refuses claims no key and costs no body
		// (withinGoingRun). A refused request whose key already holds an answer still reaches
		// the keyed layer, which answers it from that key alone and never runs its handler
		// (answerRefusedRun): so a retry after its run ended reads the write it made, and no
		// handler runs a write for a run this check did not admit. Inside the keyed layer the
		// replay would come first by itself, but a refused run would then claim its key, and
		// the same intent sent again without the header would be answered the key reused.
		{applies: routeWrites, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return s.withinGoingRun(next, core.KeyedMethod(route))
		}, judge: (*server).judgesNothing},
		{applies: routeWrites, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			var decoder *v2Decoder
			if route.Decoded() {
				decoder = mustV2Decoder(route)
			}
			return s.gateDelegatedWrite(route, decoder, next)
		}, judge: (*server).judgeDelegatedWrite},
		// Just inside the project check, once the project the row writes is known and a
		// credential named for another project was refused it, and outside the keyed layer, so a
		// row that names the controller rule admits its project's controller there, or refuses
		// a credential that lacks the row's scopes before it claims an idempotency key
		// (gateControllerRule).
		{applies: routeUsesControllerRule, wrap: (*server).gateControllerRule, judge: (*server).judgeControllerRule},
		{applies: routeWrites, wrap: (*server).withinProjectScope, judge: (*server).judgeProjectScope},
		// The sight gate, just inside the prefix layer, so the row it reads is the whole id the
		// handler reads (sight.go).
		{applies: everyRoute, wrap: (*server).holdToSight, judge: (*server).judgeSight},
		// Just inside the prefix layer and outside every other, so a request for an ask, or for a
		// comment's create an issue, of a project its caller does not read is marked before any layer
		// or the handler reads it, and each read of it by its name answers as for a name no row has
		// (withinSeenTarget).
		{applies: everyRoute, wrap: (*server).withinSeenTarget, judge: (*server).judgeSeenTarget},
		{applies: everyRoute, wrap: (*server).resolveIDPrefixes, judge: (*server).judgeIDPrefixes},
		{applies: everyRoute, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return s.refuseUnstorableParameters(route.Pattern, next)
		}, judge: (*server).judgesNothing},
		{applies: core.ApiRoute.Decoded, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return s.readV2Query(mustV2Decoder(route), next)
		}, judge: (*server).judgesNothing},
		{applies: everyRoute, wrap: (*server).asOfGate, judge: (*server).judgesNothing},
		{applies: everyRoute, wrap: (*server).gateCallerRule, judge: (*server).judgeCallerRule},
		{applies: routeWrites, wrap: (*server).writeNeedsASignedInPerson, judge: (*server).judgeSignIn},
		{applies: routeWrites, wrap: func(s *server, _ core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return s.refuseChangedLogin(next)
		}, judge: (*server).judgesNothing},
		{applies: everyRoute, wrap: (*server).gateCallerScopes, judge: (*server).judgeCallerScopes},
		{applies: everyRoute, wrap: func(s *server, route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return s.RefuseLimitedToken(route, next)
		}, judge: (*server).judgeLimitedToken},
		{applies: everyRoute, wrap: func(_ *server, _ core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
			return varyOnDisplayTrees(next)
		}, judge: (*server).judgesNothing},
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
		{applies: routeWrites, wrap: (*server).drainBeforeAnswer, judge: (*server).judgeBodyDrain},
	}
}

func everyRoute(core.ApiRoute) bool { return true }

func routeWrites(route core.ApiRoute) bool { return route.Method != http.MethodGet }

func (s *server) liveSocketHandler(serve http.HandlerFunc) http.Handler {
	admitted := s.RefuseLimitedToken(core.SocketRoute(core.LiveSocketPattern), trackTransactions(s.socketGate(core.LiveSocketPattern,
		s.holdUntilPrivate("GET "+core.LiveSocketPattern, s.liveSocketViewer, s.WriteAuthenticationError,
			s.refuseUnstorableParameters(core.LiveSocketPattern, serve)))))
	return accesslog.HandlerOn(core.LiveSocketPattern, s.trackBrokerSocketKept(awaitLiveUpgrade(s.whileCallerResolves(
		s.callerStillResolves, nil, s.timeAuth(s.decideBrokerToken(admitted))))), s.Clock(), s.Deps.Logger, s.Deps.Shares)
}

// liveSocketViewer is the live socket's viewer read for its sight gate (holdUntilPrivate). The
// caller gate in front of it has resolved the caller (socketGate), and nothing behind it resolves
// the caller again, so it observes the upgrade's time on authentication, signals the resolution
// (liveUpgradeResolved), so the socket's checks start, and then reads the admitted caller's viewer
// (liveSocketViewerOf). An upgrade the caller gate refuses signals nothing and ends its checks'
// wait with its request.
//
// A check that closes the socket while that read waits cancels the read with the socket's context
// (whileCallerResolves). The upgrade then answers what the check found (socketCheckRefusal), not
// the read it cut. With no check's end held, as when the client went away, the read's own error
// stands.
func (s *server) liveSocketViewer(r *http.Request) (*http.Request, model.Viewer, bool, error) {
	core.AuthTimeOf(r.Context()).Observe()
	liveUpgradeResolved(r)
	r, viewer, resolved, err := s.liveSocketViewerOf(r)
	if err != nil && r.Context().Err() != nil {
		if ended := socketCheckEndOf(r); ended != nil {
			return r, viewer, resolved, socketCheckRefusal(ended)
		}
	}
	return r, viewer, resolved, err
}

// socketCheckRefusal is the answer to an upgrade whose socket's check ended with ended before
// the upgrade was admitted: what a request with the same credential is answered where the check
// judged it, and a fault of the server's where it had no answer in time. A check past its bound
// or its own broker deadline is errCheckPastBound, which is 500 INTERNAL, not a token refusal.
// A prompt broker failure keeps its 503 and retry interval; an established socket uses that
// same cause to reconnect instead (whileCallerResolves).
func socketCheckRefusal(ended error) error {
	if refusal, refused := core.BrokerTokenRefusal(ended); refused {
		return refusal
	}
	return ended
}

// liveUpgradeResolvedKey carries, on a live socket's request, the channel the sight gate's viewer
// read closes once the upgrade's own resolution of its caller has returned (liveSocketViewer,
// liveUpgradeResolved). whileCallerResolves arms the socket's first check only once it has closed.
type liveUpgradeResolvedKey struct{}

// awaitLiveUpgrade puts a fresh liveUpgradeResolvedKey channel on each live socket's request,
// outside whileCallerResolves, so the checks' copy of the request carries it.
func awaitLiveUpgrade(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(context.WithValue(r.Context(), liveUpgradeResolvedKey{}, make(chan struct{}))))
	}
}

// liveUpgradeResolved closes the liveUpgradeResolvedKey channel r carries, where it carries one.
// It runs once for each upgrade (liveSocketViewer): a second close would panic.
func liveUpgradeResolved(r *http.Request) {
	if resolved, ok := r.Context().Value(liveUpgradeResolvedKey{}).(chan struct{}); ok {
		close(resolved)
	}
}

// trackTransactions marks the request's context for the pool's nested-acquire check
// (poolguard.WithTransactionTracking), for a mount beside the route table: the websockets.
func trackTransactions(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(poolguard.WithTransactionTracking(r.Context())))
	}
}

// routeContext is the request context of a row of the route table, made in one copy of the
// request: transaction tracking, as trackTransactions marks it, and every call to GitHub the row
// makes tagged as the API's (GitHubCaller), as TagGitHubCalls tags it. The results read tags its
// own calls narrower (ResultsCaller, deriveCIResults).
func routeContext(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := githubrate.WithCaller(poolguard.WithTransactionTracking(r.Context()), core.GitHubCaller)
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

// whileCallerResolves serves a connection that outlives its request, a websocket, only while the
// credential it was admitted with resolves: a CredentialCheck after the connection opens, and
// after each check that found the caller still resolving, a CredentialCheck after that check
// started, it asks stillResolves of the request again, and once that refuses (a logout, a
// membership the sign-in issuer no longer confirms, a revoked token) it cancels the connection's
// context, on which the document server and the live socket close the socket. stillResolves is the
// mount's own admission asked again, never a wider one: the live socket's is callerStillResolves,
// which resolves whichever credential admitted it, and the document socket's is
// documentSocketStillResolves, which checks only the selected credential: a broker-issued token, a
// personal bearer, a cookie, or an Identity-Aware Proxy assertion. A different credential cannot
// keep the socket open once the selected one ends. The check runs beside the handler, which holds
// pooled connections of its own while it admits and serves the socket, so it takes a mark of its
// own for the pool (poolguard.ForConcurrentWorker), never the request's, which the handler may
// hold: on the document socket it runs inside trackTransactions (poolguard.ErrNestedAcquire). It
// resolves on a context detached from the access-log line, which names the caller the socket was
// admitted as (accesslog.Detached).
//
// The check is apart from the live socket's ping, which it sends every defaultStreamHeartbeat,
// fifteen seconds, so a check each second (defaultCredentialCheck) costs the page no frame. It
// reads the process's identity cache and a broker token's kept answer, so it costs no statement
// and no introspection while the entry it reads stands. The document socket's read of its
// credential's project (readsRoom), which is statements, runs on a timer of its own, once each
// roomReadInterval from the admission's hand-off (seenDocumentSocket, roomReadsFrom), after the
// upgrade's own read of the project, on a goroutine of its own and at most one at a time. The
// checks go on each second while it runs, and the wake at a broker token's kept answer's end too,
// and a check that is held delays neither its start nor its answer, which closes the socket as a
// check's refusal would. One check runs at a time: while a check's answer is pending the loop takes
// no check tick.
//
// A check, and a project read, that has not answered within socketCheckBound on the real clock
// closes the socket for a reopen (errCheckPastBound), whatever it waits on: a joined identity
// read, an identity issuer, the broker, the pool. The bound is on the real clock, not the
// server's, as the identity cache's own read bound is, so a test that moves a fake for the checks
// fires no bound (defaultSocketCheckBound says why three seconds). A check whose identity reads
// both answered too late to hand on (identity.ErrStaleAnswer) closes the socket for a reopen too.
//
// From the cancel on, whatever its cause - the refusal's, which has none, or the expiry's below - a
// document socket carries no room update, only the remaining payload of a frame already admitted
// and, when the cause sends one, the close. No message its page completes reaches the room,
// whenever it began: the document service reads this request's context itself, as well as the
// socket's own, each time it decides a frame either way (docs/socket_end.go).
//
// Under DISPATCH_IDENTITY=iap a websocket is the one request whose assertion ages. IAP signs a
// fresh assertion for every request it passes. Google gives an assertion at most ten minutes.
// The verifier also allows oidc.IAPClockSkew past its expiry. A check returns
// identity.ErrCredentialExpired only for an expired assertion whose other checks still pass:
// IAP's key set verifies it and its person is still admitted. The first check that observes this
// error cancels the context with errCredentialExpired to rotate the socket.
//
// The live socket closes with contracts.LiveSocketMaxAgeClose (4001, reason "credential expired",
// liveSocket.write), on which the page reopens it at once and shows nothing. The document socket
// closes with the frame ygo sends for that cause: contracts.DocumentAdmissionRevokedCloseCode
// (4412, DOC_ADMISSION_REVOKED), on which the provider reconnects. The reopened socket's upgrade
// carries a fresh assertion, judged again as any upgrade is. An expired assertion cannot admit
// the reopened socket, and the rotation does not treat its person as no longer admitted.
// An IAP user's sockets each reopen about every ten minutes.
//
// Any other refusal at a check closes the live socket with 1008 and the document socket with
// no close frame, which its peer reads as 1006. This includes an expired assertion that IAP's keys
// no longer verify (a key IAP withdrew) or whose person is no longer admitted.
//
// A broker-issued token's check that reaches its own deadline or cannot reach the broker closes
// its socket for a reopen in the same way; the reopened upgrade asks the broker afresh.
//
// No check of a socket is armed before its upgrade has resolved its caller, a broker-issued
// token's verification included: a check armed at the request's arrival would join the read the
// upgrade waits on - an identity read, a sign-in's membership renewal, a wait for the pool, the
// broker's introspection - and, past socketCheckBound or at a broker check's deadline, cancel
// this context, the parent of the upgrade's own, so it would refuse the upgrade it was there to
// keep. That verification waits for the broker as long as the introspection's own bound allows
// (ciphertoken's introspectTimeout). A live socket's first check is armed CredentialCheck after
// that resolution has returned (liveUpgradeResolvedKey). The resolution is the caller gate's
// (socketGate), and liveSocketViewer signals it before it reads the caller's viewer, so the checks run
// beside that read, and beside serveLiveSocket's read of the page's build (retiredBuild) after it.
// A document socket's checks start once its caller gate has resolved its caller
// (refuseDocumentSocketCredential) and decideDocumentSocketCaller has decided who the socket is,
// before the sight gate reads its viewer (documentSocketViewer) and its room's
// project (seenDocumentSocket), so they run beside those reads. A check that closes the socket
// while any of these reads waits cancels it, and the upgrade is refused with what the check
// found, its refusal as a request is refused, or 500 where it had no answer in time
// (socketCheckEnd, socketCheckRefusal); serveLiveSocket and seenDocumentSocket give that answer,
// before they upgrade, for any check that closed the socket by the time their reads returned. No
// read's wait so adds anything to how long a revoked credential's socket outlives it. A broker
// token's socket's first check falls at the end of the kept answer its upgrade's verification
// read (brokerTokenActor) where that end comes first, and at once where that end has passed by
// the time the checks start (wakeAtKeptEnd).
//
// For a live socket whose upgrade spans a revocation, the ten seconds a revoked credential's
// socket may outlive it rest on the identity cache, not on the socket's own clock: the upgrade's
// resolution may take an answer read before the revocation, and no caller takes an admitting
// answer read IdentityCacheTTL or more after its read began (identity.Cache's joinOnce,
// identity.ErrStaleAnswer), so the checks from that resolution on read afresh within the bound
// defaultSocketCheckBound states. A live mount whose chain never sends the resolution's signal
// (liveUpgradeResolved, which liveSocketViewer sends) leaves its socket unchecked for its whole
// life, since its first check waits for that signal.
func (s *server) whileCallerResolves(stillResolves, readsRoom func(*http.Request) error, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.SocketHandlers.Begin(1) {
			s.WriteHandlerError(w, r, core.ErrShuttingDown)
			return
		}
		defer s.SocketHandlers.Done()
		var checking duty.Work
		defer checking.Wait()
		ctx, closeConnection := context.WithCancelCause(r.Context())
		defer closeConnection(nil)
		end := &socketCheckEnd{}
		check := r.WithContext(poolguard.ForConcurrentWorker(accesslog.Detached(ctx)))
		closeFor := func(err error) {
			// Only a close the loop decides is held: a check the client's own close cut answers
			// as one with no answer in time would, which is no answer to give that client.
			if ctx.Err() == nil {
				end.hold(err)
			}
			if errors.Is(err, identity.ErrCredentialExpired) || errors.Is(err, errCheckPastBound) ||
				errors.Is(err, identity.ErrStaleAnswer) || errors.Is(err, ciphertoken.ErrBrokerUnreachable) {
				closeConnection(core.ErrCredentialExpired)
			} else {
				closeConnection(nil)
			}
		}
		checking.Go(func() {
			// The check runs on the server's clock, so a test that drives a fake decides when
			// the caller is resolved again rather than shortening the interval.
			kept, _ := check.Context().Value(core.BrokerSocketKeptKey{}).(*core.BrokerSocketKept)
			if resolved, ok := check.Context().Value(liveUpgradeResolvedKey{}).(chan struct{}); ok {
				s.LiveChecksAwaitingUpgrade.Add(1)
				select {
				case <-ctx.Done():
					return
				case <-resolved:
				}
			}
			// next is when the next check falls, and checkedFrom when the check last taken
			// began, the zero time before the first.
			var next, checkedFrom time.Time
			if kept != nil {
				next = s.Clock().Now().Add(s.Deps.CredentialCheck)
			}
			// The project read counts from the admission's hand-off (roomReadsFrom), so none waits
			// beside the admission's own read on the same tables and refuses a sound upgrade at its
			// bound; a request that carries no hand-off reads no project. readAt is when the next
			// read is due, the zero time until the hand-off. A read due by a check's moment starts
			// before that check where no read is in flight, whatever order their timers fired in;
			// one due while a read runs starts once that read answers (the tick below).
			var handOff *roomHandOff
			var handedOn <-chan struct{}
			if readsRoom != nil {
				if handOff = roomReadsFrom(check); handOff != nil {
					handedOn = handOff.done
				}
			}
			var readAt time.Time
			var reads clock.Timer
			var readDue <-chan time.Time
			defer func() {
				if reads != nil {
					reads.Stop()
				}
			}()
			takeHandOff := func() {
				handedOn = nil
				readAt = handOff.at.Add(roomReadInterval)
				reads = s.Clock().NewTimerAt(readAt)
				readDue = reads.C()
			}
			checks := s.Clock().NewTimer(s.Deps.CredentialCheck)
			defer checks.Stop()
			wakeAtKeptEnd := func() {
				if kept == nil {
					return
				}
				// Without waking at the kept answer's end, the check that finds it ended starts
				// anywhere inside the CredentialCheck second before its deadline, so a sound
				// socket would close for a reopen whenever the broker's answer took longer than
				// what remained of that second. An end that has already passed is checked at
				// once when no check has begun since it: the check after one that began before
				// the end and returned after it, and a first check whose end passed before the
				// checks started. An end at or before the last check's start is one that check
				// took and did not refresh, as where a test replaces brokerTokenCheck, and it
				// waits for the next check rather than re-arm the timer at once on every pass.
				until := kept.Get()
				if until.IsZero() || !until.Before(next) {
					return
				}
				switch now := s.Clock().Now(); {
				case until.After(now):
					next = until
					checks.ResetAt(until)
				case until.After(checkedFrom):
					next = now
					checks.ResetAt(now)
				}
			}
			wakeAtKeptEnd()
			// roomRead is the answer of the project read in flight, nil while none is. The loop
			// takes the read's timer only while no read is in flight, as it takes a check's tick
			// only while no check is, so a timer that fires during a read starts the next read as
			// soon as that one has answered.
			var roomRead <-chan error
			readIsDue := func() {
				readAt = s.Clock().Now().Add(roomReadInterval)
				reads.ResetAt(readAt)
				s.RoomReadsStarted.Add(1)
				// A mark of its own for the pool, since the checks go on beside it.
				roomRead = s.startBoundedCheck(check.WithContext(poolguard.ForConcurrentWorker(check.Context())), readsRoom)
			}
			// checked is the answer of the check in flight, nil while none is.
			var checked <-chan error
			for {
				var tick <-chan time.Time
				if checked == nil {
					tick = checks.C()
				}
				var due <-chan time.Time
				if roomRead == nil {
					due = readDue
				}
				select {
				case <-ctx.Done():
					return
				case <-handedOn:
					takeHandOff()
				case <-due:
					readIsDue()
				case err := <-roomRead:
					roomRead = nil
					s.RoomReadsAnswered.Add(1)
					if err != nil {
						closeFor(err)
						return
					}
				case <-tick:
					// A read due by this check's moment starts before the check where no read
					// is in flight; one due while a read runs starts once that read answers.
					select {
					case <-handedOn:
						takeHandOff()
					default:
					}
					if roomRead == nil && !readAt.IsZero() && !s.Clock().Now().Before(readAt) {
						readIsDue()
					}
					checkedFrom = s.Clock().Now()
					next = checkedFrom.Add(s.Deps.CredentialCheck)
					// The check resolves the admission's credential from a detached copy of
					// the request, which for a broker-issued token asks the broker's answer
					// alone rather than the proof the upgrade already spent
					// (brokerTokenCheck). Its context is the socket's child, so a close the
					// project read decides ends it.
					checked = s.startBoundedCheck(check, stillResolves)
				case err := <-checked:
					checked = nil
					if err == nil {
						checks.ResetAt(next)
						wakeAtKeptEnd()
					}
					// Counted once the check after it is armed, and before a refusal closes the
					// socket, so a test that waits on the count reads where that check falls.
					s.HeartbeatChecks.Add(1)
					if err != nil {
						closeFor(err)
						return
					}
				}
			}
		})
		handler(w, r.WithContext(context.WithValue(ctx, socketCheckEndKey{}, end)))
	}
}

// socketCheckEndKey carries, on the request whileCallerResolves hands its handler, the
// *socketCheckEnd of that request's socket.
type socketCheckEndKey struct{}

// socketCheckEnd is the error of the check that closed a socket (whileCallerResolves' closeFor),
// held only where the socket's context was still live, so a close the client caused holds none.
// The live socket's sight gate reads it once its viewer read has failed (liveSocketViewer), and
// serveLiveSocket once its read of the page's build has returned (retiredBuild), before it
// upgrades; the document socket's gate reads it once its viewer read has failed
// (documentSocketViewer), and seenDocumentSocket once its room's reads have returned, before it
// hands the socket on. A check that closes the socket while any of those reads waits cancels that
// read, and the upgrade answers the check.
type socketCheckEnd struct {
	mu  sync.Mutex
	err error
}

func (e *socketCheckEnd) hold(err error) {
	e.mu.Lock()
	e.err = err
	e.mu.Unlock()
}

// socketCheckEndOf is the error the check that closed r's socket ended with, or nil where none has
// or r carries no socketCheckEnd.
func socketCheckEndOf(r *http.Request) error {
	end, ok := r.Context().Value(socketCheckEndKey{}).(*socketCheckEnd)
	if !ok {
		return nil
	}
	end.mu.Lock()
	defer end.mu.Unlock()
	return end.err
}

// errCheckPastBound is startBoundedCheck's answer for a check that did not answer within
// socketCheckBound, on which whileCallerResolves closes the socket for a reopen.
var errCheckPastBound = errors.New("the socket's check did not answer within its bound")

// startBoundedCheck runs check of r on a goroutine of its own and answers the channel its answer
// comes on, so the socket's loop takes other answers while it waits. The answer is check's, or
// errCheckPastBound once socketCheckBound (zero: defaultSocketCheckBound) has passed on the real
// clock with no answer, or with an answer the bound's end caused. The context check runs on ends at
// the bound, so a read it waits on stops then; a check that does not read it still leaves its
// socket's loop at the bound.
func (s *server) startBoundedCheck(r *http.Request, check func(*http.Request) error) <-chan error {
	answered := make(chan error, 1)
	if !s.ReadWork.Go(func() {
		ctx, cancel := context.WithTimeoutCause(r.Context(), cmp.Or(s.SocketCheckBound, defaultSocketCheckBound), errCheckPastBound)
		defer cancel()
		answer := make(chan error, 1)
		if !s.ReadWork.Go(func() { answer <- check(r.WithContext(ctx)) }) {
			answered <- core.ErrShuttingDown
			return
		}
		select {
		case err := <-answer:
			if err != nil && errors.Is(context.Cause(ctx), errCheckPastBound) {
				err = errCheckPastBound
			}
			answered <- err
		case <-ctx.Done():
			answered <- context.Cause(ctx)
		}
	}) {
		answered <- core.ErrShuttingDown
	}
	return answered
}

// roomReadInterval is how often an open document socket reads whether the credential that admitted
// it still reads the project of the room's document (documentSocketStillReadsRoom), on a timer of
// its own (whileCallerResolves). The project read is statements, so it keeps that pace beside the
// checks, which judge the credential every CredentialCheck from memory.
const roomReadInterval = 15 * time.Second

func refusedStatus(refused *apicode.Refused, r *http.Request) int {
	_, status, _ := core.CodePair(core.RequestAPIVersion(r), refused.Code)
	return status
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

func limitedGateActor(caller core.RuleCaller) model.Actor {
	if caller.Broker || caller.Actor.Owner != nil {
		return caller.Actor
	}
	return model.Actor{}
}

const (
	legionPublisherStagingRepo = "cybermonklabs/legion"
	legionPublisherStagingBy   = "started"
)

func legionPublisherRefusalFor(routes []core.ApiRoute) string {
	var listed []string
	for _, route := range routes {
		if route.PublisherReads {
			listed = append(listed, route.Method+" "+route.Pattern)
		}
	}
	return "this credential is Legion's staging publisher token, which must be read-only and may call only " +
		strings.Join(listed, ", ") + " (repo=" + legionPublisherStagingRepo + ", by=" + legionPublisherStagingBy + ")" +
		callerIntrospectionRefusalSuffix(routes)
}

func deploysOnlyRefusal(routes []core.ApiRoute) string {
	var listed []string
	for _, route := range routes {
		if route.DeploysScope {
			listed = append(listed, route.Method+" "+route.Pattern)
		}
	}
	return "this request's credential is a deploys token, which may call only the routes Dispatch's deploys list names (" +
		strings.Join(listed, ", ") + ")" + callerIntrospectionRefusalSuffix(routes)
}

// resultsOnlyRefusal is the message of every 403 RESULTS_ONLY_TOKEN refuseLimitedToken answers:
// the routes that state ResultsScope, in words, in the order routes() mounts them (by pattern and
// then method), followed by the mounted caller-introspection routes (callerIntrospectionRefusalSuffix).
// It is built once from the rows of the route table (register), so it names every such route a
// running Dispatch mounts, and no other. Only a route file states ResultsScope, so every route
// of the results list is a /api/v1 route.
func resultsOnlyRefusal(routes []core.ApiRoute) string {
	var listed []string
	for _, route := range routes {
		if route.ResultsScope {
			listed = append(listed, route.Method+" "+route.Pattern)
		}
	}
	return "this request's credential is a results token, which may call only the routes Dispatch's results list names (" +
		strings.Join(listed, ", ") + ")" + callerIntrospectionRefusalSuffix(routes)
}

// callerIntrospectionRefusalSuffix is the end of the message that refuses a results-only, a
// deploys-only, an approve-only or a read-only token, or Legion's staging publisher: the
// caller-introspection routes the server mounts, which each of them may also call. The same
// message names both sets of routes on every refusal, /api/v1 and GET /ws/live included.
func callerIntrospectionRefusalSuffix(routes []core.ApiRoute) string {
	var names []string
	for _, route := range routes {
		if route.CallerIntrospection {
			names = append(names, route.Method+" "+route.Pattern)
		}
	}
	if len(names) == 0 {
		return ": nothing ran"
	}
	return " and the caller-introspection routes (" + strings.Join(names, ", ") + "): nothing ran"
}

func readOnlyRefusalFor(routes []core.ApiRoute) string {
	var refused []string
	for _, route := range routes {
		if route.Method == http.MethodGet && route.Read.Writes == core.ReadWritesNothingForAPI && route.Read.RefuseReadOnly {
			refused = append(refused, route.Method+" "+route.Pattern)
		}
	}
	message := "this request's credential is a read-only token, which may call only the GET routes Dispatch classes as reads"
	if len(refused) > 0 {
		message += " (all but " + strings.Join(refused, ", ") + ")"
	}
	return message + callerIntrospectionRefusalSuffix(routes)
}

func (s *server) asOfGate(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	absent := route.AbsentFields
	answers := route.Read.AsOf == core.AsOfAnswersForAPI
	queryDecoded := route.Decoded()
	notServed := core.AsOfParameter + ": " + name + " holds no history; it answers the present only"
	gated := !core.CallerKindFactsOf(route.Caller.Kind).NoCredential
	return func(w http.ResponseWriter, r *http.Request) {
		var credential *model.Credential
		if gated {
			admitted, ok := s.AdmittedCredential(w, r)
			if !ok {
				return
			}
			credential = admitted
		} else {
			credential = core.ResolvedCredential(r.Context())
		}
		if credential != nil && credential.ReadOnly && !credential.Cut.IsZero() {
			if answers {
				serveAtCut(w, r, name, absent, asof.CutAt(credential.Cut), accesslog.CutFromToken, next)
				return
			}
			next(w, r)
			return
		}
		// A decoded row's decoder refuses a key its query does not declare, as_of among them, so
		// the gate reads as_of only where the row answers it and its query declares it
		// (asOfQuery): GET /api/v2/me/inbox (v2AsOf).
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
			sent = queryNames(r.URL.RawQuery, core.AsOfParameter)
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
			core.WriteError(w, r, apicode.InvalidAsOf, fmt.Sprintf(
				"as_of: the query names as_of and does not decode (%v): send a query in which each pair decodes", undecodable))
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
		if err := s.Deps.Store.Pool.QueryRow(r.Context(), selectNowQuery).Scan(&now); err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("read the database's present time to check as_of: %w", err))
			return
		}
		if cut.Time().After(now) {
			core.WriteError(w, r, apicode.InvalidAsOf, fmt.Sprintf(
				"as_of %s is later than the database's present time, %s: a read at a past time answers only a time that is past",
				cut, core.CutText(now)))
			return
		}
		if !gated {
			if _, decided := r.Context().Value(core.ResolvedCallerKey{}).(core.ResolvedCaller); !decided {
				r = s.WithResolvedCaller(r)
			}
		}
		serveAtCut(w, r, name, absent, cut, accesslog.CutFromAsOf, next)
	}
}

const selectNowQuery = "select now()"

// queryNames reports whether a pair of the raw query raw names key: its key, as sent or decoded, is
// key. It reads the pairs that url.ParseQuery drops too. url.ParseQuery splits the pairs at & and
// drops each pair that holds a semicolon, so each part of such a pair between its semicolons is
// read as a pair here.
func queryNames(raw, key string) bool {
	for pair := range strings.SplitSeq(raw, "&") {
		for part := range strings.SplitSeq(pair, ";") {
			sent, _, _ := strings.Cut(part, "=")
			if sent == key {
				return true
			}
			if decoded, err := url.QueryUnescape(sent); err == nil && decoded == key {
				return true
			}
		}
	}
	return false
}

func (s *server) settingsWriter(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	if s.CallerHoldsScope(r, model.ScopePerson) {
		return s.ActingPerson(w, r)
	}
	if !core.ActorNamesWriter(supplied) {
		sent := core.RequestSessionSent(r)
		apiform.WarnLoneCR(r.Context(), "session", sent)
		if session := strings.TrimSpace(sent); session != "" {
			supplied = &model.Actor{Kind: "session", ID: session}
		}
	}
	return s.RequireActor(w, r, supplied)
}

// requireCallerScope refuses a request whose credential does not hold one scope, for a field
// that is not a route's own gate: the claim's `force` (issue_claim.go), which every
// authenticated caller may send and only a person's own credential may set. Where such a check
// passes a caller it lacks the scope for rather than refusing it, callerHoldsScope above is the
// predicate to read instead.
func (s *server) requireCallerScope(w http.ResponseWriter, r *http.Request, scope string) bool {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return false
	}
	if err := fieldScopeRefusal(caller.Credential, scope); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

func fieldScopeRefusal(credential *model.Credential, scope string) error {
	if credential.Holds(scope) {
		return nil
	}
	return core.MissingScopeError(scope, fmt.Sprintf(
		"this request's credential does not hold the %s scope, which this field requires", scope))
}

// The reasons a route's DecisionBlockExempt gives for leaving an ask block in its body unrefused.
// The ask writes are left alone by one decision: the same card is drawn for an ask block written
// in an ask's question, an option's label, an answer's text or a resolution's reason, and none of
// those writes is refused, because an ask already reaches a person, so a block inside one is ugly
// rather than silent; because that wording is held by the ask's own check
// (asking.RefuseLongWording) and not by the body bound the rule sits beside; and because refusing a
// person's answer text would stop the person answering the ask, which the rule exists to keep
// possible. Each /api/v2 route of the same writes is left alone for its /api/v1 route's reason.
const (
	askEditExemption = "an edit's question and options are held by asking.RefuseLongWording against the ask as it will be stored, and an ask block in an ask is left alone, as an ask's own wording is"
	reviewExemption  = "while an approval request is open this route answers it, closing the ask with asking.Asks.AnswerRequest, and the decision that leaves an ask's own wording alone leaves an answer's text alone too; the same reason text reaches the stored review unchecked through POST /api/v1/asks/{id}/answer (asks/routes/end.go), so refusing one side would be inconsistent rather than protective. An ask block written there still draws a card nobody can answer on the approval chip"
	handoffExemption = "the body is one JSON object, held to contracts.DispatchHandoffBodyMax and stored as sent with each CR LF and lone CR of its whitespace written as a line feed (handoffs.go); every reader is given its fields as JSON and none of it as Markdown, so no decision card is ever drawn from it"
)
