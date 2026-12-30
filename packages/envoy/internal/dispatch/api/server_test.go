package api

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	sharedwait "github.com/sjawhar/envoy/testwait"
)

const apiTestParallelism = 8

type refusalPanics struct{ store.Conn }

func (c refusalPanics) CheckContext(ctx context.Context, method string) error {
	if err := c.Conn.CheckContext(ctx, method); err != nil {
		panic(err)
	}
	return nil
}

func panicOnARefusalAtACut(inner store.Conn) store.Conn { return refusalPanics{Conn: inner} }

// TestMain sets the package's default -parallel (apiTestParallelism), sends the default log to
// a file (sendDefaultLoggerToFile), and runs the tests through the Dispatch harness's Main, which
// waits for their databases to drop and drops the templates the binary made for itself (Open's,
// the server's, stays on the server), and through testnats.Main, which removes the shared NATS
// server used by the CI verification route tests. Each merge-window harness's origin is a copy of
// the one built for the binary (mergewindowtest.Run). The contract rows' broker databases are each a
// test's own (brokerstoretest.URL), dropped in that test's cleanup, so no broker harness wraps the
// run. DISPATCH_API_ISSUE_LIST_CORPORA names the issue-list corpora made before the tests
// (eagerIssueListCorpora), whose seeds then spend the target's time and not a case's.
func TestMain(m *testing.M) {
	PanicOnMisnamedAbsentForTest()
	if err := flag.Set("test.parallel", strconv.Itoa(apiTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	storetest.SetDefaultDecorators(asof.Decorate, panicOnARefusalAtACut)
	if err := sendDefaultLoggerToFile(); err != nil {
		fmt.Fprintf(os.Stderr, "dispatch api tests: %v\n", err)
		os.Exit(1)
	}
	filled, from, err := eagerIssueListCorpora()
	if err != nil {
		fmt.Fprintf(os.Stderr, "dispatch api tests: %v\n", err)
		os.Exit(1)
	}
	store.ObserveUndeclaredRulesForTest(recordUndeclaredRule)
	observeSnapshotOnceBegan = recordSnapshotOnceBegan
	lostReaderObserver = recordLostReader
	code := storetest.RunEagerFrom(func() int { return mergewindowtest.Run(func() int { return testnats.Main(m) }) }, from, filled...)
	if undeclared := undeclaredContentWrites(); len(undeclared) > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: routes not declared WritesContent wrote caller content in this run (TestOnlyDeclaredRoutesWriteContent):\n\t%s\n",
			strings.Join(undeclared, "\n\t"))
		code = max(code, 1)
	}
	if refused := refusedUndeclaredRules(); len(refused) > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: requests of this run were refused an owner rule that their route does not declare (OwnerRules):\n\t%s\n",
			strings.Join(refused, "\n\t"))
		code = max(code, 1)
	}
	if lost := askedWithNoReader(); len(lost) > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: this run built answers with no reader (viewerFrom), so a lost reader would read as one who sees nothing:\n\t%s\n",
			strings.Join(lost, "\n\t"))
		code = max(code, 1)
	}
	if late := snapshotsOnceBegan(); len(late) > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: reads of this run opened a snapshot after they had begun to answer, where a change of their caller's grants can no longer start them again:\n\t%s\n",
			strings.Join(late, "\n\t"))
		code = max(code, 1)
	}
	if lost := askedWithNoReader(); len(lost) > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: this run built answers with no reader (viewerFrom), so a lost reader would read as one who sees nothing:\n\t%s\n",
			strings.Join(lost, "\n\t"))
		code = max(code, 1)
	}
	census := takeContentWriteCensus()
	switch {
	case census.requested == 0:
		fmt.Fprintln(os.Stderr, "UNKNOWN: no request of this run reached a route declared WritesContent, so it judged no route's declaration")
	case census.answered == 0:
		fmt.Fprintf(os.Stderr, "UNKNOWN: the %d requests of this run that reached routes declared WritesContent were all refused, so none had to write and no route's declaration was judged\n",
			census.requested)
	case census.seen == 0:
		fmt.Fprintf(os.Stderr, "UNKNOWN: the recorder saw no call of the document service's writes, though routes declared WritesContent answered %d of %d requests with a 2xx, so no route's declaration was judged\n",
			census.answered, census.requested)
		code = max(code, 1)
	case census.routed == 0:
		fmt.Fprintf(os.Stderr, "UNKNOWN: the recorder saw %d calls of the document service's writes and named the route of none, so no route's declaration was judged\n",
			census.seen)
		code = max(code, 1)
	default:
		fmt.Fprintf(os.Stderr, "the recorder counted %d content writes from %d of the %d routes declared WritesContent, which %d requests reached and answered %d with a 2xx; it saw %d calls of the document service's writes, %d under a route\n",
			census.recorded, census.writing, census.declared, census.requested, census.answered, census.seen, census.routed)
	}
	unreached, undeclared, reached := unreachedUndeclaredWrites()
	if undeclared == 0 {
		fmt.Fprintln(os.Stderr, "UNKNOWN: the route table holds no mutating route left undeclared WritesContent, so no route was looked for among the requests of this run")
	} else {
		fmt.Fprintf(os.Stderr, "%d of the %d mutating routes not declared WritesContent (test hooks left out) were reached by no request of this run, which reached %d routes:\n",
			len(unreached), undeclared, reached)
		for _, route := range unreached {
			fmt.Fprintf(os.Stderr, "\t%s\n", route)
		}
	}
	os.Exit(code)
}

func sendDefaultLoggerToFile() error {
	file, err := os.CreateTemp(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), "dispatch-api-default-logger-*.log")
	if err != nil {
		return fmt.Errorf("make the default logger's file: %w", err)
	}
	log.SetOutput(file)
	fmt.Fprintf(os.Stderr, "dispatch api tests: the default logger writes to %s\n", file.Name())
	return nil
}

func sharedAgentTokens(t testing.TB, setting string) *auth.SharedAgentTokens {
	t.Helper()
	tokens, err := auth.ParseSharedAgentTokens(setting)
	if err != nil {
		t.Fatalf("ParseSharedAgentTokens(%q): %v", setting, err)
	}
	return tokens
}

func withDocumentService(t testing.TB, input DepsInput) DepsInput {
	t.Helper()
	if input.Events == nil {
		input.Events = events.NewBroker()
	}
	origins := text.ServerOrigins(input.ServerURL, input.ServedOrigins, input.FormerOrigins)
	documents := docs.New(docs.Deps{Store: input.Store, Events: input.Events, Identity: input.Identity, Origins: origins})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, testwait.Context(t), documents); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	input.Docs = documents
	return input
}

// NewDeps builds no document service of its own: a service it built would have no holder to shut
// it down, and its compaction worker would outlive every server it served. An input with none is
// refused.
func TestNewDepsRefusesAnInputWithNoDocumentService(t *testing.T) {
	t.Parallel()
	if _, err := NewDeps(DepsInput{}); err == nil {
		t.Fatal("an input with no document service was accepted, want it refused")
	}
}

type testServerOptions struct {
	newIssueLabel            string
	newIssueSession          string
	specRoots                string
	testHooks                bool
	documentTestHooks        bool
	searchItemsWorkerRuns    bool
	servedOrigins            []string
	formerOrigins            []string
	pushPublicKey            string
	pushEndpointOrigins      []string
	store                    *store.Store
	ciStamps                 CIStamps
	telemetry                *telemetry.Reader
	mergeWindowRepos         []string
	mergeWindowQueueCaps     mergewindow.QueueCaps
	noMergeBot               bool
	conflictWorker           *conflicts.Client
	app                      *auth.AppConfig
	githubAPIBase            string
	resultsGitHubTokenSource githubapp.RepositoryTokenSource
	githubOAuth              *githuboauth.Client
	settle                   time.Duration
	deferBlockIndexBlocks    int
	documentClock            clock.Clock
	oidc                     ServiceTokenVerifier
	admins                   []string
	accessAccounts           []ServiceSubject
	privacyStores            PrivacyStores
	brokerTokens             func(*store.Store) *ciphertoken.Verifier
	agentSecretsURL          string
	identity                 identity.Identity
	identityCache            *identity.Cache
	identityCacheOff         bool
	envoyURL                 string
	envoyTimeout             time.Duration
	persistence              func(*store.Store) docs.VersionedStore
	documentSocket           bool
	documentLogger           *slog.Logger
	logger                   *slog.Logger
	agentStream              agentstream.Source
	agentPublisher           AgentPublisher
	noAgentPublisher         bool
	podView                  PodReader
	embedder                 embed.Embedder
	answerer                 Answerer
	answerModel              string
	files                    files.Store
	largeFileStorage         string
	lifetime                 context.Context
	clock                    clock.Clock
	credentialCheck          time.Duration
	noCompactionQueue        bool
	pageWaits                interface {
		Sleep(ctx context.Context, d time.Duration) error
	}
	takeoverWindow               time.Duration
	defineBound                  time.Duration
	tracer                       pgx.QueryTracer
	liveSocketAge                func() time.Duration
	liveSocketClock              clock.Clock
	liveSocketPingClock          clock.Clock
	goingStreamPollClock         clock.Clock
	bodyDrainClock               clock.Clock
	liveKinds                    map[string]liveKind
	dashboardEntry               string
	rewriteDefine                *RewriteDefine
	testModels                   map[string]reviewer.Model
	buildCommit                  string
	dashboardAssets              DashboardAssets
	browserPeers                 bool
	duplicateBound               time.Duration
	referencesBound              time.Duration
	issueMapWalkLimit            int
	inboxStatementBound          time.Duration
	searchHedgeAfter             time.Duration
	searchAddedIssues            bool
	slotWait                     time.Duration
	cutStatementBound            time.Duration
	claimWalkStatement           string
	claimWalkBound               time.Duration
	relay                        bool
	processLiveWindow            time.Duration
	afterIssueLoad               func(ctx context.Context, key string)
	relatedBound                 time.Duration
	metrics                      *metrics.Registry
	shares                       *accesslog.Shares
	issueCreateScope             bool
	outageIssueProjects          []string
	deployRecorderRows           DeployRecorderRows
	projectRepositoryReaders     []ServiceSubject
	sessionMoveConsumers         []ServiceSubject
	exclusionRosterReaders       map[string]string
	parentStatusRuleProjects     []string
	listenerRosterUncached       bool
	notices                      *pglisten.Hub
	privacyAnswer                *privacyanswer.Guard
	privacyHubConfigured         bool
	outboxPublisher              outbox.Publisher
	ciRecords                    delivery.CIRecords
	checkStatesCurrentHeadExpiry bool
	questionMapETagKeys          [][]byte
	questionBlocksCache          *refs.QuestionBlocksCache
	questionMapHooks             *questionMapReadHooks
	graphExcerptLogs             *slog.Logger
	ciRecord                     *ciRecordRig
	ciEvidence                   cievents.Reader
	dispatchChecks               cievents.DispatchChecks
	githubRate                   *githubrate.Counter
	stagedCI                     bool
}

const testTakeoverWindow = 750 * time.Millisecond

const takeOverWaitBound = 2 * time.Second

const shortTakeoverWindow = 125 * time.Millisecond

const testReferencesClosureBound = pastTheRun

const testServerURL = "https://dispatch.example"

var testOrigins = text.NewOrigins(testServerURL)

var testSigningKey = auth.SingleSigningKey("signing-key")

func headerIdentity(database *store.Store) identity.HeaderIdentity {
	return identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)}
}

var testServerPeople = []string{"alice", "bob"}

func seedPeople(t testing.TB, database *store.Store, emails ...string) {
	t.Helper()
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	for _, email := range emails {
		if err := people.Record(context.Background(), email); err != nil {
			t.Fatalf("seed person %q: %v", email, err)
		}
	}
}
func newTestHandler(t *testing.T) http.Handler {
	t.Helper()
	handler, _, _ := newTestServer(t, testServerOptions{})
	return handler
}

func newTestHandlerWithStore(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{})
	return handler, database
}

func newTestHandlerWithTestHooks(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	return handler, database
}

func countRows(t *testing.T, database *store.Store, statement string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := database.Pool.QueryRow(context.Background(), statement, args...).Scan(&count); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return count
}

func withAdmittedCaller(t testing.TB, served *server, request *http.Request) *http.Request {
	t.Helper()
	actor, human, err := served.optionalActor(request)
	if err != nil {
		t.Fatalf("the caller of %s %s does not resolve, so the caller gate would refuse it: %v", request.Method, request.URL.Path, err)
	}
	return request.WithContext(context.WithValue(request.Context(), admittedCallerKey{}, resolvedCaller{actor: actor, human: human}))
}

func testEnvoyAccountTokenFile(t testing.TB, envoyURL string) string {
	t.Helper()
	if envoyURL == "" {
		return ""
	}
	path := filepath.Join(t.TempDir(), "envoy-account-token")
	if err := os.WriteFile(path, []byte("dispatch-test-account-token\n"), 0o600); err != nil {
		t.Fatalf("write Dispatch's test account token: %v", err)
	}
	return path
}

