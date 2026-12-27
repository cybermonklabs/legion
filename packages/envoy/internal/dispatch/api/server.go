package api

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/poolguard"
)

var projectKeyPattern = regexp.MustCompile(contracts.ProjectKeyPattern)

// projectKeyProblem is every route's refusal of a value that is not a project key: the field it
// came in and the rule, worded once in contracts (PROJECT_KEY_RULE) so the dispatch command and
// the server say the same thing.
func projectKeyProblem(field, value string) string {
	return fmt.Sprintf("%s %q is not a project key: %s", field, value, contracts.ProjectKeyRule)
}

// ServiceTokenVerifier verifies a Kubernetes pod's projected service-account token against the
// issuer its iss names among those Dispatch trusts, and answers the name DISPATCH_OIDC_ISSUER gives
// that issuer, empty for its one bare issuer URL, with the token's claims, decoding the verified
// payload into each of into as well. *oidc.VerifierSet is the one Dispatch serves with: until a
// token's issuer is discovered its VerifyClaims fails with an error matching
// oidc.ErrIssuerUnavailable.
type ServiceTokenVerifier interface {
	VerifyClaims(ctx context.Context, raw string, into ...any) (issuer string, claims oidc.Claims, err error)
}

// AgentPublisher is what a person's targeted message is queued through when no store of the
// listener's holds its session (queueForUnknownSession, message_queue_publish.go): the bus client
// (*bus.Client) where the deployment has NATS, and an AgentPublishRecorder in a test process that
// has none.
type AgentPublisher interface {
	// PublishReportingDuplicateWithin publishes the envelope and returns once the stream has
	// acknowledged it, reporting whether the stream already held it. ctx bounds the whole publish,
	// and a publish whose ctx has ended sends nothing.
	PublishReportingDuplicateWithin(context.Context, contracts.Envelope) (bool, error)
}

// WriteDestinationResolver reads destinations for stored events without publishing them.
// It can return partial destinations with an error.
type WriteDestinationResolver func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error)

type CIRecords = delivery.CIRecords

// Deps are the API's application dependencies.
type Deps struct {
	Store    *store.Store
	Identity identity.Identity
	// IdentityCache is the process's identity cache: the personal tokens this server resolves are
	// kept there (personalTokenActor), and the revoke and the scope change of one drop it there
	// once they commit, as Identity keeps and drops each sign-in's in the same cache where the
	// process shares it (cmd/dispatch's requestIdentityFor). Nil keeps nothing.
	IdentityCache *identity.Cache
	AgentTokens   *auth.SharedAgentTokens
	CIStamps      CIStamps
	// Admins are the deployment's administrators (cmd/dispatch: DISPATCH_ADMINS), each a lowercase
	// email: one signed in as themselves lists the members and sets a member's kind (members.go),
	// and reads and changes every project's access record (routeRow.AdminsReach,
	// project_access.go), though none of a private project's content its list does not give them;
	// an agent's credential acting for one is held to its own list (adminReaches). Empty names
	// nobody.
	Admins []string
	// AccessAccounts are the verified service-account tokens that read the project and person
	// access answers the secrets broker reads, each a subject bound to its issuer (cmd/dispatch:
	// DISPATCH_ACCESS_ACCOUNTS; access_answer.go, servesServiceToken). Empty names none, and those
	// routes admit no caller.
	AccessAccounts []ServiceSubject
	// PrivacyStores maps verified service-account pairs to the stores they represent.
	PrivacyStores PrivacyStores
	// NewIssueLabel and NewIssueSession configure the issue the dashboard's search bar files
	// from the words a person typed when those words match nothing it found
	// (GET /api/v1/settings/new-issue and GET /api/v2/settings/new-issue; cmd/dispatch:
	// DISPATCH_NEW_ISSUE_LABEL, DISPATCH_NEW_ISSUE_SESSION). NewIssueLabel empty is an issue that
	// carries no label; NewIssueSession empty is an issue made with no conversation started on it.
	NewIssueLabel   string
	NewIssueSession string
	// SpecForm is the form of The Spec the API judges with (spec_form.go): the roots that
	// DISPATCH_SPEC_ROOTS names, under which the form gate judges the spec and the Verification
	// document of each issue, and each root's terms.md. The zero SpecForm names no root and covers
	// no document.
	SpecForm SpecForm
	// Origins is the server's web origins, canonical first (text.ServerOrigins of DepsInput's
	// ServerURL, ServedOrigins and FormerOrigins): a dashboard URL of any of them that a text or a
	// request writes is read as the reference its page names.
	Origins text.Origins
	Docs    docs.API
	// WhoamiOrigins is the server's origins as GET /api/v1/whoami names them: the router's one
	// origin table's list (routes: hostOrigins.origins), the list GET /auth/whoami names, so the
	// dispatch command reads the list the page reads and the API keeps no copy of the settings it
	// is built from. nil, where neither list is set or no router built the API, names none.
	WhoamiOrigins       []string
	PushPublicKey       string
	PushEndpointOrigins []string
	pushCanonicalOrigin string
	pushFormerOrigins   []string
	// ReferenceReadGate wraps each single read a read of several records runs
	// (GET /api/v2/reference-reads, referenceReadsMux), outside that read's mount and layers: the
	// gate the router holds every /api/v1 path to before its mux runs (routes: gateAPIV1Member,
	// beside endAPIV1), so a member is refused as its single read sent alone is - once /api/v1 has
	// ended, 410 API_V1_ENDED. The router sets it as it registers the API; nil, as a test that
	// mounts the API with no router leaves it, wraps nothing.
	ReferenceReadGate func(http.Handler) http.Handler
	// Embedder embeds a search request's query for meaning search (LEGION-549), and its Identity
	// is the only one search compares queries with (INFRA-393); nil means Dispatch has no
	// embedder, and search answers keyword-only on every request, always setting
	// SearchResponse.Degraded.
	Embedder embed.Embedder
	// HedgeEmbedder is where a query embedding's second call goes (queryEmbedders): another
	// deployment of Embedder's model and version on Embedder's endpoint and credential
	// (cmd/dispatch: DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT), whose answer is compared as Embedder's.
	// The embedding queue never calls it. Nil, which every deployment that has not set it runs,
	// sends the second call to Embedder.
	HedgeEmbedder embed.Embedder
	// EmbedKeepWarmInterval and EmbedKeepWarmIdentity are the embedder's keep-warm's interval and
	// the identity of the one deployment it calls (cmd/dispatch: DISPATCH_EMBED_KEEP_WARM_INTERVAL
	// and DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT), both zero, the default, where it does not run. The
	// command runs the keep-warm (embed.KeepWarm), not the API: search reads neither, but the
	// keep-warm changes how long its query embeddings take, so its pipeline version names both
	// (searchPipelineInputs).
	EmbedKeepWarmInterval time.Duration
	EmbedKeepWarmIdentity string
	// Answerer answers one question from what Dispatch holds (INFRA-1279), for the three going
	// routes; nil means the deployment configured no model, where a run is still recorded and
	// its stream carries the error frame contracts.GoingErrorNoModelConfigured, and the
	// capability route says no model is configured.
	Answerer Answerer
	// AnswerModel is the model the Answerer asks, the command bar's group's deployment
	// (cmd/dispatch: DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT), which the capability route names so an
	// operator compares deployments; "" where no model is configured.
	AnswerModel string
	// Decider serves typed decisions on the leased command-bar socket.
	Decider *Decider
	// RewriteDefine is a person's Rewrite and Define (rewrite_define.go); nil is
	// a deployment that sets no model group for them (cmd/dispatch:
	// DISPATCH_REWRITE_DEFINE_MODEL_*), whose Rewrite and Define routes answer 503.
	RewriteDefine *RewriteDefine
	// TestModels are the models a request may name in its Dispatch-Test-Model header in place of
	// Rewrite's and Define's own model (test_model.go; cmd/dispatch: DISPATCH_TEST_MODELS), each
	// with its share of its deployment's pacer. Only a server with TestHooksEnabled reads the
	// header; nil names none.
	TestModels               map[string]reviewer.Model
	Envoy                    *envoy.Client
	Events                   *events.Broker
	ResolveWriteDestinations WriteDestinationResolver
	// GitHub calls the GitHub App API for architecture-source access checks and the web app's
	// GitHub reads; nil is the "no app credentials yet" state and answers ErrNoAppKey.
	GitHub *githubapp.Client
	// ResultsGitHub supplies repository reads for result attribution and comparison without a
	// GitHub App key. Other GitHub work must use GitHub.
	ResultsGitHub *githubapp.Client
	// GitHubConnections opens user tokens for verified browser principals only. Nil is public-only.
	GitHubConnections *store.GitHubConnections
	// GitHubOAuth is the GitHub App's OAuth client of the account link (DepsInput.GitHubOAuth): what
	// refreshes a linked account's expired token pair and revokes an unlinked account's token. Nil
	// refreshes and revokes nothing.
	GitHubOAuth *githuboauth.Client
	// Architecture imports a project's architecture model from its configured
	// sources; the ticker, the Refresh route, and the sync tool share it, so this process never
	// fetches one project twice at once. The source row, not this sharing, orders every process's
	// writes (architecture.Importer).
	Architecture *architecture.Importer
	// Attributor attributes the pull requests a results read or a recorded result reads through
	// for (delivery.Attributor.ReadThroughCommitPulls), owes the merge window the reads of the
	// pull requests whose links an issue write changes (delivery.Attributor.QueueLinkedReads), and
	// marks their head rows after the write (delivery.Attributor.LeaveLinkedHeadsUnread). NewDeps
	// builds it of MergeWindowRepos, so it owes the merge window the reads the process's own
	// Attributor does.
	Attributor *delivery.Attributor
	// MergeWindowRepos is the repositories the merge window runs for in this process, as DepsInput
	// names them, and none where it does not run; MergeWindowQueueCaps is each one's configured cap
	// (DepsInput.MergeWindowQueueCaps). GET /api/v1/merge-window/repos/{owner}/{name}/tail plans
	// the removal of a queue's tail for these repositories alone, with the effective cap: 0 unless
	// the recorded base-branch required checks include merge-window.
	MergeWindowRepos     []string
	MergeWindowQueueCaps mergewindow.QueueCaps
	// MergeBot is the read-only record surface for all four merge-bot reports.
	// It is nil without a Store; those reports then answer 404 FEATURE_OFF.
	MergeBot MergeBotRecords
	// ConflictWorker is shared with the merge window; repository reads use its same protocol and bound.
	ConflictWorker *ForwardMergeWorker
	// OIDC verifies a JWT-shaped bearer as a Kubernetes pod's projected
	// service-account token; nil is the unconfigured deployment, where a
	// JWT-shaped bearer is only ever an unknown personal token. A configured
	// verifier stays non-nil while its issuer is undiscovered, so such a bearer
	// is answered 503 then, never taken for a personal token.
	OIDC ServiceTokenVerifier
	// BrokerTokens decides a caller presenting an access token the secrets broker issued, under
	// the DPoP scheme (brokerTokenActor); nil is a deployment with no broker, which has no such
	// credential kind and answers a DPoP presentation exactly as it always has.
	BrokerTokens *ciphertoken.Verifier
	// AgentStream relays a live session's own conversation to a human watching it; nil is a
	// deployment with no NATS, where an agent view is refused STREAM_UNAVAILABLE.
	AgentStream agentstream.Source
	// AgentPublisher queues a person's targeted message on its session's own subject when neither
	// the listener's registry nor its known-session store holds that session. Nil is a deployment
	// with no NATS and no test hooks, where such a message settles failed instead.
	AgentPublisher AgentPublisher
	// AgentSecrets relays the credential-request UI to the secrets broker; nil (the broker URL
	// is unconfigured) means the feature is off: the pending list answers null, and every other
	// handler that needs it answers 404 FEATURE_OFF.
	AgentSecrets *cipher.Client
	// IssueCreateScope requires person or issue-create before createIssueFrom writes anything
	// (cmd/dispatch: DISPATCH_ISSUE_CREATE_SCOPE). False preserves existing create behavior.
	IssueCreateScope bool
	// OutageIssueProjects are the project keys whose proven Legion daemon may open its project's
	// outage issue while IssueCreateScope is on (cmd/dispatch:
	// DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS; outageIssueGranted). Empty grants no daemon.
	OutageIssueProjects []string
	DeployRecorderRows  DeployRecorderRows
	// ProjectRepositoryReaders are the verified service-account tokens that may read
	// GET /api/v2/access/projects/{key}/repositories, each a subject bound to its issuer
	// (cmd/dispatch: DISPATCH_PROJECT_REPOSITORY_READERS; listsServiceAccount). Empty refuses
	// every caller.
	ProjectRepositoryReaders []ServiceSubject
	// SessionMoveConsumers are the service accounts that may consume or record a session move
	// assignment, each a subject bound to its issuer. Empty refuses every caller.
	SessionMoveConsumers   []ServiceSubject
	ExclusionRosterReaders map[string]string
	// SearchHedgeAfter is how long a search of the present lets its meaning statement run alone
	// before it starts its keyword statement beside it, on a second connection, under what is left
	// of searchStatementBound (cmd/dispatch: DISPATCH_SEARCH_HEDGE_AFTER; runHedgedMeaningSearch).
	// Zero, which every deployment that has not set it runs, is no hedge: a meaning statement that
	// runs out is followed by one keyword read of searchTimeoutFallbackBudget, the fallback after
	// the bound. A search at a cut keeps its own split whatever it is (searchBoundsAtACut).
	SearchHedgeAfter  time.Duration
	SearchAddedIssues bool
	// IssueStreamBound bounds the lifetime of one streamed unpaged GET /api/v1/issues listing
	// (cmd/dispatch: DISPATCH_ISSUE_STREAM_BOUND): its context deadline, its connection write
	// deadline, and its transaction's idle_in_transaction_session_timeout. Zero keeps
	// DefaultIssueStreamBound (130 s).
	IssueStreamBound time.Duration
	// SearchItemsWorkerRuns says this server's process runs the search items worker (cmd/dispatch,
	// RunSearchItemsWorker, woken by each commit that queued a row), so a write reaches
	// search_items within about a second of its commit. Where it is false, as for every server a
	// test builds, a search of the present drains search_items_queue before it reads
	// (drainSearchItemsBeforeSearch), so it reads every write committed before it.
	SearchItemsWorkerRuns bool
	// MeaningVectors is which meaning_vectors partitions this process has read into the database's
	// shared buffers (cmd/dispatch runs RunMeaningVectorPrewarm on it). A search of the present reads
	// a small project's copies exactly and walks the graph of a large project's warm partition for
	// its document and comment arms (meaningVectorReachIn); nil, as every server a test builds leaves
	// it unless it says otherwise, runs neither arm, and documents and comments are ranked by their
	// keyword arms and the meaning of their own windows.
	MeaningVectors *MeaningVectorResidency
	// Files holds uploaded files' bytes outside Postgres (cmd/dispatch: DISPATCH_FILE_STORE_BUCKET);
	// nil keeps them in each version's row, and a row that still holds bytes is served from the
	// row either way (files.BackfillRows moves them).
	Files files.Store
	// PodView reads the pods agents' sessions run in (cmd/dispatch: DISPATCH_POD_VIEW_PROJECT).
	// A nil reader gives the pod routes an empty page.
	PodView PodReader
	// LargeFileStorage is the place the deployment keeps files larger than an upload may be
	// (cmd/dispatch: DISPATCH_LARGE_FILE_STORAGE); the refusal of such an upload names it
	// (uploadTooLarge). Empty is a deployment that names none.
	LargeFileStorage string
	TestHooksEnabled bool
	// SafeDeleteHooks are the test switches shared with the document service.
	SafeDeleteHooks *safedeletehooks.Switches
	// BeforeDeliveryCommit is what a test process runs inside the transaction of every write
	// that makes a delivery, after its write batch and before its commit, with the kind and the
	// id of the post it writes; its error rolls that write back. nil, which every deployment
	// leaves it, runs nothing; only a test process sets it (cmd/dispatch:
	// DISPATCH_TEST_DELIVERY_COMMIT, under the test hooks), so an end-to-end run can hold a
	// write open at that point and kill the process there, or end it in a rollback. register
	// wires it into the server's own seam (server.beforeDeliveryCommit), which a test of this
	// package sets directly and with the transaction beside it.
	BeforeDeliveryCommit func(ctx context.Context, postKind, postID string) error
	// Notices is the process's one shared LISTEN connection (the pglisten.Hub cmd/dispatch
	// builds), the one a message create's and a Retry's wait for the relay's outcome hears on: the
	// relay's settle notice (dispatch_delivery_settled) for the attempt it waits on, and the hub's
	// redial, after which a notice sent while it had no connection is read again. Its handlers are
	// registered before the hub runs. Nil is a server that hears none.
	Notices *pglisten.Hub
	// CredentialCheck is how often a document socket and a live socket resolve their caller again
	// (whileCallerResolves), each closing at the first check that refuses the caller. The check
	// reads the identity cache (IdentityCache) and a broker token's kept answer
	// (ciphertoken.Verifier.LiveKeptUntil), so a check inside an entry's life costs no statement
	// and no introspection. How soon a revoked credential's sockets close at
	// defaultCredentialCheck is said there for a broker token, and at defaultSocketCheckBound for a
	// sign-in and a personal token.
	CredentialCheck time.Duration
	// RouteRosterTTL replaces how long a stored listener answer serves issue reads and agents
	// lists (routeRosterTTL, issue_route_status.go). Zero keeps five seconds; only a test process
	// sets another (cmd/dispatch: DISPATCH_TEST_ROUTE_ROSTER_TTL, under the test hooks), so a row
	// that reads two processes inside one answer's life needs no timing window.
	RouteRosterTTL time.Duration
	// ListenerTakeoverWindow replaces how long a sender keeps trying a listener that is being
	// replaced (listenerTakeoverWindow, envoy_resolve.go). Zero keeps twelve seconds; a
	// deployment leaves it zero, and only a test process sets another (cmd/dispatch:
	// DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW, under the test hooks), so a send to a session that
	// is gone settles without sleeping the production window.
	ListenerTakeoverWindow time.Duration
	// DefineBound replaces how long one Define may run (DefineBound, definitions.go). Zero keeps
	// 150 seconds; a deployment leaves it zero, and only a test process sets a shorter one
	// (cmd/dispatch: DISPATCH_TEST_DEFINE_BOUND, under the test hooks), so a browser row whose
	// Define the database holds sees Dispatch end it without sleeping the production bound.
	DefineBound time.Duration
	// GoingFrozenSearch, where a test process sets it (cmd/dispatch:
	// DISPATCH_TEST_GOING_FROZEN_SEARCH, under the test hooks), gives the card's seeding search
	// production's frozen answer to the question in place of the local search (goingSearch). Nil
	// is a deployment's, which searches its own store.
	GoingFrozenSearch *GoingFrozenSearch
	GoingRunEvents    *GoingRunEventSignal
	// HorizonStallAfter and HorizonWarnEvery replace how long a pending event-horizon
	// observation waits before the process logs its stall warning, and how often each of that
	// Horizon's three warnings repeats - the stall warning while the stall stands, the
	// failed-observation warning and the failed-persist warning (events.Horizon.SetStallWarning).
	// Zero keeps the horizon's own five and thirty seconds; a deployment leaves both zero, and
	// only a test process sets another (cmd/dispatch: DISPATCH_TEST_HORIZON_STALL_AFTER and
	// DISPATCH_TEST_HORIZON_WARN_EVERY, under the test hooks), so a test whose wait keys on the
	// stall warning sees it inside its own patience.
	HorizonStallAfter time.Duration
	HorizonWarnEvery  time.Duration
	// LiveSocketAge is how long a GET /ws/live socket lives before it closes with 4001 (max age),
	// drawn as it opens. Nil draws it uniformly from [contracts.LiveSocketMinAge,
	// contracts.LiveSocketMaxAge), so the sockets a deploy opened together do not all end
	// together; a test returns a fixed age.
	LiveSocketAge func() time.Duration
	// LiveSocketClock is what a GET /ws/live socket's read deadlines run on: the pong deadline, two
	// heartbeats after the page's last pong, the wait for the page's close frame once the socket
	// sent its own (liveSocketCloseWait), and the drain's wait for the rest of a frame past the read
	// limit, liveSocketCloseWait too, which takes the pong deadline's place (endReads). Nil is
	// clock.Real(), as a deployment leaves it; only a test sets another, a clocktest fake on which
	// no page's reads end until the test moves it there. It is not Clock, so a test that moves the
	// server's clock through its credential checks or to a socket's age ends no read with it.
	LiveSocketClock clock.Clock
	// LiveSocketPingClock is what a GET /ws/live socket's heartbeat runs on: the ping, and the
	// heartbeat frame beside it, its writer sends every defaultStreamHeartbeat, arming each next
	// one once the one before it is written (clock.Ticker). Nil is clock.Real(), as a deployment
	// leaves it; only a test sets another, a clocktest fake it moves a heartbeat at a time. It is
	// neither Clock nor LiveSocketClock, so a test that holds a socket's reads or moves the
	// server's clock still has its sockets pinged on the wall clock.
	LiveSocketPingClock clock.Clock
	// GoingStreamPollClock is what an open going stream's poll runs on: the wait of goingStreamPoll
	// between two reads of the record for the frames its run stored since the last
	// (streamGoingAnswer). Nil is clock.Real(), as a deployment leaves it; only a test sets
	// another, a clocktest fake it moves to each poll a stream has armed. It is not Clock, so a
	// test that holds the server's clock, as the going routes' rig does, still has its streams
	// poll on the wall clock.
	GoingStreamPollClock clock.Clock
	// BodyDrainClock is what a drain of a request's body reads its deadline from: the read
	// deadline it sets on the connection is bodyDrainLimit past this clock's now as the drain
	// begins (readFor), and the connection judges it on the wall clock. Nil is clock.Real(), as a
	// deployment leaves it; only a test sets another, a clocktest fake that stands at the moment
	// the test judges the deadline from. It is not Clock, so a test whose server's clock stands at
	// a fixed date still has each drain bounded bodyDrainLimit past the wall clock's now.
	BodyDrainClock clock.Clock
	// PollClock is what the server's polls and the retries of its background reads wait on: the
	// event feed head's waits and the bound they run to (eventFeedHead), and the delivery hub's
	// waits before it reads its change cursor or takes its feed again (intake, seedEvents). The
	// event stream relay's waits run on the relay's own clock
	// (eventStreamRelay.clock). Nil is clock.Real(), as a deployment leaves it; only a test sets
	// another, a clocktest fake it moves to each wait armed on it. It is not Clock, so a test that
	// holds the server's clock still, as many of this package's do, still has these waits end on
	// the wall clock.
	PollClock clock.Clock
	// ListenerRosterUncached is for end-to-end test processes only: every read of the listener's
	// session list (route_status on an issue read, GET /api/v1/agents and GET /api/v2/agents) asks
	// the listener rather than reading the stored answer every process shares (the route_roster
	// row), so a test that changes the listener's sessions sees the change at its next read. A
	// deployment leaves it false.
	ListenerRosterUncached bool
	// CIEvidence reads Dispatch's CI record, which only the CI-lane intake writes, for the check
	// states settler (checkStatesCIAt), the results routes and the merge bot gate (readCIRecordAt).
	// It writes nothing. Nil reads the record in Store (ciEvidence), as every deployment does; a test
	// sets it to see or fail the reads.
	CIEvidence cievents.Reader
	StagedCI   bool
	// CIRecords reads the listener's CI bucket for verified absence decisions, the check states
	// settler, the results routes and the merge bot gate before cutover or after rollback.
	// It is nil where the process has no NATS, and none of these readers writes it.
	CIRecords                    delivery.CIRecords
	CheckStatesCurrentHeadExpiry bool
	// DispatchChecks is the check runs Dispatch writes itself (cievents.DispatchChecks, which the
	// server builds from DISPATCH_VERDICT_APP_ID and the merge window's approval check), which the
	// results routes, the settler and the merge bot gate never count as CI evidence (ciSelect). The
	// zero value still lists the merge window's own runs by name, and no verdict or approval run.
	DispatchChecks cievents.DispatchChecks
	// Metrics is the process's registry, which register adds the API's own gauges and counters
	// to; nil adds none, as this package's tests run.
	Metrics *metrics.Registry
	// Shares is the process's ledger of each caller's database time (accesslog.Shares), which
	// every access line this package writes charges: the table's routes (routeHandler), the
	// document socket and the live socket. Nil charges nothing, as this package's tests run.
	Shares *accesslog.Shares
	// AnswersLatency times each answers read this process serves, GET
	// /api/v1/agents/{session_id}/answers and GET /api/v2/agents/{session_id}/answers alike
	// (sessionAnswersRoute, sessionAnswersV2Route), from the moment it enters the route's handler
	// chain, as the access-log line times it (routeHandler), for the keyword fill's pause, which
	// shares it (textversions); nil times none.
	AnswersLatency *sessionanswers.Latency
	// DashboardEntry is the entry chunk (`/assets/index-*.js`) of the dashboard build this process
	// serves, "" when it serves none; GET /api/v1/dashboard/builds answers it as serving, and GET
	// /api/v2/dashboard-builds marks the build whose entry it is as serving.
	DashboardEntry string
	// BuildCommit is the legion commit this process was built from, which cmd/dispatch holds in
	// its own `buildCommit` and the image build stamps (docker/Dockerfile's LEGION_COMMIT). It
	// is hashed into every list validator (listETag), so two builds never answer one ETag for
	// two bodies; a build nothing stamped - every `go test` binary, a devbox `go run` - leaves
	// it empty, which is one identity for every such build and is why a deploy is what it is
	// for rather than a key anything depends on being unique.
	BuildCommit string
	// QuestionMapETagKeys are the 32-byte AES-256 keys derived from DISPATCH_SIGNING_KEY under
	// QuestionMapETagKeyInfo that seal and open GET /api/v1/references/questions ETags
	// (question_map_etag.go): the first seals, and any opens during key rotation. Nil disables
	// question-map ETags.
	QuestionMapETagKeys [][]byte
	// DashboardAssets is the store of the files every dashboard build published, its source maps
	// among them, which GET /api/v2/source-maps/{file} reads (getSourceMap). routes.BuildAppContext
	// adapts the router's asset store to it; nil, as in the Go test rigs that build no store,
	// answers every map 404.
	DashboardAssets DashboardAssets
	// Clock is the clock these timers of this package run on: the check on which a socket
	// resolves its caller again (whileCallerResolves), a live socket's age (serveLiveSocket), the
	// delivery hub's moments and its one timer, which wakes its worker for a view's recompute, a
	// window's expiry or the freshness verdict's crossing (register's hubClockOf), the bound on
	// listRouteRoster's read of the listener's session list (routeRosterTimeout, or
	// rosterCache.timeout where a test sets one), the budget of a broadcast's resolution of its
	// recipients (resolveBroadcastSessions, broadcastResolveAllowance), the listener client's
	// window, the related-item check's allowance (relatedBounds), an agent view's wait for its
	// replay (agentStreamReplayTimeout), its re-arm
	// of the session (agentStreamWatchInterval) and its retry after a failed relay call
	// (agentStreamRetry), a going run's window and its stream's deadline (startGoingRun,
	// streamGoingAnswer), the since read's wait (sinceHorizon), the bounded closure read's start,
	// budget and context bound (inClosureRead), a failed feed's retry (endEventsAfterFailure), a
	// test-hook call's timeout and its poll (testHookFanout.call), the moment each agent-state
	// cutoff is judged against (parseAgentStateCutoff refuses a cutoff that stands more than
	// agentStateCutoffSkew ahead of this clock's reading) and the time each access-log line records
	// (accesslog.HandlerOn), which a test hands AnswersLatency's clock too. A test that hands the
	// server a fake standing at another moment than the wall clock therefore sends its marks from
	// that fake. This clock also runs the keyed run bound (IdempotencyRunLimit), the claim,
	// settlement and release bookkeeping bounds (claimRequestKey, settleRequestKey,
	// releaseRequestKey), the ticker for lease renewals (keyedLeaseRenewal, renewRequestKeyLease),
	// and the slow-write hook's delay (slowedByTestHook). It runs the related-item check's meaning
	// deadline (relatedMeaningAllowance) and cross-project grace (crossProjectGrace), its record
	// and retry bounds (relatedRecordTimeout, relatedRecordRetryTimeout), the bound on embedQuery
	// (searchEmbedTimeout), a hedged search's hedge and its keyword read's deadline
	// (runHedgedMeaningSearch), and the near-copy gate and record bounds (duplicateGate,
	// nearCopyRecordTimeout). Every bound this package puts on a listener lookup runs on it, as
	// the listener client's own window does. The deploy routes (POST /api/v1/deploys and POST
	// /api/v2/deploys) judge a deploy's deployed_at, and stamp a deploy that names none, at
	// Clock's now (recordDeploy, which both call), and each route that takes an
	// agent-state cutoff - a Clear, a read mark or a dismissal mark: the agent-state write and an
	// agent mark under /api/v2, the Inbox's read and dismissal, a thread's read mark, and the
	// /api/v2 thread and Inbox marks - judges it against Clock's now plus agentStateCutoffSkew
	// (parseAgentStateCutoff). A Define use (recordDefineUse) and a Rewrite request's
	// writing_check_events row (recordWritingCheck) are dated at Clock's now, whose UTC day a
	// reader of those records counts them on. GET /api/v1/merge-window/repos/{owner}/{name}/tail
	// makes its plan at Clock's now, which the window's bounds on its reads of GitHub and of the
	// queue are judged from (delivery.ReadWindowTail). The delivery timeline, measures and pipeline
	// reads and the Legion board (getDeliveryTimeline, getDeliveryMeasures, getDeliveryPipeline and
	// getLegionBoard, at /api/v1 and /api/v2) answer the computed_at of Clock's now, the pipeline
	// the at of that now where the request names none and the board its facts as of it, as the
	// delivery hub computing the same bodies does. Nil, which every deployment leaves it, is
	// clock.Real(), for a server Register builds and for one built directly alike
	// (server.clock); a test passes a clocktest.Fake and moves it.
	Clock clock.Clock
	// ParentStatusRule is DISPATCH_PARENT_STATUS_RULE_PROJECTS: the projects R24 holds in, where a
	// write that would leave a closed issue with an open issue below it is refused 409
	// PARENT_STATUS_CONFLICT, and a reopen moves the closed issues above it to in_progress
	// (parent_status_rule.go). The zero value holds in no project.
	ParentStatusRule ParentStatusRule
	// Telemetry reads the event store's views: the Legion board's numbers (cmd/dispatch:
	// DISPATCH_CLICKHOUSE_READ_USER beside DISPATCH_CLICKHOUSE_URL; telemetry.NewReader). Nil, a
	// deployment with no ClickHouse or no read user, shows current state alone and says "telemetry
	// not configured" where the numbers would be (telemetryStatusOf).
	Telemetry *telemetry.Reader
	// Logger is where the server writes the lines it writes through log: each request's access-log
	// line and the one debug line of a request its client closed (accesslog.HandlerOn), and every
	// line of each route, loop and helper that calls
	// log, since a function that writes one line there writes all of its lines there. Nil means
	// each of them goes to the handler slog.Default() has when the line is written, as every
	// deployment runs; a line of any other function of the package, which writes through slog
	// itself, goes there whatever Logger is. A test that reads the server's lines passes one of its
	// own, so it runs beside the others.
	Logger *slog.Logger
}

