package api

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
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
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

const (
	callerRestricted   = "restricted@example.com"
	callerOutsider     = "outsider@example.com"
	callerOtherProject = "OTHER"
	callerUsedProject  = "USED"
	callerUsedSession  = "ses_caller_used0001"
	callerOtherSession = "ses_caller_other0001"
)

const callerArchRepo = "callers/arch"

// A callerServer that is released serves what a release leaves in production: row rules off, no limited member, a hub
// without the bucket of the privacy answer, and a secrets broker that sends no session use.
type callerServer struct{ hooks, issueCreateScope, public, released bool }

var callerServers = []callerServer{{}, {hooks: true}, {issueCreateScope: true}, {public: true}}

func callerSetting(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func (s callerServer) issueCreateScopeSetting() string {
	if s.issueCreateScope {
		return "on"
	}
	return ""
}

func (s callerServer) projectsSetting() string {
	if s.public {
		return "public"
	}
	return ""
}

func (s callerServer) sends(mount callerMount) bool {
	return mount.hook == s.hooks && (!s.issueCreateScope || slices.Contains(callerIssueCreateMounts, mount.name()) ||
		mount.name() == "POST /api/v2/projects/{key}/legion-outages")
}

func (s callerServer) String() string {
	text := "test hooks " + callerSetting(s.hooks)
	if s.issueCreateScope {
		text += ", issue-create scope on"
	}
	if s.public {
		text += ", projects public"
	}
	if s.released {
		text += ", as released"
	}
	return text
}

func (s callerServer) hub(t *testing.T) *privacyanswer.Guard {
	t.Helper()
	if !s.released {
		return nil
	}
	return atHub(t, hubWithoutBucket).privacyAnswer
}

type callerIdentity struct {
	cookie identity.CookieIdentity
	iap    identity.IAPIdentity
	header *onePrincipalIdentity
}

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

const callerIAPAudience = "/projects/123456789012/global/backendServices/7328"

const callerIAPEmail = "alice@example.com"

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

func (iap *callerIAP) identity(database *store.Store) identity.IAPIdentity {
	return identity.IAPIdentity{
		Verifier: iap.verifier,
		Rule:     callerIAPRule{identity.DomainRule{Domain: "example.com"}},
		People:   peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil),
	}
}

func (iap *callerIAP) assertion(t *testing.T) string {
	t.Helper()
	now := time.Now()
	return iap.keys.Mint(t, iap.signing, map[string]any{
		"iss": oidc.IAPIssuer, "aud": callerIAPAudience, "sub": "accounts.google.com:118000000000000007328",
		"email": callerIAPEmail, "hd": "example.com", "iat": now.Unix(), "exp": now.Add(pastTheRun).Unix(),
	})
}

type callerIAPRule struct{ identity.DomainRule }

func (rule callerIAPRule) Person(claims oidc.Claims) (string, error) {
	email, err := rule.DomainRule.Person(claims)
	if err == nil && email == callerIAPEmail {
		return "alice", nil
	}
	return email, err
}

type callerWorld struct {
	server                         callerServer
	handler                        http.Handler
	database                       *store.Store
	deps                           Deps
	served                         *server
	broker                         *canonicalUseBroker
	key                            *brokerCaller
	cookies                        map[string]*http.Cookie
	personalTokens                 map[string]string
	iapAssertion                   string
	serviceListed, serviceUnlisted string
	cut                            string
	session                        string
	claimed                        map[string]bool
	said                           map[string]bool
	drive                          *driveWorld
	tour                           *routeTour
	listener                       *httptest.Server
	signIns                        map[string]*callerWorld
}

var callerQuiet = slog.New(slog.DiscardHandler)

var callerProjectRepositoryReaders = []ServiceSubject{{Subject: projectRepositoryReader}}

var callerPrivacyStores = PrivacyStores{callerProjectRepositoryReaders[0]: "archive"}

var callerAdmins = []string{"alice"}

const callerRosterService = "roster-reader"