func newTestServer(t testing.TB, options testServerOptions) (http.Handler, *store.Store, Deps) {
	t.Helper()
	handler, database, deps, _ := newRegisteredTestServer(t, options)
	return handler, database, deps
}

func newRegisteredTestServer(t testing.TB, options testServerOptions) (http.Handler, *store.Store, Deps, *server) {
	t.Helper()
	return buildTestServer(t, options, cleanupsOf(t))
}

func cleanupsOf(t testing.TB) func(func()) {
	return func(f func()) { testcleanup.Add(t, f) }
}

func newStoppableTestServer(t testing.TB, options testServerOptions) (handler http.Handler, deps Deps, served *server, stop func()) {
	t.Helper()
	if options.lifetime == nil {
		options.lifetime = t.Context()
	}
	lifetime, end := context.WithCancel(options.lifetime)
	options.lifetime = lifetime
	var steps []func()
	handler, _, deps, served = buildTestServer(t, options, func(step func()) { steps = append(steps, step) })
	var once sync.Once
	return handler, deps, served, func() {
		once.Do(func() {
			end()
			for _, step := range slices.Backward(steps) {
				step()
			}
		})
	}
}

func buildTestServer(t testing.TB, options testServerOptions, atEnd func(func())) (http.Handler, *store.Store, Deps, *server) {
	t.Helper()
	if options.documentClock != nil && options.settle != 0 {
		t.Fatalf("testServerOptions: settle (%v) and documentClock are both set: a document service on documentClock runs production's settle (docs.DefaultSettle), so leave settle zero", options.settle)
	}
	logs := testServerLogger(t)
	settle := options.settle
	if settle == 0 && options.documentClock == nil {
		settle = 20 * time.Millisecond
	}
	serverClock := options.clock
	switch {
	case serverClock == clock.Real():
		serverClock = nil
	case options.relay && serverClock == nil:
		serverClock = clocktest.Held()
	}
	lifetime := options.lifetime
	if lifetime == nil {
		lifetime = t.Context()
	}
	database := options.store
	// A database the server's own setup opened is dropped once the test ends, so its document
	// service's Shutdown leaves the settlements it owes there (docs.Deps.ShutdownLeavesOwedSettlements).
	// A server on a store the test passes shuts down as a production one does: a parent's database
	// that a subtest's server ran on, or a template a Fill seeds, is read again after the server.
	leaveOwed := database == nil
	if database == nil {
		database = storetest.Open(t)
	}
	if options.ciRecord != nil {
		options.ciRecord.attach(database.Pool)
	}
	if options.tracer != nil {
		database = &store.Store{Pool: storetest.Traced(t, database.Pool, options.tracer, nil)}
	}
	// Every request runs as dispatch_app under its caller's viewer, as in a deployment, so a path
	// that loses its viewer fails here. The Deps this answers hold database as their Store, on which
	// a test's own statements run.
	requests := storetest.RequestClosedBy(t, database, atEnd)
	broker := events.NewBroker()
	var documentPersistence docs.VersionedStore
	if options.persistence != nil {
		documentPersistence = options.persistence(database)
	}
	var brokerTokens *ciphertoken.Verifier
	if options.brokerTokens != nil {
		brokerTokens = options.brokerTokens(database)
	}
	origins := text.ServerOrigins(testServerURL, options.servedOrigins, options.formerOrigins)
	var socketIdentity identity.Identity
	if options.documentSocket || options.browserPeers {
		socketIdentity = headerIdentity(database)
	}
	var safeDeleteHooks *safedeletehooks.Switches
	if options.testHooks {
		safeDeleteHooks = &safedeletehooks.Switches{}
	}
	documentService := docs.New(docs.Deps{
		Store: database, Persistence: documentPersistence, Events: broker, Settle: settle, Clock: options.documentClock, Identity: socketIdentity,
		Origins: origins, Logger: cmp.Or(options.documentLogger, logs), DeferBlockIndexBlocks: options.deferBlockIndexBlocks,
		ShutdownLeavesOwedSettlements: leaveOwed,
		NoCompactionQueue:             options.noCompactionQueue,
		SafeDeleteHooks:               safeDeleteHooks, TestHooks: options.documentTestHooks,
	})
	atEnd(func() {
		finishTestServerCleanup(t, "shutdown document service", documentService.Shutdown)
	})
	seedPeople(t, database, testServerPeople...)
	var people identity.Identity = headerIdentity(database)
	if options.identity != nil {
		people = options.identity
	}
	agentPublisher := options.agentPublisher
	switch {
	case options.noAgentPublisher:
		agentPublisher = nil
	case agentPublisher == nil:
		agentPublisher = NewAgentPublishRecorder()
	}
	agentSecretsTokenFile := ""
	if options.agentSecretsURL != "" {
		agentSecretsTokenFile = accountTokenFile(t, credentialTestAccountToken)
	}
	questionMapKeys := options.questionMapETagKeys
	if questionMapKeys == nil {
		questionMapKeys = testSigningKey.Derive(QuestionMapETagKeyInfo)
	}
	deps, err := NewDeps(DepsInput{
		Store:                    requests,
		System:                   database,
		Identity:                 people,
		IdentityCache:            options.identityCache,
		IdentityCacheOff:         options.identityCacheOff,
		AgentTokens:              sharedAgentTokens(t, "agent-token"),
		CIStamps:                 options.ciStamps,
		Telemetry:                options.telemetry,
		NewIssueLabel:            options.newIssueLabel,
		NewIssueSession:          options.newIssueSession,
		SpecForm:                 specFormOn(t, options.specRoots, origins, documentService),
		ServerURL:                testServerURL,
		PushPublicKey:            options.pushPublicKey,
		PushEndpointOrigins:      options.pushEndpointOrigins,
		ServedOrigins:            options.servedOrigins,
		FormerOrigins:            options.formerOrigins,
		Docs:                     documentService,
		Events:                   broker,
		MergeWindowRepos:         options.mergeWindowRepos,
		ConflictWorker:           options.conflictWorker,
		App:                      options.app,
		GitHubAPIBase:            options.githubAPIBase,
		ResultsGitHubTokenSource: options.resultsGitHubTokenSource,
		GitHubTokenKeys:          testSigningKey,
		GitHubOAuth:              options.githubOAuth,
		TestHooksEnabled:         options.testHooks,
		CredentialCheck:          options.credentialCheck,
		EnvoyURL:                 options.envoyURL,
		EnvoyTimeout:             options.envoyTimeout,
		SafeDeleteHooks:          safeDeleteHooks,
		EnvoyAccountTokenFile:    testEnvoyAccountTokenFile(t, options.envoyURL),
		ListenerTakeoverWindow:   cmp.Or(options.takeoverWindow, testTakeoverWindow),
		DefineBound:              options.defineBound,
		HorizonStallAfter:        horizontest.StallWarning,
		HorizonWarnEvery:         horizontest.StallWarning,
		OIDC:                     options.oidc,
		Admins:                   options.admins,
		AccessAccounts:           options.accessAccounts,
		PrivacyStores:            options.privacyStores,
		BrokerTokens:             brokerTokens,
		AgentSecretsURL:          options.agentSecretsURL,
		AgentSecretsTokenFile:    agentSecretsTokenFile,
		AgentStream:              options.agentStream,
		AgentPublisher:           agentPublisher,
		Embedder:                 options.embedder,
		Answerer:                 options.answerer,
		AnswerModel:              options.answerModel,
		Files:                    options.files,
		PodView:                  options.podView,
		LargeFileStorage:         options.largeFileStorage,
		DashboardEntry:           options.dashboardEntry,
		RewriteDefine:            options.rewriteDefine,
		TestModels:               options.testModels,
		BuildCommit:              options.buildCommit,
		QuestionMapETagKeys:      questionMapKeys,
		DashboardAssets:          options.dashboardAssets,
		Metrics:                  options.metrics,
		Shares:                   options.shares,
		IssueCreateScope:         options.issueCreateScope,
		OutageIssueProjects:      options.outageIssueProjects,
		DeployRecorderRows:       options.deployRecorderRows,
		ProjectRepositoryReaders: options.projectRepositoryReaders,
		SessionMoveConsumers:     options.sessionMoveConsumers,
		ExclusionRosterReaders:   options.exclusionRosterReaders,
		SearchHedgeAfter:         options.searchHedgeAfter,
		SearchAddedIssues:        options.searchAddedIssues,
		ParentStatusRule:         ParentStatusRule{projects: slices.Sorted(slices.Values(options.parentStatusRuleProjects))},
		ListenerRosterUncached:   options.listenerRosterUncached,
		MergeWindowQueueCaps:     options.mergeWindowQueueCaps,
		Clock:                    serverClock,
		Logger:                   cmp.Or(options.logger, logs),
		CIEvidence:               options.ciEvidence,
		DispatchChecks:           options.dispatchChecks,
		GitHubRate:               options.githubRate,

		StagedCI:                     options.stagedCI,
		CIRecords:                    options.ciRecords,
		CheckStatesCurrentHeadExpiry: options.checkStatesCurrentHeadExpiry,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	deps.LiveSocketAge = options.liveSocketAge
	deps.SearchItemsWorkerRuns = options.searchItemsWorkerRuns
	deps.LiveSocketClock = options.liveSocketClock
	deps.LiveSocketPingClock = options.liveSocketPingClock
	deps.GoingStreamPollClock = options.goingStreamPollClock
	deps.BodyDrainClock = options.bodyDrainClock
	test, isTest := t.(*testing.T)
	relaying := isTest && options.relay && options.notices == nil
	var notices *noticeHub
	if relaying {
		notices = newNoticeHub(database)
	}
	deps.Notices = options.notices
	deps.PrivacyAnswer = options.privacyAnswer
	deps.PrivacyHubAbsent = !options.privacyHubConfigured
	deps.SessionUses = &SessionUseService{
		Store: database, BrokerConfigured: options.brokerTokens != nil, PrivacyAnswer: options.privacyAnswer,
		PrivacyHubAbsent: !options.privacyHubConfigured, DatabaseGeneration: database.Pool.SessionUseGeneration,
		Clock: serverClock, Log: options.logger,
	}
	if options.pageWaits != nil {
		deps.Attributor.WithPageWaits(options.pageWaits)
	}
	if options.noMergeBot {
		deps.MergeBot = nil
	}
	mux := http.NewServeMux()
	registered := deps
	registered.Docs = contentWriteRecorder{Service: documentService}
	if notices != nil {
		registered.Notices = notices.hub
	}
	served := register(routeCounting{mux}, lifetime, registered)
	deps.Store = database
	maps.Copy(served.liveKinds, options.liveKinds)
	served.duplicateBound = options.duplicateBound
	served.referencesBound = cmp.Or(options.referencesBound, testReferencesClosureBound)
	if options.issueMapWalkLimit > 0 {
		served.issueMapWalkLimit = options.issueMapWalkLimit
	}
	served.inboxStatementBound = options.inboxStatementBound
	served.cutStatementBound = options.cutStatementBound
	served.slotWait = options.slotWait
	served.claimWalkStatement = options.claimWalkStatement
	served.claimWalkBound = options.claimWalkBound
	served.processLiveWindow = options.processLiveWindow
	served.afterIssueLoad = options.afterIssueLoad
	if options.questionBlocksCache != nil {
		served.questionBlocksCache = options.questionBlocksCache
	}
	served.questionMapHooks = options.questionMapHooks
	served.graphExcerptLogs = cmp.Or(options.graphExcerptLogs, logs)
	served.withRelatedBound(options.relatedBound)
	documentClock, _ := options.documentClock.(*clocktest.Fake)
	registerQuietServerUntil(atEnd, database, served, documentService, documentClock, mux, relaying)
	atEnd(func() { waitBackgroundOf(t, served) })
	if relaying {
		notices.runUntil(test, atEnd)
		publisher := options.outboxPublisher
		if publisher == nil {
			publisher = &recordingOutboxPublisher{}
		}
		runRelayBesideUntil(served, publisher, atEnd)
	}
	return mux, database, deps, served
}

var processDefaultLogger = slog.Default()

func testServerLogger(t testing.TB) *slog.Logger {
	handler := testServerHandler{
		output: &testOutput{},
		own:    slog.NewTextHandler(t.Output(), nil),
		derive: func(handler slog.Handler) slog.Handler { return handler },
	}
	testcleanup.Add(t, handler.output.end)
	return slog.New(handler)
}

type testOutput struct {
	mu    sync.Mutex
	ended atomic.Bool
}

func (o *testOutput) end() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ended.Store(true)
}

type testServerHandler struct {
	output *testOutput
	own    slog.Handler
	derive func(slog.Handler) slog.Handler
}

func (h testServerHandler) toDefault() (slog.Handler, bool) {
	if current := slog.Default(); current != processDefaultLogger || h.output.ended.Load() {
		return h.derive(current.Handler()), true
	}
	return nil, false
}

func (h testServerHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if handler, ok := h.toDefault(); ok {
		return handler.Enabled(ctx, level)
	}
	return h.own.Enabled(ctx, level)
}

func (h testServerHandler) Handle(ctx context.Context, record slog.Record) error {
	h.output.mu.Lock()
	defer h.output.mu.Unlock()
	if handler, ok := h.toDefault(); ok {
		return handler.Handle(ctx, record)
	}
	return h.own.Handle(ctx, record)
}

func (h testServerHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return testServerHandler{
		output: h.output,
		own:    h.own.WithAttrs(attrs),
		derive: func(handler slog.Handler) slog.Handler { return h.derive(handler).WithAttrs(attrs) },
	}
}

func (h testServerHandler) WithGroup(name string) slog.Handler {
	return testServerHandler{
		output: h.output,
		own:    h.own.WithGroup(name),
		derive: func(handler slog.Handler) slog.Handler { return h.derive(handler).WithGroup(name) },
	}
}

func finishTestServerCleanup(t testing.TB, what string, finish func(context.Context) error) {
	t.Helper()
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		if err := finish(context.Background()); err != nil {
			t.Errorf("%s: %v", what, err)
		}
		return
	}
	began := time.Now()
	share := testwait.CleanupShare()
	deadline := testwait.DeadlineGivingUpAt(end)
	if late := began.Add(share); late.After(end) {
		end = late
	}
	report := share / 2
	if latest := deadline.Add(-share - report); latest.Before(end) {
		end = latest
	}
	waitEnd := end.Add(report)
	ctx, cancel := context.WithDeadline(context.Background(), end)
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- finish(ctx) }()
	err, answered := testwait.Within(finished, time.Until(waitEnd))
	if !answered {
		sharedwait.Fail(t, fmt.Sprintf("testwait: %s: %s did not return within its cleanup allowance", t.Name(), what),
			sharedwait.Wait{What: what, Began: began, End: waitEnd,
				EndDescription: sharedwait.DeadlineLess(deadline.Sub(waitEnd))})
		return
	}
	if err != nil {
		t.Errorf("%s: %v", what, err)
	}
}