// defaultStreamHeartbeat is how often a live socket pings its page and sends it a heartbeat frame;
// the page's pong deadline is two of them (serveLiveSocket). It is not how often a socket resolves
// its caller again, which is Deps.CredentialCheck.
const defaultStreamHeartbeat = 15 * time.Second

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

// DepsInput contains raw boot values used to construct API dependencies.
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
	CIStamps         CIStamps
	// Admins and AccessAccounts are DISPATCH_ADMINS and DISPATCH_ACCESS_ACCOUNTS; see Deps.
	Admins         []string
	AccessAccounts []ServiceSubject
	// PrivacyStores is the configured service-account-to-store list. See Deps.
	PrivacyStores PrivacyStores
	// NewIssueLabel and NewIssueSession are the two new-issue settings; see Deps. A label longer
	// than one an issue may carry, or a session id that is no session id, refuses startup.
	NewIssueLabel   string
	NewIssueSession string
	// SpecForm is the form of The Spec the process built (NewSpecForm), which set the gate of Docs.
	// Nil builds one that names no root, through NewSpecForm, on Docs.
	SpecForm  *SpecForm
	ServerURL string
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
	// Embedder embeds a search request's query for meaning search (LEGION-549); nil turns it off.
	Embedder embed.Embedder
	// HedgeEmbedder is where a query embedding's second call goes; nil sends it to Embedder. See
	// Deps.HedgeEmbedder.
	HedgeEmbedder embed.Embedder
	// EmbedKeepWarmInterval and EmbedKeepWarmIdentity are the keep-warm's interval
	// (DISPATCH_EMBED_KEEP_WARM_INTERVAL) and the identity of the deployment it calls, both zero
	// where it does not run. See Deps.EmbedKeepWarmInterval.
	EmbedKeepWarmInterval time.Duration
	EmbedKeepWarmIdentity string
	// Answerer answers a going request's question (INFRA-1279); nil means no model is
	// configured. See Deps.Answerer; cmd/dispatch builds it (newAnswerer).
	Answerer Answerer
	// AnswerModel is the model the Answerer asks; see Deps.AnswerModel.
	AnswerModel string
	// Decider serves typed decisions; see Deps.Decider.
	Decider *Decider
	// RewriteDefine is Rewrite and Define; nil is none. See Deps.RewriteDefine.
	RewriteDefine *RewriteDefine
	// TestModels are the models the Dispatch-Test-Model header may name; see Deps.TestModels.
	TestModels               map[string]reviewer.Model
	Events                   *events.Broker
	ResolveWriteDestinations WriteDestinationResolver
	// MergeWindowRepos is the repositories the merge window runs for, as the boot reads
	// DISPATCH_MERGE_WINDOW_REPOS, and none where the window does not run (cmd/dispatch's main):
	// Deps.Attributor owes the window a read of an open pull request of one of them whose link an
	// issue write changes (delivery.Attributor.WithMergeWindow), and the tail route serves these
	// alone (Deps.MergeWindowRepos). None is the window off.
	MergeWindowRepos []string
	// MergeWindowQueueCaps is each repository's merge queue cap, as the boot reads
	// DISPATCH_MERGE_WINDOW_QUEUE_CAPS (cmd/dispatch's main); a repository it does not name has
	// none. See Deps.MergeWindowQueueCaps.
	MergeWindowQueueCaps mergewindow.QueueCaps
	// ConflictWorker is the production client also used by the merge-window evaluator.
	ConflictWorker *ForwardMergeWorker

	// App is the loaded GitHub App credentials (nil when unconfigured);
	// GitHubAPIBase overrides the GitHub API origin (DISPATCH_GITHUB_API_BASE).
	App                      *auth.AppConfig
	GitHubAPIBase            string
	ResultsGitHubTokenSource githubapp.RepositoryTokenSource
	// GitHubTokenKeys seal connection tokens. Empty keys disable linked-reader access.
	GitHubTokenKeys auth.SigningKeys
	// GitHubOAuth is the GitHub App's OAuth client of the account link, which the router builds of
	// its GitHub-link settings (routes.GitHubLink) where they are complete; see Deps.GitHubOAuth.
	GitHubOAuth *githuboauth.Client
	OIDC        ServiceTokenVerifier
	// GitHubRate is the process's one count of its calls to GitHub, which the GitHub client
	// counts on (githubapp.WithRateCounter), the rate reading reports and the GitHub series on
	// /metrics record (RegisterGitHubCalls, which cmd/dispatch calls); nil counts none.
	GitHubRate        *githubrate.Counter
	GitHubConditional *githubapp.ConditionalReads
	// BrokerTokens decides a broker-issued DPoP token; nil where no broker is configured. See
	// Deps.BrokerTokens; cmd/dispatch builds it (brokerTokenVerifier).
	BrokerTokens *ciphertoken.Verifier
	// AgentStream is the live agent conversation relay; nil where the deployment has no NATS.
	AgentStream agentstream.Source
	// AgentPublisher queues a targeted message for a session no store of the listener's holds;
	// nil queues none. See Deps.AgentPublisher; cmd/dispatch passes its NATS client.
	AgentPublisher AgentPublisher
	// AgentSecretsURL is the secrets broker's API base URL (DISPATCH_AGENT_SECRETS_URL); empty
	// means the feature is off. AgentSecretsTokenFile is the file holding Dispatch's own
	// projected Kubernetes ServiceAccount token, which the client presents on every broker call.
	AgentSecretsURL       string
	AgentSecretsTokenFile string
	// IssueCreateScope is DISPATCH_ISSUE_CREATE_SCOPE. See Deps.IssueCreateScope.
	IssueCreateScope bool
	// OutageIssueProjects is DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS. See Deps.OutageIssueProjects.
	OutageIssueProjects []string
	DeployRecorderRows  DeployRecorderRows
	// ProjectRepositoryReaders is DISPATCH_PROJECT_REPOSITORY_READERS. See
	// Deps.ProjectRepositoryReaders.
	ProjectRepositoryReaders []ServiceSubject
	// SessionMoveConsumers is DISPATCH_SESSION_MOVE_CONSUMERS. See Deps.SessionMoveConsumers.
	SessionMoveConsumers   []ServiceSubject
	ExclusionRosterReaders map[string]string
	// SearchHedgeAfter is DISPATCH_SEARCH_HEDGE_AFTER. See Deps.SearchHedgeAfter.
	SearchHedgeAfter  time.Duration
	SearchAddedIssues bool
	// IssueStreamBound is DISPATCH_ISSUE_STREAM_BOUND. See Deps.IssueStreamBound.
	IssueStreamBound time.Duration
	// SearchItemsWorkerRuns says the process runs RunSearchItemsWorker. See Deps.SearchItemsWorkerRuns.
	SearchItemsWorkerRuns bool
	// MeaningVectors is the process's meaning vector residency. See Deps.MeaningVectors.
	MeaningVectors *MeaningVectorResidency
	// Files is the uploaded-file store; nil keeps files in Postgres. See Deps.Files.
	Files files.Store

	PodView PodReader
	// LargeFileStorage is DISPATCH_LARGE_FILE_STORAGE. See Deps.LargeFileStorage.
	LargeFileStorage string
	TestHooksEnabled bool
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
	// GoingFrozenSearch is the card's frozen seeding search; see Deps.GoingFrozenSearch.
	GoingFrozenSearch *GoingFrozenSearch
	GoingRunEvents    *GoingRunEventSignal
	// HorizonStallAfter and HorizonWarnEvery replace the five-second stall threshold and the
	// thirty-second repeat of every event-horizon warning; see Deps.HorizonStallAfter.
	HorizonStallAfter time.Duration
	HorizonWarnEvery  time.Duration
	// ListenerRosterUncached is for end-to-end test processes only; see
	// Deps.ListenerRosterUncached.
	ListenerRosterUncached bool
	// CIEvidence is the reader of Dispatch's CI record; see Deps.CIEvidence.
	CIEvidence cievents.Reader
	StagedCI   bool
	// CIRecords is the reader of the listener's CI record; see Deps.CIRecords.
	CIRecords                    delivery.CIRecords
	CheckStatesCurrentHeadExpiry bool
	// DispatchChecks is the check runs Dispatch writes itself; see Deps.DispatchChecks.
	DispatchChecks cievents.DispatchChecks
	// Metrics is the process's metrics registry; see Deps.Metrics.
	Metrics *metrics.Registry
	// Shares is the process's ledger of each caller's database time; see Deps.Shares.
	Shares *accesslog.Shares
	// AnswersLatency times the answers reads for the keyword fill's pause; see
	// Deps.AnswersLatency.
	AnswersLatency *sessionanswers.Latency
	// DashboardEntry is this process's dashboard entry chunk; see Deps.DashboardEntry.
	DashboardEntry string
	// BuildCommit is the commit this process was built from; see Deps.BuildCommit.
	BuildCommit string
	// QuestionMapETagKeys are the derived AES-256 keys for question-map ETags; see Deps.QuestionMapETagKeys.
	QuestionMapETagKeys [][]byte
	// DashboardAssets is the store of every dashboard build's files; see Deps.DashboardAssets.
	DashboardAssets DashboardAssets
	// Clock is the clock the API's timers and the listener client's window run on, and the deploy
	// routes' and every agent-state cutoff's now; see Deps.Clock. Nil is clock.Real().
	Clock clock.Clock
	// ParentStatusRule is DISPATCH_PARENT_STATUS_RULE_PROJECTS; see Deps.ParentStatusRule.
	ParentStatusRule ParentStatusRule
	// Telemetry reads the event store's views; nil reads none. See Deps.Telemetry.
	Telemetry *telemetry.Reader
	// Logger is where the server writes its lines; see Deps.Logger. Nil is the default logger as
	// it is at each line.
	Logger *slog.Logger
}