var callerExclusionRosterReaders = map[string]string{driveProject: callerRosterService}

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
		privacyAnswer:            server.hub(t),
		privacyHubConfigured:     server.released,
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
		privacyStores:            callerPrivacyStores,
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
	drive.seedReportReads(t)
	awaitSettledDocuments(t, raw)
	drainSearchItems(t, t.Context(), raw)
	var definition string
	if err := raw.Pool.QueryRow(context.Background(), `
		insert into definitions (id, person, ask_id, project, words, inputs, definitions, calls)
		values (gen_random_uuid(), 'alice', $1::uuid, $2, '{cut}', '{text}', '[]', '[]') returning id::text`,
		drive.values["ask"], driveProject).Scan(&definition); err != nil {
		t.Fatalf("seed alice's definition: %v", err)
	}
	drive.values["definition"] = definition
	drive.values["goingRun"] = stoppedGoingRun(t, drive.rig.handler, personalTokenOwnedBy(t, raw, "alice", model.ScopePerson))
	seedGoingPlan(t, raw, drive.values["goingRun"], drive.values["issue"])
	if server.hooks {
		for _, pause := range []string{"live-write-pauses/after-commit", "socket-pauses/before-token", "write-pauses/after-read"} {
			target := "/api/v1/artifacts/" + drive.values["spec"] + "/_test/" + pause
			if armed := dispatchRequest(t, drive.rig.handler, http.MethodPut, target, nil, "alice"); armed.Code != http.StatusNoContent {
				t.Fatalf("arm the pause %s: status=%d body=%s", target, armed.Code, cutBody(armed.Body.String()))
			}
		}
	}
	world := &callerWorld{
		server: server, handler: drive.rig.handler, database: raw, deps: drive.rig.deps, served: drive.rig.served,
		broker: drive.rig.broker, key: drive.caller, session: driveSession, drive: drive,
	}
	world.equip(t, service, iap)
	return world
}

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

func newCallerWrites(t *testing.T, server callerServer, service *serviceTokenIssuer, iap *callerIAP) *callerWorld {
	t.Helper()
	database := storetest.Open(t)
	fakeURL, listener := newFakeListener(t, nil, nil)
	listenerURL := tourDeliveryListener(t, fakeURL, listener)
	github := &tourGitHub{answers: map[string]http.HandlerFunc{}}
	githubURL := callerWritesGitHub(t, github)
	secrets := newTourSecretsBroker(t)
	brokerTokens := newCanonicalUseBroker(t)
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
		privacyAnswer:            server.hub(t),
		privacyHubConfigured:     server.released,
		envoyURL:                 listenerURL,
		app:                      &auth.AppConfig{ClientID: "Iv1.tour", PEM: callerAppKey(t)},
		githubAPIBase:            githubURL,
		agentSecretsURL:          secrets.server.URL,
		brokerTokens:             stubBrokerTokens(t, brokerTokens),
		oidc:                     service.verifier(t),
		projectRepositoryReaders: callerProjectRepositoryReaders,
		privacyStores:            callerPrivacyStores,
		pushPublicKey:            pushTestPublicKey,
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

func (w *callerWorld) forCaller(t *testing.T, mount callerMount, kind capturedCaller) (*callerWorld, callerMount) {
	t.Helper()
	if mount.pattern != "/api/v2/going-runs/{id}/plan-review" && mount.pattern != "/api/v2/going-runs/{id}/reversal" {
		return w, mount
	}
	name := "cookie"
	if kind.id == "iap" {
		name = "iap"
	}
	if w.signIns == nil {
		w.signIns = map[string]*callerWorld{}
	}
	selected := w.signIns[name]
	if selected == nil {
		identities := w.deps.Identity.(*callerIdentity)
		deps := w.served.deps
		deps.Identity = identities.cookie
		if name == "iap" {
			deps.Identity = identities.iap
		}
		mux := http.NewServeMux()
		served := register(mux, w.served.lifetime, deps)
		testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
		copy := *w
		copy.handler, copy.served, copy.deps = mux, served, deps
		selected = &copy
		w.signIns[name] = selected
	}
	for _, route := range selected.served.routes() {
		if route.Method == mount.method && route.Pattern == mount.pattern {
			mount.route = route
			return selected, mount
		}
	}
	t.Fatalf("the concrete %s server mounts no %s", name, mount.name())
	return nil, callerMount{}
}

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

func callerGitHubJSON(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}
}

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
		workflows: map[string]string{
			".github/workflows/deploy.yml":    ".github/workflows/deploy.yml",
			".github/workflows/pr-checks.yml": ".github/workflows/pr-checks.yml",
		},
	}).handler(t)
	mux := http.NewServeMux()
	mux.Handle("/repos/"+specResultsRepository+"/", httputil.NewSingleHostReverseProxy(resultsBase))
	mux.Handle("POST /app/installations/{id}/access_tokens", arch)
	mux.Handle("/repos/"+callerArchRepo, arch)
	mux.Handle("/repos/"+callerArchRepo+"/", arch)
	mux.HandleFunc("/", tour.serve)
	return githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
}

func callerAppKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate the GitHub App's key: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