func waitBackgroundOf(t testing.TB, served *server) {
	t.Helper()
	releaseHeld(t)
	finishTestServerCleanup(t, "wait for the server's background work", func(context.Context) error {
		served.waitBackground()
		return nil
	})
}

// registerJoined registers a server on mux with deps for the rest of the test, as Register does on
// the test's context, and waits out its background work at the test's end (waitBackgroundOf).
func registerJoined(t testing.TB, mux RouteMux, deps Deps) {
	t.Helper()
	served := register(mux, t.Context(), deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
}

func directServer(deps Deps) *server {
	deps.System = cmp.Or(deps.System, deps.Store)
	served := &server{deps: deps, lifetime: context.Background(), telemetry: deps.Telemetry}
	served.brokerTokenCheck = served.brokerTokenStillLive
	return served
}

func awaitArmedAt(t *testing.T, fake *clocktest.Fake, what string, at time.Time) {
	t.Helper()
	testwait.Until(t, what+" armed for "+at.Format(time.RFC3339Nano), func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, at.Equal)
	})
}

func awaitArmedCountAt(t *testing.T, fake *clocktest.Fake, what string, at time.Time, count int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s armed %d times for %s", what, count, at.Format(time.RFC3339Nano)), func() ([]time.Time, bool) {
		armed := fake.Armed()
		n := 0
		for _, deadline := range armed {
			if deadline.Equal(at) {
				n++
			}
		}
		return armed, n >= count
	})
}

func writeSessionRecord(t *testing.T, w http.ResponseWriter, sessionsJSON, sessionID string) {
	t.Helper()
	writeSessionRecordAt(t, w, sessionsJSON, sessionID, time.Now())
}

func writeSessionRecordAt(t *testing.T, w http.ResponseWriter, sessionsJSON, sessionID string, now time.Time) {
	t.Helper()
	var rows []map[string]any
	if err := json.Unmarshal([]byte(sessionsJSON), &rows); err != nil {
		t.Errorf("decode the stub listener's sessions: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	for _, row := range rows {
		if row["session_id"] != sessionID {
			continue
		}
		if _, named := row["state"]; !named {
			row["state"] = envoy.StateLive
		}
		if _, named := row["last_seen"]; !named {
			row["last_seen"] = now.UnixMilli()
		}
		_ = json.NewEncoder(w).Encode(row)
		return
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error":"no live session ` + sessionID + `"}`))
}

func waitForDatabaseLocks(t *testing.T, holder pgx.Tx, want int) {
	t.Helper()
	storetest.WaitForLockWaiters(t, holder, want)
}

func awaitResponse(t *testing.T, responses <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	return testwait.Receive(t, "the concurrent request's answer", responses)
}

func dispatchRequest(t testing.TB, handler http.Handler, method, target string, body any, login string) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, newDispatchRequest(t, method, target, body, login))
	return response
}

func newDispatchRequest(t testing.TB, method, target string, body any, login string) *http.Request {
	t.Helper()
	if strings.HasSuffix(target, "/answer") {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode answer request body: %v", err)
		}
		input := map[string]any{}
		if string(data) != "null" {
			if err := json.Unmarshal(data, &input); err != nil {
				t.Fatalf("decode answer request body: %v", err)
			}
		}
		if _, provided := input["expected_edited_at"]; !provided {
			input["expected_edited_at"] = nil
		}
		body = input
	}
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode request body: %v", err)
		}
		reader = bytes.NewReader(data)
	}
	request := httptest.NewRequest(method, target, reader)
	request.Header.Set("Content-Type", "application/json")
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	}
	return request
}

func multipartRequest(t *testing.T, handler http.Handler, target string, fields map[string]string, filename, contentType string, content []byte, login string) *httptest.ResponseRecorder {
	t.Helper()
	body, bodyType, err := apitest.MultipartUpload(fields, filename, contentType, content)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, target, body)
	request.Header.Set("Content-Type", bodyType)
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func databaseFingerprint(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select tablename from pg_tables
		where schemaname = 'public'
		  and tablename not in ('duty_holds', 'duty_lease_generations')
	`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read table names: %v", err)
	}
	if len(tables) == 0 {
		t.Fatal("the schema has no tables; a fingerprint of it proves nothing")
	}
	digests := make([]string, len(tables))
	for index, table := range tables {
		rows := pgx.Identifier{table}.Sanitize() + " t"
		switch table {
		case "events":
			rows = `(select to_jsonb(e) - array['published_at', 'published_destinations', 'refused_destinations',
				'attempt_count', 'next_attempt_at', 'publish_error', 'owed_keys', 'owed_seq'] as written from events e) t`
		case "comment_deliveries", "message_deliveries":
			rows = `(select to_jsonb(d) - 'claimed_at' as written from ` + pgx.Identifier{table}.Sanitize() + ` d) t`
		case "delivery_intents":
			rows = `(select to_jsonb(i) - array['claimed_at', 'first_tried_at', 'attempt_count', 'last_error',
				'next_attempt_at'] as written from delivery_intents i) t`
		}
		digests[index] = fmt.Sprintf(`(select count(*) || ':' || coalesce(sum(hashtextextended(t::text, 0)), 0) from %s)`, rows)
	}
	var values []string
	if err := database.Pool.QueryRow(ctx, "select array["+strings.Join(digests, ", ")+"]").Scan(&values); err != nil {
		t.Fatalf("fingerprint the tables: %v", err)
	}
	fingerprint := make(map[string]string, len(tables))
	for index, table := range tables {
		fingerprint[table] = values[index]
	}
	return fingerprint
}

func TestADatabaseFingerprintHashesEveryTableAndTellsAWriteApart(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	before := databaseFingerprint(t, database)

	rows, err := database.Pool.Query(ctx, `select tablename from pg_tables where schemaname = 'public'`)
	if err != nil {
		t.Fatalf("list public tables: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read public table names: %v", err)
	}
	tables = slices.DeleteFunc(tables, func(table string) bool { return table == "duty_holds" || table == "duty_lease_generations" })
	slices.Sort(tables)
	if got := slices.Sorted(maps.Keys(before)); !slices.Equal(got, tables) {
		t.Fatalf("fingerprinted tables = %q, want %q", got, tables)
	}
	for _, table := range tables {
		relation := pgx.Identifier{table}.Sanitize()
		switch table {
		case "events":
			relation = `(select to_jsonb(e) - array['published_at', 'published_destinations', 'refused_destinations',
				'attempt_count', 'next_attempt_at', 'publish_error', 'owed_keys', 'owed_seq'] as written from events e)`
		case "comment_deliveries", "message_deliveries":
			relation = `(select to_jsonb(d) - 'claimed_at' as written from ` + relation + ` d)`
		case "delivery_intents":
			relation = `(select to_jsonb(i) - array['claimed_at', 'first_tried_at', 'attempt_count', 'last_error',
				'next_attempt_at'] as written from delivery_intents i)`
		}
		var want string
		if err := database.Pool.QueryRow(ctx, `select count(*) || ':' || coalesce(sum(hashtextextended(t::text, 0)), 0) from `+relation+` t`).Scan(&want); err != nil {
			t.Fatalf("compute the per-table fingerprint of %s: %v", table, err)
		}
		if got := before[table]; got != want {
			t.Errorf("fingerprint of %s = %q, want %q", table, got, want)
		}
	}

	if _, err := database.Pool.Exec(ctx, `insert into duty_holds (name, holder, expires_at) values ('fingerprint-test', gen_random_uuid(), now() + interval '1 hour')`); err != nil {
		t.Fatalf("insert an excluded duty hold: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into duty_lease_generations (name, generation) values ('fingerprint-test', 1)`); err != nil {
		t.Fatalf("insert an excluded lease generation: %v", err)
	}
	if after := databaseFingerprint(t, database); !maps.Equal(before, after) {
		t.Fatalf("an excluded duty hold or lease generation changed the fingerprint: before %v, after %v", before, after)
	}
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('HASH', 'Fingerprint test', 'alice')`); err != nil {
		t.Fatalf("insert a project: %v", err)
	}
	after := databaseFingerprint(t, database)
	if got := slices.Sorted(maps.Keys(after)); !slices.Equal(got, tables) {
		t.Fatalf("fingerprinted tables after the insert = %q, want %q", got, tables)
	}
	for _, table := range tables {
		if table == "projects" {
			if after[table] == before[table] {
				t.Errorf("fingerprint of %s did not change after the insert: %q", table, after[table])
			}
		} else if after[table] != before[table] {
			t.Errorf("fingerprint of %s changed from %q to %q after the insert into projects", table, before[table], after[table])
		}
	}
}

func assertUnchanged(t *testing.T, request string, before, after map[string]string) {
	t.Helper()
	for _, table := range slices.Sorted(maps.Keys(after)) {
		if before[table] != after[table] {
			t.Errorf("%s changed table %s", request, table)
		}
	}
}

func awaitBackgroundWrites(t *testing.T, srv *server) {
	t.Helper()
	rows, err := srv.deps.System.Pool.Query(context.Background(), `select key from projects`)
	if err != nil {
		t.Fatalf("list projects: %v", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read project keys: %v", err)
	}
	for _, project := range projects {
		awaitTermStatsRefresh(t, srv, project)
	}
	idle := make(chan struct{})
	go func() {
		srv.detached.Wait()
		close(idle)
	}()
	testwait.Receive(t, "the server's detached work to end", idle)
}

func assertRefusal(t *testing.T, request string, status int, body []byte, code, field string) {
	t.Helper()
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &refusal)
	if status != http.StatusBadRequest || refusal.Code != code || !strings.HasPrefix(refusal.Error, field+" holds a ") {
		t.Errorf("%s = %d %s %q, want 400 %s naming %s", request, status, refusal.Code, refusal.Error, code, field)
	}
}

func decodeBody[T any](t testing.TB, response *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode response body %q: %v", response.Body.String(), err)
	}
	return value
}

func overCapCases(limit int) map[string]struct {
	text   string
	length int
} {
	return map[string]struct {
		text   string
		length int
	}{
		"one character over":      {strings.Repeat("a", limit+1), limit + 1},
		"counted in UTF-16 units": {strings.Repeat("😀", limit/2+1), limit + 2},
	}
}

func assertCapExceeded(t *testing.T, request string, response *httptest.ResponseRecorder, field string, length, limit int, hint string) {
	t.Helper()
	want := fmt.Sprintf("%s is %d characters over the %d-character limit (%d/%d)", field, length-limit, limit, length, limit)
	if hint != "" {
		want += "; " + hint
	}
	assertRefusalMessage(t, request, response, want)
}

func assertBlockCapExceeded(t *testing.T, request string, response *httptest.ResponseRecorder, field string, position int, blockType string, units int) {
	t.Helper()
	limit := contracts.DispatchBlockUnits
	want := fmt.Sprintf("%s block %d (%s) is %d characters over the %d-character block limit (%d/%d)",
		field, position, blockType, units-limit, limit, units, limit)
	assertRefusalMessage(t, request, response, want)
}

func assertBlockCountExceeded(t *testing.T, request string, response *httptest.ResponseRecorder, field string, blocks int) {
	t.Helper()
	limit := contracts.DispatchItemBlocks
	want := fmt.Sprintf("%s is %d blocks over the %d-block limit (%d/%d)", field, blocks-limit, limit, blocks, limit)
	assertRefusalMessage(t, request, response, want)
}

func assertRefusalMessage(t *testing.T, request string, response *httptest.ResponseRecorder, want string) {
	t.Helper()
	body := response.Body.String()
	refusal := decodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	if response.Code != http.StatusBadRequest || refusal.Code != "CAP_EXCEEDED" || refusal.Error != want {
		t.Fatalf("%s: status=%d body=%.300s, want 400 CAP_EXCEEDED %q", request, response.Code, body, want)
	}
}

func TestCreateProjectIssueAndReadPrimaryDocument(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	project := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice")
	if project.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", project.Code, project.Body.String())
	}

	issueResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "First issue", "spec": "# Hello",
	}, "alice")
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", issueResponse.Code, issueResponse.Body.String())
	}
	issue := decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
		LastSeq           int    `json:"last_seq"`
	}](t, issueResponse)
	if issue.Key != "TEST-1" {
		t.Fatalf("issue key: got %q, want TEST-1", issue.Key)
	}
	if issue.PrimaryArtifactID == "" {
		t.Fatal("created issue has no primary artifact")
	}
	if issue.LastSeq != 1 {
		t.Fatalf("created issue event sequence: got %d, want 1", issue.LastSeq)
	}

	textResponse := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice")
	if textResponse.Code != http.StatusOK {
		t.Fatalf("read primary document: status=%d body=%s", textResponse.Code, textResponse.Body.String())
	}
	text := decodeBody[struct {
		Markdown string `json:"markdown"`
		Version  *int   `json:"version"`
	}](t, textResponse)
	if text.Markdown != "# Hello\n" || text.Version == nil || *text.Version != 1 {
		t.Fatalf("primary document: got %#v, want markdown # Hello at version 1", text)
	}
}

func TestCreateIssueWithMissingOrBlankSpecGetsAnEmptyPrimaryDocument(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	project := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice")
	if project.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", project.Code, project.Body.String())
	}

	empty := ""
	whitespace := " \n\t "
	for _, test := range []struct {
		name string
		spec *string
	}{
		{name: "omitted"},
		{name: "empty", spec: &empty},
		{name: "whitespace", spec: &whitespace},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := map[string]any{"project": "TEST", "title": "Seeded issue", "force": true}
			if test.spec != nil {
				input["spec"] = *test.spec
			}
			issueResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", input, "alice")
			if issueResponse.Code != http.StatusCreated {
				t.Fatalf("create issue: status=%d body=%s", issueResponse.Code, issueResponse.Body.String())
			}
			issue := decodeBody[struct {
				PrimaryArtifactID string `json:"primary_artifact_id"`
			}](t, issueResponse)

			textResponse := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice")
			if textResponse.Code != http.StatusOK {
				t.Fatalf("read primary document: status=%d body=%s", textResponse.Code, textResponse.Body.String())
			}
			text := decodeBody[struct {
				Markdown string `json:"markdown"`
				Version  *int   `json:"version"`
			}](t, textResponse)
			if text.Markdown != "" || text.Version == nil || *text.Version != 1 {
				t.Fatalf("primary document = %#v, want empty markdown at version 1", text)
			}
		})
	}
}

func TestCreateIssueRejectsSpecOutsideProofSchema(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	project := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice")
	if project.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", project.Code, project.Body.String())
	}
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Invalid spec", "spec": "<details>x</details>",
	}, "alice")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_MARKDOWN"`) {
		t.Fatalf("create invalid issue spec: status=%d body=%s", response.Code, response.Body.String())
	}
}