// NewDeps parses boot configuration once and returns API dependencies. It refuses an input with
// no document service (DepsInput.Docs).
func NewDeps(input DepsInput) (Deps, error) {
	newIssue, problem := newIssueSettingsFrom(input.NewIssueLabel, input.NewIssueSession)
	switch problem {
	case "label":
		return Deps{}, fmt.Errorf("invalid DISPATCH_NEW_ISSUE_LABEL %q (at most %d characters)", newIssue.Label, contracts.IssueLabelMax)
	case "session":
		return Deps{}, fmt.Errorf("invalid DISPATCH_NEW_ISSUE_SESSION %q (expected a session id)", newIssue.Session)
	}
	if input.Docs == nil {
		return Deps{}, errors.New("api.NewDeps: Docs is required: the caller builds the document service and shuts it down once its server is done with it")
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
	specForm := input.SpecForm
	if specForm == nil {
		built, err := NewSpecForm("", origins, input.Docs)
		if err != nil {
			return Deps{}, err
		}
		specForm = &built
	}
	if input.Events == nil {
		input.Events = events.NewBroker()
	}
	var envoyClient *envoy.Client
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
		envoyClient = envoy.New(envoyURL, options...)
	}
	// The GitHub client counts its calls on the process's one Counter for the rate reading, and
	// obeys and records the rate limits every process shares (github_rate_limits): GitHub budgets
	// the App and each installation, not this process.
	githubOptions := []githubapp.Option{
		githubapp.WithRateCounter(input.GitHubRate),
		githubapp.WithConditionalReads(input.GitHubConditional),
	}
	if input.Store != nil {
		githubOptions = append(githubOptions, githubapp.WithLimits(ratelimit.New(input.Store.Pool)))
	}
	var github, resultsGitHub *githubapp.Client
	var err error
	if input.ResultsGitHubTokenSource != nil {
		if err := RefuseMixedGitHubCredentials(input.App, input.ResultsGitHubTokenSource); err != nil {
			return Deps{}, err
		}
		resultsGitHub, err = githubapp.NewRepositoryReader(input.GitHubAPIBase, input.ResultsGitHubTokenSource, githubOptions...)
	} else {
		github, err = githubapp.New(input.App, input.GitHubAPIBase, githubOptions...)
	}
	if err != nil {
		return Deps{}, err
	}
	var connections *store.GitHubConnections
	if input.Store != nil && !input.GitHubTokenKeys.Empty() {
		connections = store.NewGitHubConnections(input.Store.Pool, input.GitHubTokenKeys)
	}
	var agentSecretsClient *cipher.Client
	if url := strings.TrimSpace(input.AgentSecretsURL); url != "" {
		agentSecretsClient = cipher.New(url, input.AgentSecretsTokenFile)
	}
	check := cmp.Or(input.CredentialCheck, defaultCredentialCheck)
	identityCache := input.IdentityCache
	switch {
	case input.IdentityCacheOff:
		identityCache = nil
	case identityCache == nil:
		identityCache = identity.NewCache(input.Clock)
	}
	deps := Deps{
		Store:                        input.Store,
		Identity:                     input.Identity,
		IdentityCache:                identityCache,
		AgentTokens:                  input.AgentTokens,
		CIStamps:                     input.CIStamps,
		Admins:                       input.Admins,
		AccessAccounts:               input.AccessAccounts,
		PrivacyStores:                input.PrivacyStores,
		NewIssueLabel:                newIssue.Label,
		NewIssueSession:              newIssue.Session,
		SpecForm:                     *specForm,
		Origins:                      origins,
		WhoamiOrigins:                input.WhoamiOrigins,
		PushPublicKey:                input.PushPublicKey,
		PushEndpointOrigins:          input.PushEndpointOrigins,
		pushCanonicalOrigin:          pushCanonicalOrigin,
		pushFormerOrigins:            input.FormerOrigins,
		Docs:                         input.Docs,
		Embedder:                     input.Embedder,
		HedgeEmbedder:                input.HedgeEmbedder,
		EmbedKeepWarmInterval:        input.EmbedKeepWarmInterval,
		EmbedKeepWarmIdentity:        input.EmbedKeepWarmIdentity,
		Answerer:                     input.Answerer,
		AnswerModel:                  input.AnswerModel,
		Decider:                      input.Decider,
		RewriteDefine:                input.RewriteDefine,
		TestModels:                   input.TestModels,
		Envoy:                        envoyClient,
		Events:                       input.Events,
		ResolveWriteDestinations:     input.ResolveWriteDestinations,
		GitHub:                       github,
		ResultsGitHub:                resultsGitHub,
		GitHubConnections:            connections,
		GitHubOAuth:                  input.GitHubOAuth,
		Architecture:                 architecture.NewImporter(input.Store, github, input.Events),
		Attributor:                   delivery.NewAttributor().WithMergeWindow(input.MergeWindowRepos),
		MergeWindowRepos:             input.MergeWindowRepos,
		MergeWindowQueueCaps:         input.MergeWindowQueueCaps,
		ConflictWorker:               input.ConflictWorker,
		OIDC:                         input.OIDC,
		BrokerTokens:                 input.BrokerTokens,
		AgentStream:                  input.AgentStream,
		AgentPublisher:               input.AgentPublisher,
		AgentSecrets:                 agentSecretsClient,
		IssueCreateScope:             input.IssueCreateScope,
		OutageIssueProjects:          input.OutageIssueProjects,
		DeployRecorderRows:           input.DeployRecorderRows,
		ProjectRepositoryReaders:     input.ProjectRepositoryReaders,
		SessionMoveConsumers:         input.SessionMoveConsumers,
		ExclusionRosterReaders:       input.ExclusionRosterReaders,
		SearchHedgeAfter:             input.SearchHedgeAfter,
		IssueStreamBound:             input.IssueStreamBound,
		SearchAddedIssues:            input.SearchAddedIssues,
		SearchItemsWorkerRuns:        input.SearchItemsWorkerRuns,
		MeaningVectors:               input.MeaningVectors,
		Files:                        input.Files,
		PodView:                      input.PodView,
		LargeFileStorage:             input.LargeFileStorage,
		TestHooksEnabled:             input.TestHooksEnabled,
		SafeDeleteHooks:              input.SafeDeleteHooks,
		BeforeDeliveryCommit:         input.BeforeDeliveryCommit,
		Notices:                      input.Notices,
		CredentialCheck:              check,
		RouteRosterTTL:               input.RouteRosterTTL,
		ListenerTakeoverWindow:       input.ListenerTakeoverWindow,
		DefineBound:                  input.DefineBound,
		GoingFrozenSearch:            input.GoingFrozenSearch,
		GoingRunEvents:               input.GoingRunEvents,
		HorizonStallAfter:            input.HorizonStallAfter,
		HorizonWarnEvery:             input.HorizonWarnEvery,
		ListenerRosterUncached:       input.ListenerRosterUncached,
		CIEvidence:                   input.CIEvidence,
		StagedCI:                     input.StagedCI,
		CIRecords:                    input.CIRecords,
		CheckStatesCurrentHeadExpiry: input.CheckStatesCurrentHeadExpiry,
		DispatchChecks:               input.DispatchChecks,
		Metrics:                      input.Metrics,
		Shares:                       input.Shares,
		AnswersLatency:               input.AnswersLatency,
		DashboardEntry:               input.DashboardEntry,
		BuildCommit:                  input.BuildCommit,
		QuestionMapETagKeys:          input.QuestionMapETagKeys,
		DashboardAssets:              input.DashboardAssets,
		Clock:                        input.Clock,
		ParentStatusRule:             input.ParentStatusRule,
		Telemetry:                    input.Telemetry,
		Logger:                       input.Logger,
	}
	if input.Store != nil {
		deps.MergeBot = mergebotstore.New(input.Store.Pool)
	}
	return deps, nil
}

// ciEvidence is the reader of Dispatch's CI record (Deps.CIEvidence): the one deps holds, else the
// record in deps' database.
func (d Deps) ciEvidence() cievents.Reader {
	if d.CIEvidence != nil || d.Store == nil {
		return d.CIEvidence
	}
	return cievents.StoreReader{Queryer: d.Store.Pool}
}

// RefuseMixedGitHubCredentials keeps the results-only token out of the App client's jobs.
func RefuseMixedGitHubCredentials(app *auth.AppConfig, source githubapp.RepositoryTokenSource) error {
	if source != nil && app != nil && app.PEM != "" {
		return errors.New("DISPATCH_GITHUB_READ_BROKER_PROFILE cannot be used with a GitHub App private key")
	}
	return nil
}

func (d *Deps) resultsGitHub() *githubapp.Client {
	if d.ResultsGitHub != nil {
		return d.ResultsGitHub
	}
	return d.GitHub
}

// server holds the construction fields used by named composite literals and one embedded state
// value for each handler concern. New fields belong to the state file for their concern, so
// independent work does not converge on this declaration.
type server struct {
	deps           Deps
	goingRunEvents *GoingRunEventSignal
	agentReads     http.Handler
	goingWrites    *http.ServeMux
	goingReaders   goingRunReaders
	// telemetry is Deps.Telemetry, the reads of the event store's views, nil where the deployment
	// configures none; each read takes a Scope of one project for one caller (telemetryScope).
	telemetry *telemetry.Reader
	// searchItemsFilled holds that the search items fill has finished, once a search has read it
	// so (searchItemsReady): a finished fill stays finished, so no later search reads it again.
	searchItemsFilled atomic.Bool
	// searchReadSettled is how a search of the present finds its keyword candidates, once a search
	// has read that no index of the database's ranking is missing (searchRead): nothing drops one
	// at run time, and a process that ranks with BM25 or that will never rank with it changes no
	// ranker, so no later search reads the catalog again.
	searchReadSettled atomic.Pointer[store.SearchRead]
	// lifetime bounds every live socket and the loops that serve them: it is the process's own
	// context, cancelled when the server is shutting down, so a deploy closes each live socket
	// with 1012, ending every subscription it carries, and http.Server.Shutdown is not held for
	// its whole budget by a connection that never goes idle. The delivery hub and the event
	// stream relay run on it. It bounds no delivery: a send a request leaves running (a
	// broadcast's recipients) finishes across the signal, and the wait Register returns holds
	// shutdown for it (detached). Register sets it from its lifetime parameter and refuses a nil one, since nothing would
	// ever end the work it bounds; a test passes its own t.Context(). A server a test builds
	// directly has none unless the test sets it (directServer sets context.Background()).
	lifetime context.Context
	// broadcastResolveBudget overrides the budget a broadcast's recipient resolution runs under,
	// on the server's clock (Deps.Clock); zero, which every server the deployment builds leaves it,
	// means broadcastResolveTimeout. Only a test sets it, for a budget already over when the
	// resolution first looks at it, as
	// TestBroadcastWhoseBudgetEndsBeforeEverySessionIsReadWritesNothingAndLeavesItsKeyFree needs:
	// no clock a test moves can give that, since a fake fires a positive budget only once the test
	// moves it, and the resolution looks before any move can.
	broadcastResolveBudget time.Duration
	// rosters is how this process reads and refreshes the stored listener answer every process's
	// issue reads judge routes against and agents lists list (issue_route_status.go). Only
	// register gives it non-zero TTLs.
	rosters rosterCache
	// listAnswers keeps what the comment list and the activity feed last answered, under the ETag
	// each answers with, so a warm read of either writes bytes instead of making them again
	// (list_answers.go). Every server register mounts has one; a server a test builds directly
	// (directServer) has none, and every method of the cache takes a nil one, which keeps
	// nothing.
	listAnswers *listAnswerCache
	// githubSnippets keeps the files the snippet route (github_snippet.go) reads of GitHub, by
	// repository, commit and path, and shares its reads in flight, for the life of the process.
	githubSnippets gitHubSnippetFiles
	// commentLists keeps each comment list a read built, so the next build reads only the comments
	// written since (comment_list_rows.go).
	commentLists *commentListCache
	serverGoingState
	serverRouteState
	serverSearchState
	serverSourceMapsState
	serverDeliveryState
	serverCommentsState
	serverEventState
	serverLiveState
	serverWriteState
	serverPrioritiesState
	serverResultsState
	serverQuestionsState
	serverAuthState
	serverIssueMapsState
	serverIssueListState
	serverSessionsState
}

// queryer is the pgx surface shared by *store.Pool and pgx.Tx, so one loader
// serves both the plain-read and in-transaction paths. A loader that reads
// several statements at once queues them in one batch on it (loadArtifactDetails,
// loadAskDetails) rather than spending a round trip on each.
type queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
}

// RouteMux is what Register mounts the routes on: an *http.ServeMux in a server, and in the routes
// package's TestAKeyedWriteNeverRunsUnkeyed one that also keeps the pattern of each, so the test
// reads every route the router mounts from the mounting itself rather than from a list kept beside
// it, and finds a write mounted beside the table, which runs outside keyedWrites.
type RouteMux interface {
	Handle(pattern string, handler http.Handler)
	HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request))
}

// Register mounts every native-workspace route on mux, at /api/v1 and at /api/v2. Each route is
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
// /ws/live does, and reads no personal token, a read-only one included
// (refuseDocumentSocketCredential).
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
// Wait blocks until every keyed write's handler, every delivery a handler detached from its
// request (a broadcast's recipients) and the comment lists' warm-up (WarmCommentLists) have
// settled, and until the hub, every live socket (and every subscription it ran), the relay and the
// test hooks' listener have ended. Call it only after lifetime has been cancelled and before the
// database pool closes.
// ArmExit sets the deadline for agent subscriptions and queued publishes before the server
// drains HTTP. Wait still joins the database work that prepares and settles delivery.
//
// Register panics when lifetime is nil: the hub, the relay and the test hooks' listener would run
// on no context that ever ends, so they would outlive the process's shutdown, or the test that
// built the server, and the returned wait would block for ever once an events subscription had
// started the relay, or at once under the test hooks.
func Register(mux RouteMux, lifetime context.Context, deps Deps) Background {
	return register(mux, lifetime, deps).background()
}

// background is the Background of s, which Register answers.
func (s *server) background() Background {
	return Background{
		Wait:                      s.waitBackground,
		ListenAgent:               s.listenAgentAtItsDirectory,
		ArmExit:                   s.natsExit.arm,
		SettleDeliveries:          s.settleOwedDeliveries,
		EventHead:                 s.eventFeedHead,
		PageLogin:                 s.pageLogin,
		EventHorizon:              s.horizon,
		RunCheckStates:            s.runCheckStates,
		PostSystemMessage:         s.postSystemMessage,
		RelayIntent:               s.relayIntent,
		TimeAuth:                  s.timeAuth,
		RunGitHubSnippetEvictions: s.runGitHubSnippetEvictions,
		PrepareOpenAPI:            s.openAPI.load,
		WarmCommentLists: func() {
			s.detached.Go(func() { s.warmCommentLists(s.lifetime, commentListWarm) })
		},
	}
}

// Background is the work a registered server does beside answering its requests, for the process
// that serves it to drive.
type Background struct {
	// Wait is the wait Register describes, for shutdown.
	Wait func()
	// ListenAgent binds the private socket the worker supervisor uses.
	ListenAgent func(runtime string) (*AgentListener, error)
	// ArmExit starts the absolute deadline for any agent-stream join or queued publish.
	// Call it once, before draining HTTP.
	ArmExit func(time.Time)
	// SettleDeliveries is one pass of the delivery sweep (settleOwedDeliveries): it settles the
	// owed attempts nothing can send any more and sends none, since the outbox's relay sends every
	// delivery (dispatch://INFRA-7343). The maintenance loop runs it (RunMaintenanceSweep).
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
	EventHorizon func() *events.Horizon
	// RunCheckStates is the check states settler's loop (runCheckStates, check_states.go), which
	// every process runs on its own reservation of the lease pool and its listener hub's wake on
	// CheckStatesOwedChannel, until ctx ends: it publishes one check.state_changed event for each
	// change of the state of a `before_merge` check at an open head, or at a head an open pull
	// request has left.
	RunCheckStates func(ctx context.Context, leases duty.Leases, wake <-chan struct{})
	// PostSystemMessage posts message on its issue under its own id (model.SystemMessage), written
	// by actor, a system actor of Dispatch's own, through the one writer every issue message goes
	// through (postSystemMessage, createStoredMessage), and answers the message's id; a post made
	// again under the same id writes no second message. Dispatch's outbox posts the message that
	// says a role-routed event was recorded undelivered with it (internal/dispatch/outbox,
	// postUndeliveredNotes).
	PostSystemMessage func(ctx context.Context, actor model.Actor, message model.SystemMessage) (string, error)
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
}

// waitBackground waits for every keyed handler and every delivery a request left running past
// its client, and for the comment lists' warm-up, then for every live socket and the
// subscriptions it ran, serving none that opens from then on (liveSocketSet.wait), then for the
// hub's goroutines, the relay's and the test hooks' listener. The detached work comes first
// because lifetime does not stop a keyed handler or a delivery: a keyed handler is bounded by
// IdempotencyRunLimit, and each delivery's listener calls have a receipt timeout. Queued publishes
// also have the NATS exit deadline, if supplied; no such deadline changes the database work this
// wait holds the pool open for.
func (s *server) waitBackground() {
	s.detached.Wait()
	s.liveSockets.wait()
	if count := s.natsExit.abandonedSubscriptions.Swap(0); count != 0 {
		s.log().Warn("dispatch: stopped waiting for agent-stream subscriptions at exit", "subscriptions", count)
	}
	s.deliveryHub.wait()
	s.eventRelay.wait()
	if s.testHooks != nil {
		s.testHooks.wait()
	}
}

// detachedFrom is ctx for work a request hands to the server's background work (detached.Go),
// which runs on past the request: the request's values without its cancellation
// (context.WithoutCancel), and without its access-log line (accesslog.Detached), so the work's
// statements and waits for a connection add nothing to the request's db_ms, db_calls and
// db_wait_ms, whether they run before its line is written or after. None of that work notes a
// caller or a search on the line (accesslog.Note, accesslog.NoteSearch), so the mask takes
// nothing else from it.
func detachedFrom(ctx context.Context) context.Context {
	return accesslog.Detached(context.WithoutCancel(ctx))
}

// goReadWorker counts a read worker for a test that joins it. Production leaves readWorkers nil
// and starts the same goroutine without a counter.
func (s *server) goReadWorker(work func()) {
	if workers := s.readWorkers; workers != nil {
		workers.Go(work)
		return
	}
	go work()
}

const meaningSearchLimit = 4
const searchBusyRetryAfterSeconds = 1

// meaningSlotWait is how long an interactive search waits in line for a meaning slot before it
// answers by keywords alone (runSearch). A slot is held for the query's embedding and the meaning
// statement, which can run to searchStatementBound (15 s), so a short wait seldom outlasts a held
// search; what it buys is that a slot given back within it goes to the searches that waited, in
// the order they came (semaphore.Weighted is first in, first out), rather than to whichever retry
// arrives first. Two seconds keeps the worst wait a small part of the bound, and the keyword read
// that follows a wait that ran out keeps the bound of its own. A server waits it unless a test
// set server.slotWait (meaningSlotWaitBound).
const meaningSlotWait = 2 * time.Second

// meaningSlotWaitBound is how long an interactive search waits in line for a meaning slot:
// whatever the server was built with, else meaningSlotWait. Only a test sets the field, so a row
// that does not mean to race the wait is not a race against 2 s of wall clock.
func (s *server) meaningSlotWaitBound() time.Duration {
	return cmp.Or(s.slotWait, meaningSlotWait)
}

// meaningSlots bounds concurrent query embeddings and meaning statements. An interactive search
// waits up to meaningSlotWaitBound for a shared slot, and searches by keywords alone when none
// came free (runKeywordBusy). A search of the present whose kinds run no meaning arm takes a
// shared slot if one is free, and with none answers by its keyword statement (runSearch). The
// question answerer waits for a shared slot within its deadline. Related checks also need one of
// the relatedWork places, so those checks cannot occupy the final shared slot.
//
// filtered is the process's one extended-budget place. A search filtered by status, author or a
// written time whose document or comment slice is above its kind's exact-read bound tries to take
// it once, without waiting, before its count passes (meaningQueue.build), and gives it back only
// once its meaning queue has stopped (meaningQueue.stop). Such a search spends up to 1 s on
// documents and 4 s on comments beside its other slices, while it holds a shared slot and its
// helpers' connections, so a few of them at once would hold every slot for seconds. A search
// refused the place runs no count pass: it walks each such slice with the walk's first graph
// search alone, within the slice's share of the time left, marked filter_budget.
type meaningSlots struct {
	shared      *semaphore.Weighted
	relatedWork *semaphore.Weighted
	filtered    *semaphore.Weighted
}

// meaningSearchSlots is the process's one meaningSlots, which every route and direct server
// caller shares; the first call makes it.
func (s *server) meaningSearchSlots() meaningSlots {
	s.meaningSlotsOnce.Do(func() {
		s.meaningSlots = meaningSlots{
			shared:      semaphore.NewWeighted(meaningSearchLimit),
			relatedWork: semaphore.NewWeighted(meaningSearchLimit - 1),
			filtered:    semaphore.NewWeighted(1),
		}
	})
	return s.meaningSlots
}

// tryFilteredPlace takes the extended-budget place if it is free now, and never waits for it.
func (s meaningSlots) tryFilteredPlace() bool {
	return s.filtered.TryAcquire(1)
}

// releaseFilteredPlace gives back the extended-budget place its holder took (tryFilteredPlace).
func (s meaningSlots) releaseFilteredPlace() {
	s.filtered.Release(1)
}

// errMeaningSlotsBusy is waitInteractive's answer when no shared slot came free within its wait
// while the search's own context still ran.
var errMeaningSlotsBusy = errors.New("no meaning-search slot came free within the wait")

// tryInteractive takes a shared slot for an interactive search if one is free now.
func (s meaningSlots) tryInteractive() bool {
	return s.shared.TryAcquire(1)
}

// waitInteractive waits in line up to wait (meaningSlotWaitBound) for a shared slot, for an
// interactive search that found none free (tryInteractive). It answers nil with the slot held,
// errMeaningSlotsBusy with none held when the wait ran out, or the context's own error, with none
// held, when ctx ended first.
func (s meaningSlots) waitInteractive(ctx context.Context, wait time.Duration) error {
	bounded, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if err := s.shared.Acquire(bounded, 1); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errMeaningSlotsBusy
	}
	return nil
}

// searchBusyError is the refusal of a search that found no meaning slot and whose keyword read
// found nothing either: 503 SEARCH_BUSY with Retry-After, so a caller that asks again knows how
// long the server wants it to wait, and no reader takes the empty keyword page for "nothing
// matches". The message says what happened and what the answer means, and asks for no retry: a
// refusal that tells every caller to try again multiplies the load that caused it.
func searchBusyError() *apiError {
	refusal := errorf(apicode.SearchBusy,
		"every meaning-search slot was held, so the meaning half of this search never ran, and a search by keywords alone found nothing: its result is unknown, and this is not an empty result")
	refusal.retryAfter = searchBusyRetryAfterSeconds
	return refusal
}

// waitForAnswerer gives the question answerer a shared slot within its own deadline.
func (s meaningSlots) waitForAnswerer(ctx context.Context) error {
	return s.shared.Acquire(ctx, 1)
}

// release returns a shared slot held by the caller.
func (s meaningSlots) release() {
	s.shared.Release(1)
}

// errMeaningSlotWait distinguishes a related read that never took a slot from a read
// that started and failed or ran out of time.
var errMeaningSlotWait = errors.New("wait for a meaning-search slot")

// relatedMeaningSlot is a single goroutine's hold on the two places a related read needs.
// The caller can defer release once, then release and take again between reads.
type relatedMeaningSlot struct {
	slots meaningSlots
	held  bool
}

// take reserves a related place and a shared slot unless the hold already has both.
// If the context ends before both are available, take leaves neither held.
func (h *relatedMeaningSlot) take(ctx context.Context) error {
	if h.held {
		return nil
	}
	if err := h.slots.relatedWork.Acquire(ctx, 1); err != nil {
		return fmt.Errorf("%w: %w", errMeaningSlotWait, err)
	}
	if err := h.slots.shared.Acquire(ctx, 1); err != nil {
		h.slots.relatedWork.Release(1)
		return fmt.Errorf("%w: %w", errMeaningSlotWait, err)
	}
	h.held = true
	return nil
}

// release gives back the place and the slot the hold has, if it has them.
func (h *relatedMeaningSlot) release() {
	if !h.held {
		return
	}
	h.held = false
	h.slots.release()
	h.slots.relatedWork.Release(1)
}

const (
	deliveryAcceptSeconds  = "envoy_dispatch_delivery_accept_seconds"
	agentFrameRelaySeconds = "envoy_dispatch_agent_frame_relay_seconds"
)

func registerDeliveryAcceptLatency(registry *metrics.Registry) *metrics.Histogram {
	if registry == nil {
		return nil
	}
	return registry.NewHistogram(
		deliveryAcceptSeconds, "Seconds from a Dispatch delivery attempt's creation to acceptance.",
		[]float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60})
}

func registerAgentFrameRelayLatency(registry *metrics.Registry) *metrics.Histogram {
	if registry == nil {
		return nil
	}
	return registry.NewHistogram(
		agentFrameRelaySeconds, "Seconds from a session publishing live output to Dispatch relaying it over a live socket.",
		[]float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10})
}