func (w *callerWorld) equip(t *testing.T, service *serviceTokenIssuer, iap *callerIAP) {
	t.Helper()
	w.said, w.personalTokens = map[string]bool{}, map[string]string{}
	w.listener = httptest.NewServer(w.handler)
	testcleanup.Add(t, w.listener.Close)
	for project, name := range map[string]string{callerOtherProject: "The other project", callerUsedProject: "The project a session used"} {
		if created := dispatchRequest(t, w.handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": project, "name": name,
		}, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", project, created.Code, cutBody(created.Body.String()))
		}
	}
	seedExec(t, w.database, "the sessions whose conversation a caller asks for", `insert into agent_sessions (id, person)
		select id, 'alice' from unnest($1::text[]) id`, []string{plannerSessionID, interruptTestSession})
	if !w.server.released {
		seedMember(t, w.database, w.deps, callerRestricted, "restricted", callerOtherProject)
		useSession(t, w.database, tourRecipient, "alice")
		useSession(t, w.database, callerUsedSession, "alice", callerUsedProject)
	}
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
	if w.server.released {
		storetest.AsReleased(t, w.database)
	}
	w.cut = databaseCut(t, w.database).String()
}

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
			_, _, err := access.SetVisibility(ctx, tx, w.deps.Events, key, model.ProjectPrivate, by, noWaitRestriction)
			return err
		})
	}
	return keys
}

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

type callerTarget struct {
	project  string
	projects []string
	session  string
	person   bool
	// offIssue is whether the request stores an entry on no issue and no document of a project.
	offIssue bool
}

// writer is the session whose token presents the request: for an entry off an issue one that also used a project which that
// token does not reach, whatever its world was asked before.
func (target callerTarget) writer(session string) string {
	if target.offIssue {
		return callerUsedSession
	}
	return session
}

func (w *callerWorld) sessionToken(session, scope string, projects []string) string {
	return w.says(ciphertoken.Introspection{
		Active: true, Session: session, Person: "alice", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: projects,
		Scope: scope, ExpiresAt: time.Now().Add(pastTheRun).Unix(), ClientID: ciphertoken.ExchangeClientID, Thumbprint: w.key.jkt,
	})
}

func (w *callerWorld) personSessionToken(session, person string, projects []string, personPod bool) string {
	return w.says(ciphertoken.Introspection{
		Active: true, Session: session, Person: person, ProjectScope: ciphertoken.ProjectScopePerson, Projects: projects,
		Scope: "dispatch.write", PersonPod: personPod, ExpiresAt: time.Now().Add(pastTheRun).Unix(),
		ClientID: ciphertoken.ExchangeClientID, Thumbprint: w.key.jkt,
	})
}

func (w *callerWorld) sessionCaller(session string, target callerTarget) string {
	if !target.person {
		return w.sessionToken(session, "dispatch.write", []string{target.project})
	}
	return w.personSessionToken(session, "alice", target.projects, false)
}

func (w *callerWorld) says(answer ciphertoken.Introspection) string {
	if answer.ValidFor == nil {
		answer.ValidFor = new(int64(8))
	}
	named := answer
	named.ExpiresAt = 0
	encoded, err := json.Marshal(named)
	if err != nil {
		panic("encode a broker answer: " + err.Error())
	}
	sum := sha256.Sum256(encoded)
	token := "caller-token-" + hex.EncodeToString(sum[:12])
	if !w.said[token] {
		if w.server.released {
			w.broker.SaysWithoutSessionUse(token, answer)
		} else {
			w.broker.Says(token, answer)
		}
		w.said[token] = true
	}
	return token
}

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

func (w *callerWorld) brokered(t *testing.T, send callerSend, token string) *http.Request {
	t.Helper()
	signed := w.key.caller.Signed(t, send.method, testServerURL+send.target, token)
	return send.request(t, signed.Header.Get("Authorization"), signed.Header.Get("DPoP"))
}

func (w *callerWorld) latestProject(t *testing.T) string {
	t.Helper()
	if w.drive != nil {
		return driveProject
	}
	made := w.strings(t, `select key from projects where key <> all($1) order by created_at desc, key desc limit 1`, []string{callerOtherProject, callerUsedProject})
	if len(made) == 0 {
		return callerOtherProject
	}
	return made[0]
}

func (w *callerWorld) projectsOf(t *testing.T) []string {
	t.Helper()
	if w.drive == nil {
		return nil
	}
	return slices.DeleteFunc(w.strings(t, `select key from projects order by key`), func(key string) bool { return key == callerOtherProject || key == callerUsedProject })
}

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