// A quoted closing tag a tab ends opens a block of HTML in the browser editor's parser and none
// in goldmark, and that block swallows the line under it, so nothing the document could be
// stored as reads back as written and the create is refused, naming the line as written
// (pmdoc's htmlFlowRefusal).
func TestCreateIssueRejectsASpecLineTheBrowserReadsAsBlockHTML(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	project := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice")
	if project.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", project.Code, project.Body.String())
	}
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "A closing tag a tab ends", "spec": "> </a\t>\n> text\n",
	}, "alice")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_MARKDOWN"`) {
		t.Fatalf("create a spec line the browser reads as block HTML: status=%d body=%s", response.Code, response.Body.String())
	}
	refusal := decodeBody[struct {
		Error string `json:"error"`
	}](t, response).Error
	if !strings.Contains(refusal, `line 1, "> </a\t>"`) {
		t.Fatalf("refusal names no line as written: %q", refusal)
	}
}

func TestDocumentTextReportsUnavailableService(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{
		Store:       database,
		Persistence: failingLoadStore{VersionedStore: docs.NewPgVersioned(database)},
		Events:      broker,
	})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
	deps, err := NewDeps(DepsInput{
		Store:    database,
		Identity: headerIdentity(database),
		Docs:     documentService,
		Events:   broker,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	registerJoined(t, mux, deps)

	if response := dispatchRequest(t, mux, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	issueResponse := dispatchRequest(t, mux, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Issue", "spec": "before",
	}, "alice")
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", issueResponse.Code, issueResponse.Body.String())
	}
	issue := decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, issueResponse)

	response := dispatchRequest(t, mux, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice")
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"DOC_SERVICE_UNAVAILABLE"`) {
		t.Fatalf("unavailable document response: status=%d body=%s", response.Code, response.Body.String())
	}

	blocks := dispatchRequest(t, mux, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice")
	if blocks.Code != http.StatusServiceUnavailable || !strings.Contains(blocks.Body.String(), `"code":"DOC_SERVICE_UNAVAILABLE"`) {
		t.Fatalf("unavailable document blocks: status=%d body=%s", blocks.Code, blocks.Body.String())
	}
}

type failingLoadStore struct {
	docs.VersionedStore
}

func (failingLoadStore) Load(context.Context, string) (persistence.LoadResult, error) {
	return persistence.LoadResult{}, errors.New("persistence unavailable")
}

func (failingLoadStore) DocumentStamp(context.Context, string) (docs.DocumentStamp, error) {
	return docs.DocumentStamp{}, errors.New("persistence unavailable")
}

func (failingLoadStore) DocumentStamps(context.Context, []string) ([]docs.DocumentStamp, error) {
	return nil, errors.New("persistence unavailable")
}

func (failingLoadStore) LoadDocument(context.Context, string) (docs.LoadedDocument, error) {
	return docs.LoadedDocument{}, errors.New("persistence unavailable")
}

func TestDocumentEditRejectsInvalidOperationField(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	issueResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Issue", "spec": "before",
	}, "alice")
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", issueResponse.Code, issueResponse.Body.String())
	}
	issue := decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, issueResponse)

	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "with": "after"}},
	}, "alice")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_OP"`) || !strings.Contains(response.Body.String(), "find") {
		t.Fatalf("invalid edit response: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestEventNotifyRules(t *testing.T) {
	t.Parallel()
	broker := events.NewBroker()
	user := model.Actor{Kind: "user", ID: "alice"}
	session := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	for _, test := range []struct {
		name  string
		event model.Event
		want  bool
	}{
		{name: "user message", event: model.Event{Type: "message.created", Actor: user}, want: true},
		{name: "session message", event: model.Event{Type: "message.created", Actor: session}, want: false},
		{name: "user title change", event: model.Event{Type: "issue.updated", Actor: user}, want: true},
		{name: "session ask", event: model.Event{Type: "ask.opened", Actor: session}, want: false},
		{name: "session resolve", event: model.Event{Type: "ask.resolved", Actor: session}, want: false},
		{name: "user resolve", event: model.Event{Type: "ask.resolved", Actor: user}, want: true},
		{name: "user named version", event: model.Event{Type: "artifact.version", Actor: user, Payload: map[string]any{"version": model.Version{Named: true}}}, want: true},
		{name: "session named version", event: model.Event{Type: "artifact.version", Actor: session, Payload: map[string]any{"version": model.Version{Named: true}}}, want: false},
		{name: "user unnamed version", event: model.Event{Type: "artifact.version", Actor: user, Payload: map[string]any{"version": model.Version{Named: false}}}, want: false},
		{name: "user human edit", event: model.Event{Type: "artifact.human_edited", Actor: user, Payload: model.ArtifactHumanEditedEventPayload{ArtifactID: "artifact-1", FromVersion: 4, ToVersion: 7}}, want: true},
		{name: "child status", event: model.Event{Type: "child.status", Actor: session}, want: true},
		{name: "child added", event: model.Event{Type: "child.added", Actor: session}, want: true},
		{name: "child removed", event: model.Event{Type: "child.removed", Actor: session}, want: true},
		{name: "project creation", event: model.Event{Type: "project.created", Actor: user}, want: false},
		{name: "repository project mapping", event: model.Event{Type: "settings.repo_project.updated", Actor: user}, want: false},
		{name: "architecture source", event: model.Event{Type: "settings.architecture_source.updated", Actor: user}, want: false},
		{name: "spec source", event: model.Event{Type: "settings.spec_source.updated", Actor: user}, want: false},
		{name: "project default assignee", event: model.Event{Type: "settings.project_default_assignee.updated", Actor: user}, want: false},
		{name: "user state", event: model.Event{Type: "user_state.updated", Actor: user}, want: false},
		{name: "user thread state", event: model.Event{Type: "user_thread_state.updated", Actor: user}, want: false},
		{name: "user decision kept", event: model.Event{Type: "decision.kept", Actor: user}, want: false},
		{name: "user priority write", event: model.Event{Type: "priority.updated", Actor: user, Payload: model.PriorityEventPayload{ID: "ship-the-daemon", Change: model.PriorityChanged}}, want: false},
		{name: "user resolved priority of another write", event: model.Event{Type: "issue.updated", Actor: user, Payload: model.IssueEventPayload{Changed: []string{"resolved_priority"}}}, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := broker.Notify(test.event); got != test.want {
				t.Fatalf("Notify(%+v) = %t, want %t", test.event, got, test.want)
			}
		})
	}
}

func TestExternalIssueResolutionAndAutoCreation(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	for number := 1; number <= 2; number++ {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "TEST", "title": "ordinary issue", "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue %d: status=%d body=%s", number, response.Code, response.Body.String())
		}
	}
	unlinked := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/resolve?ref=owner/repo%237", nil, "alice")
	if unlinked.Code != http.StatusNotFound {
		t.Fatalf("resolve unlinked external issue: status=%d body=%s", unlinked.Code, unlinked.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"external": "owner/repo#7", "project": "TEST",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("auto-create external issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := decodeBody[struct {
		Key           string `json:"key"`
		ExternalLinks []struct {
			URL string `json:"url"`
		} `json:"external_links"`
	}](t, created)
	if issue.Key != "TEST-3" {
		t.Fatalf("external issue key: got %q, want TEST-3", issue.Key)
	}
	if len(issue.ExternalLinks) != 1 || issue.ExternalLinks[0].URL != "https://github.com/owner/repo/issues/7" {
		t.Fatalf("external links: got %#v", issue.ExternalLinks)
	}
}

// If this test fails because it is brittle, delete it.
func TestExternalIssueReferenceResolvesBothGitHubURLShapes(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	create := func(title string) model.Issue {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "TEST", "title": title, "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[model.Issue](t, response)
	}
	link := func(key, url string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
			"external_links": []map[string]string{{"url": url}},
		}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("link %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
	}
	issueLink := create("GitHub issue link")
	pullLink := create("GitHub pull request link")
	link(issueLink.Key, "https://github.com/owner/repo/issues/42")

	resolvedIssue := dispatchRequest(
		t,
		handler,
		http.MethodGet,
		"/api/v1/issues/resolve?ref=owner/repo%2342",
		nil,
		"alice",
	)
	if resolvedIssue.Code != http.StatusOK {
		t.Fatalf("resolve GitHub issue link: status=%d body=%s", resolvedIssue.Code, resolvedIssue.Body.String())
	}
	if got := decodeBody[struct {
		Key string `json:"key"`
	}](t, resolvedIssue).Key; got != issueLink.Key {
		t.Fatalf("resolved issue key = %q, want %q", got, issueLink.Key)
	}

	if _, err := database.Pool.Exec(t.Context(), `
		insert into issue_external_links (issue_key, url, kind) values ($1, 'https://github.com/owner/repo/pull/42', 'url')
	`, pullLink.Key); err != nil {
		t.Fatalf("store historical pull request link on %s: %v", pullLink.Key, err)
	}
	resolvedPull := dispatchRequest(
		t,
		handler,
		http.MethodGet,
		"/api/v1/issues/resolve?ref=owner/repo%2342",
		nil,
		"alice",
	)
	if resolvedPull.Code != http.StatusBadRequest {
		t.Fatalf("resolve ambiguous GitHub links: status=%d body=%s", resolvedPull.Code, resolvedPull.Body.String())
	}
	body := resolvedPull.Body.String()
	if !strings.Contains(body, `"code":"AMBIGUOUS_ISSUE_REF"`) ||
		!strings.Contains(body, issueLink.Key) ||
		!strings.Contains(body, pullLink.Key) {
		t.Fatalf("ambiguous response = %s, want AMBIGUOUS_ISSUE_REF naming %s and %s", body, issueLink.Key, pullLink.Key)
	}
}