// register is Register, answering the server it mounted, whose delivery hub and event stream
// relay a test waits out before its database closes. It is also called with an empty Deps, so it
// must stay cheap and must not dial or read the nil Store: whatever reaches the database or the
// network starts later, from a handler, the relay's first subscriber or the hub's, or on a
// goroutine of its own, as the event log's boot mark does (takeBootMark), for a server that has a
// Store. The test hooks' listener is one of those: it needs Deps.TestHooksEnabled and a Store and
// dials on a goroutine of its own, since a process has to be listening before another process
// calls a hook.
func register(mux RouteMux, lifetime context.Context, deps Deps) *server {
	if lifetime == nil {
		panic("api.Register: the lifetime parameter is required: it is the context that ends the delivery hub, the event stream relay and every live socket (a test passes t.Context())")
	}
	if splitting := indexesSplittingReaders(store.MeaningGraphKinds, searchRowNodeKinds, graphstore.Visibilities(), rowVisibilityAdmitted); len(splitting) > 0 {
		panic("api.Register: the search indexes would hold rows that only some readers of their project may read: " + strings.Join(splitting, "; "))
	}
	memory := memorybudget.Limit()
	s := &server{
		deps: deps, lifetime: lifetime, telemetry: deps.Telemetry,
		listAnswers:  newListAnswerCache(memorybudget.Share(memory, listAnswerCacheBytes, memorybudget.Ceiling)),
		commentLists: newCommentListCache(memorybudget.Share(memory, commentListCacheBytes, memorybudget.Ceiling)),
		rosters: rosterCache{
			ttl: cmp.Or(deps.RouteRosterTTL, routeRosterTTL), silenceTTL: routeRosterSilenceTTL,
		}}
	s.goingRunEvents = deps.GoingRunEvents
	if s.goingRunEvents == nil {
		s.goingRunEvents = NewGoingRunEventSignal()
	}
	s.brokerTokenCheck = s.brokerTokenStillLive
	s.issueMapWalkLimit = issueMapWalkBound
	s.questionMapSeal = newQuestionMapETagSeal(deps.QuestionMapETagKeys)
	s.questionBlocksCache = refs.DefaultQuestionBlocksCache()
	s.checkStatesSchedule = checkStatesProduction
	s.natsExit.ctx, s.natsExit.expire = context.WithCancel(context.Background())
	s.sourceMapReads = semaphore.NewWeighted(maxSourceMapReads)
	// The search log key, made once for this server: crypto/rand.Read answers no error, since it
	// ends the process when the system's source fails.
	s.searchLogKey = make([]byte, 32)
	_, _ = rand.Read(s.searchLogKey)
	// Every input of the search pipeline's version is fixed for the process's life, so it is
	// computed once here; it reads the build's commit, the identities of the embedder and of the
	// hedge deployment, and the keep-warm's interval and the identity of the deployment it calls,
	// and nothing else of Deps (searchPipelineInputsOf).
	s.searchPipeline = searchPipelineVersion(searchPipelineInputsOf(deps))
	s.liveKinds = map[string]liveKind{
		liveEventsView: {resumes: true, start: s.startEventsView},
		liveAgentView:  {start: s.startAgentView},
	}
	s.eventRelay = newEventStreamRelay(s, lifetime)
	s.takeBootMark()
	// The relay's settle notices the waiting requests of this process read (R5,
	// delivery_intent_wait.go): one handler for the channel the relay's settle notifies and one
	// callback for each new connection of the hub, registered here, before cmd/dispatch runs the
	// hub - a registration made after Run panics (pglisten.Hub). Neither blocks: each signals the
	// waiters it names and returns.
	if deps.Notices != nil {
		s.settleNotices = newSettleNotices()
		deps.Notices.Handle(model.DeliverySettledChannel, s.settleNotices.settled)
		deps.Notices.OnConnected(s.settleNotices.connected)
		invalidate := func(string) { s.socketAccess.Invalidate() }
		deps.Notices.Handle(store.AccessChangedChannel, invalidate)
		deps.Notices.Handle(events.SessionAccessChannel, invalidate)
		deps.Notices.OnConnected(s.socketAccess.Invalidate)
	}
	// A test process's hold or rollback of every delivery write (Deps.BeforeDeliveryCommit) is
	// the server's own seam, with the write's transaction dropped: the setting that sets it names
	// the post alone, and the seam's other callers are this package's tests, which read the
	// transaction.
	if deps.BeforeDeliveryCommit != nil {
		hook := deps.BeforeDeliveryCommit
		s.beforeDeliveryCommit = func(ctx context.Context, _ pgx.Tx, write deliveryWrite) error {
			return hook(ctx, write.PostKind, write.PostID)
		}
	}
	s.unguardedReplacements = registerUnguardedReplacements(deps.Metrics)
	s.documentRepairs = registerDocumentRepairs(deps.Metrics)
	s.unguardedFileReplacements = registerUnguardedFileReplacements(deps.Metrics)
	s.resultRolesNamed = registerResultRolesNamed(deps.Metrics)
	s.authSeconds = registerAuthSeconds(deps.Metrics)
	s.searchRecordFailures = registerSearchRecordFailures(deps.Metrics)
	s.searchDegraded = registerSearchDegraded(deps.Metrics)
	s.deliveryAcceptLatency = registerDeliveryAcceptLatency(deps.Metrics)
	s.agentFrameRelayLatency = registerAgentFrameRelayLatency(deps.Metrics)
	s.deliveryHub = newDeliveryHub(s, lifetime, hubClockOf{s.clock()})
	if deps.TestHooksEnabled && deps.Store != nil {
		s.testHooks = startTestHookFanout(s, lifetime)
	}
	routes := s.routes()
	if undecidable := s.undecidableWrites(routes); len(undecidable) > 0 {
		// A mutating row the project check cannot decide would serve a project-scoped caller a
		// write nothing judged, so the table is refused rather than mounted (project_scope.go).
		panic("api.Register: the route table holds a mutating row the project-scope check cannot decide: " + strings.Join(undecidable, "; "))
	}
	if misplaced := controllerRuleFaults(routes); len(misplaced) > 0 {
		// The controller rule admits a writer without the scopes the row names, so a row that
		// names it anywhere but in place of settings on a project's write is refused rather than
		// mounted (controller_rule.go).
		panic("api.Register: the route table names the controller rule where it may not stand: " + strings.Join(misplaced, "; "))
	}
	if refused := readClassRefusals(routes); len(refused) > 0 {
		// A GET route with no class is one nobody has read for what it writes, a GET route stating
		// no as_of kind is one nobody has decided an as_of for, a route that is not a GET stating
		// one would open a write to a token minted only to read, and a caller-introspection mark on
		// any route but the three callerIntrospectionRoutes names would let every limited token
		// past the gate there, so the table is refused rather than mounted with a read-only token,
		// an as_of or any other limited credential served or refused by nothing anyone decided
		// (routeDecl.Read, routeRow.Read, routeRow.CallerIntrospection).
		panic("api.Register: the route table has invalid read classes or caller-introspection marks: " + strings.Join(refused, "; "))
	}
	if refused := sightClassRefusals(routes); len(refused) > 0 {
		// A route that states no sight class is one nobody has read for what it answers a caller
		// that does not see its rows, so the table is refused rather than mounted with such a
		// caller served by nothing anyone decided (routeDecl.Sight, sight.go).
		panic("api.Register: the route table holds a route whose sight class the gate cannot hold: " + strings.Join(refused, "; "))
	}
	// The route table carries both lists and the introspection routes the server will mount.
	// The approve list was compiled into the rows as routes built them (applyApprovePolicy), which
	// refused a table it does not map onto; the refusal's wording is read from those rows.
	s.resultsRefusal = resultsOnlyRefusal(routes)
	s.deploysRefusal = deploysOnlyRefusal(routes)
	s.approveRefusal = approveOnlyRefusalFor(routes)
	for _, version := range []apiVersion{apiV1, apiV2} {
		going, err := buildGoingCatalogue(routes, version)
		if err != nil {
			// A catalogue entry naming a row this table does not hold at its version or does not
			// class as a write, a placeholder no argument of the tool fills, or a relation named in
			// neither edge family, is refused rather than mounted (going_catalogue.go).
			panic("api.Register: the route table holds a row the going catalogue cannot hold: " + err.Error())
		}
		if version == apiV2 {
			s.goingV2 = going
		} else {
			s.going = going
		}
	}
	if shapeless := shapelessRoutes(routes); len(shapeless) > 0 {
		// A row with no shape is a row the generated OpenAPI document would leave out, so the
		// one definition of the API would stop being one; the table is refused rather than
		// mounted (routes_shapes.go).
		panic("api.Register: the route table holds a row with no request and response shape: " + strings.Join(shapeless, "; "))
	}
	if undecided := undecidedIDRoutes(routes); len(undecided) > 0 {
		// A route whose id wildcard says neither what it names nor why no prefix is resolved there
		// would answer a short id as no id at all - a route file stating no ID, a routeRow
		// with no IDs column - so the table is refused rather than mounted (routeDecl.ID, a routeRow's IDs).
		panic("api.Register: the route table holds a route whose id the prefix layer cannot decide: " + strings.Join(undecided, "; "))
	}
	if undecodable := undecodableRoutes(routes); len(undecodable) > 0 {
		// A route whose query or body the decoder cannot read, an authority rule that could
		// never hold, or authorities declared on a route the decoder does not read, which no gate
		// holds a request to, would refuse, admit or drop requests by a declaration nothing reads
		// as written, so the table is refused rather than mounted (decode_v2.go).
		panic("api.Register: the route table holds a route whose request declarations the decoder cannot read: " + strings.Join(undecodable, "; "))
	}
	s.routeIndex = routeIndexEntries(servedAt(apiV1, routes))
	v2Routes := servedAt(apiV2, routes)
	s.routeIndexV2 = routeIndexV2Entries(v2Routes)
	s.openAPI.routes = v2Routes
	// The single reads GET /api/v2/reference-reads answers, each behind its own route's layers
	// (reference_reads.go); a read it names that the table does not hold refuses the table.
	s.referenceReads = referenceReadsMux(s, routes)
	agentReads := http.NewServeMux()
	s.agentReads = agentReads
	// Only command-write routes are mounted here, never the document socket or
	// any other HTTP handler that would resolve the caller again.
	goingWrites := http.NewServeMux()
	s.goingWrites = goingWrites
	for _, route := range routes {
		handler := s.routeHandler(route)
		mux.HandleFunc(route.Method+" "+route.Pattern, handler)
		if route.Method == http.MethodGet && goingAgentReadRoute(route.Pattern) {
			agentReads.HandleFunc(route.Method+" "+route.Pattern, handler)
		}
		if goingWriteRoute(route.Method, route.Pattern) {
			goingWrites.HandleFunc(route.Method+" "+route.Pattern, handler)
		}
	}
	if websocket, ok := deps.Docs.(documentSocket); ok {
		// The chain that admits a document socket, a sign-in or a broker-issued token, is
		// documentSocketHandler's (document_socket.go). Its checks re-check the credential that
		// admitted the socket and nothing the request carries beside it (documentSocketStillResolves),
		// its project read asks that credential's read of the document's project again once each
		// roomReadInterval (documentSocketStillReadsRoom), and the check of the document's project at
		// the upgrade reads that same credential (seenDocumentSocket). The sight gate in that chain
		// reads what that credential sees (documentSocketViewer) and refuses a restricted member,
		// since what the socket relays is held to no viewer yet; E3 replaces both checks.
		documentSocketPath.Handle(mux, s.documentSocketHandler(websocket))
	}
	liveSocketPath.Handle(mux, s.liveSocketHandler(s.serveLiveSocket))
	return s
}

// routeHandler is the chain register mounts one route of the table behind: the route's own
// handler inside every layer the route runs, in the one order every route runs them. It is the one
// place that order is written, so register, a test that mounts a made-up row to meet the chain a
// real one meets, and a test that walks the table with each row's handler replaced
// (read_only_token_test.go) build the same chain. A layer whose closure holds its apiRoute
// parameter moves that kilobyte to the heap on every call, a call that answers the handler
// unwrapped included, so refuseLimitedToken, which wraps every route, and the state gates and the
// session check, which wrap few, hold the facts their closures read instead.
func (s *server) routeHandler(route apiRoute) http.HandlerFunc {
	handler := s.routeLayers(route)
	// The row's request context is made once, with its transaction tracking and its calls to
	// GitHub tagged as the API's (routeContext).
	handler = s.decideServiceToken(s.decideBrokerToken(routeContext(handler)))
	if route.Method+" "+route.Pattern == statusChangeRoute {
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
	if route.tagsItsAnswers() {
		// Just outside compression, so the ETag of a tagged read's JSON answer - each /api/v2
		// read's, and each /api/v1 read's whose row names TaggedAtV1 - is the hash of the bytes
		// sent, one tag for each content coding (RFC 9110 §8.8.3.3), and inside the access-log
		// line, so the line records the 304 a reader holding that tag is answered
		// (conditional_reads.go).
		served = tagAnswers(served)
	}
	if name := route.Method + " " + route.Pattern; (name == sessionAnswersRoute || name == sessionAnswersV2Route) && s.deps.AnswersLatency != nil {
		// Just inside the access-log line, so the time of an answers read the keyword fill
		// pauses on is the time the line records for it, every layer of the chain included. The
		// line is timed on the server's clock, which a test hands the Latency too, so the two read
		// one clock.
		served = timedAnswersReads(s.deps.AnswersLatency, served)
	}
	served = accesslog.HandlerFuncOn(route.Pattern, served, s.clock(), s.deps.Logger, s.deps.Shares)
	// Just outside the access-log line, so the request's time on authentication is observed as
	// its line is written, once, however many layers inside resolved its caller (timeAuth).
	served = s.timeAuth(served)
	if route.Version == apiV1 {
		// Outermost of the writers, so the Link it sets when the status is written follows every
		// layer's answer - a refusal before the handler, a keyed replay, the handler's own - and
		// reads whatever value the handler resolved for it (v1_successor.go).
		served = linkSuccessor(route, served)
	}
	return withMountedRoute(route, loneCRWarner{callers: &s.loneCRCallers, clock: s.clock()}, served)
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
func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	// The route itself rides the request too, for the code behind the layers
	// that reads a fact of it.
	//
	// The decoder and the authority gate hold every route apiRoute.decoded names, a row served
	// in both versions at its /api/v1 path as at its /api/v2 path, so that path reads, gates and
	// answers the row's one declaration as /api/v2 does (R2). The keyed layer does not follow
	// them: keyedMethod keys a PUT and a DELETE on a route the rules of /api/v2 bind alone
	// (apiRoute.v2Bound), since on /api/v1 neither takes an Idempotency-Key
	// (docs/site/src/content/docs/dispatch/server/keyed-writes.md).
	var decoder *v2Decoder
	if route.decoded() {
		decoder = mustV2Decoder(route)
	}
	handler := s.withinSeenDocument(route, s.routeOwnHandler(route))
	if route.VariesOnAsks {
		handler = varyOnAsks(handler)
	}
	if reportsWriteRecipients(route) {
		handler = s.nameWriteRecipients(handler)
	}
	if decoder != nil {
		// Just around the handler, inside the keyed layer that spools an upload's body as it
		// spools every upload's: the handler reads the upload's declared fields and its file
		// through the decoder (v2Body, v2Upload), and never r.FormValue.
		handler = s.readV2Upload(decoder, handler)
	}
	keyedWrite := keyedMethod(route)
	if keyedWrite {
		handler = s.keyedWrites(route, handler)
		// Just outside the keyed layer, so an approve-only token's keyed answer of an ask that is no
		// approval request is refused before the layer looks its key up, claims it or replays what
		// it holds (approve_policy.go). Every check outside this one has run before it.
		handler = s.gateApproveOnlyAskAnswer(route, handler)
	}
	if route.RefusesClosedOwner {
		handler = s.refuseUploadToAClosedIssue(handler)
	}
	if decoder != nil {
		// After the decoder has read the body and outside the keyed layer, so a value the
		// credential lacks the scope for is refused before the handler runs and claims no
		// idempotency key (authorities_v2.go).
		handler = s.gateV2Authorities(route, handler)
		// Just outside the authority gate, so an approve-only token's state is judged first, on the
		// body the decoder read within its bound, as the authority gate always judged it
		// (approve_policy.go).
		handler = s.gateApproveOnlyStates(route, handler)
		handler = s.gateCredentialCreationStates(route, handler)
		// After the project, session and login checks and before the state check, the authority
		// gate and the keyed layer: a JSON body is read once, bounded by the route's BodyLimit,
		// decoded, and put back as the bytes the keyed layer fingerprints (decode_v2.go).
		handler = s.readV2Body(decoder, handler)
	}
	if route.Method != http.MethodGet {
		// A write made for a run of the command bar: the one reader of its header, inside the
		// checks below, so a caller they refuse is told that first, and outside the keyed
		// layer and the upload's spool, so a run it refuses claims no key and costs no body
		// (withinGoingRun). A refused request whose key already holds an answer still reaches
		// the keyed layer, which answers it from that key alone and never runs its handler
		// (answerRefusedRun): so a retry after its run ended reads the write it made, and no
		// handler runs a write for a run this check did not admit. Inside the keyed layer the
		// replay would come first by itself, but a refused run would then claim its key, and
		// the same intent sent again without the header would be answered the key reused.
		handler = s.withinGoingRun(handler, keyedWrite)
		handler = s.gateDelegatedWrite(route, decoder, handler)
		// Just inside the project check, once the project the row writes is known and a
		// credential named for another project was refused it, and outside the keyed layer, so a
		// row that names the controller rule admits its project's controller there, or refuses
		// a credential that lacks the row's scopes before it claims an idempotency key
		// (gateControllerRule).
		handler = s.gateControllerRule(route, handler)
		// Outside the keyed layer and the upload's spool, so a write to another project's
		// object, into another session's own rows, or by a machine's credential that names no
		// person claims no idempotency key and costs no body (withinProjectScope,
		// withinSessionScope, writeNeedsASignedInPerson).
		handler = s.withinProjectScope(route, handler)
		// The sight gate, just outside the project check: for a caller that does not see every
		// row, a write to a row it does not see and a write to a row nobody holds get the gate's
		// one answer before the project check reads either, since that check answers a row of
		// another project and a missing row differently. The session, login and sign-in checks
		// outside answer first, as they do for a missing row (sight.go). A row the hidden-target
		// check outside holds is that check's alone (withinSeenTarget): the gate carries its viewer,
		// and both writes get the route's own answer of a missing row.
		handler = s.holdToSight(route, handler)
		handler = s.withinSessionScope(route, handler)
		// Outermost of the three, so a machine's credential that names a service and no person,
		// and that no job entry and no personless account entry minted, is told it may make no
		// write at all rather than which session the write it tried belongs to. The project check
		// has nothing to tell it: such a token is held to no one project (broker_token.go). A
		// job's token names a service and no person too, under the project scope named or public,
		// and an account entry's token naming no person does under named; each passes this check
		// to the two inside it, recorded under its service. A read-only token, which may name a
		// service and no person as well, never reaches here except on a caller-introspection
		// route: the limited-token gate further out has answered it on every other write
		// (refuseLimitedToken).
		handler = s.writeNeedsASignedInPerson(route, handler)
		handler = s.refuseChangedLogin(handler)
	} else {
		// The sight gate of a read, just inside the prefix layer, so the row it reads is the
		// whole id the handler reads (sight.go).
		handler = s.holdToSight(route, handler)
	}
	// Just inside the prefix layer and outside every other, so a request for an ask, or for a
	// comment's create an issue, of a project its caller does not read is marked before any layer
	// or the handler reads it, and each read of it by its name answers as for a name no row has
	// (withinSeenTarget).
	handler = s.withinSeenTarget(route, handler)
	// Outside the two scope checks and outside the GET test, so it runs before them and
	// before every handler, on a read as on a write: the whole id it resolves a path
	// prefix into is the value the project check resolves and the value the handler
	// addresses its row by, one value for both (resolveIDPrefixes, project_scope.go).
	handler = s.resolveIDPrefixes(route, handler)
	handler = s.refuseUnstorableParameters(route.Pattern, handler)
	if decoder != nil {
		// Just inside the route's scope gate, so a query key the route does not declare is
		// refused 400 QUERY_KEY_UNKNOWN before any lookup or write (R4).
		handler = s.readV2Query(decoder, handler)
	}
	if len(route.OAuthScopes) > 0 {
		// Ahead of the keyed layer and the project and session checks, so the row's own
		// scopes are the first thing a request is held to once the limited-token gate outside it
		// has let it through: a credential that holds none is told so rather than told its
		// write belongs to another project or another session, and its refusal claims no
		// idempotency key, so the person who ticks the scope back is not answered the stored
		// refusal under the same key. It is inside the drain, so a client that asked to be
		// told to continue is handled as it is for every other early answer.
		handler = s.gateRouteScopes(route, handler)
	}
	if route.Auth == authBrowser {
		handler = s.gateBrowserSignIn(handler)
	}
	// Outside the scope gate and every layer inside it, so a request that sends as_of to a row
	// that holds no history, or an as_of the row cannot read, is refused before anything the row
	// does: before the row's own scopes, an id prefix's lookup, the stored-text check, the
	// project and session checks and the Idempotency-Key, none of which it reaches, so it claims
	// no key. It is inside the limited-token gate, which resolves the caller first, so the cut a
	// read-only token carries is known before as_of is read (asOfGate).
	handler = s.asOfGate(route, handler)
	// A limited member cannot use any query, scope or target check of a settings write.
	if route.Sight == sightProjectSettings {
		handler = s.holdOpenViewer("limited members cannot change project settings", handler)
	}
	// Outside the scope gate and every layer inside it, so that, on routes without
	// CallerIntrospection, a read-only token on a row outside the read class, or one that carries
	// a cut on a read of kind asOfNoHistory, a results token on a row the results list does not
	// name, or an approve-only token on a row the approve list does not name, is refused before
	// anything the row does: before the row's own scopes, which would name a scope to ask for
	// where no scope makes the row its to call, or which an approve-only token would pass with its
	// person's scopes person and approve; before the sign-in check, which would tell it to sign a
	// person in; and before a Dispatch-Login check, an id prefix's lookup, the project and session
	// checks and the Idempotency-Key, none of which it reaches, so it claims no key. It is inside
	// the drain, as the scope gate is, so a client that asked to be told to continue is handled as
	// for every other early answer.
	handler = s.refuseLimitedToken(route.Method+" "+route.Pattern, route, handler)
	// One place for the whole table: every answer says its body depends on Dispatch-Trees
	// (varyOnDisplayTrees), so no cache between a browser and Dispatch hands a reader with
	// trees an answer written for a reader without them. It is outside the scope gate and the
	// limited-token gate, so a refusal by either carries the header too. The answer's other Vary,
	// on Accept-Encoding, is added outside it, where the encoding is chosen (compressAnswers).
	handler = varyOnDisplayTrees(handler)
	if route.Method != http.MethodGet {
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
		handler = s.drainBeforeAnswer(route, handler)
	}
	return handler
}

// liveSocketPattern is the path of the live socket, which register mounts beside the table: the
// route whose request line reads the page's build off the query (accesslog.LiveSocketRoute).
const liveSocketPattern = accesslog.LiveSocketRoute

// liveSocketHandler is the chain register mounts GET /ws/live behind, around serve, which is
// serveLiveSocket there and a stand-in in a test that walks every mount a limited token can
// reach (results_token_test.go): one place for the order, as routeHandler is for a row.
//
// The limited-token gate sits just inside decideBrokerToken, whose decision it reads, and ahead
// of the upgrade. The socket is no row of the table and no read, since a socket delivers whatever
// its views carry, so it passes the gate its own name (liveSocketRoute) and the empty route
// (apiRoute{}), which classes nothing as a read and states neither ResultsScope nor ApproveOnly.
// A read-only token of every kind is answered 403 before a socket is ever opened for it:
// AS_OF_TOKEN_NOT_SERVED for a token that carries a cut, since the socket holds no past answer,
// and READ_ONLY_TOKEN for every other. A results token is answered 403 RESULTS_ONLY_TOKEN and an
// approve-only token 403 APPROVE_ONLY_TOKEN there too. The socket is admitted by whichever
// credential optionalActor resolves - a bearer, a broker-issued token or a sign-in cookie - so
// its check resolves that same credential again (callerStillResolves), and a broker-issued token
// asks the broker as the document socket's check does (brokerTokenStillLive). What the socket
// relays is held to no viewer yet, so the sight gate refuses it to a restricted member at the
// upgrade and admits every full member (holdUntilPrivate).
//
// The upgrade's time on authentication is marked just inside whileCallerResolves, so no check,
// which resolves on a copy of the request taken outside it, adds to it, and is observed when the
// upgrade's resolution returns (liveSocketViewer), since the upgraded request runs for the
// socket's whole life (timeAuth).
//
// A broker-issued token's socket carries the end of the verifier's kept answer on its context
// (trackBrokerSocketKept, outside whileCallerResolves so the check's copy shares it), set by the
// upgrade's verification (brokerTokenActor), which bounds each check's wait for the broker. That
// verification asks the broker again for an answer that ended while it spent the proof or
// recorded the session (ciphertoken.Verifier.VerifyHeld, Recheck), so the end it keeps is still to
// come as it returns; an end that passes later is held to that end plus one check by the socket's
// checks, as any open socket's is. Every live socket's first check waits for the upgrade's own
// resolution of its caller, which the sight gate makes before it reads the caller's viewer
// (awaitLiveUpgrade, liveSocketViewer), so no check joins and cancels the read that resolution
// waits on. The checks then run beside the gate's viewer read, and a
// check that closes the socket while that read waits cancels it on purpose and refuses the upgrade
// with its own answer.
func (s *server) liveSocketHandler(serve http.HandlerFunc) http.Handler {
	admitted := s.refuseLimitedToken(liveSocketRoute, apiRoute{},
		trackTransactions(s.holdUntilPrivate("GET "+liveSocketPattern, s.liveSocketViewer, s.writeAuthenticationError,
			s.refuseUnstorableParameters(liveSocketPattern, serve))))
	return accesslog.HandlerOn(liveSocketPattern, s.trackBrokerSocketKept(awaitLiveUpgrade(s.whileCallerResolves(
		s.callerStillResolves, nil, s.timeAuth(s.decideBrokerToken(admitted))))), s.clock(), s.deps.Logger, s.deps.Shares)
}

// liveSocketViewer is the live socket's viewer read for its sight gate (holdUntilPrivate). It
// resolves the caller first, with a store or without one, and there observes the upgrade's time on
// authentication, since nothing behind it resolves the caller again. It then signals the
// resolution (liveUpgradeResolved), whatever the resolution answered, so the socket's checks
// start, and reads the viewer (liveSocketViewerOf), which reads the resolution the request carries.
//
// A check that closes the socket while that read waits cancels the read with the socket's context
// (whileCallerResolves). The upgrade then answers what the check found (socketCheckRefusal), not
// the read it cut. With no check's end held, as when the client went away, the read's own error
// stands.
func (s *server) liveSocketViewer(r *http.Request) (*http.Request, model.Viewer, bool, error) {
	if _, decided := r.Context().Value(resolvedCallerKey{}).(resolvedCaller); !decided {
		r = s.withResolvedCaller(r)
	}
	authTimeOf(r.Context()).observe()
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
	if refusal, refused := brokerTokenRefusal(ended); refused {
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
		ctx := githubrate.WithCaller(poolguard.WithTransactionTracking(r.Context()), GitHubCaller)
		handler(w, r.WithContext(webcaps.WithRequest(ctx, r)))
	}
}

// GitHubCaller is the caller kind of every call to GitHub a row of the route table makes
// (githubrate.WithCaller), which the rate reading and the GitHub series on /metrics count the
// process's own calls by, unless a narrower kind tags the call: the results read's (ResultsCaller).
const GitHubCaller = "api"

// GitHubProxyCaller is the caller kind of every call to GitHub the GitHub proxy makes
// (/api/github/rest/*), which the routes package mounts beside the route table and tags apart
// from the API's (TagGitHubCalls).
const GitHubProxyCaller = "proxy"

// TagGitHubCalls tags the request's calls to GitHub as kind's (githubrate.WithCaller): the
// handler's own, those of the keyed layer's run of it, which keeps the request's values past its
// cancel, and those of an architecture sync a route starts, whose flight keeps its starter's
// values. The route table's rows take GitHubCaller with their transaction tracking
// (routeContext); the routes package's GitHub proxy, which is no row, takes GitHubProxyCaller
// alone.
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
// that resolution has returned (liveUpgradeResolvedKey). The resolution is the sight gate's
// (liveSocketViewer), which returns before the gate reads the caller's viewer, so the checks run
// beside that read, and beside serveLiveSocket's read of the page's build (retiredBuild) after it.
// A document socket's checks start once decideDocumentSocketCaller has resolved its caller and
// decided what admits it, before the gate reads its viewer (documentSocketViewer) and its room's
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
				closeConnection(errCredentialExpired)
			} else {
				closeConnection(nil)
			}
		}
		go func() {
			// The check runs on the server's clock, so a test that drives a fake decides when
			// the caller is resolved again rather than shortening the interval.
			kept, _ := check.Context().Value(brokerSocketKeptKey{}).(*brokerSocketKept)
			if resolved, ok := check.Context().Value(liveUpgradeResolvedKey{}).(chan struct{}); ok {
				s.liveChecksAwaitingUpgrade.Add(1)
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
				next = s.clock().Now().Add(s.deps.CredentialCheck)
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
				reads = s.clock().NewTimerAt(readAt)
				readDue = reads.C()
			}
			checks := s.clock().NewTimer(s.deps.CredentialCheck)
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
				until := kept.get()
				if until.IsZero() || !until.Before(next) {
					return
				}
				switch now := s.clock().Now(); {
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
				readAt = s.clock().Now().Add(roomReadInterval)
				reads.ResetAt(readAt)
				s.roomReadsStarted.Add(1)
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
					s.roomReadsAnswered.Add(1)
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
					if roomRead == nil && !readAt.IsZero() && !s.clock().Now().Before(readAt) {
						readIsDue()
					}
					checkedFrom = s.clock().Now()
					next = checkedFrom.Add(s.deps.CredentialCheck)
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
					s.heartbeatChecks.Add(1)
					if err != nil {
						closeFor(err)
						return
					}
				}
			}
		}()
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
	go func() {
		ctx, cancel := context.WithTimeoutCause(r.Context(), cmp.Or(s.socketCheckBound, defaultSocketCheckBound), errCheckPastBound)
		defer cancel()
		answer := make(chan error, 1)
		go func() { answer <- check(r.WithContext(ctx)) }()
		select {
		case err := <-answer:
			if err != nil && errors.Is(context.Cause(ctx), errCheckPastBound) {
				err = errCheckPastBound
			}
			answered <- err
		case <-ctx.Done():
			answered <- context.Cause(ctx)
		}
	}()
	return answered
}

