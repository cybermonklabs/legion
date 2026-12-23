package api

// route_callers_world_test.go is where TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit sends
// each mount's valid request: for each server setting (callerServer), a world of the reads, the
// read drive's seeded store (driveWorld.seed), whose values fill every GET row's drive, and worlds
// of the writes, each the route tour's server (routeTour), on which each write's request is made
// fresh. Each world holds every kind of caller's credential (capturedCallers), and every project in
// it is private and alice's, so a full member that no list names does not see the row a request
// names, but in the world of a server whose projects are public (callerServer.public), where every
// project is public, so every full member sees its rows. Each world's server signs a person in by
// cookie or behind an Identity-Aware Proxy (callerIAP), and holds the state a valid request of a
// mount the drive and the tour leave unanswered needs: a document service with its test hooks on
// where the server mounts them (callerHookedDocuments), a session that answers a probe of its
// conversation's history, and GitHub answers for the merge window's repository, an architecture
// source and a CI job's run (callerReadsGitHub, callerWritesGitHub).

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The people, the project and the session of every world beside alice, who owns each project:
// callerRestricted is a restricted member whom callerOtherProject's list names, and
// callerOutsider a full member whom no list names. callerOtherSession is a session no request
// names.
const (
	callerRestricted   = "restricted@example.com"
	callerOutsider     = "outsider@example.com"
	callerOtherProject = "OTHER"
	callerOtherSession = "ses_caller_other0001"
)

// callerArchRepo is the architecture source the writes' world's GitHub answers whole
// (callerWritesGitHub): archFiles at shaArch, the head of its branch main.
const callerArchRepo = "callers/arch"

// callerServer is a server setting the table has rows for: whether it mounts the test hooks
// (Deps.TestHooksEnabled), whether issue creation needs person or issue-create
// (Deps.IssueCreateScope), and whether its world leaves its projects public rather than making
// each private and alice's (callerWorld.privatize). Every row a deployment mounts and both sockets
// are sent to a server with all three off, and again to one whose projects are public, where a
// caller that sees no private project reaches the rule and the handler behind the project check;
// each test hook to a server with the test hooks on, the only one that mounts it; and the two
// issue-create mounts to a server with the scope on too.
type callerServer struct{ hooks, issueCreateScope, public bool }

var callerServers = []callerServer{{}, {hooks: true}, {issueCreateScope: true}, {public: true}}