func TestExternalIssueCreationReusesPullRequestLink(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	existing := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Linked pull request",
	}, "alice")
	if existing.Code != http.StatusCreated {
		t.Fatalf("create existing issue: status=%d body=%s", existing.Code, existing.Body.String())
	}
	issue := decodeBody[model.Issue](t, existing)
	if linked := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"external_links": []map[string]string{{
			"url": "https://github.com/owner/repo/pull/42",
		}},
	}, "alice"); linked.Code != http.StatusOK {
		t.Fatalf("link pull request: status=%d body=%s", linked.Code, linked.Body.String())
	}

	reused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"external": "owner/repo#42", "project": "TEST",
	}, "alice")
	if reused.Code != http.StatusOK {
		t.Fatalf("reuse pull-request link: status=%d body=%s", reused.Code, reused.Body.String())
	}
	if got := decodeBody[model.Issue](t, reused).Key; got != issue.Key {
		t.Fatalf("reused issue key = %q, want %q", got, issue.Key)
	}
	var issueCount int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from issues`).Scan(&issueCount); err != nil {
		t.Fatalf("count issues: %v", err)
	}
	if issueCount != 1 {
		t.Fatalf("issue count = %d, want 1", issueCount)
	}
}

// An import names its project: a create that names external and no project, or an empty one,
// is refused, and stores no issue and no link.
func TestExternalIssueRejectsAMissingProject(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, body := range []map[string]string{
		{"external": "owner/repo#1"},
		{"external": "owner/repo#1", "project": ""},
		{"external": "owner/repo#1", "project": "  "},
	} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if response.Code != http.StatusBadRequest || responseCode(t, response) != "INVALID_ISSUE" {
			t.Errorf("create %v: status=%d body=%s, want 400 INVALID_ISSUE", body, response.Code, response.Body.String())
		}
	}
	var issues, links int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from issues), (select count(*) from issue_external_links)
	`).Scan(&issues, &links); err != nil {
		t.Fatalf("count issues and links: %v", err)
	}
	if issues != 0 || links != 0 {
		t.Fatalf("after the refusals: %d issues and %d links, want none", issues, links)
	}
}

// An external ref already linked to an issue of one project is not imported into another: the
// refusal names the issue it is linked to, that issue's project and the project asked for.
func TestExternalIssueLinkedInAnotherProjectIsRefused(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	for _, project := range []map[string]string{{"key": "CORE", "name": "Core"}, {"key": "OTHER", "name": "Other"}} {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", project, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project["key"], response.Code, response.Body.String())
		}
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"external": "owner/repo#1", "project": "CORE",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("import owner/repo#1 into CORE: status=%d body=%s", created.Code, created.Body.String())
	}
	key := decodeBody[model.Issue](t, created).Key
	refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"external": "owner/repo#1", "project": "OTHER",
	}, "alice")
	if refused.Code != http.StatusBadRequest || responseCode(t, refused) != "EXTERNAL_PROJECT_MISMATCH" ||
		!strings.Contains(refused.Body.String(), key) {
		t.Fatalf("import owner/repo#1 into OTHER: status=%d body=%s, want 400 EXTERNAL_PROJECT_MISMATCH naming %s", refused.Code, refused.Body.String(), key)
	}
	besideTheKey := strings.ReplaceAll(refused.Body.String(), key, "")
	for _, project := range []string{"CORE", "OTHER"} {
		if !strings.Contains(besideTheKey, project) {
			t.Errorf("import owner/repo#1 into OTHER: body=%s, want project %s named beside the issue %s", refused.Body.String(), project, key)
		}
	}
	var issues int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from issues`).Scan(&issues); err != nil {
		t.Fatalf("count issues: %v", err)
	}
	if issues != 1 {
		t.Fatalf("issue count = %d, want 1", issues)
	}
}

// If this test fails because it is brittle, delete it.
func TestArtifactVersions(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	issueResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Issue", "spec": "# Initial",
	}, "alice")
	issue := decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, issueResponse)
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", issueResponse.Code, issueResponse.Body.String())
	}

	first := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "a.png"}, "a.png", "image/png", []byte("first image"), "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("upload first image: status=%d body=%s", first.Code, first.Body.String())
	}
	image := decodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, first)
	blob := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+image.Artifact.ID+"/versions/1", nil, "alice")
	checksum := sha256.Sum256([]byte("first image"))
	if blob.Code != http.StatusOK || blob.Body.String() != "first image" || blob.Header().Get("Content-Type") != "image/png" || blob.Header().Get("ETag") != hex.EncodeToString(checksum[:]) || blob.Header().Get("Content-Disposition") != `attachment; filename="a.png"; filename*=UTF-8''a.png` || blob.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("stream first blob: status=%d headers=%v body=%s", blob.Code, blob.Header(), blob.Body.String())
	}

	second := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "a.png"}, "a.png", "image/png", []byte("second image"), "alice")
	if second.Code != http.StatusCreated {
		t.Fatalf("upload second image: status=%d body=%s", second.Code, second.Body.String())
	}
	version := decodeBody[struct {
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}](t, second)
	if version.Version.Number != 2 {
		t.Fatalf("second image version: got %d, want 2", version.Version.Number)
	}

	notes := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "notes.md"}, "notes.md", "text/markdown", []byte("# Notes"), "alice")
	if notes.Code != http.StatusCreated {
		t.Fatalf("upload document: status=%d body=%s", notes.Code, notes.Body.String())
	}
	uploaded := decodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, notes)
	replacement := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "notes.md", "precondition": uploadBaseField(t, handler, uploaded.Artifact.ID)}, "notes.md", "text/markdown", []byte("# Revised"), "alice")
	if replacement.Code != http.StatusCreated {
		t.Fatalf("replace document: status=%d body=%s", replacement.Code, replacement.Body.String())
	}
	text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+uploaded.Artifact.ID+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"# Revised\n"`) {
		t.Fatalf("read replaced document: status=%d body=%s", text.Code, text.Body.String())
	}

}

func agentRequest(t *testing.T, handler http.Handler, method, target string, body any, token string) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode agent request body: %v", err)
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// If this test fails because it is brittle, delete it.
func TestIssueRouteVersionEventsAndChildStatus(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	parentResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Parent",
	}, "alice")
	parent := decodeBody[struct {
		Key string `json:"key"`
	}](t, parentResponse)
	childResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Child", "parent": parent.Key,
	}, "alice")
	child := decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, childResponse)
	if childResponse.Code != http.StatusCreated {
		t.Fatalf("create child: status=%d body=%s", childResponse.Code, childResponse.Body.String())
	}
	updated := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]string{
		"route": "role:legion-controller-x",
	}, "alice")
	if updated.Code != http.StatusOK || !strings.Contains(updated.Body.String(), `"route":"role:legion-controller-x"`) {
		t.Fatalf("set valid route: status=%d body=%s", updated.Code, updated.Body.String())
	}
	invalid := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]string{
		"route": "bogus",
	}, "alice")
	if invalid.Code != http.StatusBadRequest || !strings.Contains(invalid.Body.String(), `"code":"ROUTE_INVALID"`) {
		t.Fatalf("reject invalid route: status=%d body=%s", invalid.Code, invalid.Body.String())
	}
	status := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]string{
		"status": "in_progress",
	}, "alice")
	if status.Code != http.StatusOK {
		t.Fatalf("change child status: status=%d body=%s", status.Code, status.Body.String())
	}

	named := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+child.PrimaryArtifactID+"/versions", map[string]string{
		"summary": "checkpoint",
	}, "alice")
	if named.Code != http.StatusCreated || !strings.Contains(named.Body.String(), `"named":true`) {
		t.Fatalf("create user named version: status=%d body=%s", named.Code, named.Body.String())
	}
	blankSummary := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+child.PrimaryArtifactID+"/versions", map[string]string{
		"summary": "   ",
	}, "alice")
	if blankSummary.Code != http.StatusBadRequest || !strings.Contains(blankSummary.Body.String(), `"code":"INVALID_VERSION"`) {
		t.Fatalf("blank-summary named version: status=%d body=%s", blankSummary.Code, blankSummary.Body.String())
	}
	sessionVersion := agentRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+child.PrimaryArtifactID+"/versions", map[string]any{
		"summary": "agent checkpoint",
		"actor":   map[string]string{"kind": "session", "id": "abcdef0123456789"},
	}, "agent-token")
	if sessionVersion.Code != http.StatusCreated {
		t.Fatalf("create session named version: status=%d body=%s", sessionVersion.Code, sessionVersion.Body.String())
	}

	childEvents := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+child.Key+"/events", nil, "alice")
	var childLog []struct {
		Seq    int    `json:"seq"`
		Type   string `json:"type"`
		Notify bool   `json:"notify"`
	}
	if err := json.NewDecoder(childEvents.Body).Decode(&childLog); err != nil {
		t.Fatalf("decode child events: %v", err)
	}
	if len(childLog) != 5 {
		t.Fatalf("child events: got %#v, want five events", childLog)
	}
	for index, event := range childLog {
		if event.Seq != index+1 {
			t.Fatalf("child event %d sequence: got %d, want %d", index, event.Seq, index+1)
		}
	}
	if !childLog[3].Notify || childLog[4].Notify {
		t.Fatalf("named version notifications: got user=%t session=%t", childLog[3].Notify, childLog[4].Notify)
	}

	parentEvents := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+parent.Key+"/events", nil, "alice")
	var parentLog []struct {
		Type   string `json:"type"`
		Notify bool   `json:"notify"`
	}
	if err := json.NewDecoder(parentEvents.Body).Decode(&parentLog); err != nil {
		t.Fatalf("decode parent events: %v", err)
	}
	if len(parentLog) != 2 || parentLog[1].Type != "child.status" || !parentLog[1].Notify {
		t.Fatalf("parent events: got %#v, want child.status notification", parentLog)
	}
}

func TestListIssueEventsSupportsNewestCursorAndIDLookup(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	issueResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Event queries",
	}, "alice")
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", issueResponse.Code, issueResponse.Body.String())
	}
	issue := decodeBody[struct {
		Key string `json:"key"`
	}](t, issueResponse)

	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin event seed transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	broker := events.NewBroker()
	eventIDs := make(map[int]int64, 249)
	for wantSeq := 2; wantSeq <= 250; wantSeq++ {
		event, err := broker.Append(ctx, tx, model.Event{
			IssueKey: new(issue.Key),
			Type:     "test.seeded",
			Actor:    model.Actor{Kind: "session", ID: "seed-session-0123456789"},
			Payload:  map[string]any{"seq": wantSeq},
		})
		if err != nil {
			t.Fatalf("append event %d: %v", wantSeq, err)
		}
		if event.Seq != wantSeq {
			t.Fatalf("seed event sequence: got %d, want %d", event.Seq, wantSeq)
		}
		eventIDs[wantSeq] = event.ID
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit event seed transaction: %v", err)
	}

	type listedEvent struct {
		ID  int64 `json:"id"`
		Seq int   `json:"seq"`
	}
	newest := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events?order=desc", nil, "alice")
	if newest.Code != http.StatusOK {
		t.Fatalf("list newest events: status=%d body=%s", newest.Code, newest.Body.String())
	}
	newestLog := decodeBody[[]listedEvent](t, newest)
	if len(newestLog) != 200 {
		t.Fatalf("newest events: got %d, want 200", len(newestLog))
	}
	for index, event := range newestLog {
		if want := 250 - index; event.Seq != want {
			t.Fatalf("newest event %d: got sequence %d, want %d", index, event.Seq, want)
		}
	}

	before := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events?before=51", nil, "alice")
	if before.Code != http.StatusOK {
		t.Fatalf("list events before cursor: status=%d body=%s", before.Code, before.Body.String())
	}
	beforeLog := decodeBody[[]listedEvent](t, before)
	if len(beforeLog) != 50 {
		t.Fatalf("events before cursor: got %d, want 50", len(beforeLog))
	}
	for index, event := range beforeLog {
		if want := 50 - index; event.Seq != want {
			t.Fatalf("event before cursor %d: got sequence %d, want %d", index, event.Seq, want)
		}
	}

	ids := dispatchRequest(t, handler, http.MethodGet,
		"/api/v1/issues/"+issue.Key+"/events?ids="+fmt.Sprintf("%d,%d,%d", eventIDs[250], eventIDs[2], eventIDs[100]),
		nil, "alice")
	if ids.Code != http.StatusOK {
		t.Fatalf("list event IDs: status=%d body=%s", ids.Code, ids.Body.String())
	}
	idLog := decodeBody[[]listedEvent](t, ids)
	for index, want := range []int{2, 100, 250} {
		if len(idLog) != 3 || idLog[index].Seq != want {
			t.Fatalf("events by ID: got %#v, want sequences [2 100 250]", idLog)
		}
	}

	for _, target := range []string{
		"/api/v1/issues/" + issue.Key + "/events?ids=" + strings.Repeat("1,", 50) + "1",
		"/api/v1/issues/" + issue.Key + "/events?after=0&before=10",
		"/api/v1/issues/" + issue.Key + "/events?after=0&order=desc",
		"/api/v1/issues/" + issue.Key + "/events?after=not-a-number",
		"/api/v1/issues/" + issue.Key + "/events?before=not-a-number",
		"/api/v1/issues/" + issue.Key + "/events?before=",
		"/api/v1/issues/" + issue.Key + "/events?before=%20",
	} {
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_QUERY"`) {
			t.Fatalf("reject invalid event query %q: status=%d body=%s", target, response.Code, response.Body.String())
		}
	}
}