// errCredentialExpired is the cause whileCallerResolves cancels a socket's context with once the
// credential its upgrade carried has expired (identity.ErrCredentialExpired). ygo reads CloseCode
// off the cause and sends the document socket's peer that close frame, and the live socket reads
// the cause itself (liveSocket.write).
var errCredentialExpired error = credentialExpired{}

// credentialExpired is that cause's type: an error whose CloseCode ygo sends.
type credentialExpired struct{}

func (credentialExpired) Error() string {
	return "the credential this socket was opened with has expired; the page opens it again with a fresh one"
}

// CloseCode is the close frame ygo sends the document socket's peer: the document socket's code
// for a socket whose admission no longer stands, on which the provider reconnects and the
// reconnect is admitted again (contracts.DocumentAdmissionRevokedCloseCode).
func (credentialExpired) CloseCode() (int, string) {
	return contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}

// signInLogin is the person the request's sign-in resolves to (Identity.Login): the sign-in
// cookie, or under DISPATCH_IDENTITY=iap the request's IAP assertion. It reads no Authorization
// header. With no identity configured it is 500 IDENTITY_ERROR. It is the one read of a sign-in
// that the API's caller (optionalActor) and the document socket's credential check
// (documentSocketStillResolves) make, and it is a span of the request's time on
// authentication under the browser credential it reads (authTime): inside a caller's own span it
// adds nothing, and on a check's request, which carries none, it times nothing. It names the
// credential before it refuses a server with no identity, so that upgrade's time is observed too.
// It repeats TimeSignIn's span rather than calling it, which names the credential and calls Login
// on one Identity it is given.
func (s *server) signInLogin(r *http.Request) (string, error) {
	timed := authTimeOf(r.Context())
	timed.start()
	defer timed.stop()
	timed.name(credentialSignIn, s.deps.Identity, r)
	if s.deps.Identity == nil {
		return "", errorf(apicode.IdentityError, "identity service unavailable")
	}
	return s.deps.Identity.Login(r)
}

// roomReadInterval is how often an open document socket reads whether the credential that admitted
// it still reads the project of the room's document (documentSocketStillReadsRoom), on a timer of
// its own (whileCallerResolves). The project read is statements, so it keeps that pace beside the
// checks, which judge the credential every CredentialCheck from memory.
const roomReadInterval = 15 * time.Second

// apiError is a refusal a handler returns rather than writes: its code, which carries the name
// and the status each version answers it with, and its message. writeHandlerError writes it for
// the version of the request it answers.
type apiError struct {
	code           apicode.Code
	message        string
	statusOverride int // ANSWER_NOT_KEPT uses the original answer's status.
	// retryAfter is the Retry-After the answer carries, in whole seconds, and 0 for an answer
	// that carries none. Only a refusal that knows when the caller may come back sets it, as
	// brokerTokenActor's 503 PROOF_STORE_UNAVAILABLE does with 1. writeHandlerError writes the
	// header.
	retryAfter int
	// scope is the OAuth scope a missing-scope refusal names, and is empty for every other
	// refusal. Only missingScopeError sets it; writeHandlerError writes the challenge header
	// from it, so a refusal a handler returns as an error is the same answer refuseMissingScope
	// writes directly.
	scope string
}

func (e *apiError) Error() string { return e.message }

// statusFor is the status e answers r with, in the version r's route serves.
func (e *apiError) statusFor(r *http.Request) int {
	_, status, _ := codePair(requestAPIVersion(r), e.code)
	return status
}

func errorf(code apicode.Code, format string, args ...any) *apiError {
	return &apiError{code: code, message: fmt.Sprintf(format, args...)}
}

// parseQueryInt reads one query parameter as an integer within [min, max]. present is false
// when the caller did not supply the parameter at all; a parameter repeated, not an integer, or
// outside the bound is present with valid false. issue_page.go's parseIssuePage and search.go's
// handler each format their own code and message around a false valid, since the two routes
// disagree on them.
func parseQueryInt(query url.Values, field string, min, max int) (value int, present, valid bool) {
	values, ok := query[field]
	if !ok {
		return 0, false, false
	}
	parsed, err := strconv.Atoi(values[0])
	if len(values) != 1 || err != nil || parsed < min || parsed > max {
		return 0, true, false
	}
	return parsed, true, true
}

// parseQueryBool reads one query parameter as true or false, as parseQueryInt reads one as an
// integer: present is false when the request carried no value the route reads, and a value that
// is neither "true" nor "false" is present with valid false, so each route writes its own code
// and message around it. Four handlers read such a parameter, in three ways: search's
// ?keywords_only= (GET /api/v1/search and GET /api/v1/search/results), the ?keywords_only= of GET
// /api/v1/projects/{key}/related, the ?planned_or_rated= of GET /api/v1/projects/{key}/plans, and
// the /api/v1 document lists' ?include_deleted= (includeDeletedQuery). Every reading is carried
// here rather than one being changed to match another: trim cuts the value's surrounding
// whitespace before it is read, which search does and the related, plans and document-list routes
// do not; readFirst reads the parameter as url.Values.Get does - the first value, however many
// were sent, and a blank one as no value at all - which the related and plans routes do where
// search and the document-list routes refuse a repeated or a blank one.
func parseQueryBool(query url.Values, field string, trim, readFirst bool) (value, present, valid bool) {
	values, ok := query[field]
	if !ok {
		return false, false, false
	}
	first := values[0]
	if trim {
		first = strings.TrimSpace(first)
	}
	if readFirst {
		if first == "" {
			return false, false, false
		}
	} else if len(values) != 1 {
		return false, true, false
	}
	switch first {
	case "false":
		return false, true, true
	case "true":
		return true, true, true
	}
	return false, true, false
}

// refuseChangedLogin runs a write route's handler only for the person who pressed the write, when
// the request names one in DispatchLoginHeader: the page sends the login of whoever was signed in
// at the press with every write, retries included, and another tab may sign someone else in in
// place, so a retry goes out on the new cookie before this tab knows. The person who pressed it is
// the one the page's admission signs in (pageCallerOf), from the two credentials a page presents:
// the person at a browser, or the owner of a personal token, which an agent's page sends as its
// bearer. A broker token is no page's credential, since each of its requests needs a fresh proof
// (ciphertoken.Presented), so it names nobody who pressed a write. A request whose caller is another
// person, or no person at all, is answered 409 LOGIN_CHANGED before anything runs - before
// its Idempotency-Key is read, so its key is untouched. A caller that resolves to nobody (a lapsed
// cookie, a revoked token) is passed on to the 401 written further in - the keyed layer's for a
// keyed write, the handler's for any other - so a write a session lapsed under waits for the
// sign-in that follows. A request without the header - the dispatch command, an agent, a script -
// is not checked. Logins are compared as model.CanonicalLogin compares them.
func (s *server) refuseChangedLogin(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pressed := r.Header.Values(contracts.DispatchLoginHeader)
		if len(pressed) == 0 {
			handler(w, r)
			return
		}
		page, err := s.pageCallerOf(r)
		if err != nil && !errors.Is(err, errNoPagePerson) {
			handler(w, r)
			return
		}
		// The caller is resolved once a request: the key layer and the handler read this.
		r = r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, resolvedCaller{actor: page.caller, human: page.human}))
		login := strings.TrimSpace(pressed[0])
		if err == nil && s.pressesOnAPage(r, page) && len(pressed) == 1 && login != "" && page.person().ID == model.CanonicalLogin(login) {
			handler(w, r)
			return
		}
		writeError(w, r, apicode.LoginChanged, fmt.Sprintf(
			"this write was pressed by %q and its request is not signed in as them: nothing ran; it goes only as the person who pressed it",
			login))
	}
}

// pressesOnAPage is whether page's credential is one a page presents: the browser's sign-in, or a
// personal token.
func (s *server) pressesOnAPage(r *http.Request, page pageCaller) bool {
	presented, _ := s.credentialOf(r)
	return page.human || presented == credentialPersonalToken
}

// optionalActor resolves the request's caller. The authentication scheme decides the credential
// before anything reads a token: RFC 9449 Section 7.2 refuses a DPoP-bound token presented under
// any other scheme, so a broker-issued token reaches Dispatch under DPoP alone and a DPoP
// presentation is never retried as another kind. Which credential a request presents is
// credentialOf's to say, which the read-only gate reads too (resolvePersonalToken). Each branch
// names that caller on the request's access-log line (accesslog.Note), which costs the line what
// the authentication already resolved and never a lookup of its own. Its time, the read of what
// the request presents included, is the request's time on authentication, under the credential the
// first resolution read (authTime); a caller already decided costs a context read and adds none.
func (s *server) optionalActor(r *http.Request) (model.Actor, bool, error) {
	// The caller may already be decided: a keyed write resolves before its handler
	// (keyedWrites), and a DPoP presentation is decided once a request however many layers
	// resolve it (decideBrokerToken), which is why a refusal rides along — a proof spent on
	// the first resolution cannot answer the second.
	if caller, ok := r.Context().Value(resolvedCallerKey{}).(resolvedCaller); ok {
		return caller.actor, caller.human, caller.err
	}
	timed := authTimeOf(r.Context())
	timed.start()
	defer timed.stop()
	presented, token := s.credentialOf(r)
	timed.name(presented, s.deps.Identity, r)
	switch presented {
	case credentialBrokerToken:
		return s.brokerTokenActor(r)
	case credentialNoBearer:
		return model.Actor{}, false, errorf(apicode.Unauthorized, "invalid bearer token")
	case credentialSharedToken:
		accesslog.Note(r.Context(), accesslog.KindSharedToken, "")
		// A credential that holds no scope, not the absence of one: the deployment's one
		// shared token is nobody's, so it acts as no person.
		return model.Actor{Credential: scopelessCredential}, false, nil
	case credentialServiceToken:
		return s.serviceTokenActor(r, token)
	case credentialPersonalToken:
		actor, err := s.personalTokenActor(r.Context(), token)
		if err != nil {
			return model.Actor{}, false, err
		}
		if actor.Owner == nil {
			return model.Actor{}, false, errorf(apicode.Unauthorized, "invalid bearer token")
		}
		var tokenID string
		if actor.Credential != nil {
			tokenID = actor.Credential.TokenID
		}
		accesslog.NoteToken(r.Context(), accesslog.KindToken, *actor.Owner, tokenID)
		return actor, false, nil
	}
	// What is left is credentialSignIn: no Authorization header, or a blank one.
	login, err := s.signInLogin(r)
	if err != nil {
		return model.Actor{}, false, err
	}
	accesslog.Note(r.Context(), accesslog.KindUser, login)
	// A person at a browser is the person, so their cookie holds every scope and names no agent
	// that acted for them. The cookie proved the login, so the actor is Proven.
	return model.Actor{Kind: "user", ID: login, Credential: personCredential, Proven: true}, true, nil
}

// credentialKind is the credential a request presents, as credentialOf names it.
type credentialKind int

const (
	// credentialSignIn is a request with no Authorization header, or a blank one, whose caller is
	// whoever the deployment's sign-in (Deps.Identity) reads it as, or nobody.
	credentialSignIn credentialKind = iota
	// credentialBrokerToken is an access token the secrets broker issued, under the DPoP scheme.
	credentialBrokerToken
	// credentialNoBearer is an Authorization header Dispatch reads no token from: a scheme other
	// than Bearer and DPoP, or either with no token. No credential matches it.
	credentialNoBearer
	// credentialSharedToken is the deployment's shared agent token (DISPATCH_AGENT_TOKEN).
	credentialSharedToken
	// credentialServiceToken is a bearer shaped as a JWT, where Dispatch verifies service-account
	// tokens (Deps.OIDC).
	credentialServiceToken
	// credentialPersonalToken is every other bearer, which only a personal token can be
	// (personalTokenActor).
	credentialPersonalToken
)

// credentialOf names the credential r presents, with the bearer token it carries where
// optionalActor reads one, in the order optionalActor resolves them. It is the one place that
// order is written: optionalActor resolves a request by it, and the read-only gate resolves a
// personal token before the route does by it too (resolvePersonalToken), so the two cannot
// disagree about which request presents one. It reads r's Authorization header and compares its
// bearer with the shared token's values (auth.MatchesSharedAgentToken, which logs a value on its
// way out), and asks no store, no sign-in and no verifier.
func (s *server) credentialOf(r *http.Request) (credentialKind, string) {
	if _, presented := ciphertoken.Presented(r); presented {
		return credentialBrokerToken, ""
	}
	token, present := auth.BearerToken(r)
	switch {
	case !present:
		return credentialSignIn, ""
	case token == "":
		return credentialNoBearer, ""
	case auth.MatchesSharedAgentToken(r, token, s.deps.AgentTokens):
		return credentialSharedToken, ""
	case s.deps.OIDC != nil && oidc.LooksLikeJWT(token):
		return credentialServiceToken, token
	}
	return credentialPersonalToken, token
}

// The three credentials every request of their kind shares. Each is a fact of the deployment
// rather than of one request — a browser's cookie holds every scope (model.Scopes: person,
// approve, p0, settings and issue-create), the shared agent token holds none, and a verified
// service-account token of the one bare issuer URL holds none with ServiceAccount set — and the
// cookie's is on the dashboard's hottest path, so allocating any of them per request would be
// waste. Nothing writes a Credential or appends to its Scopes: Holds reads, actScopes copies the
// slice header onto the act it records, and tokenScopes builds a set of its own.
var (
	scopelessCredential      = &model.Credential{}
	serviceAccountCredential = &model.Credential{ServiceAccount: true}
	personCredential         = &model.Credential{Scopes: model.Scopes}
)

// serviceTokenClaims are the verified claims beyond oidc.Claims read from a Kubernetes projected
// service-account token to key its database-time charge: its jti, else the bound pod's uid
// under kubernetes.io.
type serviceTokenClaims struct {
	JTI        string `json:"jti"`
	Kubernetes struct {
		Pod struct {
			UID string `json:"uid"`
		} `json:"pod"`
	} `json:"kubernetes.io"`
}