func callerSetting(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// issueCreateScopeSetting is the server's issue-create scope as a row of the table names it: "on",
// and "" where it is off, which the table leaves out of a row.
func (s callerServer) issueCreateScopeSetting() string {
	if s.issueCreateScope {
		return "on"
	}
	return ""
}

// projectsSetting is the server's projects as a row of the table names them: "public", and ""
// where its world makes them private, which the table leaves out of a row.
func (s callerServer) projectsSetting() string {
	if s.public {
		return "public"
	}
	return ""
}

// sends is whether the server is sent mount: one it mounts, and with the scope on only a mount
// whose answer the scope decides.
func (s callerServer) sends(mount callerMount) bool {
	return mount.hook == s.hooks && (!s.issueCreateScope || slices.Contains(callerIssueCreateMounts, mount.name()))
}

func (s callerServer) String() string {
	text := "test hooks " + callerSetting(s.hooks)
	if s.issueCreateScope {
		text += ", issue-create scope on"
	}
	if s.public {
		text += ", projects public"
	}
	return text
}

// callerIdentity is the sign-in of a world's server: a browser's session cookie
// (identity.CookieIdentity), else an Identity-Aware Proxy assertion (identity.IAPIdentity), else
// the test header the read drive's and the tour's own setups sign in with, which also holds a
// verified principal for one person (onePrincipalIdentity). A deployment runs one sign-in; this
// server takes all three, so one world answers both forms of a person at a browser and the setups
// that made its rows. alice's browser holds a verified principal of her own (callerPrincipal),
// as a person signed in through an issuer does, so a route a verified browser alone may call
// admits her.
type callerIdentity struct {
	cookie identity.CookieIdentity
	iap    identity.IAPIdentity
	header *onePrincipalIdentity
}

// callerPrincipal is alice's verified principal at a browser.
var callerPrincipal = auth.Principal{Issuer: "https://issuer.callers.example", Subject: "callers-subject-alice"}

func (i *callerIdentity) Login(r *http.Request) (string, error) {
	switch {
	case auth.HasSessionCookie(r):
		return i.cookie.Login(r)
	case identity.HasIAPAssertion(r):
		return i.iap.Login(r)
	}
	return i.header.Login(r)
}

func (i *callerIdentity) Principal(r *http.Request, email string) (auth.Principal, bool, error) {
	if email == "alice" {
		return callerPrincipal, true, nil
	}
	return i.header.Principal(r, email)
}

var _ identity.PrincipalIdentity = (*callerIdentity)(nil)

// callerIAPAudience is the audience the worlds' Identity-Aware Proxy signs its assertions for.
const callerIAPAudience = "/projects/123456789012/global/backendServices/7328"

// callerIAPEmail is the address an assertion of the worlds' Identity-Aware Proxy names alice by.
const callerIAPEmail = "alice@example.com"

// callerIAP is the Identity-Aware Proxy every world's server sits behind beside its cookie: a key
// set served on this machine in IAP's place, so no test calls Google, and the verifier of the
// assertions it signs.
type callerIAP struct {
	keys     *oidctest.Issuer
	signing  *oidctest.Key
	verifier *oidc.IAPVerifier
}

func newCallerIAP(t *testing.T) *callerIAP {
	t.Helper()
	keys := oidctest.New(t)
	signing := oidctest.NewES256Key(t, "callers-iap-key")
	keys.Publish(signing)
	return &callerIAP{keys: keys, signing: signing, verifier: oidc.NewIAPVerifier(callerIAPAudience, oidc.NewKeysAt(keys.URL()+"/keys"))}
}

// identity is the sign-in behind the proxy of a world on database, which records the people it
// admits there.
func (iap *callerIAP) identity(database *store.Store) identity.IAPIdentity {
	return identity.IAPIdentity{
		Verifier: iap.verifier,
		Rule:     callerIAPRule{identity.DomainRule{Domain: "example.com"}},
		People:   peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil),
	}
}

// assertion is an assertion the proxy signed for alice, live past the run.
func (iap *callerIAP) assertion(t *testing.T) string {
	t.Helper()
	now := time.Now()
	return iap.keys.Mint(t, iap.signing, map[string]any{
		"iss": oidc.IAPIssuer, "aud": callerIAPAudience, "sub": "accounts.google.com:118000000000000007328",
		"email": callerIAPEmail, "hd": "example.com", "iat": now.Unix(), "exp": now.Add(pastTheRun).Unix(),
	})
}

// callerIAPRule is the rule the worlds' proxy signs people in under: example.com's, as a
// deployment behind IAP admits them, with callerIAPEmail signed in as alice, the login every
// world's rows are alice's under.
type callerIAPRule struct{ identity.DomainRule }

func (rule callerIAPRule) Person(claims oidc.Claims) (string, error) {
	email, err := rule.DomainRule.Person(claims)
	if err == nil && email == callerIAPEmail {
		return "alice", nil
	}
	return email, err
}

// callerWorld is one world: its server, the broker it asks about a broker-issued token and the
// key every such token is bound to, and the credentials of the kinds of caller that need one
// made: the three people's cookies, alice's personal tokens, alice's assertion behind the proxy,
// the two service-account tokens and the cut of the read-only token that carries one. drive is
// the reads' world's seeded store, and tour the writes' world's tour; each world has one of them.
type callerWorld struct {
	server   callerServer
	handler  http.Handler
	database *store.Store
	deps     Deps
	served   *server
	broker   *ciphertokentest.StubBroker
	key      *brokerCaller
	cookies  map[string]*http.Cookie
	// personalTokens is alice's personal tokens, each minted for one set of scopes (personalToken).
	personalTokens map[string]string
	// iapAssertion is the assertion the proxy signed for alice.
	iapAssertion string
	// serviceListed is a verified service-account token whose subject
	// Deps.ProjectRepositoryReaders, Deps.AccessAccounts and Deps.SessionMoveConsumers list, and
	// serviceUnlisted one whose subject they do not.
	serviceListed, serviceUnlisted string
	// cut is the database's clock once the world was made, which the read-only token with a cut
	// carries.
	cut string
	// session is the one session every request is made for, where its path names none.
	session string
	// claimed is each project a public world's builds have already answered as made
	// (privatize).
	claimed map[string]bool
	// said is each broker token said to the broker, so a token is said once: the verifier keeps a
	// broker's answer for a while (ciphertoken's answerCache), so a token whose answer changed
	// would be answered as before.
	said  map[string]bool
	drive *driveWorld
	tour  *routeTour
	// listener serves the world's handler to a socket's upgrade, for as long as the world lives.
	listener *httptest.Server
}