func TestActorAuthenticationRules(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	unauthenticated := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "")
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("header-less project creation: status=%d body=%s", unauthenticated.Code, unauthenticated.Body.String())
	}
	noActor := agentRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "agent-token")
	if noActor.Code != http.StatusBadRequest || !strings.Contains(noActor.Body.String(), `"code":"ACTOR_KIND"`) {
		t.Fatalf("bearer without actor: status=%d body=%s", noActor.Code, noActor.Body.String())
	}
	userActor := agentRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": "TEST", "name": "Test project", "actor": map[string]string{"kind": "user", "id": "alice"},
	}, "agent-token")
	if userActor.Code != http.StatusBadRequest || !strings.Contains(userActor.Body.String(), `"code":"ACTOR_KIND"`) {
		t.Fatalf("bearer user actor: status=%d body=%s", userActor.Code, userActor.Body.String())
	}
	wrongToken := agentRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": "TEST", "name": "Test project", "actor": map[string]string{"kind": "session", "id": "abcdef0123456789"},
	}, "wrong-token")
	if wrongToken.Code != http.StatusUnauthorized {
		t.Fatalf("wrong bearer: status=%d body=%s", wrongToken.Code, wrongToken.Body.String())
	}
}

func TestBearerReadRoutesDoNotRequireActor(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := agentRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEST",
		"title":   "Bearer reads",
		"spec":    "# Read me",
		"actor":   map[string]string{"kind": "session", "id": "abcdef0123456789"},
	}, "agent-token")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created)
	askResponse := agentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Is this readable?",
		"actor":    map[string]string{"kind": "session", "id": "abcdef0123456789"},
	}, "agent-token")
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	ask := decodeBody[struct {
		ID string `json:"id"`
	}](t, askResponse)
	comment := agentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body":  "A readable comment",
		"actor": map[string]string{"kind": "session", "id": "abcdef0123456789"},
	}, "agent-token")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", comment.Code, comment.Body.String())
	}

	for _, read := range []struct {
		name   string
		target string
	}{
		{name: "the project list", target: "/api/v1/projects"},
		{name: "the issue list", target: "/api/v1/issues"},
		{name: "the issue reference lookup", target: "/api/v1/issues/resolve?ref=" + issue.Key},
		{name: "the issue", target: "/api/v1/issues/" + issue.Key},
		{name: "the issue's events", target: "/api/v1/issues/" + issue.Key + "/events"},
		{name: "the issue's artifacts", target: "/api/v1/issues/" + issue.Key + "/artifacts"},
		{name: "the ask", target: "/api/v1/asks/" + ask.ID},
		{name: "the issue's comments", target: "/api/v1/issues/" + issue.Key + "/comments"},
		{name: "the primary document", target: "/api/v1/artifacts/" + issue.PrimaryArtifactID},
		{name: "the primary document's text", target: "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/text"},
		{name: "the primary document's first version", target: "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/versions/1"},
	} {
		t.Run(read.name, func(t *testing.T) {
			response := agentRequest(t, handler, http.MethodGet, read.target, nil, "agent-token")
			if response.Code != http.StatusOK {
				t.Fatalf("bearer read %s: status=%d body=%s", read.target, response.Code, response.Body.String())
			}
		})
	}

	inbox := agentRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "agent-token")
	if inbox.Code != http.StatusForbidden || !strings.Contains(inbox.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) {
		t.Fatalf("the shared token's inbox: status=%d body=%s, want 403 %s", inbox.Code, inbox.Body.String(), apicode.OAuthScopeRequired.V1Name())
	}
	anonymous := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "")
	if anonymous.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous issue read: status=%d body=%s", anonymous.Code, anonymous.Body.String())
	}
}

func TestPerUserIssueStateIsIsolated(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Issue",
	}, "alice")
	issue := decodeBody[struct {
		Key string `json:"key"`
	}](t, created)
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	saved := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", map[string]any{
		"pinned": true, "last_read_seq": 1, "dismissed": []string{"ask-1"},
	}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("save Alice state: status=%d body=%s", saved.Code, saved.Body.String())
	}
	alice := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/state", nil, "alice")
	if !strings.Contains(alice.Body.String(), `"TEST-1":{"pinned":true,"last_read_seq":1,"dismissed":["ask-1"],"seq":0}`) {
		t.Fatalf("Alice state: status=%d body=%s", alice.Code, alice.Body.String())
	}
	bob := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/state", nil, "bob")
	if bob.Code != http.StatusOK || strings.Contains(bob.Body.String(), issue.Key) {
		t.Fatalf("Bob state leaked Alice pin: status=%d body=%s", bob.Code, bob.Body.String())
	}
	session := agentRequest(t, handler, http.MethodGet, "/api/v1/me/state", nil, "agent-token")
	if session.Code != http.StatusForbidden || !strings.Contains(session.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) {
		t.Fatalf("the shared token's state: status=%d body=%s, want 403 %s", session.Code, session.Body.String(), apicode.OAuthScopeRequired.V1Name())
	}
}

func TestUserIssueStateSequenceRejectsStaleWrites(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Issue",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := decodeBody[struct {
		Key string `json:"key"`
	}](t, created)

	legacy := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", map[string]any{
		"dismissed": []string{"legacy"},
	}, "alice")
	if legacy.Code != http.StatusOK {
		t.Fatalf("legacy state write: status=%d body=%s", legacy.Code, legacy.Body.String())
	}

	sequenced := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", map[string]any{
		"dismissed": []string{"first"}, "seq": 1,
	}, "alice")
	if sequenced.Code != http.StatusOK {
		t.Fatalf("first sequenced state write: status=%d body=%s", sequenced.Code, sequenced.Body.String())
	}

	stale := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", map[string]any{
		"dismissed": []string{"stale"}, "seq": 1,
	}, "alice")
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale state write: status=%d body=%s", stale.Code, stale.Body.String())
	}
	conflict := decodeBody[struct {
		Code  string `json:"code"`
		State struct {
			Dismissed []string `json:"dismissed"`
			Seq       int64    `json:"seq"`
		} `json:"state"`
	}](t, stale)
	if conflict.Code != "STATE_STALE" || len(conflict.State.Dismissed) != 1 || conflict.State.Dismissed[0] != "first" || conflict.State.Seq != 1 {
		t.Fatalf("stale state conflict = %#v", conflict)
	}
}

func TestUserIssueStateHidesTargetsBeforeInvalidInputAndStaleState(t *testing.T) {
	t.Parallel()
	fixture := newSightFixture(t)
	handler, database := fixture.rig.handler, fixture.rig.database
	for _, login := range []string{sightRestricted, sightOutsider} {
		seedExec(t, database, "seed a mark retained after its issue became hidden", `
			insert into user_issue_state (login, issue_key, pinned, last_read_seq, dismissed, seq)
			values ($1, $2, true, 3, '["private-mark"]', 7)
		`, login, fixture.hidden.issue)
		written := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+fixture.seen.issue+"/state",
			map[string]any{"pinned": true, "last_read_seq": 3, "dismissed": []string{"own-mark"}, "seq": 7}, login)
		if written.Code != http.StatusOK {
			t.Fatalf("%s writes a visible issue's personal state: status=%d body=%s", login, written.Code, written.Body.String())
		}
		state := decodeBody[userIssueState](t, written)
		if !state.Pinned || state.LastReadSeq != 3 || !slices.Equal(state.Dismissed, []string{"own-mark"}) || state.Seq != 7 {
			t.Fatalf("%s's visible issue state = %#v", login, state)
		}
	}
	var eventsBefore int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where type = 'user_state.updated'`).Scan(&eventsBefore); err != nil {
		t.Fatal(err)
	}
	for _, login := range []string{sightRestricted, sightOutsider} {
		for _, input := range []struct {
			name, body string
			seenStatus int
		}{
			{"valid", `{"pinned":false,"seq":8}`, http.StatusOK},
			{"malformed JSON", `{"pinned":`, http.StatusBadRequest},
			{"invalid field type", `{"pinned":"yes"}`, http.StatusBadRequest},
			{"invalid read position", `{"last_read_seq":-1}`, http.StatusBadRequest},
			{"stale sequence", `{"pinned":false,"seq":7}`, http.StatusConflict},
		} {
			t.Run(login+"/"+input.name, func(t *testing.T) {
				at := func(issue string) *httptest.ResponseRecorder {
					return fixture.keyedWrite(http.MethodPut, "/api/v1/me/issues/"+issue+"/state", input.body, "", login)
				}
				hidden, missing := at(fixture.hidden.issue), at(sightHidden+"-1999999999")
				if hidden.Code != http.StatusNotFound || responseCode(t, hidden) != "ISSUE_NOT_FOUND" ||
					missing.Code != hidden.Code || missing.Body.String() != hidden.Body.String() {
					t.Fatalf("hidden state: %d %s; missing state: %d %s; want one 404 ISSUE_NOT_FOUND",
						hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
				}
				if !sightSameHeaders(hidden.Header(), sightCall{sent: []string{fixture.hidden.issue}},
					missing.Header(), sightCall{sent: []string{sightHidden + "-1999999999"}}) {
					t.Fatalf("hidden headers %v differ from missing headers %v", hidden.Header(), missing.Header())
				}
				if input.seenStatus != http.StatusOK {
					control := at(fixture.seen.issue)
					if control.Code != input.seenStatus {
						t.Fatalf("the same input on a visible issue: status=%d body=%s, want %d",
							control.Code, control.Body.String(), input.seenStatus)
					}
					if input.seenStatus == http.StatusConflict {
						stale := decodeBody[userStateStaleError](t, control)
						if stale.Code != "STATE_STALE" || !stale.State.Pinned || stale.State.LastReadSeq != 3 ||
							!slices.Equal(stale.State.Dismissed, []string{"own-mark"}) || stale.State.Seq != 7 {
							t.Fatalf("visible stale answer = %#v", stale)
						}
					}
				}
			})
		}
		for _, issue := range []struct{ key, dismissed string }{
			{fixture.hidden.issue, "private-mark"}, {fixture.seen.issue, "own-mark"},
		} {
			var state userIssueState
			var dismissed []byte
			if err := database.Pool.QueryRow(t.Context(), `
				select pinned, last_read_seq, dismissed, seq
				from user_issue_state where login = $1 and issue_key = $2
			`, login, issue.key).Scan(&state.Pinned, &state.LastReadSeq, &dismissed, &state.Seq); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(dismissed, &state.Dismissed); err != nil {
				t.Fatal(err)
			}
			if !state.Pinned || state.LastReadSeq != 3 || !slices.Equal(state.Dismissed, []string{issue.dismissed}) || state.Seq != 7 {
				t.Fatalf("%s's personal state for %s changed after refused writes: %#v", login, issue.key, state)
			}
		}
	}
	var eventsAfter int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where type = 'user_state.updated'`).Scan(&eventsAfter); err != nil {
		t.Fatal(err)
	}
	if eventsAfter != eventsBefore {
		t.Fatalf("refused state writes appended events: before=%d after=%d", eventsBefore, eventsAfter)
	}
}