// tokenID is the token's own key for database-time charging: its verified jti, else its bound
// pod's uid, or "" when the token carries neither.
func (c serviceTokenClaims) tokenID() string {
	return cmp.Or(strings.TrimSpace(c.JTI), strings.TrimSpace(c.Kubernetes.Pod.UID))
}

// verifyServiceToken verifies raw with verifier and reads its registered and Kubernetes projected
// token claims from the verified payload, with the name of the issuer that took it
// (ServiceTokenVerifier).
func verifyServiceToken(ctx context.Context, verifier ServiceTokenVerifier, raw string) (string, oidc.Claims, serviceTokenClaims, error) {
	var extra serviceTokenClaims
	issuer, claims, err := verifier.VerifyClaims(ctx, raw, &extra)
	if err != nil {
		return "", oidc.Claims{}, serviceTokenClaims{}, err
	}
	return issuer, claims, extra, nil
}

// serviceTokenActor authenticates a JWT-shaped bearer as a Kubernetes pod's
// projected service-account token. A rejected token is a 401 of its own: it
// never falls through to the personal-token lookup, so OIDC_TOKEN_INVALID tells
// an operator the token was verified and refused rather than simply unknown. A
// token the verifier could not judge because its issuer has not been discovered
// is a 503 OIDC_ISSUER_UNAVAILABLE, never a 401: the caller retries rather than
// reads its token as refused. While any service-account list has an entry, a verified token
// is accepted only on that list's routes (serviceSubjectLists). Dispatch records the actor's
// subject alone, so a named issuer's token must match a listed issuer and subject even when the
// lists are empty: two trusted clusters can run accounts of one name.
func (s *server) serviceTokenActor(r *http.Request, token string) (model.Actor, bool, error) {
	issuer, claims, extra, err := verifyServiceToken(r.Context(), s.deps.OIDC, token)
	if errors.Is(err, oidc.ErrIssuerUnavailable) {
		return model.Actor{}, false, errorf(apicode.OIDCIssuerUnavailable,
			"the service-account token issuer cannot be reached; try again in a minute")
	}
	if err != nil {
		reason := oidc.Reason(err)
		// The class only. The error carries the token's own unverified iss and
		// aud, which an unauthenticated caller chooses: optionalActor runs
		// before any authorization, so logging them lets anyone write what they
		// like into the operator's log on every request.
		slog.Warn("dispatch: service-account token rejected", "reason", reason)
		return model.Actor{}, false, errorf(apicode.OIDCTokenInvalid,
			"service-account token rejected (%s)", reason)
	}
	accesslog.NoteToken(r.Context(), accesslog.KindService, serviceCaller(issuer, claims.Subject), extra.tokenID())
	lists := s.serviceSubjectLists()
	if !servesServiceToken(r.Context(), lists[:], issuer, claims.Subject) {
		return model.Actor{}, false, errServiceTokenOffItsRoute
	}
	// A credential that holds no scope, not the absence of one: a pod's projected token proves a
	// workload and no person, so it acts as nobody.
	credential := serviceAccountCredential
	if issuer != "" {
		credential = &model.Credential{ServiceAccount: true, ServiceAccountIssuer: issuer}
	}
	return model.Actor{Service: &claims.Subject, Credential: credential}, false, nil
}

// serviceCaller is the caller the access-log line names for a verified service-account token: its
// subject, after the name of its issuer and a slash where DISPATCH_OIDC_ISSUER names its issuers,
// so two trusted clusters' service accounts of one name are two callers on the line.
func serviceCaller(issuer, subject string) string {
	if issuer == "" {
		return subject
	}
	return issuer + "/" + subject
}

// actorFrom is the actor a write records: the caller optionalActor resolved, or, for a bearer
// that proves no session of its own, the session its body names. The request's credential stops
// here (model.Actor.Recorded): a handler stores this actor and compares it with a stored one,
// which carries none.
func (s *server) actorFrom(r *http.Request, supplied *model.Actor) (model.Actor, error) {
	actor, present, err := s.optionalActor(r)
	if err != nil {
		return model.Actor{}, err
	}
	return recordedActor(r, actor, present, supplied)
}

// recordedActor is actorFrom for a caller that optionalActor already resolved: the caller, when
// present says the caller is a person at a browser, else the session that bearerSessionActor
// resolves, with no credential.
func recordedActor(r *http.Request, caller model.Actor, present bool, supplied *model.Actor) (model.Actor, error) {
	if !present {
		var err error
		if caller, err = bearerSessionActor(r, caller, supplied); err != nil {
			return model.Actor{}, err
		}
	}
	return caller.Recorded(), nil
}

// credentialProvesSession is whether the request's credential proved a session of its own - a
// broker-issued token, which the broker binds to one session - rather than a caller that must
// name its session in the body.
func credentialProvesSession(authenticated model.Actor) bool {
	return authenticated.Kind == "session" && authenticated.ID != ""
}

// actorNamesWriter is whether a request body names a writer at all: an actor carrying a kind or
// an id, either of which is the caller saying who writes. A body that names neither leaves the
// writer to the credential.
func actorNamesWriter(supplied *model.Actor) bool {
	return supplied != nil && (strings.TrimSpace(supplied.ID) != "" || strings.TrimSpace(supplied.Kind) != "")
}

// actScopes is the scopes an act records of credential: the ones of model.Scopes, which an act's
// reader may ask about (ActorAct.Holds; DISPATCH_SCOPES and ActorActSchema in @legion/contracts).
// An act records the credential's whole set, so the act of a personal token that holds p0 records
// p0, though no reader of a recorded act asks for it: they ask for approve alone.
// legion-status, which a Legion daemon's own broker token holds and holds alone, proves that token
// for the records a daemon writes of an issue, its step records, its plans, its role holders and
// the step_session of its own project's handoffs (isIssueDaemon). It is not a grant an act
// carries, so such a credential's act records no scope.
// No credential holds it beside another
// scope (model.Credential), so every other credential's scopes are recorded whole, with no copy.
func actScopes(credential *model.Credential) []string {
	if credential.Holds(model.ScopeLegionStatus) {
		return nil
	}
	return credential.Scopes
}

// bearerSessionActor resolves the acting session for a bearer caller: the caller names its own
// session in the request body, and what the token itself proved — a personal token's owner, a
// service token's verified subject — stays attached for attribution. Neither is ever taken from
// the body, which a caller controls. The session is the caller the access-log line names, since
// it is the one a reader of the log is looking for; the token's own proof is already noted.
//
// A credential that proved a session of its own — a broker-issued token, which the broker binds
// to one session — decides it instead, so such a caller need not name itself at all. A body
// actor is then only an agreement: one that names the same session is taken, for its Origin,
// which nothing else carries; one that names any other writer is 403 ACTOR_SESSION_MISMATCH,
// rather than silently recording the write as a session the caller merely asked for. The refusal
// names no session ID: it points the caller at whoami, which names the session the credential
// proved. Every credential that proves no session — a cookie, a personal token, a Kubernetes
// service-account token — keeps the rule above exactly.
func bearerSessionActor(r *http.Request, authenticated model.Actor, supplied *model.Actor) (model.Actor, error) {
	// The origin of the body's actor is free text a reader is shown, so it is stored with line
	// feeds alone (pmdoc.LineFeeds), as every free text a write stores is, on both branches below.
	// The id is left as sent: it names the writer.
	supplied = actorWithOriginLineFeeds(supplied)
	if credentialProvesSession(authenticated) {
		// A body that names no writer at all leaves the session to the credential; one that names
		// anything else than that same session is the mismatch.
		named := actorNamesWriter(supplied)
		if named && (supplied.Kind != "session" || strings.TrimSpace(supplied.ID) != authenticated.ID) {
			return model.Actor{}, errorf(apicode.ActorSessionMismatch,
				"this request's credential acts for a session of its own, and its actor names another writer; GET /api/v1/whoami names the credential's session")
		}
		// Recorded: the actor a handler writes and compares carries no credential, as a stored
		// actor decoded from JSON carries none (model.Actor.Recorded). It keeps the Proven mark
		// brokerTokenActor set, with or without an owner, since the credential, not the body,
		// named this session.
		actor := authenticated.Recorded()
		if supplied != nil {
			actor.Origin = supplied.Origin
		}
		// The credential itself proved this session, and for a token the broker scoped to a
		// person it proved whose session it is too (brokerTokenActor sets Owner from the token
		// and never from a body). That pair is what R14 calls "a session the server itself
		// proved theirs", and the store ties the two with an alias_of tuple on the next write
		// (graphstore.aliases). The act names the session the credential proved, exactly as
		// actingPerson names the agent that acted for a person, and is SessionProven for the same
		// reason actingPerson's is: the credential, not the request, named that session. The
		// actor's kind and id are left as they were, so every stored author, every event and
		// every reader keeps the shape it has.
		//
		// A delegated token's actor already carries the daemon session that acted for the
		// subject as its proven act (brokerTokenActor), which this self-act must not replace:
		// graphstore.provedOwner gives that proven subject the same owner alias.
		//
		// A session named in a request body earns none of this: the branch below, which every
		// credential that proves no session of its own takes, records the session the caller
		// asked for, no act and no Proven mark, because an actor that merely claims a session
		// proves nothing about whose it is (R14).
		if actor.Act == nil && actor.Owner != nil && *actor.Owner != "" && authenticated.Credential != nil &&
			authenticated.Credential.Session == authenticated.ID {
			actor.Act = &model.ActorAct{
				Session:       authenticated.ID,
				SessionProven: true,
				Scopes:        actScopes(authenticated.Credential),
			}
		}
		accesslog.Note(r.Context(), accesslog.KindSession, actor.ID)
		return actor, nil
	}
	if supplied == nil || supplied.Kind != "session" || strings.TrimSpace(supplied.ID) == "" {
		return model.Actor{}, errorf(apicode.ActorKind, "bearer callers require actor.kind session")
	}
	warnOfALoneCR(r, "actor.id", supplied.ID)
	accesslog.Note(r.Context(), accesslog.KindSession, supplied.ID)
	return model.Actor{
		Kind:    "session",
		ID:      supplied.ID,
		Origin:  supplied.Origin,
		Owner:   authenticated.Owner,
		Service: authenticated.Service,
		// No Credential: this actor is one a handler records and compares, and a stored actor
		// was decoded from JSON, which carries none (model.Actor.Recorded). A layer that needs
		// the request's own credential reads it from optionalActor (callerHoldsScope).
		// Not Proven, whatever the body says: the body named this session and the credential
		// proved none.
	}, nil
}

// actorWithOriginLineFeeds is supplied, a body's actor, with each member of its origin written
// with line feeds alone (pmdoc.LineFeeds): supplied itself where no member holds a carriage
// return, else a copy, so the actor the body decoded is left as it was. The id stays as sent.
func actorWithOriginLineFeeds(supplied *model.Actor) *model.Actor {
	if supplied == nil || supplied.Origin == nil {
		return supplied
	}
	origin := supplied.Origin
	lined := *origin
	lined.Host, lined.Machine, lined.Cwd = pmdoc.LineFeeds(origin.Host), pmdoc.LineFeeds(origin.Machine), pmdoc.LineFeeds(origin.Cwd)
	lined.Tmux, lined.Pane, lined.SessionTitle = pmdoc.LineFeeds(origin.Tmux), pmdoc.LineFeeds(origin.Pane), pmdoc.LineFeeds(origin.SessionTitle)
	if lined == *origin {
		return supplied
	}
	// Copied to the heap only here: taking lined's address would move it there on every call.
	actor := *supplied
	actor.Origin = new(lined)
	return &actor
}

// writeAuthenticationError answers a caller that did not resolve: 401 NO_IDENTITY, or 503
// SIGNIN_UNAVAILABLE for a person whose lapsed confirmation the sign-in issuer could not renew,
// with the code and message identity.Refusal gives each, as identity.WriteError renders them;
// anything else as writeHandlerError does. Only identity's own sentinels reach identity.Refusal,
// so a service-account token's issuer outage (serviceTokenActor's OIDC_ISSUER_UNAVAILABLE) never
// reads as the sign-in issuer's.
func (s *server) writeAuthenticationError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, identity.ErrNoIdentity) || errors.Is(err, identity.ErrSignInUnavailable) {
		code, message := identity.Refusal(err)
		writeError(w, r, code, message)
		return
	}
	s.writeHandlerError(w, r, err)
}

func (s *server) requireAuthenticated(w http.ResponseWriter, r *http.Request) bool {
	if _, _, err := s.optionalActor(r); err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	return true
}

func (s *server) requireActor(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	actor, err := s.actorFrom(r, supplied)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, false
	}
	return actor, true
}

// decodeOptionalJSON decodes the request body into dst when the request carries one, so a route
// whose body is optional (a cookie caller sends none; a bearer names its session in `actor`)
// accepts both. It writes the decode error and returns false on a malformed body.
func (s *server) decodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.ContentLength == 0 {
		return true
	}
	if err := decodeJSON(r, dst); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	return true
}

// insufficientScopeChallenge is the WWW-Authenticate header RFC 6750 section 3.1 gives a refusal
// for a scope the credential does not hold. Both ways of writing that refusal go through it, so
// a caller cannot tell them apart by the challenge.
func insufficientScopeChallenge(scope string) string {
	return fmt.Sprintf("Bearer error=%q, scope=%q", "insufficient_scope", scope)
}

// refuseMissingScope answers 403 OAUTH_SCOPE_REQUIRED for one scope the request's credential
// does not hold, under the challenge RFC 6750 section 3.1 gives that refusal. writeError sets no
// header, so the header goes on here and the body through it, which keeps the refusal the same
// shape as every other.
func refuseMissingScope(w http.ResponseWriter, r *http.Request, scope, message string) {
	w.Header().Set("WWW-Authenticate", insufficientScopeChallenge(scope))
	writeError(w, r, apicode.OAuthScopeRequired, message)
}

// missingScopeError is refuseMissingScope as an error, for a check that cannot run at the gate
// because what it reads is known only once a row is loaded (recordAnswer's approval asks).
// writeHandlerError writes the challenge header from the error's scope, so such a refusal is the
// gate's own answer in every part a caller can see.
func missingScopeError(scope, message string) *apiError {
	return &apiError{code: apicode.OAuthScopeRequired, message: message, scope: scope}
}

// gateRouteScopes is the one place a route's OAuth scopes are enforced: register wraps every row
// that declares any (routeDecl.OAuthScopes) in it, ahead of the keyed, project and session
// layers, so the declaration is what decides and a handler restates nothing. What each
// credential holds is said once, on routeDecl.OAuthScopes. The first scope the credential lacks,
// in the order the row declares them, is 403 OAUTH_SCOPE_REQUIRED (refuseMissingScope); a caller
// that does not resolve at all answers through writeAuthenticationError, as every gate on this
// server does. On a row that names the controller rule (routeRow.OAuthAlternative), a credential
// that proves a session is let through without the scopes, since the rule needs the project the
// row writes, which is known only further in: gateControllerRule decides it there.
//
// The caller it resolved rides along (resolvedCallerKey), so no layer behind it verifies the
// same bearer twice or presents the same DPoP proof twice.
//
// The gate's work, the resolution it makes included, is the request's time on authentication
// (authTime), which ends before anything is answered or the handler runs.
func (s *server) gateRouteScopes(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		timed := authTimeOf(r.Context())
		timed.start()
		actor, human, err := s.optionalActor(r)
		lacked := -1
		if err == nil && !(route.OAuthAlternative == controllerRule && provesControllerSession(actor)) {
			lacked = slices.IndexFunc(route.OAuthScopes, func(scope string) bool {
				return !actor.Credential.Holds(scope)
			})
		}
		timed.stop()
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		if lacked >= 0 {
			refuseMissingScope(w, r, route.OAuthScopes[lacked], fmt.Sprintf(
				"this request's credential does not hold the %s scope, which this route requires", route.OAuthScopes[lacked]))
			return
		}
		handler(w, r.WithContext(context.WithValue(
			r.Context(), resolvedCallerKey{}, resolvedCaller{actor: actor, human: human})))
	}
}

// refuseLimitedToken is the one place a limited credential is held to what it may call: a
// read-only credential (model.Credential.ReadOnly) to the read class, a results-only one
// (model.Credential.ResultsOnly) to the routes that state ResultsScope, and an approve-only one
// (model.Credential.ApproveOnly) to the routes the approve list names. Caller-introspection
// routes are the exception (routeRow.CallerIntrospection). name identifies the mounted route.
// GET /ws/live and a broker-issued token on GET /ws/doc/{room} pass an empty route, so neither
// is a read. A personal bearer on the document socket passes a read of the present, so an
// otherwise eligible read-only personal bearer can join read-only. The gate reads every
// credential that can be limited:
//
//   - A broker-issued token is already decided by decideBrokerToken, which runs outside it and
//     carries its decision on the context (resolvedCallerKey); verifying it again would present
//     the request's DPoP proof twice, and a proof is single use.
//   - A personal token is decided nowhere before the handler, so the gate resolves it once
//     through optionalActor and carries the result on the context, its error included, as
//     decideBrokerToken carries its own (resolvePersonalToken). It knows a personal token by the
//     classifier optionalActor resolves by (credentialOf), so it resolves every request
//     optionalActor would resolve as one. Every layer behind it then reads that result rather
//     than looking the token up again, so a token that did not resolve is answered by the layer
//     that answers it today, with the same refusal.
//   - A cookie, the deployment's shared token and a service-account JWT are never read-only, so
//     the gate resolves none of them: a cookie request costs it a context read and a look at an
//     Authorization header it does not carry, and the gate writes no people row.
//
// Every other read-only credential is refused with 403 READ_ONLY_TOKEN on every row that is
// not a read (readWritesNothing), every live conversation read, and both sockets.
// In each case next does not run. Other requests run next: whoami and GET /api/v2/me name the
// token's cut, a row of kind answers answers as of it (asOfGate), and the reads of several records
// leave each member's route to answer it. The broker's verifier marks a credential as at most one
// of these three kinds (ciphertoken.shapeOf).
//
// Once the caller is resolved and before anything is answered, every answer to a request whose
// personal token resolved names that token's expiry (nameTokenExpiry, tokenExpiresHeader), its
// refusals here and those of every layer behind included; a request that presents no personal
// token, or one whose token did not resolve, is answered without it.
//
// No refusal carries a WWW-Authenticate challenge, unlike a missing scope's
// (refuseMissingScope): RFC 6750 Section 3.1 has the challenge name the scope a request needs,
// and no scope makes such a route the token's to call. Their codes are the contract a client
// reads, and the results and approve refusals' messages are the routes each list names, in words
// (server.resultsRefusal, built by resultsOnlyRefusal, and server.approveRefusal, which names
// both versions' routes), followed by the mounted caller-introspection routes.
//
// The gate's work, the personal token's resolution included, is the request's time on
// authentication (authTime), which ends before anything is answered or next runs.
func (s *server) refuseLimitedToken(name string, route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	read := route.Read.Writes == readWritesNothing
	// A cut holds no answer on either socket, which the gate knows by its name since each passes
	// the empty route, nor on a read that holds no history (asOfNoHistory). whoami and GET
	// /api/v2/me (asOfCaller) name the cut, and a row of kind answers answers at it. The reads of
	// several records (asOfMemberReads) leave each single read to answer that token.
	refusesACut := name == liveSocketRoute || name == documentSocketRoute || (read && route.Read.AsOf == asOfNoHistory)
	noPastAnswer := "; " + name + " holds no past answer"
	introspection, resultsScope, approveOnly, deploysScope := route.CallerIntrospection, route.ResultsScope, route.ApproveOnly, route.DeploysScope
	createsCredential, refuseReadOnly := route.CreatesCredential, route.Read.RefuseReadOnly
	delegationAdmitted := delegationAdmits(route)
	limitedTokenRefusal := func(r *http.Request) (code apicode.Code, message string, refused bool) {
		if !deploysScope && deploysOnlyRequest(r) {
			return apicode.DeploysOnlyToken, s.deploysRefusal, true
		}
		if isDispatchJudge(r) && !servesDispatchJudge(r, name) {
			return apicode.Unauthorized, "invalid bearer token", true
		}
		if legionPublisherRequest(r) && (readOnlyCredential(r.Context()) == nil ||
			r.Method != http.MethodGet || r.URL.EscapedPath() != "/api/v2/merge-bot/staging") {
			return apicode.ReadOnlyToken, legionPublisherReadRefusal, true
		}
		if introspection {
			return
		}
		if !resultsScope && resultsOnlyRequest(r) {
			return apicode.ResultsOnlyToken, s.resultsRefusal, true
		}
		if !approveOnly && approveOnlyRequest(r) {
			return apicode.ApproveOnlyToken, s.approveRefusal, true
		}
		if delegatedRequest(r) && !delegationAdmitted {
			refusal := delegationRefusal("this route is not a session read or a permitted text answer operation")
			return refusal.code, refusal.message, true
		}
		if createsCredential && signInApproveRequest(r) {
			return apicode.BrowserSignInRequired, credentialNeedsBrowserRefusal, true
		}
		credential := readOnlyCredential(r.Context())
		switch {
		case credential == nil:
			return
		case refusesACut && !credential.Cut.IsZero():
			return apicode.AsOfTokenNotServed, "this token reads Dispatch as of " + cutText(credential.Cut) + noPastAnswer, true
		case !read || refuseReadOnly:
			return apicode.ReadOnlyToken, readOnlyRefusal, true
		}
		return
	}
	return func(w http.ResponseWriter, r *http.Request) {
		timed := authTimeOf(r.Context())
		timed.start()
		r = s.resolvePersonalToken(r)
		// Before any answer, so a refusal here or by any layer behind carries it too.
		w = nameTokenExpiry(w, r)
		code, message, refused := limitedTokenRefusal(r)
		timed.stop()
		if refused {
			writeError(w, r, code, message)
			return
		}
		next(w, r)
	}
}

// The broker verifies the service name before this gate. A session name or an
// HTTP header cannot give a caller the Legion publisher's permission.
func legionPublisherRequest(r *http.Request) bool {
	caller, _ := r.Context().Value(resolvedCallerKey{}).(resolvedCaller)
	return caller.err == nil && caller.actor.Service != nil && *caller.actor.Service == "legion-full-suite-publisher"
}