// callerQuiet is the logger of each world's server and document service: the test sends some ten
// thousand requests, and each would write its access-log line to the run's output. Each world also
// reads the listener's session list afresh at each request (listenerRosterUncached), so no answer
// depends on how long ago a request before it stored one (routeRosterTTL).
var callerQuiet = slog.New(slog.DiscardHandler)

// callerProjectRepositoryReaders is Deps.ProjectRepositoryReaders, Deps.AccessAccounts and
// Deps.SessionMoveConsumers of every world: the subject of the secrets broker's workload, which reads
// a project's repositories and the access answers, standing in for a session move's watch too.
var callerProjectRepositoryReaders = []ServiceSubject{{Subject: projectRepositoryReader}}

// callerAdmins is Deps.Admins of every world: alice, the person every world's callers act for,
// whom the members' routes admit through her own sign-in alone.
var callerAdmins = []string{"alice"}

// callerRosterService is the read-only broker service callerExclusionRosterReaders, the
// Deps.ExclusionRosterReaders of every world, lists as the reader of the exclusion roster of the
// reads' seeded project, whose broker token the roster-reader caller presents.
const callerRosterService = "roster-reader"

var callerExclusionRosterReaders = map[string]string{driveProject: callerRosterService}

// newCallerReads is the reads' world of server: the read drive's server and seed (newDriveRig,
// driveWorld.seed) on a server of the setting, signing in by cookie and behind iap too, verifying
// service-account tokens of service's, and with the agent stream and the secrets broker the
// conversation and credential reads read through, as the route tour's server has them. The
// planner's session answers a probe of its conversation's history with an empty page, so the
// history read relays an answer.
func newCallerReads(t *testing.T, server callerServer, service *serviceTokenIssuer, iap *callerIAP) *callerWorld {
	t.Helper()
	raw := storetest.Open(t)
	drive := &driveWorld{raw: raw, tracer: &poolStatements{}, github: &driveGitHub{}, values: map[string]string{}}
	githubBase := drive.github.serve(t)
	signIn := &callerIdentity{
		cookie: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: peoplestore.NewPgSessionStore(raw.Pool)},
		iap:    iap.identity(raw),
		header: &onePrincipalIdentity{header: headerIdentity(raw), login: drivePerson, principal: drivePrincipal},
	}
	stream := agentstream.NewMemory()
	stream.SetHistory(plannerSessionID, contracts.AgentStreamHistoryProbe, agentstream.Frame(fmt.Sprintf(
		`{"v":%d,"kind":"history","session_id":%q,"frames":[]}`, contracts.AgentStreamProtocol, plannerSessionID)))
	drive.rig = newBrokerTokenRigOn(t, testServerOptions{
		store:                    raw,
		testHooks:                server.hooks,
		issueCreateScope:         server.issueCreateScope,
		searchItemsWorkerRuns:    true,
		app:                      &auth.AppConfig{ClientID: driveAppClientID, PEM: callerAppKey(t)},
		githubAPIBase:            callerReadsGitHub(t, githubBase),
		identity:                 signIn,
		githubOAuth:              githuboauth.New(driveAppClientID, driveAppClientSecret, githubBase, githubBase),
		envoyURL:                 driveListener(t, driveSessionsJSON, map[string][]string{driveSession: {"notifications.dispatch.issue." + driveProject + "-1.>", "notifications.dispatch.document." + driveProject + ".>"}}),
		mergeWindowRepos:         []string{driveWindowRepo},
		mergeWindowQueueCaps:     mergewindow.QueueCaps{driveWindowRepo: driveWindowCap},
		dashboardAssets:          holdingSourceMap(driveSourceMap),
		ciStamps:                 stampedCIStamps{},
		oidc:                     service.verifier(t),
		projectRepositoryReaders: callerProjectRepositoryReaders,
		accessAccounts:           callerProjectRepositoryReaders,
		sessionMoveConsumers:     callerProjectRepositoryReaders,
		admins:                   callerAdmins,
		exclusionRosterReaders:   callerExclusionRosterReaders,
		agentStream:              stream,
		agentSecretsURL:          newTourSecretsBroker(t).server.URL,
		listenerRosterUncached:   true,
		logger:                   callerQuiet,
		documentLogger:           callerQuiet,
	})
	if server.hooks {
		callerHookedDocuments(t, drive.rig.served, &drive.rig.deps, raw)
	}
	drive.caller = newBrokerCaller(t)
	seedPeople(t, raw, drivePerson)
	drive.mintTokens(t)
	drive.seed(t)
	awaitSettledDocuments(t, raw)
	fillCoverageCounts(t, raw)
	drainSearchItems(t, t.Context(), raw)
	// A definition of alice's own: a definition is read by its person alone, and the seed's is P's.
	var definition string
	if err := raw.Pool.QueryRow(context.Background(), `
		insert into definitions (id, person, ask_id, project, words, inputs, definitions, calls)
		values (gen_random_uuid(), 'alice', $1::uuid, $2, '{cut}', '{text}', '[]', '[]') returning id::text`,
		drive.values["ask"], driveProject).Scan(&definition); err != nil {
		t.Fatalf("seed alice's definition: %v", err)
	}
	drive.values["definition"] = definition
	// A command-bar run of alice's own, stopped, as the seed's is P's: a run is read by its person
	// alone.
	drive.values["goingRun"] = stoppedGoingRun(t, drive.rig.handler, personalTokenOwnedBy(t, raw, "alice", model.ScopePerson))
	seedGoingPlan(t, raw, drive.values["goingRun"], drive.values["issue"])
	if server.hooks {
		// The read of a live write's pause waits for a write to park at a pause armed on the spec,
		// which only the world's hooks read, and answers that none did once its wait is out.
		pause := "/api/v1/artifacts/" + drive.values["spec"] + "/_test/live-write-pauses/after-commit"
		if armed := dispatchRequest(t, drive.rig.handler, http.MethodPut, pause, nil, "alice"); armed.Code != http.StatusNoContent {
			t.Fatalf("arm the pause %s: status=%d body=%s", pause, armed.Code, cutBody(armed.Body.String()))
		}
	}
	world := &callerWorld{
		server: server, handler: drive.rig.handler, database: raw, deps: drive.rig.deps, served: drive.rig.served,
		broker: drive.rig.broker, key: drive.caller, session: driveSession, drive: drive,
	}
	world.equip(t, service, iap)
	return world
}