func TestMessageMutationAppendsAndPublishesEvent(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Issue",
	}, "alice")
	issue := decodeBody[struct {
		Key string `json:"key"`
	}](t, created)
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	message := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]string{
		"body": "please review",
	}, "alice")
	if message.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", message.Code, message.Body.String())
	}
	log := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if !strings.Contains(log.Body.String(), `"type":"message.created"`) || !strings.Contains(log.Body.String(), `"notify":true`) {
		t.Fatalf("message event: status=%d body=%s", log.Code, log.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestResolveIssueRejectsMalformedNativeKey(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/resolve?ref=TEST-not-a-number", nil, "alice")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_ISSUE_REF"`) {
		t.Fatalf("resolve malformed key: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestArtifactUploadRecognizesParameterizedMarkdown(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Issue",
	}, "alice")
	issue := decodeBody[struct {
		Key string `json:"key"`
	}](t, created)
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	response := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "notes.md",
	}, "notes.md", "text/markdown; charset=utf-8", []byte("# Notes"), "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload parameterized Markdown: status=%d body=%s", response.Code, response.Body.String())
	}
	artifact := decodeBody[struct {
		Artifact struct {
			Kind string `json:"kind"`
		} `json:"artifact"`
	}](t, response)
	if artifact.Artifact.Kind != "doc" {
		t.Fatalf("parameterized Markdown kind: got %q, want doc", artifact.Artifact.Kind)
	}
}

func TestArtifactSlugsIncludeExtensions(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Issue",
	}, "alice")
	issue := decodeBody[struct {
		Key string `json:"key"`
	}](t, created)
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	markdown := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "report.md",
	}, "report.md", "text/markdown", []byte("# Report"), "alice")
	if markdown.Code != http.StatusCreated {
		t.Fatalf("upload report.md: status=%d body=%s", markdown.Code, markdown.Body.String())
	}
	pdf := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "report.pdf",
	}, "report.pdf", "application/pdf", []byte("PDF"), "alice")
	if pdf.Code != http.StatusCreated {
		t.Fatalf("upload report.pdf: status=%d body=%s", pdf.Code, pdf.Body.String())
	}
	markdownArtifact := decodeBody[struct {
		Artifact struct {
			Slug string `json:"slug"`
		} `json:"artifact"`
	}](t, markdown)
	pdfArtifact := decodeBody[struct {
		Artifact struct {
			Slug string `json:"slug"`
		} `json:"artifact"`
	}](t, pdf)
	if markdownArtifact.Artifact.Slug != "report-md" || pdfArtifact.Artifact.Slug != "report-pdf" {
		t.Fatalf("artifact slugs: got Markdown %q and PDF %q, want report-md and report-pdf", markdownArtifact.Artifact.Slug, pdfArtifact.Artifact.Slug)
	}
}

func TestArtifactSlugsDisambiguateNormalizedNameCollisions(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Issue",
	}, "alice")
	issue := decodeBody[struct {
		Key string `json:"key"`
	}](t, created)
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	markdown := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "report.md",
	}, "report.md", "text/markdown", []byte("# Report"), "alice")
	if markdown.Code != http.StatusCreated {
		t.Fatalf("upload report.md: status=%d body=%s", markdown.Code, markdown.Body.String())
	}
	dashed := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "Report.md",
	}, "Report.md", "application/octet-stream", []byte("report"), "alice")
	if dashed.Code != http.StatusCreated {
		t.Fatalf("upload Report.md: status=%d body=%s", dashed.Code, dashed.Body.String())
	}
	versioned := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name":         "report.md",
		"precondition": encodeUploadBase(t, uploadBaseNamed(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", "report.md")),
	}, "report.md", "text/markdown", []byte("# Revision"), "alice")
	if versioned.Code != http.StatusCreated {
		t.Fatalf("upload report.md version 2: status=%d body=%s", versioned.Code, versioned.Body.String())
	}
	first := decodeBody[struct {
		Artifact struct {
			Slug string `json:"slug"`
		} `json:"artifact"`
	}](t, markdown)
	second := decodeBody[struct {
		Artifact struct {
			Slug string `json:"slug"`
		} `json:"artifact"`
	}](t, dashed)
	version := decodeBody[struct {
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}](t, versioned)
	if first.Artifact.Slug != "report-md" || second.Artifact.Slug != "report-md-2" || version.Version.Number != 2 {
		t.Fatalf("artifact collision result: got slugs %q, %q and version %d; want report-md, report-md-2, 2", first.Artifact.Slug, second.Artifact.Slug, version.Version.Number)
	}
}

func TestConcurrentStatusPatchesUseCommittedPreimage(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{documentClock: clocktest.New(time.Now())})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	parentResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Parent",
	}, "alice")
	childResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Child", "parent": "TEST-1",
	}, "alice")
	parent := decodeBody[struct {
		Key string `json:"key"`
	}](t, parentResponse)
	child := decodeBody[struct {
		Key string `json:"key"`
	}](t, childResponse)
	if parentResponse.Code != http.StatusCreated || childResponse.Code != http.StatusCreated {
		t.Fatalf("create parent and child: parent=%d child=%d", parentResponse.Code, childResponse.Code)
	}

	lock, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin status lock: %v", err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if err := store.LockOwner(context.Background(), lock, store.IssueOwner(child.Key)); err != nil {
		t.Fatalf("take the child's owner lock: %v", err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]string{
			"status": "in_progress",
		}, "alice")
	}()
	waitForDatabaseLocks(t, lock, 1)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]string{
			"status": "done",
		}, "alice")
	}()
	waitForDatabaseLocks(t, lock, 2)
	if err := lock.Commit(context.Background()); err != nil {
		t.Fatalf("release child lock: %v", err)
	}
	for range 2 {
		response := awaitResponse(t, responses)
		if response.Code != http.StatusOK {
			t.Fatalf("concurrent status update: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	eventsResponse := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+parent.Key+"/events", nil, "alice")
	var eventLog []struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.NewDecoder(eventsResponse.Body).Decode(&eventLog); err != nil {
		t.Fatalf("decode parent events: %v", err)
	}
	var transitions []struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	for _, event := range eventLog {
		if event.Type != "child.status" {
			continue
		}
		var transition struct {
			From string `json:"from"`
			To   string `json:"to"`
		}
		if err := json.Unmarshal(event.Payload, &transition); err != nil {
			t.Fatalf("decode child status payload: %v", err)
		}
		transitions = append(transitions, transition)
	}
	if len(transitions) != 2 || transitions[0].From != "triage" || transitions[0].To != "in_progress" || transitions[1].From != "in_progress" || transitions[1].To != "done" {
		t.Fatalf("child status transition chain: got %#v, want triage→in_progress→done", transitions)
	}
}

func TestConcurrentPartialUserStateUpdatesPreserveFields(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Issue",
	}, "alice")
	issue := decodeBody[struct {
		Key string `json:"key"`
	}](t, created)
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	initial := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", map[string]any{
		"pinned": false,
	}, "alice")
	if initial.Code != http.StatusOK {
		t.Fatalf("create state: status=%d body=%s", initial.Code, initial.Body.String())
	}

	lock, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the project lock's holder: %v", err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if err := store.LockOwner(context.Background(), lock, store.ProjectOwner("TEST")); err != nil {
		t.Fatalf("hold the project's owner lock: %v", err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", map[string]any{
			"pinned": true,
		}, "alice")
	}()
	waitForDatabaseLocks(t, lock, 1)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", map[string]any{
			"last_read_seq": 7,
		}, "alice")
	}()
	waitForDatabaseLocks(t, lock, 2)
	if err := lock.Commit(context.Background()); err != nil {
		t.Fatalf("release the project's owner lock: %v", err)
	}
	for range 2 {
		response := awaitResponse(t, responses)
		if response.Code != http.StatusOK {
			t.Fatalf("concurrent user state update: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	stateResponse := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/state", nil, "alice")
	state := decodeBody[map[string]userIssueState](t, stateResponse)
	if !state[issue.Key].Pinned || state[issue.Key].LastReadSeq != 7 {
		t.Fatalf("user state: got %#v, want pinned with last_read_seq 7", state[issue.Key])
	}
}

func TestIssueExternalLinksRequireAbsoluteHTTPURLs(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "External links",
	}, "alice")
	issue := decodeBody[struct {
		Key string `json:"key"`
	}](t, created)
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	for _, address := range []string{"javascript:alert(1)", "file:///etc/passwd", "/relative"} {
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
			"external_links": []map[string]string{{"url": address}},
		}, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_URL"`) {
			t.Fatalf("reject unsafe link %q: status=%d body=%s", address, response.Code, response.Body.String())
		}
	}
	valid := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"external_links": []map[string]string{{"url": "http://100.64.0.1:8766/issues/TEST-1"}},
	}, "alice")
	if valid.Code != http.StatusOK || !strings.Contains(valid.Body.String(), `"external_links":[{"url":"http://100.64.0.1:8766/issues/TEST-1","kind":"url"}]`) {
		t.Fatalf("accept HTTP external link: status=%d body=%s", valid.Code, valid.Body.String())
	}
}

func TestDocumentUploadIndexesDispatchReferences(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Document references",
	}, "alice")
	issue := decodeBody[struct {
		Key string `json:"key"`
	}](t, created)
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	uploaded := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "notes.md",
	}, "notes.md", "text/markdown", []byte("See dispatch://TEST-1/artifact/spec."), "alice")
	artifact := decodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, uploaded)
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	var references int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from refs
		where from_kind = 'artifact' and from_id = $1 and to_kind = 'artifact' and to_id = 'TEST-1/spec'
	`, artifact.Artifact.ID).Scan(&references); err != nil {
		t.Fatalf("count uploaded document references: %v", err)
	}
	if references != 1 {
		t.Fatalf("uploaded document references = %d, want 1", references)
	}
}

func TestIssueDocumentCreationIndexesDispatchReferences(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Created references", "spec": "See dispatch://TEST-1/artifact/spec.",
	}, "alice")
	issue := decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created)
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	var references int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from refs
		where from_kind = 'artifact' and from_id = $1 and to_kind = 'artifact' and to_id = 'TEST-1/spec'
	`, issue.PrimaryArtifactID).Scan(&references); err != nil {
		t.Fatalf("count created document references: %v", err)
	}
	if references != 1 {
		t.Fatalf("created document references = %d, want 1", references)
	}
}

