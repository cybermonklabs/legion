package api

// route_callers_world_test.go is where TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit sends
// each mount's valid request: for each server setting (callerServer), a world of the reads, the
// read drive's seeded store (driveWorld.seed), whose values fill every GET row's drive, and worlds
// of the writes, each the route tour's server (routeTour), on which each write's request is made
// fresh. Each world holds every kind of caller's credential (capturedCallers), and every project
// in it is private and alice's, so a full member that no list names does not see the row a
// request names.

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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

// callerServer is a server setting the table has rows for: whether it mounts the test hooks
// (Deps.TestHooksEnabled). Every row a deployment mounts and both sockets are sent to a server
// with them off, and each test hook to a server with them on, the only one that mounts it.
type callerServer struct{ hooks bool }

var callerServers = []callerServer{{hooks: false}, {hooks: true}}

func callerSetting(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func (s callerServer) String() string { return "test hooks " + callerSetting(s.hooks) }

// callerIdentity is the sign-in of a world's server: a browser's session cookie
// (identity.CookieIdentity), else the test header the read drive's and the tour's own setups
// sign in with, which also holds a verified principal for one person (onePrincipalIdentity). A
// deployment runs one sign-in; this server takes both, so one world answers a cookie and the
// setups that made its rows. alice's browser holds a verified principal of her own
// (callerPrincipal), as a person signed in through an issuer does, so a route a verified browser
// alone may call admits her.
type callerIdentity struct {
	cookie identity.CookieIdentity
	header *onePrincipalIdentity
}

// callerPrincipal is alice's verified principal at a browser.
var callerPrincipal = auth.Principal{Issuer: "https://issuer.callers.example", Subject: "callers-subject-alice"}

func (i *callerIdentity) Login(r *http.Request) (string, error) {
	if auth.HasSessionCookie(r) {
		return i.cookie.Login(r)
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

// callerWorld is one world: its server, the broker it asks about a broker-issued token and the
// key every such token is bound to, and the credentials of the kinds of caller that need one
// made: the three people's cookies, alice's three personal tokens, the two service-account tokens
// and the cut of the read-only token that carries one. drive is the reads' world's seeded store,
// and tour the writes' world's tour; each world has one of them.
type callerWorld struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	served   *server
	broker   *ciphertokentest.StubBroker
	key      *brokerCaller
	cookies  map[string]*http.Cookie
	// personalTokens is alice's personal tokens, each minted for one set of scopes and one list
	// of projects (personalToken).
	personalTokens map[string]string
	// serviceListed is a verified service-account token whose subject
	// Deps.ProjectRepositoryReaders lists, and serviceUnlisted one whose subject it does not.
	serviceListed, serviceUnlisted string
	// cut is the database's clock once the world was made, which the read-only token with a cut
	// carries.
	cut string
	// session is the one session every request is made for, where its path names none.
	session string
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

// callerProjectRepositoryReaders is Deps.ProjectRepositoryReaders of every world: the subject of
// the secrets broker's workload, which reads a project's repositories.
var callerProjectRepositoryReaders = []string{projectRepositoryReader}

// newCallerReads is the reads' world of server: the read drive's server and seed (newDriveRig,
// driveWorld.seed) on a server of the setting, signing in by cookie too, verifying
// service-account tokens of service's, and with the agent stream and the secrets broker the
// conversation and credential reads read through, as the route tour's server has them.
func newCallerReads(t *testing.T, server callerServer, service *serviceTokenIssuer) *callerWorld {
	t.Helper()
	raw := storetest.Open(t)
	drive := &driveWorld{raw: raw, tracer: &poolStatements{}, github: &driveGitHub{}, values: map[string]string{}}
	githubBase := drive.github.serve(t)
	signIn := &callerIdentity{
		cookie: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: peoplestore.NewPgSessionStore(raw.Pool)},
		header: &onePrincipalIdentity{header: headerIdentity(raw), login: drivePerson, principal: drivePrincipal},
	}
	drive.rig = newBrokerTokenRigOn(t, testServerOptions{
		store:                    raw,
		testHooks:                server.hooks,
		searchItemsWorkerRuns:    true,
		app:                      &auth.AppConfig{ClientID: driveAppClientID, PEM: callerAppKey(t)},
		githubAPIBase:            githubBase,
		identity:                 signIn,
		githubOAuth:              githuboauth.New(driveAppClientID, driveAppClientSecret, githubBase, githubBase),
		envoyURL:                 driveListener(t, driveSessionsJSON, map[string][]string{driveSession: {"notifications.dispatch.issue." + driveProject + "-1.>", "notifications.dispatch.document." + driveProject + ".>"}}),
		mergeWindowRepos:         []string{driveWindowRepo},
		mergeWindowQueueCaps:     mergewindow.QueueCaps{driveWindowRepo: driveWindowCap},
		dashboardAssets:          holdingSourceMap(driveSourceMap),
		ciStamps:                 stampedCIStamps{},
		oidc:                     service.verifier(t),
		projectRepositoryReaders: callerProjectRepositoryReaders,
		agentStream:              agentstream.NewMemory(),
		agentSecretsURL:          newTourSecretsBroker(t).server.URL,
		listenerRosterUncached:   true,
		logger:                   callerQuiet,
		documentLogger:           callerQuiet,
	})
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
	world := &callerWorld{
		handler: drive.rig.handler, database: raw, deps: drive.rig.deps, served: drive.rig.served,
		broker: drive.rig.broker, key: drive.caller, session: driveSession, drive: drive,
	}
	world.equip(t, service)
	return world
}

// newCallerWrites is the writes' world of server: the route tour's server (newRouteTour) on a
// server of the setting, signing in by cookie too, and verifying service-account tokens of
// service's, which its project repositories reader's token is minted by.
func newCallerWrites(t *testing.T, server callerServer, service *serviceTokenIssuer) *callerWorld {
	t.Helper()
	database := storetest.Open(t)
	fakeURL, listener := newFakeListener(t, nil, nil)
	listenerURL := tourDeliveryListener(t, fakeURL)
	github := &tourGitHub{answers: map[string]http.HandlerFunc{}}
	githubURL := githubtest.Server(t, githubtest.Spec{Handle: github.serve})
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
		header: &onePrincipalIdentity{header: headerIdentity(database), login: tourPrincipalLogin, principal: tourPrincipal},
	}
	handler, traced, deps, served := newRegisteredTestServer(t, testServerOptions{
		store:                    database,
		testHooks:                server.hooks,
		envoyURL:                 listenerURL,
		app:                      &auth.AppConfig{ClientID: "Iv1.tour", PEM: callerAppKey(t)},
		githubAPIBase:            githubURL,
		agentSecretsURL:          secrets.server.URL,
		brokerTokens:             stubBrokerTokens(t, brokerTokens),
		oidc:                     service.verifier(t),
		projectRepositoryReaders: callerProjectRepositoryReaders,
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
		handler: handler, database: traced, deps: deps, served: served,
		broker: brokerTokens, key: newBrokerCaller(t), session: tourSession, tour: tour,
	}
	world.equip(t, service)
	return world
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

// equip makes the credentials of the world's callers once its rows are seeded: the other
// project, the restricted member on its list and the outsider on none, each person's cookie,
// the two service-account tokens, every project private and alice's, and then the cut; and the
// listener a socket's upgrade is dialed on, which lives as long as the world.
func (w *callerWorld) equip(t *testing.T, service *serviceTokenIssuer) {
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
	w.serviceListed = service.Mint(t, service.signing, service.Claims(projectRepositoryReader, serviceTokenAudience))
	w.serviceUnlisted = service.mint(t, serviceTokenAudience)
	w.privatize(t)
	w.cut = databaseCut(t, w.database).String()
}

// privatize makes every project of the world that is not private private and alice's, as the
// sight fixture makes HIDDEN (sightFixtureOn), and answers the projects it made private.
func (w *callerWorld) privatize(t *testing.T) []string {
	t.Helper()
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
// it names, and the session its path names.
type callerTarget struct {
	project  string
	projects []string
	session  string
}

// sessionToken is a broker token of session acting for alice under scope, with the named project
// scope projects, bound to the world's key, said to the world's broker once.
func (w *callerWorld) sessionToken(session, scope string, projects []string) string {
	return w.says(ciphertoken.Introspection{
		Active: true, Session: session, Person: "alice", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: projects,
		Scope: scope, ExpiresAt: time.Now().Add(pastTheRun).Unix(), ClientID: ciphertoken.ExchangeClientID, Thumbprint: w.key.jkt,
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

// personalToken is alice's personal token holding scopes and listing projects, minted once for
// each set and list.
func (w *callerWorld) personalToken(t *testing.T, projects []string, scopes ...string) string {
	t.Helper()
	name := strings.Join(scopes, " ") + "|" + strings.Join(projects, " ")
	if token, minted := w.personalTokens[name]; minted {
		return token
	}
	token := personalTokenOwnedBy(t, w.database, "alice", scopes...)
	hash := sha256.Sum256([]byte(token))
	if _, err := w.database.Pool.Exec(context.Background(), `update agent_tokens set projects = $2 where token_hash = $1`,
		hash[:], projects); err != nil {
		t.Fatalf("list %v on alice's personal token: %v", projects, err)
	}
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