// stoppedGoingRun starts a command-bar run through handler with token, a personal token holding
// person, and stops it, and answers the run's id. A run's grant is its person's own sign-in or
// personal token (goingGrantOf), and no rig's sign-in is an identity a grant names. The run is
// stopped so that a read of its frames sends the run's ending and closes, as no worker of a rig
// takes a queued run.
func stoppedGoingRun(t *testing.T, handler http.Handler, token string) string {
	t.Helper()
	send := func(method, target string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, brokerRequest(t, method, target, body, "Bearer "+token, ""))
		if response.Code != want {
			t.Fatalf("seed %s %s with the personal token: status=%d body=%s, want %d", method, target, response.Code, cutBody(response.Body.String()), want)
		}
		return response
	}
	run := idOf(t, "command-bar run", send(http.MethodPost, "/api/v2/going-runs", map[string]any{"words": "What does the drive read?"}, http.StatusCreated))
	send(http.MethodPut, "/api/v2/going-runs/"+run+"/state", map[string]any{"state": "stopped"}, http.StatusOK)
	return run
}

// newCallerWrites is the writes' world of server: the route tour's server (newRouteTour) on a
// server of the setting, signing in by cookie and behind iap too, verifying service-account
// tokens of service's, which its project repositories reader's token is minted by, and reading
// GitHub through callerWritesGitHub.
func newCallerWrites(t *testing.T, server callerServer, service *serviceTokenIssuer, iap *callerIAP) *callerWorld {
	t.Helper()
	database := storetest.Open(t)
	fakeURL, listener := newFakeListener(t, nil, nil)
	listenerURL := tourDeliveryListener(t, fakeURL)
	github := &tourGitHub{answers: map[string]http.HandlerFunc{}}
	githubURL := callerWritesGitHub(t, github)
	secrets := newTourSecretsBroker(t)
	brokerTokens := ciphertokentest.NewStubBroker(t)
	stand := modeltest.New(t,
		modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: `{"body":"Which way does the tour go?","options":[],"multiple":false}`}},
		modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"tour","meaning":"The way the tour goes.","links":[]}]}`}},
	)
	agentStream := agentstream.NewMemory()
	agentStream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	statements := &statementCounter{}
	signIn := &callerIdentity{
		cookie: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: peoplestore.NewPgSessionStore(database.Pool)},
		iap:    iap.identity(database),
		header: &onePrincipalIdentity{header: headerIdentity(database), login: tourPrincipalLogin, principal: tourPrincipal},
	}
	handler, traced, deps, served := newRegisteredTestServer(t, testServerOptions{
		store:                    database,
		testHooks:                server.hooks,
		issueCreateScope:         server.issueCreateScope,
		envoyURL:                 listenerURL,
		app:                      &auth.AppConfig{ClientID: "Iv1.tour", PEM: callerAppKey(t)},
		githubAPIBase:            githubURL,
		agentSecretsURL:          secrets.server.URL,
		brokerTokens:             stubBrokerTokens(t, brokerTokens),
		oidc:                     service.verifier(t),
		projectRepositoryReaders: callerProjectRepositoryReaders,
		accessAccounts:           callerProjectRepositoryReaders,
		sessionMoveConsumers:     callerProjectRepositoryReaders,
		admins:                   callerAdmins,
		exclusionRosterReaders:   callerExclusionRosterReaders,
		listenerRosterUncached:   true,
		logger:                   callerQuiet,
		documentLogger:           callerQuiet,
		agentStream:              agentStream,
		rewriteDefine:            NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
		dashboardAssets:          holdingSourceMap(tourSourceMap),
		identity:                 signIn,
		tracer:                   statements,
		ciStamps:                 stampedCIStamps{},
	})
	if server.hooks {
		callerHookedDocuments(t, served, &deps, database)
	}
	routes := map[string]apiRoute{}
	for _, route := range served.routes() {
		if route.v2Bound() {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	tour := &routeTour{
		handler: handler, database: traced, served: served, routes: routes,
		listener: listener, github: github, secrets: secrets, brokerTokens: brokerTokens,
		serviceTokens:  service,
		agentStream:    agentStream,
		personToken:    personalTokenOwnedBy(t, traced, "alice", model.ScopePerson),
		scopelessToken: personalTokenOwnedBy(t, traced, "alice"),
		rewriteModel:   stand,
		statements:     statements,
	}
	world := &callerWorld{
		server: server, handler: handler, database: traced, deps: deps, served: served,
		broker: brokerTokens, key: newBrokerCaller(t), session: tourSession, tour: tour,
	}
	world.equip(t, service, iap)
	return world
}

// callerHookedDocuments puts a document service with its own test hooks on (docs.Deps.TestHooks)
// in the place of the one served's server was built with, before any request reaches either,
// and runs its task progress worker, which the task progress hooks steer: the server's test hooks
// answer 404 TEST_HOOKS_OFF on a document service that carries none. The service is otherwise
// the one the server was built with: the test server's settle delay, origins and quiet logger.
func callerHookedDocuments(t *testing.T, served *server, deps *Deps, database *store.Store) {
	t.Helper()
	service := docs.New(docs.Deps{
		Store: database, Events: deps.Events, Settle: 20 * time.Millisecond, Origins: text.ServerOrigins(testServerURL, nil, nil),
		Logger: callerQuiet, TestHooks: true,
	})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		service.RunTaskProgressReconciliation(ctx, nil, nil)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-stopped
		if err := docstest.Shutdown(t, testwait.Context(t), service); err != nil {
			t.Errorf("shut the hooked document service down: %v", err)
		}
	})
	served.deps.Docs = service
	deps.Docs = service
}

// callerGitHubJSON answers body as GitHub's JSON.
func callerGitHubJSON(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}
}

// callerReadsGitHub is the reads' world's GitHub: the read drive's at drive (driveGitHub), and
// beside it the merge window's repository (driveWindowRepo), which the App is installed on and
// whose workflows list no run, so the merge bot's shadow read of a day reads GitHub whole.
func callerReadsGitHub(t *testing.T, drive string) string {
	t.Helper()
	base, err := url.Parse(drive)
	if err != nil {
		t.Fatalf("read the drive's GitHub address %q: %v", drive, err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/"+driveWindowRepo+"/installation",
		callerGitHubJSON(`{"id":77,"app_slug":"dispatch-test","permissions":{"actions":"read","contents":"read"}}`))
	mux.HandleFunc("GET /repos/"+driveWindowRepo+"/actions/", callerGitHubJSON(`{"total_count":0,"workflow_runs":[]}`))
	mux.Handle("/", httputil.NewSingleHostReverseProxy(base))
	return githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
}

// callerWritesGitHub is the writes' world's GitHub: the tour's (tourGitHub), and beside it two
// repositories a write the tour's GitHub cannot answer reads whole. callerArchRepo is an
// architecture source holding archFiles at shaArch, which a save proves and a sync of that one
// source reads, as fakeGitHubApp answers it; specResultsRepository is the repository of a CI
// job's run, whose check run, spec files and workflow file specGitHub answers, as the results
// route reads them. fakeGitHubApp mints every installation token too, a ghs_fake_ token its
// repository read holds callerArchRepo's to: the server keeps the first token it mints, and a
// tour step that tells the tour's GitHub to mint another could otherwise be the first.
func callerWritesGitHub(t *testing.T, tour *tourGitHub) string {
	t.Helper()
	results := &specGitHub{
		checkRuns: map[int64]specCheckRunAnswer{specResultsCheckRun: {name: "go-checks", headSHA: specResultsCommit}},
		files:     map[string]map[string]string{specResultsCommit: specResultsFiles},
		workflows: map[string]map[string]string{specResultsCommit: {specResultsWorkflowPath: specResultsWorkflow}},
	}
	resultsBase, err := url.Parse(results.serve(t))
	if err != nil {
		t.Fatalf("read the results repository's GitHub address: %v", err)
	}
	arch := (&fakeGitHubApp{
		installations: map[string]string{callerArchRepo: "read"},
		repos:         map[string]*fakeArchitectureRepo{callerArchRepo: {commit: shaArch, files: archFiles()}},
	}).handler(t)
	mux := http.NewServeMux()
	mux.Handle("/repos/"+specResultsRepository+"/", httputil.NewSingleHostReverseProxy(resultsBase))
	mux.Handle("POST /app/installations/{id}/access_tokens", arch)
	mux.Handle("/repos/"+callerArchRepo, arch)
	mux.Handle("/repos/"+callerArchRepo+"/", arch)
	mux.HandleFunc("/", tour.serve)
	return githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
}

// callerAppKey is a GitHub App's private key, as PEM, for a world's server to read GitHub as.
func callerAppKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate the GitHub App's key: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

// equip makes the credentials of the world's callers once its rows are seeded: the other project,
// the restricted member on its list and the outsider on none, each person's cookie, alice's
// assertion behind iap, the two service-account tokens, every project private and alice's but in a
// world whose projects are public (privatize), and then the cut; and the listener a socket's
// upgrade is dialed on, which lives as long as the world.
func (w *callerWorld) equip(t *testing.T, service *serviceTokenIssuer, iap *callerIAP) {
	t.Helper()
	w.said, w.personalTokens = map[string]bool{}, map[string]string{}
	w.listener = httptest.NewServer(w.handler)
	testcleanup.Add(t, w.listener.Close)
	if created := dispatchRequest(t, w.handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": callerOtherProject, "name": "The other project",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create %s: status=%d body=%s", callerOtherProject, created.Code, cutBody(created.Body.String()))
	}
	seedMember(t, w.database, w.deps, callerRestricted, "restricted", callerOtherProject)
	seedMember(t, w.database, w.deps, callerOutsider, "full", "")
	sessions := peoplestore.NewPgSessionStore(w.database.Pool)
	w.cookies = map[string]*http.Cookie{}
	for _, login := range []string{"alice", callerRestricted, callerOutsider} {
		generation, err := sessions.EnsureSession(context.Background(), login)
		if err != nil {
			t.Fatalf("start %s's browser session: %v", login, err)
		}
		cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, testSigningKey, false))
		if err != nil {
			t.Fatalf("parse %s's session cookie: %v", login, err)
		}
		w.cookies[login] = cookie
	}
	w.iapAssertion = iap.assertion(t)
	w.serviceListed = service.Mint(t, service.signing, service.Claims(projectRepositoryReader, serviceTokenAudience))
	w.serviceUnlisted = service.mint(t, serviceTokenAudience)
	w.privatize(t)
	w.cut = databaseCut(t, w.database).String()
}

// privatize makes every project of the world that is not private private and alice's, as the
// sight fixture makes HIDDEN (sightFixtureOn), and answers the projects it made private. A world
// whose projects are public leaves each as it is and answers the projects made since it last
// answered.
func (w *callerWorld) privatize(t *testing.T) []string {
	t.Helper()
	if w.server.public {
		if w.claimed == nil {
			w.claimed = map[string]bool{}
		}
		var made []string
		for _, key := range w.strings(t, `select key from projects order by key`) {
			if !w.claimed[key] {
				w.claimed[key] = true
				made = append(made, key)
			}
		}
		return made
	}
	ctx := context.Background()
	keys := w.strings(t, `select key from projects where visibility <> $1 order by key`, model.ProjectPrivate)
	by := model.Actor{Kind: "user", ID: "alice"}
	for _, key := range keys {
		accessWrite(t, w.database, "make "+key+" private", func(tx pgx.Tx) error {
			if _, _, err := access.SetOwner(ctx, tx, w.deps.Events, key, "alice", by); err != nil {
				return err
			}
			_, _, err := access.SetVisibility(ctx, tx, w.deps.Events, key, model.ProjectPrivate, by)
			return err
		})
	}
	return keys
}

// strings is each text value statement answers, in order.
func (w *callerWorld) strings(t *testing.T, statement string, args ...any) []string {
	t.Helper()
	rows, err := w.database.Pool.Query(context.Background(), statement, args...)
	if err != nil {
		t.Fatalf("read (%s): %v", statement, err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read (%s): %v", statement, err)
	}
	return values
}

// callerTarget is what the callers that name projects or a session name for one request: the
// project it is made in, the projects a caller that lists projects lists, which hold every row
// it names, the session its path names, and whether its route needs the person scope of every
// caller (callerMount.needsPerson).
type callerTarget struct {
	project  string
	projects []string
	session  string
	person   bool
}

// sessionToken is a broker token of session acting for alice under scope, with the named project
// scope projects, bound to the world's key, said to the world's broker once.
func (w *callerWorld) sessionToken(session, scope string, projects []string) string {
	return w.says(ciphertoken.Introspection{
		Active: true, Session: session, Person: "alice", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: projects,
		Scope: scope, ExpiresAt: time.Now().Add(pastTheRun).Unix(), ClientID: ciphertoken.ExchangeClientID, Thumbprint: w.key.jkt,
	})
}

// sessionCaller is the broker token of session for target in a shape the broker mints: acting for
// alice under the project scope person, listing target's projects, on a route that needs the
// person scope, which only such a token of a session holds; and elsewhere named for target's one
// project, since the broker names one project at most in a named token, which holds no scope.
func (w *callerWorld) sessionCaller(session string, target callerTarget) string {
	if !target.person {
		return w.sessionToken(session, "dispatch.write", []string{target.project})
	}
	return w.says(ciphertoken.Introspection{
		Active: true, Session: session, Person: "alice", ProjectScope: ciphertoken.ProjectScopePerson, Projects: target.projects,
		Scope: "dispatch.write", ExpiresAt: time.Now().Add(pastTheRun).Unix(), ClientID: ciphertoken.ExchangeClientID, Thumbprint: w.key.jkt,
	})
}

// says says answer to the world's broker, under a token named by the answer's content but its
// expiry, and answers the token: two requests that need the same answer present one token, and
// one that needs another presents another, which no answer the verifier keeps stands in for.
func (w *callerWorld) says(answer ciphertoken.Introspection) string {
	named := answer
	named.ExpiresAt = 0
	encoded, err := json.Marshal(named)
	if err != nil {
		panic("encode a broker answer: " + err.Error())
	}
	sum := sha256.Sum256(encoded)
	token := "caller-token-" + hex.EncodeToString(sum[:12])
	if !w.said[token] {
		w.broker.Says(token, answer)
		w.said[token] = true
	}
	return token
}

// personalToken is alice's personal token holding scopes, minted once for each set.
func (w *callerWorld) personalToken(t *testing.T, scopes ...string) string {
	t.Helper()
	name := strings.Join(scopes, " ")
	if token, minted := w.personalTokens[name]; minted {
		return token
	}
	token := personalTokenOwnedBy(t, w.database, "alice", scopes...)
	w.personalTokens[name] = token
	return token
}

// brokered is send presented under DPoP with token, with a fresh proof of the world's key.
func (w *callerWorld) brokered(t *testing.T, send callerSend, token string) *http.Request {
	t.Helper()
	signed := w.key.caller.Signed(t, send.method, testServerURL+send.target, token)
	return send.request(t, signed.Header.Get("Authorization"), signed.Header.Get("DPoP"))
}

// latestProject is the project the world made last, by the time it was made, and the read
// drive's project in the reads' world, whose seed made every project it holds at once.
func (w *callerWorld) latestProject(t *testing.T) string {
	t.Helper()
	if w.drive != nil {
		return driveProject
	}
	made := w.strings(t, `select key from projects where key <> $1 order by created_at desc, key desc limit 1`, callerOtherProject)
	if len(made) == 0 {
		return callerOtherProject
	}
	return made[0]
}

// projectsOf is the projects every row of the reads' world is in, and nil in the writes' world,
// whose requests each name the projects their build made.
func (w *callerWorld) projectsOf(t *testing.T) []string {
	t.Helper()
	if w.drive == nil {
		return nil
	}
	return slices.DeleteFunc(w.strings(t, `select key from projects order by key`), func(key string) bool { return key == callerOtherProject })
}

// seedGoingPlan stores a plan of the command-bar run run, of one row that retitles issue, which no
// worker of a test server proposes, so the read of a run's plan has one to answer. Its proposed
// title is never applied.
func seedGoingPlan(t *testing.T, database *store.Store, run, issue string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `
		with saved as (
			insert into going_plans (run_id, plan, step, state, summary, version, proposal)
			values ($1::uuid, 1, 1, 'waiting', 'A seeded plan', 'seeded', '{}')
			returning run_id, plan
		)
		insert into going_plan_rows (run_id, plan, row, change, needs, state, shown)
		select run_id, plan, 0,
			json_build_object('tool', 'dispatch_issue_update', 'class', 'field',
				'arguments', json_build_object('issue', $2::text, 'title', 'A proposed title')),
			'{}', 'waiting', json_build_object('item', $2::text, 'issue', $2::text)
		from saved`, run, issue)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed a plan of the run %s: %v (%v)", run, tag, err)
	}
}