// A link to a tab of an issue that is a view of the issue (the dashboard's pages file: the
// Activity tab, `dispatch://<KEY>/activity`) is an edge to the issue, as a link to the issue is.
func TestADocumentsLinkToATabOfAnIssueIsAnEdgeToTheIssue(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Tab references",
	}, "alice")
	issue := decodeBody[struct {
		Key string `json:"key"`
	}](t, created)
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	uploaded := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "notes.md",
	}, "notes.md", "text/markdown", []byte("See dispatch://"+issue.Key+"/activity."), "alice")
	artifact := decodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, uploaded)
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	var references int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from refs
		where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2
	`, artifact.Artifact.ID, issue.Key).Scan(&references); err != nil {
		t.Fatalf("count the document's edges to its issue: %v", err)
	}
	if references != 1 {
		t.Fatalf("the document's edges to %s = %d, want 1", issue.Key, references)
	}
}

type socketStandIn func(http.ResponseWriter, *http.Request)

func (serve socketStandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) { serve(w, r) }

func (socketStandIn) RefuseHiddenDocument(w http.ResponseWriter) {
	http.Error(w, "document not found", http.StatusNotFound)
}

func (socketStandIn) RefuseSignIn(w http.ResponseWriter, _ error) {
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

type cookieRequest func(method, target string, body any) *httptest.ResponseRecorder

func newCookieServer(t *testing.T) (http.Handler, *peoplestore.PgSessionStore, *http.Cookie, cookieRequest) {
	t.Helper()
	handler, sessions, cookie, request, _ := newCookieServerOn(t, storetest.Open(t), 0)
	return handler, sessions, cookie, request
}

func newCookieServerOn(t *testing.T, database *store.Store, check time.Duration) (http.Handler, *peoplestore.PgSessionStore, *http.Cookie, cookieRequest, *docs.Service) {
	t.Helper()
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	cookieIdentity := identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}
	requests := storetest.Request(t, database)
	broker := events.NewBroker()
	// These tests never move the fake document clock, so no settlement runs during the test.
	documentService := docs.New(docs.Deps{
		Store: database, Events: broker, Identity: cookieIdentity, Clock: clocktest.New(time.Now()),
	})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
	deps, err := NewDeps(DepsInput{
		Store: requests, System: database, Identity: cookieIdentity, AgentTokens: sharedAgentTokens(t, "agent-token"),
		Docs: documentService, Events: broker, CredentialCheck: check,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	handler := http.NewServeMux()
	registerJoined(t, handler, deps)
	generation, err := sessions.EnsureSession(context.Background(), "alice@d.example")
	if err != nil {
		t.Fatalf("establish alice's session: %v", err)
	}
	seedPeople(t, database, "alice@d.example")
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("alice@d.example", generation, testSigningKey, true))
	if err != nil {
		t.Fatalf("parse session cookie: %v", err)
	}
	request := func(method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var payload *bytes.Reader
		if body == nil {
			payload = bytes.NewReader(nil)
		} else {
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("encode request: %v", err)
			}
			payload = bytes.NewReader(encoded)
		}
		req := httptest.NewRequest(method, target, payload)
		req.AddCookie(cookie)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	return handler, sessions, cookie, request, documentService
}

func TestRevokedCookieIsRejectedAcrossDispatchSurfaces(t *testing.T) {
	t.Parallel()
	handler, sessions, cookie, request := newCookieServer(t)
	if response := request(http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test"}); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := request(http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": "Cookie issue"})
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created)

	if err := sessions.RevokeSessions(context.Background(), "alice@d.example"); err != nil {
		t.Fatalf("revoke alice's sessions: %v", err)
	}
	response := request(http.MethodGet, "/api/v1/issues/"+issue.Key, nil)
	if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), `"code":"NO_IDENTITY"`) {
		t.Fatalf("revoked cookie issue read: status=%d body=%s", response.Code, response.Body.String())
	}
	httpServer := httptest.NewServer(handler)
	testcleanup.Add(t, httpServer.Close)
	for _, path := range []string{"/ws/doc/" + issue.PrimaryArtifactID, "/ws/live"} {
		wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + path
		connection, response, err := dialLive(t, gws.DefaultDialer, wsURL, http.Header{"Cookie": []string{cookie.Name + "=" + cookie.Value}})
		if connection != nil {
			_ = connection.Close()
		}
		if err == nil || response == nil || (response.StatusCode != http.StatusUnauthorized && response.StatusCode != http.StatusForbidden) {
			t.Fatalf("revoked cookie websocket %s: response=%#v err=%v, want rejected handshake", path, response, err)
		}
	}
}

// The document socket refuses the shared agent token the HTTP API accepts: that token acts for no
// person, and a personal bearer needs the person scope (refuseDocumentSocketCredential). The
// same room admits the person's cookie, and the token sent beside that cookie decides, so it is
// refused too: a bearer is the connection's credential whatever rides beside it.
func TestTheDocumentSocketRefusesTheSharedAgentToken(t *testing.T) {
	t.Parallel()
	handler, _, cookie, request := newCookieServer(t)
	if response := request(http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test"}); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := request(http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": "Document door"})
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created)
	httpServer := httptest.NewServer(handler)
	testcleanup.Add(t, httpServer.Close)
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/doc/" + issue.PrimaryArtifactID

	whoami := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
	whoami.Header.Set("Authorization", "Bearer agent-token")
	whoamiResponse := httptest.NewRecorder()
	handler.ServeHTTP(whoamiResponse, whoami)
	if whoamiResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/whoami with the shared agent token: status=%d body=%s, want 200", whoamiResponse.Code, whoamiResponse.Body.String())
	}
	refused := func(name string, header http.Header) {
		t.Helper()
		connection, response, err := dialLive(t, gws.DefaultDialer, wsURL, header)
		if connection != nil {
			_ = connection.Close()
		}
		if err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("the document socket with %s: response=%#v err=%v, want a refused handshake (401)", name, response, err)
		}
	}
	refused("the shared agent token", http.Header{"Authorization": []string{"Bearer agent-token"}})
	connection, response, err := dialLive(t, gws.DefaultDialer, wsURL, http.Header{"Cookie": []string{cookie.Name + "=" + cookie.Value}})
	if err != nil {
		t.Fatalf("the document socket with the signed-in person's cookie: response=%#v err=%v", response, err)
	}
	_ = connection.Close()
	refused("the person's cookie beside the shared agent token", http.Header{"Cookie": []string{cookie.Name + "=" + cookie.Value}, "Authorization": []string{"Bearer agent-token"}})
}

func TestArtifactUploadSummaryCreatesNamedVersions(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Named uploads", "before")
	for _, test := range []struct {
		name        string
		artifact    string
		contentType string
		content     []byte
	}{
		{name: "document", artifact: "notes.md", contentType: "text/markdown", content: []byte("# Notes")},
		{name: "blob", artifact: "data.pdf", contentType: "application/pdf", content: []byte("%PDF")},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
				"name": test.artifact, "summary": "Initial upload",
			}, test.artifact, test.contentType, test.content, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("upload artifact: status=%d body=%s", response.Code, response.Body.String())
			}
			upload := decodeBody[struct {
				Version model.Version `json:"version"`
			}](t, response)
			if !upload.Version.Named || upload.Version.Summary == nil || *upload.Version.Summary != "Initial upload" {
				t.Fatalf("upload version = %#v, want named version with summary", upload.Version)
			}
		})
	}
}

func TestJSONMutationsRequireApplicationJSON(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	body := `{"key":"TEST","name":"Test project"}`

	plain := httptest.NewRequest(http.MethodPost, "/api/v1/projects", strings.NewReader(body))
	plain.Header.Set("X-Dispatch-User", "alice")
	plain.Header.Set("Content-Type", "text/plain")
	plainResponse := httptest.NewRecorder()
	handler.ServeHTTP(plainResponse, plain)
	if plainResponse.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain mutation status = %d body=%s, want %d", plainResponse.Code, plainResponse.Body.String(), http.StatusUnsupportedMediaType)
	}

	jsonRequest := httptest.NewRequest(http.MethodPost, "/api/v1/projects", strings.NewReader(body))
	jsonRequest.Header.Set("X-Dispatch-User", "alice")
	jsonRequest.Header.Set("Content-Type", "application/json")
	jsonResponse := httptest.NewRecorder()
	handler.ServeHTTP(jsonResponse, jsonRequest)
	if jsonResponse.Code != http.StatusCreated {
		t.Fatalf("application/json mutation status = %d body=%s, want %d", jsonResponse.Code, jsonResponse.Body.String(), http.StatusCreated)
	}
}

// If this test fails because it is brittle, delete it.
func TestUnauthenticatedLargeIssueBodyIsRejectedBeforeDecoding(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues", strings.NewReader(strings.Repeat(" ", 8<<20)))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated large body status = %d body=%s, want %d", response.Code, response.Body.String(), http.StatusUnauthorized)
	}
}

const documentSettleReach = docs.DefaultSettle

type settleReading[T any] struct {
	Read  T
	Ahead [][]time.Duration
}

func awaitSettledOn[T any](t testing.TB, what string, read func() (T, bool), clocks ...*clocktest.Fake) T {
	t.Helper()
	if len(clocks) == 0 {
		return testwait.Until(t, what, read)
	}
	last := testwait.Until(t, what+", with no deadline left within reach on the document services' clocks", func() (settleReading[T], bool) {
		value, holds := read()
		reading := settleReading[T]{Read: value, Ahead: make([][]time.Duration, len(clocks))}
		moved := false
		for index, fake := range clocks {
			_, moves := fake.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				if len(armed) == 0 {
					return time.Time{}, false
				}
				ahead := make([]time.Duration, len(armed))
				for i, at := range armed {
					ahead[i] = at.Sub(now)
				}
				reading.Ahead[index] = ahead
				return armed[0], ahead[0] <= documentSettleReach
			})
			moved = moved || moves
		}
		return reading, holds && !moved
	})
	return last.Read
}

func awaitSettledDocuments(t *testing.T, database *store.Store) {
	t.Helper()
	awaitQuietDatabase(t, database, true)
}

func awaitQuietDatabase(t *testing.T, database *store.Store, settled bool) {
	t.Helper()
	name := database.Pool.Config().ConnConfig.Database
	servers := quietServersOn(name)
	if len(servers) == 0 {
		t.Fatalf("awaitQuietDatabase: no test server is registered on database %s, so nothing tells the wait what runs there past a request (newRegisteredTestServer and newRepairFixtureOn register theirs)", name)
	}
	var clocks []*clocktest.Fake
	for _, quiet := range servers {
		if quiet.documentClock != nil {
			clocks = append(clocks, quiet.documentClock)
		}
	}
	ctx := testwait.Context(t)
	what := "the work the servers on database " + name + " run past their requests to end and no other backend to hold an xid (busy at the last read)"
	if settled {
		what = "every document to settle, " + what
	}
	awaitSettledOn(t, what, func() (string, bool) {
		busy := quietBusy(t, ctx, database, name, settled)
		return busy, busy == ""
	}, clocks...)
}

func quietBusy(t testing.TB, ctx context.Context, database *store.Store, name string, settled bool) string {
	t.Helper()
	servers := quietServersOn(name)
	for index, quiet := range servers {
		served, at := quiet.served, fmt.Sprintf("server %d", index+1)
		if mark := served.bootMark; mark != nil {
			select {
			case <-mark:
			default:
				return at + ": its boot mark is still being taken"
			}
		}
		if workRunning(&served.detached) {
			return at + ": detached work is running"
		}
		if workRunning(served.readWorkers) {
			return at + ": a read worker is running"
		}
	}
	projects := quietProjects(t, database)
	joined := map[*docs.Service]bool{}
	for index, quiet := range servers {
		served, at := quiet.served, fmt.Sprintf("server %d", index+1)
		for _, project := range projects {
			refresh := fmt.Sprintf("%s: the refresh of project %s's statistics", at, project)
			select {
			case result := <-served.termStats.DoChan(project, func() (any, error) { return nil, nil }):
				if result.Shared {
					return refresh + " was running"
				}
			case <-ctx.Done():
				return refresh + " is running: " + ctx.Err().Error()
			}
		}
		if quiet.documents == nil || joined[quiet.documents] {
			continue
		}
		joined[quiet.documents] = true
		if err := quiet.documents.IdleForTest(ctx); err != nil {
			return at + ": its document service: " + err.Error()
		}
	}
	relays := slices.ContainsFunc(servers, func(quiet *quietServer) bool { return quiet.relaying.Load() })
	var xid, owed, due bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from pg_stat_activity
		               where datname = current_database() and backend_xid is not null and pid <> pg_backend_pid()),
		       $1::boolean and exists (select 1 from doc_settlements_pending),
		       $2::boolean and exists (select 1 from public.delivery_intents
		                               where state = 'pending' and (next_attempt_at is null or next_attempt_at <= now()))
	`, settled, relays).Scan(&xid, &owed, &due); err != nil {
		t.Fatalf("read whether another backend holds an xid, a document owes its settlement or a delivery intent is due: %v", err)
	}
	switch {
	case xid:
		return "another backend of the database holds an xid"
	case owed:
		return "a document owes its settlement"
	case due:
		return "a delivery intent is due to the relay beside a server"
	}
	return ""
}

func quietProjects(t testing.TB, database *store.Store) []string {
	t.Helper()
	projects, err := SearchTermStatsProjects(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the projects whose statistics may be refreshing: %v", err)
	}
	return projects
}

func workRunning(work *duty.Work) bool {
	if work == nil {
		return false
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	return work.WaitContext(ended) != nil
}

type quietServer struct {
	served        *server
	documents     *docs.Service
	documentClock *clocktest.Fake
	handler       http.Handler
	relaying      atomic.Bool
}

var quietServers = struct {
	sync.Mutex
	byDatabase map[string][]*quietServer
}{byDatabase: map[string][]*quietServer{}}

func registerQuietServerUntil(atEnd func(func()), database *store.Store, served *server, documents *docs.Service, documentClock *clocktest.Fake, handler http.Handler, relaying bool) {
	served.readWorkers = &duty.Work{}
	name := database.Pool.Config().ConnConfig.Database
	entry := &quietServer{served: served, documents: documents, documentClock: documentClock, handler: handler}
	entry.relaying.Store(relaying)
	quietServers.Lock()
	quietServers.byDatabase[name] = append(quietServers.byDatabase[name], entry)
	quietServers.Unlock()
	atEnd(func() {
		quietServers.Lock()
		defer quietServers.Unlock()
		kept := slices.DeleteFunc(quietServers.byDatabase[name], func(registered *quietServer) bool { return registered == entry })
		if len(kept) == 0 {
			delete(quietServers.byDatabase, name)
			return
		}
		quietServers.byDatabase[name] = kept
	})
}

func quietServersOn(name string) []*quietServer {
	quietServers.Lock()
	defer quietServers.Unlock()
	return slices.Clone(quietServers.byDatabase[name])
}

func relayBesideOnce(t *testing.T, database *store.Store) {
	t.Helper()
	name := database.Pool.Config().ConnConfig.Database
	var held bool
	if err := database.Pool.QueryRow(store.WithSystemWork(context.Background()),
		`select exists (select 1 from duty_holds where name = 'dispatch-outbox' and expires_at > now())`,
	).Scan(&held); err != nil {
		t.Fatalf("read whether an outbox holds the publisher hold on %s: %v", name, err)
	}
	if held {
		return
	}
	quietServers.Lock()
	servers := quietServers.byDatabase[name]
	if len(servers) == 0 {
		quietServers.Unlock()
		t.Fatalf("no test server runs on %s, so no relay can run beside one", name)
	}
	for _, quiet := range servers {
		if quiet.relaying.Load() {
			quietServers.Unlock()
			return
		}
	}
	beside := servers[len(servers)-1]
	beside.relaying.Store(true)
	quietServers.Unlock()
	runRelayBesideUntil(beside.served, &recordingOutboxPublisher{}, func(stop func()) {
		testcleanup.Add(t, func() {
			stop()
			beside.relaying.Store(false)
		})
	})
}

func relayBesideServing(t *testing.T, handler http.Handler) {
	t.Helper()
	if database, ok := storeServing(handler); ok {
		relayBesideOnce(t, database)
	}
}

func databaseServing(t *testing.T, handler http.Handler) *store.Store {
	t.Helper()
	database, ok := storeServing(handler)
	if !ok {
		t.Fatalf("no registered test server answers through handler %T: a test that wraps its server's mux sets testServerOptions.relay on it", handler)
	}
	return database
}

func storeServing(handler http.Handler) (*store.Store, bool) {
	quietServers.Lock()
	defer quietServers.Unlock()
	for _, servers := range quietServers.byDatabase {
		for _, quiet := range servers {
			if quiet.handler == handler {
				return quiet.served.deps.System, true
			}
		}
	}
	return nil, false
}

func scrape(t *testing.T, registry *metrics.Registry) string {
	t.Helper()
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return response.Body.String()
}

func warningLine(logged, marker string) string {
	for line := range strings.SplitSeq(logged, "\n") {
		if strings.Contains(line, marker) {
			return line
		}
	}
	return ""
}

func listedForTest(enabled bool, projects ...string) []string {
	if !enabled {
		return nil
	}
	return projects
}