const legionPublisherReadRefusal = "this credential reads only Legion merge-bot staging records"

// signInApproveRequest reports whether the resolved caller holds a confirmed box sign-in token.
func signInApproveRequest(r *http.Request) bool {
	credential := resolvedCredential(r.Context())
	return credential != nil && credential.SignInApprove
}

// credentialNeedsBrowserRefusal is the message of the refusal shared by the whole-route gate
// (refuseLimitedToken) and the state gate (writeCredentialNeedsBrowser).
const credentialNeedsBrowserRefusal = "this request presents a box sign-in token with approve; sign in to Dispatch in a browser to use this credential route"

// writeCredentialNeedsBrowser is the refusal shared by the whole-route and state gates.
func writeCredentialNeedsBrowser(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, apicode.BrowserSignInRequired, credentialNeedsBrowserRefusal)
}

// resultsOnlyRequest reports whether decideBrokerToken resolved r's caller to a results
// credential (model.Credential.ResultsOnly), read as approveOnlyRequest reads an approve-only
// one. The limited-token gate admits such a caller on routes that state ResultsScope or
// CallerIntrospection (refuseLimitedToken). On a results write, the project check holds it to
// the one project its run writes the results of (withinProjectScope).
func resultsOnlyRequest(r *http.Request) bool {
	credential := resolvedCredential(r.Context())
	return credential != nil && credential.ResultsOnly
}

func deploysOnlyRequest(r *http.Request) bool {
	credential := resolvedCredential(r.Context())
	return credential != nil && credential.DeploysOnly
}

func deploysOnlyRefusal(routes []apiRoute) string {
	var listed []string
	for _, route := range routes {
		if route.DeploysScope {
			listed = append(listed, route.Method+" "+route.Pattern)
		}
	}
	return "this request's credential is a deploys token, which may call only the routes Dispatch's deploys list names (" +
		strings.Join(listed, ", ") + ")"
}

// resultsOnlyRefusal is the message of every 403 RESULTS_ONLY_TOKEN refuseLimitedToken answers:
// the routes that state ResultsScope, in words, in the order routes() mounts them (by pattern and
// then method), followed by the mounted caller-introspection routes (callerIntrospectionRefusalSuffix).
// It is built once from the rows the server mounts (register), so it names every such route a
// running Dispatch mounts, and no other. Only a route file states ResultsScope, so every route
// of the results list is a /api/v1 route.
func resultsOnlyRefusal(routes []apiRoute) string {
	var listed []string
	for _, route := range routes {
		if route.ResultsScope {
			listed = append(listed, route.Method+" "+route.Pattern)
		}
	}
	return "this request's credential is a results token, which may call only the routes Dispatch's results list names (" +
		strings.Join(listed, ", ") + ")" + callerIntrospectionRefusalSuffix(routes)
}

// callerIntrospectionRefusalSuffix is the end of both limited-token messages: the
// caller-introspection routes the server mounts, which a results-only and an approve-only token
// may also call. The same message names both sets of routes on every refusal, /api/v1 and
// GET /ws/live included.
func callerIntrospectionRefusalSuffix(routes []apiRoute) string {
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

// readOnlyRefusal is the message of every 403 READ_ONLY_TOKEN refuseLimitedToken answers: one
// text that names no route, since the read class is the table's own and a refusal that listed it
// would be stale the day a row joins it.
const readOnlyRefusal = "this request's credential is a read-only token, which may call only the GET routes Dispatch classes as reads: nothing ran"

// liveSocketRoute is GET /ws/live as the limited-token gate names it.
const liveSocketRoute = http.MethodGet + " " + liveSocketPattern

// documentSocketRoute is GET /ws/doc/{room} as the limited-token gate names it, the name
// refuseDocumentSocketCredential passes the gate: the gate refuses a cut there as it does on the
// live socket.
const documentSocketRoute = http.MethodGet + " " + documentSocketPattern

// cutText is a cut (model.Credential.Cut) as Dispatch writes it, in the answers of GET
// /api/v1/whoami and GET /api/v2/me and in the refusal of a token that carries a cut: RFC 3339 in
// UTC, with every fractional digit it has.
func cutText(cut time.Time) string {
	return cut.UTC().Format(time.RFC3339Nano)
}

// resolvePersonalToken is r with its personal token resolved through optionalActor and carried on
// its context (resolvedCallerKey), its refusal included, where nothing has decided r's caller yet,
// the server has a store, and r presents a personal token as optionalActor reads it
// (credentialOf); any other r is answered as it is. optionalActor answers a later call with what
// this carried, so the token is looked up once a request, as a DPoP proof is presented once. A
// server with no store holds no personal token, so it resolves none here, and a row that takes no
// credential answers as it did before the gate rather than reach for a store it lacks.
//
// It resolves no other credential, though optionalActor would resolve any: none other can be
// read-only and undecided here, and resolving one would change the rows that take no credential
// (GET /api/v1, GET /api/v1/schema/blocks, GET /api/v2, GET /api/v2/block-schema), which never
// resolve their caller. A sign-in is read from the store, and some sign-ins record their person
// (Deps.Identity); the shared token and a service-account token name their caller on the
// access-log line, and the second is verified.
func (s *server) resolvePersonalToken(r *http.Request) *http.Request {
	if _, decided := r.Context().Value(resolvedCallerKey{}).(resolvedCaller); decided || s.deps.Store == nil {
		return r
	}
	if presented, _ := s.credentialOf(r); presented != credentialPersonalToken {
		return r
	}
	return s.withResolvedCaller(r)
}

// withResolvedCaller is r carrying its caller as optionalActor resolves it, its refusal included
// (resolvedCallerKey): optionalActor answers a later call with what this carried, and every layer
// behind and the handler read that result.
func (s *server) withResolvedCaller(r *http.Request) *http.Request {
	actor, human, err := s.optionalActor(r)
	return r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, resolvedCaller{actor: actor, human: human, err: err}))
}

// asOfGate is the one place a request's as_of query parameter is read: register wraps every row
// of the table in it, with the mounted route, whose "<method> <pattern>" names it and whose read
// class (routeRow.Read) holds its as_of kind, the zero kind on every row that is not a GET row.
// It runs just inside the limited-token gate (refuseLimitedToken), which has resolved the caller
// (resolvedCallerKey) and refused a read-only token outside the read class except on
// caller-introspection routes. It runs outside the row's scopes, the prefix layer, the
// stored-text check and the keyed layer.
//
// A caller whose credential carries a cut (model.Credential.Cut) reads at that cut, whatever
// as_of it sends, so the layer reads no as_of for it: on a row that answers as_of it runs next
// under the token's cut (serveAtCut), as it runs next under an as_of below, and on every other
// row it runs next without a cut. The limited-token gate has already refused such a caller every
// row but whoami, GET /api/v2/me, the rows that answer as_of, caller-introspection routes and
// the reads of several records. The last run with no cut themselves, so each member's own gates
// answer the token as its single read does.
// The caller is already resolved: only a broker-issued token carries a cut, and decideBrokerToken
// resolves it before the limited-token gate.
//
// A row whose query the decoder reads (apiRoute.decoded: a /api/v2 row outside the INFRA-979
// tree) declares its query keys, and as_of is none of them: /api/v2 stands at main's freeze,
// which answered no read at a past time (dispatch://INFRA-4071/spec R2). So the layer reads no
// as_of of such a row's query, and the decoder refuses one 400 QUERY_KEY_UNKNOWN as it refuses
// every key the row does not declare (R4); both mounts of the read of several records
// (asOfMemberReads) are such rows, at /api/v1 as at /api/v2. For every other caller on every
// other row:
//
//   - A request sends as_of when a pair of its query names as_of: the pair's key, as sent or
//     decoded, is as_of. That holds for a pair that url.ParseQuery cannot decode, which it and
//     r.URL.Query() drop: a % that escapes nothing, an escape that is no hex, a semicolon. If the
//     layer read only what r.URL.Query() keeps, such an as_of would read as no as_of, and the row
//     would answer the present with no Dispatch-As-Of, or serve the present where it holds no
//     history.
//   - A request with no as_of runs next as it always did, whatever else in its query does not
//     decode. The layer reads no database and puts nothing on the context.
//   - A request that sends as_of to a row that does not answer it (asOfNoHistory, asOfCaller,
//     and every row that is not a GET row) is answered 400 AS_OF_NOT_SERVED, naming the row, and
//     next does not run. An as_of whose query does not decode gets the same answer: the row
//     refuses every as_of whatever its value, and the answer tells the caller what to change, to
//     send it no as_of.
//   - On a row that answers as_of (asOfAnswers), a query that names as_of and does not decode is
//     answered 400 INVALID_AS_OF: the pair that url.ParseQuery drops can be the as_of, or a second
//     one, so the layer cannot know which cut the caller asks for. Otherwise asof.ParseCut reads
//     the value and rounds it down to the microsecond. A value it cannot read, an as_of sent more
//     than once, and a cut later than the database's now() are answered 400 INVALID_AS_OF, and
//     next does not run. Any other cut goes on the context (asof.WithCut), and next runs under it
//     (serveAtCut): the store binds every statement that next sends under that context to the
//     cut, and refuses every write (store.Pool, asof.Bind), and every answer next writes names the
//     cut and the members it leaves out (pastAnswer). So the layer first resolves the caller, with
//     no cut on the context, where nothing has resolved it yet: a resolution can write the
//     caller's own bookkeeping (the people row a sign-in records, a membership's confirmation),
//     which is no write of the read. It carries the result on the context, its refusal included
//     (resolvedCallerKey), as resolvePersonalToken does, and every layer behind it and the
//     handler read that result (optionalActor).
func (s *server) asOfGate(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	answers := route.Read.AsOf == asOfAnswers
	queryDecoded := route.decoded()
	notServed := asOfParameter + ": " + name + " holds no history; it answers the present only"
	return func(w http.ResponseWriter, r *http.Request) {
		if credential := readOnlyCredential(r.Context()); credential != nil && !credential.Cut.IsZero() {
			if answers {
				serveAtCut(w, r, name, asof.CutAt(credential.Cut), accesslog.CutFromToken, next)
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
		if raw := r.URL.RawQuery; !strings.Contains(raw, asOfParameter) && !strings.Contains(raw, "%") {
			next(w, r)
			return
		}
		query, undecodable := url.ParseQuery(r.URL.RawQuery)
		values, sent := query[asOfParameter]
		if undecodable != nil && !sent {
			sent = queryNames(r.URL.RawQuery, asOfParameter)
		}
		if !sent {
			next(w, r)
			return
		}
		if !answers {
			writeError(w, r, apicode.AsOfNotServed, notServed)
			return
		}
		if undecodable != nil {
			writeError(w, r, apicode.InvalidAsOf, fmt.Sprintf(
				"as_of: the query names as_of and does not decode (%v): send a query in which each pair decodes", undecodable))
			return
		}
		if len(values) > 1 {
			writeError(w, r, apicode.InvalidAsOf, fmt.Sprintf(
				"as_of is in the request %d times: send one as_of", len(values)))
			return
		}
		cut, err := asof.ParseCut(values[0])
		if err != nil {
			writeError(w, r, apicode.InvalidAsOf, err.Error())
			return
		}
		// The database's present time, read once a request. The context carries no cut yet, so
		// the store sends the statement as it is written.
		var now time.Time
		if err := s.deps.Store.Pool.QueryRow(r.Context(), `select now()`).Scan(&now); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("read the database's present time to check as_of: %w", err))
			return
		}
		if cut.Time().After(now) {
			writeError(w, r, apicode.InvalidAsOf, fmt.Sprintf(
				"as_of %s is later than the database's present time, %s: a read at a past time answers only a time that is past",
				cut, cutText(now)))
			return
		}
		if _, decided := r.Context().Value(resolvedCallerKey{}).(resolvedCaller); !decided {
			r = s.withResolvedCaller(r)
		}
		serveAtCut(w, r, name, cut, accesslog.CutFromAsOf, next)
	}
}

// asOfParameter is the query parameter that asks a read for what existed at a past time.
const asOfParameter = "as_of"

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

// actingPerson answers the person a request acts for, on a route gateRouteScopes has already
// held to the `person` scope. It names no scope of the route's own: the table decides those, and
// a handler that repeated them could drift from the row it serves. On a row the table gives the
// `person` scope, the refusal below is a backstop the gate makes unreachable. On the calls whose
// row declares no scope — `GET /api/v1/issues?pinned=true` (issue_queries.go), a reword of
// another session's ask (asks.go), a follow for another session (ask_followers.go) and a removal
// of another session's subscription (subscriptionRemover, subscribers.go) — it is the only check
// of the scope, and those calls must not lose it.
//
// The actor it hands back is the person and not the agent beside them. Every route this opens
// reads the person from actor.ID (inbox.go, agent_tokens.go, ask_transitions.go), and three
// readers of what such a route records match on the actor being the person: the answers query
// (answerEventsQuery in asks.go), the event broker's notice (events.Broker.Notify) and the
// approval review read (docs/approval_review.go). A personal token's own actor carries no ID at
// all and a broker-issued token's is its session, so either would be recorded as somebody else.
// The person is the cookie caller's own login, and otherwise the owner the credential names,
// which is the one field every credential that holds a scope carries; the login is canonical
// (model.CanonicalLogin), the form everything that compares logins compares.
//
// The agent is not lost: Act names the credential that acted — its scopes, the personal token it
// is, the session a broker-issued token proved — so a write records which credential made it and
// not only whom it was made for. A browser's cookie names no agent, since the person themselves
// acted, and carries none. A credential that proved no session takes the one the `session` query
// parameter names where the caller gives it, the convention messages.go already reads; one that
// proved a session is refused a parameter naming another, 403 ACTOR_SESSION_MISMATCH, which is
// what bearerSessionActor answers the same disagreement in a body. On a /api/v2 route the
// parameter is the one the decoder read (requestSession, R4); on every other route it is read off
// the raw query, as it always was.
func (s *server) actingPerson(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	actor, ok := s.actingPersonWithCredential(w, r)
	actor.Credential = nil // Writers record a person, not the credential used to resolve them.
	return actor, ok
}

func (s *server) actingPersonWithCredential(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	actor, _, err := s.optionalActor(r)
	return s.actingResolvedPerson(w, r, actor, err)
}

func (s *server) actingResolvedPerson(w http.ResponseWriter, r *http.Request, actor model.Actor, err error) (model.Actor, bool) {
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, false
	}
	if !actor.Credential.Holds(model.ScopePerson) {
		refuseMissingScope(w, r, model.ScopePerson, fmt.Sprintf(
			"this request's credential does not hold the %s scope, which this route requires", model.ScopePerson))
		return model.Actor{}, false
	}
	// Past that check the credential is not nil: Credential.Holds answers false for nothing at
	// all.
	session := actor.Credential.Session
	if actor.Credential.TokenID != "" || session != "" {
		sent := requestSessionSent(r)
		warnOfALoneCR(r, "session", sent)
		named := strings.TrimSpace(sent)
		if named != "" {
			if session != "" && named != session {
				writeError(w, r, apicode.ActorSessionMismatch,
					"this request's credential acts for a session of its own, and its session parameter names another session; GET /api/v1/whoami names the credential's session")
				return model.Actor{}, false
			}
			session = named
		}
	}
	personWithCredential := personActor(actor, session)
	if goingMutation(r.Context()) != nil && actor.Act != nil && actor.Act.Agent == model.ActAgentCommandBar {
		personWithCredential.Act = actor.Act
	}
	personWithCredential.Credential = actor.Credential
	return personWithCredential, true
}

// personActor is the actor of the person caller's credential acts for, as actingPerson answers
// it: the cookie caller's own login, else the owner the credential names, in its canonical form,
// with an act naming the credential that acted where that credential names an agent (a personal
// token, or a broker-issued token's session), session the session the act records. The credential
// holds the person scope, so it is not nil.
func personActor(caller model.Actor, session string) model.Actor {
	credential := caller.Credential
	person := caller.ID
	if caller.Owner != nil {
		person = *caller.Owner
	}
	var act *model.ActorAct
	if credential.TokenID != "" || credential.Session != "" {
		act = &model.ActorAct{
			Session: session,
			// Only the session the credential itself proved; one a personal token's `?session=`
			// names is the caller's word.
			SessionProven: session != "" && session == credential.Session,
			TokenID:       credential.TokenID,
			TokenName:     credential.TokenName,
			Scopes:        actScopes(credential),
		}
	}
	// Proven: every credential that holds the person scope proves its person - the cookie its
	// login, a personal or broker-issued token the owner it names.
	return model.Actor{Kind: "user", ID: model.CanonicalLogin(person), Act: act, Proven: true}
}

// personLogin is the person a credential acts for, as actingPerson records them: the cookie
// caller's own login, else the owner the credential names, in canonical form
// (model.CanonicalLogin); false for a credential that does not hold the person scope.
func personLogin(actor model.Actor) (string, bool) {
	if !actor.Credential.Holds(model.ScopePerson) {
		return "", false
	}
	person := actor.ID
	if actor.Owner != nil {
		person = *actor.Owner
	}
	return model.CanonicalLogin(person), true
}

func (s *server) settingsWriter(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	if s.callerHoldsScope(r, model.ScopePerson) {
		return s.actingPerson(w, r)
	}
	if !actorNamesWriter(supplied) {
		sent := requestSessionSent(r)
		warnOfALoneCR(r, "session", sent)
		if session := strings.TrimSpace(sent); session != "" {
			supplied = &model.Actor{Kind: "session", ID: session}
		}
	}
	return s.requireActor(w, r, supplied)
}

// actSessionFromBody records on actor's act the session the request body names, for the
// person-scope handlers that decode a body actor: an ask's answer and decline (recordAnswer,
// recordDecline), its reword (rewordAsk), its resolve or retract (askCloser), document reviews
// (recordArtifactReview, createArtifactReviewV2), the issue state (putUserState), an issue mark's
// write (planMarkWrite), the follower routes (askFollowerActor), the subscriber removals
// (subscriptionRemover), and the step write and the commits write of an assignee's acceptance
// (requireStepWriter). A credential that proved no session of its own - a personal token - names
// its agent nowhere else on a route whose body is already read, so the body's actor is taken for
// it, exactly as `?session=` is taken on every other route (actingPerson). A credential that did
// prove one - a broker-issued token - decides it, and a body naming another session is the
// disagreement bearerSessionActor and actingPerson both refuse, 403 ACTOR_SESSION_MISMATCH, rather
// than a write recorded as a session the caller merely asked for. The act keeps SessionProven
// only when the body names the session the credential proved; a session the body alone names is
// not proven.
//
// Only those routes read it: decodeJSON ignores a member the route's input struct does not
// declare (it logs the member at debug and decodes the rest), so a body actor on any other route
// is dropped unread and the caller's credential alone decides the act, and four of the mutating
// rows a person's scope opened are DELETEs with no body at all. A browser's actor names no agent
// (act is nil), so there is nothing for a body to name, and its body actor is ignored here as it
// always was.
func actSessionFromBody(w http.ResponseWriter, r *http.Request, actor model.Actor, supplied *model.Actor) (model.Actor, bool) {
	warnLoneCRActSession(r, actor, supplied)
	named := ""
	if supplied != nil && supplied.Kind == "session" {
		named = strings.TrimSpace(supplied.ID)
	}
	if actor.Act == nil || named == "" {
		return actor, true
	}
	if actor.Act.Session != "" && actor.Act.Session != named {
		writeError(w, r, apicode.ActorSessionMismatch,
			"this request acts for a session of its own, and its actor names another session; GET /api/v1/whoami names the session its credential proved, and otherwise its session parameter names it")
		return model.Actor{}, false
	}
	// A copy, so a handler holding the actor actingPerson answered keeps the act it was given.
	act := *actor.Act
	act.SessionProven = act.SessionProven && act.Session == named
	act.Session = named
	actor.Act = &act
	return actor, true
}

// warnLoneCRActSession warns of a lone CR in the body's session id when actor records an act.
// It reads the raw id before any trim. The v2 ask state route also calls it before a no-op
// comparison can bypass actSessionFromBody.
func warnLoneCRActSession(r *http.Request, actor model.Actor, supplied *model.Actor) {
	if actor.Act != nil && supplied != nil && supplied.Kind == "session" {
		warnOfALoneCR(r, "actor.id", supplied.ID)
	}
}

// callerHoldsScope reports whether this request's credential holds one OAuth scope. It is the
// question every check inside a handler asks that a person's own credential must pass as the
// person at a browser passes it: taking a live holder's claim and releasing anyone's claim
// (issue_claim.go), following or unfollowing an ask for any session (ask_followers.go),
// rewording any ask (asks.go), closing another session's ask as its person (askCloser) and
// reading any direct conversation (messages.go). None of them can read it off the actor they
// hold: a bearer's recorded actor is the session it acts for, and actorFrom drops the credential
// from what it hands back (model.Actor.Recorded). A caller that does not resolve at all holds
// nothing, and the route's own gate answers it.
func (s *server) callerHoldsScope(r *http.Request, scope string) bool {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		return false
	}
	return actor.Credential.Holds(scope)
}

// requireCallerScope refuses a request whose credential does not hold one scope, for a field
// that is not a route's own gate: the claim's `force` (issue_claim.go), which every
// authenticated caller may send and only a person's own credential may set. Where such a check
// passes a caller it lacks the scope for rather than refusing it, callerHoldsScope above is the
// predicate to read instead.
func (s *server) requireCallerScope(w http.ResponseWriter, r *http.Request, scope string) bool {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	if !actor.Credential.Holds(scope) {
		refuseMissingScope(w, r, scope, fmt.Sprintf(
			"this request's credential does not hold the %s scope, which this field requires", scope))
		return false
	}
	return true
}

// capExceededError names how far a text field is over its cap so one trim lands:
// "<field> is N characters over the M-character limit (L/M)". Lengths are UTF-16 units
// (text.Units16).
func capExceededError(field string, length, limit int) *apiError {
	return errorf(apicode.CapExceeded,
		"%s is %d characters over the %d-character limit (%d/%d)", field, length-limit, limit, length, limit)
}

// countExceededError is capExceededError for item counts (options, labels), under the code of the
// field it counts.
func countExceededError(code apicode.Code, field string, count, limit int) *apiError {
	return errorf(code,
		"%s is %d over the %d-item limit (%d/%d)", field, count-limit, limit, count, limit)
}

// blockBoundError is what a route answers an itemblocks.Check with: nil where the body broke no
// rule, else the refusal the typed error words, under the code that rule is refused by. A bound
// broken (itemblocks.CapExceeded names the block, itemblocks.CountExceeded the count) carries
// CAP_EXCEEDED, the code every cap refusal carries; a body holding an ask block
// (itemblocks.DecisionBlock) carries DECISION_BLOCK_IN_BODY, since what it is refused for is
// what it holds rather than how long it is. Every route that checks a body calls this one
// helper, so a route added later cannot word the same refusal differently.
func blockBoundError(err error) *apiError {
	if err == nil {
		return nil
	}
	var decision *itemblocks.DecisionBlock
	if errors.As(err, &decision) {
		return errorf(apicode.DecisionBlockInBody, "%s", err)
	}
	return errorf(apicode.CapExceeded, "%s", err)
}

func capExceeded(w http.ResponseWriter, r *http.Request, field string, length, limit int) {
	err := capExceededError(field, length, limit)
	writeError(w, r, err.code, err.message)
}

// requireUUIDPath rejects a `{id}` path value that is no id with 400 code, the kind's
// <KIND>_ID_INPUT, before it reaches a uuid column (where pgx would surface it as a 500). kind
// names the id in the message: "ask", "comment", "message", and the kinds idPathProblem words as
// whole uuids.
//
// The value it reads is the one the prefix layer left (resolveIDPrefixes): an id written as a
// unique prefix is already the whole id by the time this runs, and what reaches here is an id
// nothing carries or a value that is no id at all. So the refusal states the rule a caller can
// act on - a whole uuid, or a prefix of it long enough to name one item - rather than telling
// them to write the whole id, which is no longer what the route needs.
//
// A value uuid.Parse reads in one of its other spellings reaches here already rewritten to the
// canonical one: the prefix layer canonicalizes the {id} of every route that takes one
// (canonicalizeUUIDPath), so this parse only decides whether the value is an id at all.
func requireUUIDPath(w http.ResponseWriter, r *http.Request, kind string, code apicode.Code) bool {
	if _, err := uuid.Parse(r.PathValue("id")); err != nil {
		writeError(w, r, code, idPathProblem(kind))
		return false
	}
	return true
}

// idPathProblem is how a route refuses a path id that names nothing, worded once so every route
// that reads one says the same thing. An ask's, a comment's and a message's id is resolved from
// a prefix before a handler sees it (routeDecl.ID), so their rule is a whole uuid or a prefix of
// one long enough to name a single item. A handoff's and a thread's is not, so theirs is the
// whole uuid it has always been.
func idPathProblem(kind string) string {
	switch kind {
	case "ask", "comment", "message":
		return kind + " id must be a whole uuid or a unique prefix of 8 characters or more"
	}
	return kind + " id must be a full uuid"
}

// maxJSONRequestBytes is the most bytes of a JSON body a route reads when its body has no limit of
// its own (routeBody): the contract's bound, contracts.JSONRequestMaxBytes, which the dashboard
// holds a write of a priority's text within, as the int64 http.MaxBytesReader takes.
const maxJSONRequestBytes int64 = contracts.JSONRequestMaxBytes

type maxBytesDiscarder struct{}

func (maxBytesDiscarder) Header() http.Header             { return nil }
func (maxBytesDiscarder) Write(value []byte) (int, error) { return len(value), nil }
func (maxBytesDiscarder) WriteHeader(int)                 {}

// actorInput is the body of every route whose only input is who acts.
type actorInput struct {
	Actor *model.Actor `json:"actor"`
}

// decodeJSON decodes r's body, one JSON value of at most maxJSONRequestBytes, into value. A member
// value does not declare is ignored, because two builds of Dispatch serve one database while a
// release rolls out, and a body a newer build's client sends can reach the older build.
// docs/site/src/content/docs/dispatch/server/processes.md, "Two builds at once", "Request bodies",
// says how a member whose loss would change what a request does ships, and its exceptions. The
// ignored top-level members are
// logged at debug with the route (logUndeclaredMembers); the test hooks, which no other build
// calls, refuse them instead (decodeJSONTestHook, and refuseUndeclaredMembers for a hook that
// reads its body itself). So do the two Rewrite routes, since a Rewrite that dropped what its body
// said would be applied with nothing to say so: POST /asks/{id}/rewrites takes no body
// (plainRewriteBody), and POST /asks/{id}/instructed-rewrites takes instructions alone
// (instructedRewriteBody), so a member either takes later ships as a new route. A string the body
// holds anywhere that carries U+0000 is refused, naming where it stands (unstorableJSON).
func decodeJSON(r *http.Request, value any) error {
	return decodeJSONWithin(r, value, maxJSONRequestBytes, errJSONTooLarge)
}

// decodeJSONWithin is decodeJSON for a route whose body has a limit of its own (routeBody): a body
// past limit bytes is tooLarge, the 413 that route answers one with.
func decodeJSONWithin(r *http.Request, value any, limit int64, tooLarge *apiError) error {
	body, err := readJSONBody(r, value, limit, tooLarge)
	if err != nil {
		return err
	}
	logUndeclaredMembers(r, value, body)
	return nil
}

// decodeJSONBody is decodeJSON for a route that reads its body's bytes again for what the decoded
// value cannot say, such as whether a member was there at all (replaceFieldsRefusal); it answers
// them.
func decodeJSONBody(r *http.Request, value any) ([]byte, error) {
	body, err := readJSONBody(r, value, maxJSONRequestBytes, errJSONTooLarge)
	if err != nil {
		return nil, err
	}
	logUndeclaredMembers(r, value, body)
	return body, nil
}

// decodeJSONTestHook is decodeJSON for a route this tree alone calls: the test hooks, mounted only
// under Deps.TestHooksEnabled. No page or command of another build reaches one, so a member the
// hook does not declare is a mistake in the test that sent it, and is refused by name rather than
// ignored.
func decodeJSONTestHook(r *http.Request, value any) error {
	body, err := readJSONBody(r, value, maxJSONRequestBytes, errJSONTooLarge)
	if err != nil {
		return err
	}
	return refuseUndeclaredMembers(value, body)
}

// refuseUndeclaredMembers is decodeJSONTestHook's refusal on its own, for a test hook that reads
// its body itself and decodes it after: it answers the error naming the top-level members of body
// that value's type does not declare, and nil when it declares them all.
func refuseUndeclaredMembers(value any, body []byte) error {
	if undeclared := undeclaredMembers(value, body); len(undeclared) > 0 {
		return errorf(apicode.InvalidJSON, "the hook does not take: %s", strings.Join(undeclared, ", "))
	}
	return nil
}

// readJSONBody decodes r's body, at most limit bytes of it, into value and returns the bytes it
// read, for the caller to judge the members value does not declare by. A body past limit is
// tooLarge, the 413 the route answers one with. Once readJSONBodyAllowingNUL has decoded and
// checked the body, an issue write's dependency list included, unstorableJSON refuses a U+0000
// in any string.
func readJSONBody(r *http.Request, value any, limit int64, tooLarge *apiError) ([]byte, error) {
	body, err := readJSONBodyAllowingNUL(r, value, limit, tooLarge)
	if err != nil {
		return nil, err
	}
	if refusal := unstorableJSON("", body); refusal != nil {
		return nil, refusal
	}
	return body, nil
}

// readJSONBodyAllowingNUL is readJSONBody without its refusal of U+0000, for the routes that
// check what their body carries as another route checks it, under that route's name for it: the
// markdown round trips of both versions (decodeRoundTrip at /api/v1, and at /api/v2 the decoder,
// since both rows' bodies say TextChecked), the inline one refusing its text's U+0000 as the
// upload refuses its content's (postMarkdownRoundTrip) and the file one its bytes' as the upload
// refuses its file part's (documentTextRefusal). Each of the four ignores a U+0000 in a member its
// body does not declare. A body that checks its own members (validateJSONBody: an issue write's
// dependency list) checks them once its first JSON value decodes and before bytes after that value
// are refused, as the decode's own type faults are.
func readJSONBodyAllowingNUL(r *http.Request, value any, limit int64, tooLarge *apiError) ([]byte, error) {
	if refusal := jsonContentTypeRefusal(r); refusal != nil {
		return nil, refusal
	}
	r.Body = http.MaxBytesReader(maxBytesDiscarder{}, r.Body, limit)
	var read bytes.Buffer
	decoder := json.NewDecoder(io.TeeReader(r.Body, &read))
	if err := decoder.Decode(value); err != nil {
		var maxBytes *http.MaxBytesError
		if errors.As(err, &maxBytes) {
			return nil, tooLarge
		}
		if refusal := dependencyFaultFirst(value, read.Bytes(), err); refusal != nil {
			return nil, refusal
		}
		return nil, invalidJSONBody(err)
	}
	if checked, ok := value.(interface{ validateJSONBody([]byte) error }); ok {
		if err := checked.validateJSONBody(read.Bytes()); err != nil {
			return nil, err
		}
	}
	if decoder.More() {
		return nil, errorf(apicode.InvalidJSON, "request body must contain one JSON value")
	}
	return read.Bytes(), nil
}

func invalidJSONBody(err error) error {
	return errorf(apicode.InvalidJSON, "invalid JSON body: %v", err)
}

// WriteJSON writes body as the JSON response with the given status.
func WriteJSON(w http.ResponseWriter, status int, body any) {
	if writer, ok := w.(interface{ writeJSON(int, any) }); ok {
		writer.writeJSON(status, body)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Warn("dispatch: write json failed", "error", err)
	}
}

// errorBody is the body of every refusal writeError answers, on every route.
type errorBody struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

// writeError is the error writer of both API versions: it answers code as the version the
// mount put on the request names it (requestAPIVersion), with its v1 name and status on a
// /api/v1 route and its v2 ones on a /api/v2 route. A code the version does not answer - the
// zero Code, a code of the other version alone, or AnswerNotKept, whose status is the call's
// (writeErrorAt) - is the server's own mistake, answered 500 INTERNAL with the site that wrote
// it logged (renderCode). So a v2-only code written on a /api/v1 route answers 500: a handler or
// helper both versions share must never return or write a v2-only code (one /api/v1 alone answers
// likewise on /api/v2); a refusal only /api/v2 gives is decided on a path only /api/v2 takes.
func writeError(w http.ResponseWriter, r *http.Request, code apicode.Code, message string) {
	writeVersionedError(w, requestAPIVersion(r), code, 0, message)
}

// writeErrorAt is writeError for the code whose status is the call's (apicode.AnswerNotKept,
// the status of the first answer a keyed write could not keep): it answers that code at status,
// and any other code as writeError answers a code the version does not answer.
func writeErrorAt(w http.ResponseWriter, r *http.Request, code apicode.Code, status int, message string) {
	writeVersionedError(w, requestAPIVersion(r), code, status, message)
}

// writeVersionedError is writeError and writeErrorAt for a version given rather than read from a
// request, which the writer that refuses from inside a ResponseWriter needs: the drain holds
// no request, and the mount builds it with the route's version (drainingWriter.begin). status is
// the call's status for a code that takes one, and 0 for every other.
func writeVersionedError(w http.ResponseWriter, version apiVersion, code apicode.Code, status int, message string) {
	name, answered := renderCode(version, code, status)
	WriteJSON(w, answered, errorBody{Code: name, Error: message})
}

// refusalPair is the name and status the request's version answers code with, for a refusal
// whose body carries more than errorBody does (editPreconditionError, issueClaimedError and the
// like): the handler writes that body with this name and status, as writeError would write its
// own.
func refusalPair(r *http.Request, code apicode.Code) (string, int) {
	return renderCode(requestAPIVersion(r), code, 0)
}

// codePair is the name and status code answers with under version, and whether that version
// answers it at all. A code whose status is the call's answers with status 0 here.
func codePair(version apiVersion, code apicode.Code) (string, int, bool) {
	if version == apiV2 {
		return code.Name(), code.Status(), code.InV2()
	}
	return code.V1Name(), code.V1Status(), code.InV1()
}

// renderCode is the name and status code answers with under version. callStatus is the status
// of a code that takes its status from the call, and 0 for any other. A code the version does
// not answer, or one given a status it does not take (or not given the one it does), renders as
// INTERNAL 500, and the site that wrote it - the first caller outside the writers - is logged,
// since only the server's own code can be at fault.
func renderCode(version apiVersion, code apicode.Code, callStatus int) (string, int) {
	name, status, answers := codePair(version, code)
	if code.StatusFromCall() {
		status = callStatus
	}
	if !answers || code.StatusFromCall() != (callStatus != 0) {
		slog.Error("dispatch: a refusal was written with a code its API version does not answer",
			"code", code.String(), "version", int(version), "call_status", callStatus, "site", refusalSite())
		name, status, _ = codePair(version, apicode.InternalError)
	}
	return name, status
}

// refusalSite is the file and line of the first caller outside the error writers, for
// renderCode's log line.
func refusalSite() string {
	pcs := make([]uintptr, 16)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		switch frame.Function[strings.LastIndex(frame.Function, ".")+1:] {
		case "renderCode", "writeVersionedError", "writeError", "writeErrorAt", "refusalPair", "writeHandlerError":
		default:
			return frame.File + ":" + strconv.Itoa(frame.Line)
		}
		if !more {
			return "unknown"
		}
	}
}

func encodeJSON(value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode JSON: %w", err)
	}
	return data, nil
}

func (s *server) appendEvent(ctx context.Context, tx pgx.Tx, event model.Event) (model.Event, error) {
	return s.deps.Events.Append(ctx, tx, event)
}

// appendCausingEvent is appendEvent for an event that causes a write of the node and tuple store
// made before it existed (graphstore.Uncaused): the event's append and the append of what that
// write stated under it, in one batch, the second naming the event's id as the id sequence left it
// (graphstore.LatestEvent). A route that writes as it goes pays one statement for the two, as
// it paid for the event alone.
func (s *server) appendCausingEvent(ctx context.Context, tx pgx.Tx, event model.Event, stated graphstore.Uncaused) (model.Event, error) {
	var appended model.Event
	err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if err := s.deps.Events.QueueAppend(b, event, func(written model.Event) { appended = written }); err != nil {
			return err
		}
		graphstore.QueueCaused(b, stated, graphstore.LatestEvent)
		return nil
	})
	return appended, err
}

// publish hands each event to the broker and then the store of the display trees of the stored
// texts their payloads carry to the server's background work (storeEventDisplayTrees). ctx is the
// caller's own: a route's request context, which by here has committed and holds no connection of
// the pool, or a background writer's. A caller that publishes while its transaction is still open
// stores nothing, and loses no tree by it: such an event carries a text its own write already
// stored.
func (s *server) publish(ctx context.Context, committed ...model.Event) {
	for _, event := range committed {
		s.deps.Events.Publish(event)
	}
	events.ObserveCommitted(ctx, committed...)
	s.storeEventDisplayTrees(ctx, committed)
}

// clock is the clock the server's timers run on and the deploy routes and every route that judges
// an agent-state cutoff read their now from (Deps.Clock names each): Deps.Clock, clock.Real()
// where that is nil, for a server Register builds and for one built directly alike, so no server
// literal sets a clock.
// It is also the clock the server stamps the moments it dates itself with, rather than the
// database: a priority's acts (its create, its writes and its removal) and an issue's advances
// relation. A test that judges such a stamp sets Deps.Clock, through clocktest.WithNow where the
// server's timers must keep running on another clock, so its stamps and its timers read one clock,
// as they do in production.
func (s *server) clock() clock.Clock {
	if s.deps.Clock != nil {
		return s.deps.Clock
	}
	return clock.Real()
}

// log is the logger a line of the server is written to (Deps.Logger names which): Deps.Logger, or
// the default logger as it is now when that is nil, so a server built with none writes exactly
// where slog.Info would. It answers the logger rather than writing the line itself, so each line
// still names its own call site as its source. Nothing keeps its answer: whatever writes later on
// the server's behalf keeps Deps.Logger and calls this again at each line, since an answer kept
// would hold the default as it was when kept.
func (s *server) log() *slog.Logger {
	if s.deps.Logger == nil {
		return slog.Default()
	}
	return s.deps.Logger
}

// pollClock is what the server's polls and the retries of its background reads wait on
// (Deps.PollClock names each): Deps.PollClock, clock.Real() where that is nil.
func (s *server) pollClock() clock.Clock {
	if s.deps.PollClock != nil {
		return s.deps.PollClock
	}
	return clock.Real()
}

// begin opens a transaction of the shared pool. Under a boundedTransaction context it sets
// Postgres's limits before it answers (limitToTransactionBound), so they hold from before the
// caller's first lock.
func (s *server) begin(ctx context.Context) (pgx.Tx, error) {
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return nil, errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	tx, err := s.deps.Store.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	if err := limitToTransactionBound(ctx, tx); err != nil {
		_ = tx.Rollback(ctx)
		return nil, fmt.Errorf("set the transaction's bound: %w", err)
	}
	return tx, nil
}

// readyPool is the pool a route reads through before it opens its transaction, with the
// refusal begin would make when there is no database.
func (s *server) readyPool() (*store.Pool, error) {
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return nil, errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	return s.deps.Store.Pool, nil
}

// lockIssue takes the issue's owner lock and returns its lifecycle status, closed or not. It is
// the lock requireOpenOwnerStatus takes, without the closed refusal, for the writes a closed
// issue still takes: a message, its deliveries and the agent's reply to one. The read is the
// statement after the lock, sent with it, so it sees a close the lock's previous holder
// committed while this one waited (store.LockOwnerAndRead).
func (s *server) lockIssue(ctx context.Context, tx pgx.Tx, key string) (string, error) {
	status, _, err := issueStatus(ctx, key, lockedOwnerRead(tx))
	return status, err
}

// issueStatusRead reads an issue's lifecycle status and whether it is open.
const issueStatusRead = `select status, closed_at is null from issues where key = $1`

// issueStatus is that read made through read: under the issue's owner lock for the check that
// decides (lockIssue, ownerStatus), and through the pool for the check a comment makes before
// its transaction opens, which reads exactly what the locked check will. It refuses nothing:
// each write that a closed issue refuses decides that from open. An issue ctx marks as one its
// request's caller does not read (hidesIssue) answers pgx.ErrNoRows, as a key no issue has, reading
// nothing.
func issueStatus(ctx context.Context, key string, read ownerRead) (string, bool, error) {
	if hidesIssue(ctx, key) {
		return "", false, pgx.ErrNoRows
	}
	var status string
	var open bool
	if err := read(ctx, store.IssueOwner(key), issueStatusRead, []any{key}, &status, &open); err != nil {
		return "", false, err
	}
	return status, open, nil
}

// closedWrite says, of one write that takes the owner's lock through ownerStatus, whether a
// closed issue takes it. A closed issue still takes a comment that is not a suggestion, a
// message, their deliveries and an agent's reply to one (takenWhenClosed); every other write that
// asks here -- an ask, a suggestion, an upload, a document edit and a named version (before the
// document service is called), a handoff, a review, an action on an existing comment -- is
// refusedWhenClosed. The writes that read the issue row for themselves never reach this and
// refuse on their own: a claim (issue_claim.go), a PATCH outside a closed issue's allow-list
// (issue_patch.go), a check result, which a closed issue takes for an after_merge or
// default_branch check (results.go), and a document rebuild with supplied markdown
// (artifact_rebuild.go), which the document service refuses with docs.ErrIssueClosed
// (docs/rebuild.go; writeHandlerError turns it into the same 409 ISSUE_CLOSED).
type closedWrite bool

const (
	takenWhenClosed   closedWrite = false
	refusedWhenClosed closedWrite = true
)

// errIssueClosed is the refusal of a write that a closed issue does not take.
var errIssueClosed error = errorf(apicode.IssueClosed, "issue is closed")

// refuseClosed is the one place the writes that take the owner's lock through ownerStatus refuse
// a closed owner: the locked checks (requireOpenOwnerStatus, lockCommentOwner, lockedComment) and
// the pooled pre-check a comment with mentions and an upload make before their transaction opens
// (refuseOwnerBeforeResolving) all decide here. It is not every closed-issue refusal the API
// makes: closedWrite names the writes that decide for themselves. open is what the owner's row
// read (ownerStatus, issueStatus): an issue is open until it closed, and a project document
// always is.
func refuseClosed(open bool, write closedWrite) error {
	if write == refusedWhenClosed && !open {
		return errIssueClosed
	}
	return nil
}

// namedVersionDiff is the diff a named version's event carries: from the version before it to it.
// Either may be the version this transaction has just queued (ledger), which the table holds only
// once Commit has run its insert, so each is taken from the ledger when it is that version, and
// read from the table otherwise (transactionVersionMarkdown). A previous version that stores no
// markdown - the file a document was before an upload made it one (storeArtifact), whose
// converting upload names its version when it carries a summary - is read as the empty text, so
// the diff is the whole of the named version.
func (s *server) namedVersionDiff(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, artifactID string, version model.Version) (*string, error) {
	if !version.Named || version.Number < 2 {
		return nil, nil
	}
	previous, found, err := transactionVersionMarkdown(ctx, tx, ledger, artifactID, version.Number-1)
	if err != nil {
		return nil, fmt.Errorf("load previous artifact version: %w", err)
	}
	if !found {
		return nil, nil
	}
	current, found, err := transactionVersionMarkdown(ctx, tx, ledger, artifactID, version.Number)
	if err == nil && !found {
		err = pgx.ErrNoRows
	}
	if err != nil {
		return nil, fmt.Errorf("load current artifact version: %w", err)
	}
	diff := text.UnifiedDiff(previous, current)
	return &diff, nil
}

// transactionVersionMarkdown is the markdown of version number of artifactID as tx sees it once its
// queue has run: the ledger's, when it is the version this transaction queued
// (docs.Ledger.PendingVersionMarkdown), else the stored row's text (versions.Text), the empty text
// for a stored file version, which holds no markdown. False when neither holds it.
func transactionVersionMarkdown(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, artifactID string, number int) (string, bool, error) {
	if markdown, pending := ledger.PendingVersionMarkdown(artifactID, number); pending {
		return markdown, true, nil
	}
	stored, err := versions.Text(ctx, tx, artifactID, number)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return stored.Text, err == nil, err
}
