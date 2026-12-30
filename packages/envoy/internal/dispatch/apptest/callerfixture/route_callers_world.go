//go:build testhooks

package callerfixture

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
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
)

const (
	callerRestricted   = "restricted@example.com"
	callerOutsider     = "outsider@example.com"
	CallerOtherProject = "OTHER"
	callerOtherSession = "ses_caller_other0001"
)

const callerArchRepo = "callers/arch"

type CallerServer struct{ Hooks, IssueCreateScope, Public bool }

func CallerSetting(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func (s CallerServer) String() string {
	text := "test hooks " + CallerSetting(s.Hooks)
	if s.IssueCreateScope {
		text += ", issue-create scope on"
	}
	if s.Public {
		text += ", projects public"
	}
	return text
}

type CallerIdentity struct {
	cookie identity.CookieIdentity
	iap    identity.IAPIdentity
	header *apitest.OnePrincipalIdentity
}

var CallerPrincipal = auth.Principal{Issuer: "https://issuer.callers.example", Subject: "callers-subject-alice"}

func (i *CallerIdentity) Login(r *http.Request) (string, error) {
	switch {
	case auth.HasSessionCookie(r):
		return i.cookie.Login(r)
	case identity.HasIAPAssertion(r):
		return i.iap.Login(r)
	}
	return i.header.Login(r)
}

func (i *CallerIdentity) Principal(r *http.Request, email string) (auth.Principal, bool, error) {
	if email == "alice" {
		return CallerPrincipal, true, nil
	}
	return i.header.Principal(r, email)
}

const callerIAPAudience = "/projects/123456789012/global/backendServices/7328"

const callerIAPEmail = "alice@example.com"

type callerIAP struct {
	keys     *oidctest.Issuer
	signing  *oidctest.Key
	verifier *oidc.IAPVerifier
}

func NewCallerIAP(t *testing.T) *callerIAP {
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
		People:   peoplestore.NewPgPeopleStore(database.Pool, apitest.TestSigningKey, nil),
	}
}

func (iap *callerIAP) Assertion(t *testing.T) string {
	t.Helper()
	now := time.Now()
	return iap.keys.Mint(t, iap.signing, map[string]any{
		"iss": oidc.IAPIssuer, "aud": callerIAPAudience, "sub": "accounts.google.com:118000000000000007328",
		"email": callerIAPEmail, "hd": "example.com", "iat": now.Unix(), "exp": now.Add(apitest.PastTheRun).Unix(),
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

type CallerWorld struct {
	Server                         CallerServer
	Handler                        http.Handler
	Database                       *store.Store
	Deps                           core.Deps
	Served                         *api.ServerForTest
	broker                         *ciphertokentest.StubBroker
	key                            *testserver.BrokerCaller
	cookies                        map[string]*http.Cookie
	personalTokens                 map[string]string
	iapAssertion                   string
	serviceListed, serviceUnlisted string
	cut                            string
	session                        string
	claimed                        map[string]bool
	said                           map[string]bool
	Drive                          *testserver.DriveWorld
	Tour                           *testserver.RouteTour
	listener                       *httptest.Server
	signIns                        map[string]*CallerWorld
	process                        ProcessConfig
	admin                          string
	principalCookies               map[string]*http.Cookie
	members                        *memberResources
}

var callerQuiet = slog.New(slog.DiscardHandler)

var CallerProjectRepositoryReaders = []core.ServiceSubject{{Subject: apitest.ProjectRepositoryReader}}

var callerPrivacyStores = core.PrivacyStores{CallerProjectRepositoryReaders[0]: "archive"}

var CallerAdmins = []string{"alice"}

const callerRosterService = "roster-reader"

var CallerExclusionRosterReaders = map[string]string{apitest.DriveProject: callerRosterService}

func NewCallerReads(t *testing.T, server CallerServer, service *apitest.ServiceTokenIssuer, iap *callerIAP, options ...Option) *CallerWorld {
	t.Helper()
	raw := storetest.Open(t)
	config := callerConfiguration(t, options)
	appKey := callerAppKey(t)
	envoyURL := testserver.DriveListener(t, apitest.DriveSessionsJSON, map[string][]string{apitest.DriveSession: {"notifications.dispatch.issue." + apitest.DriveProject + "-1.>", "notifications.dispatch.document." + apitest.DriveProject + ".>"}})
	secretsURL := apitest.NewTourSecretsBroker(t).Server.URL
	drive := &testserver.DriveWorld{Raw: raw, Tracer: &apitest.PoolStatements{}, Github: &testserver.DriveGitHub{}, Values: map[string]string{}}
	githubBase := drive.Github.Serve(t)
	githubURL := callerReadsGitHub(t, githubBase)
	var members *memberResources
	if config.members {
		members = newMemberResources(t, envoyURL, githubURL)
		envoyURL, githubURL, secretsURL = members.envoyURL, members.githubURL, members.secrets.Server.URL
	}
	signIn := &CallerIdentity{
		cookie: identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: peoplestore.NewPgSessionStore(raw.Pool)},
		iap:    iap.identity(raw),
		header: &apitest.OnePrincipalIdentity{Header: apitest.HeaderIdentity(raw), LoginField: apitest.DrivePerson, PrincipalField: apitest.DrivePrincipal},
	}
	stream := agentstream.NewMemory()
	stream.SetHistory(apitest.PlannerSessionID, contracts.AgentStreamHistoryProbe, agentstream.Frame(fmt.Sprintf(
		`{"v":%d,"kind":"history","session_id":%q,"frames":[]}`, contracts.AgentStreamProtocol, apitest.PlannerSessionID)))
	serving := testserver.TestServerOptions{
		Register:                 RegisterGitHubRoutes,
		Store:                    raw,
		TestHooks:                server.Hooks,
		IssueCreateScope:         server.IssueCreateScope,
		SearchItemsWorkerRuns:    true,
		App:                      &auth.AppConfig{ClientID: apitest.DriveAppClientID, PEM: appKey},
		GithubAPIBase:            githubURL,
		Identity:                 signIn,
		GithubOAuth:              githuboauth.New(apitest.DriveAppClientID, apitest.DriveAppClientSecret, githubBase, githubBase),
		EnvoyURL:                 envoyURL,
		MergeWindowRepos:         []string{apitest.DriveWindowRepo},
		MergeWindowQueueCaps:     mergewindow.QueueCaps{apitest.DriveWindowRepo: apitest.DriveWindowCap},
		DashboardAssets:          testserver.HoldingSourceMap(apitest.DriveSourceMap),
		CiStamps:                 testserver.StampedCIStamps{},
		Oidc:                     service.Verifier(t),
		ProjectRepositoryReaders: CallerProjectRepositoryReaders,
		PrivacyStores:            callerPrivacyStores,
		AccessAccounts:           CallerProjectRepositoryReaders,
		SessionMoveConsumers:     CallerProjectRepositoryReaders,
		Admins:                   config.admins,
		ExclusionRosterReaders:   CallerExclusionRosterReaders,
		AgentStream:              stream,
		AgentSecretsURL:          secretsURL,
		ListenerRosterUncached:   true,
		Logger:                   callerQuiet,
		DocumentLogger:           callerQuiet,
	}
	if members != nil {
		members.options(&serving)
	}
	drive.Rig = testserver.NewBrokerTokenRigOn(t, serving)
	if server.Hooks {
		callerHookedDocuments(t, drive.Rig.Served, &drive.Rig.Deps, raw)
	}
	drive.Caller = testserver.NewBrokerCaller(t)
	apitest.SeedPeople(t, raw, apitest.DrivePerson)
	drive.MintTokens(t)
	drive.Seed(t)
	if members != nil {
		members.seedWindow(t, raw)
	}
	drive.SeedReportReads(t)
	apitest.SeedAsksAtOdds(t, drive.Rig.Handler, raw, apitest.DriveProject)
	testserver.AwaitSettledDocuments(t, raw)
	apitest.DrainSearchItems(t, t.Context(), raw)
	var definition string
	if err := raw.Pool.QueryRow(context.Background(), `
		insert into definitions (id, person, ask_id, project, words, inputs, definitions, calls)
		values (gen_random_uuid(), 'alice', $1::uuid, $2, '{cut}', '{text}', '[]', '[]') returning id::text`,
		drive.Values["ask"], apitest.DriveProject).Scan(&definition); err != nil {
		t.Fatalf("seed alice's definition: %v", err)
	}
	drive.Values["definition"] = definition
	drive.Values["goingRun"] = testserver.StoppedGoingRun(t, drive.Rig.Handler, testserver.PersonalTokenOwnedBy(t, raw, "alice", model.ScopePerson))
	SeedGoingPlan(t, raw, drive.Values["goingRun"], drive.Values["issue"])
	if server.Hooks {
		for _, pause := range []string{"live-write-pauses/after-commit", "socket-pauses/before-token", "write-pauses/after-read"} {
			target := "/api/v1/artifacts/" + drive.Values["spec"] + "/_test/" + pause
			if armed := apitest.DispatchRequest(t, drive.Rig.Handler, http.MethodPut, target, nil, "alice"); armed.Code != http.StatusNoContent {
				t.Fatalf("arm the pause %s: status=%d body=%s", target, armed.Code, apitest.CutBody(armed.Body.String()))
			}
		}
	}
	world := &CallerWorld{
		Server: server, Handler: drive.Rig.Handler, Database: raw, Deps: drive.Rig.Deps, Served: drive.Rig.Served,
		broker: drive.Rig.Broker, key: drive.Caller, session: apitest.DriveSession, Drive: drive,
		admin: config.administrator,
		process: ProcessConfig{EnvoyURL: envoyURL, GitHubURL: githubURL, AppClientID: apitest.DriveAppClientID, AppKey: appKey,
			SecretsURL: secretsURL, OIDCIssuer: service.URL(), Administrator: config.administrator},
	}
	if members != nil {
		world.members = members
		world.Tour = members.tour(t, world, service)
		world.process.ModelURL = members.model.URL
		world.process.NATSURL = members.bus.url
		world.process.MergeWindowWorkerURL = members.workerURL
	}
	world.equip(t, service, iap)
	if config.administrator != "" {
		world.seedProcessSignIns(t)
	}
	return world
}

func NewCallerWrites(t *testing.T, server CallerServer, service *apitest.ServiceTokenIssuer, iap *callerIAP, options ...Option) *CallerWorld {
	t.Helper()
	database := storetest.Open(t)
	config := callerConfiguration(t, options)
	appKey := callerAppKey(t)
	fakeURL, listener := testserver.NewFakeListener(t, nil, nil)
	listenerURL := testserver.TourDeliveryListener(t, fakeURL)
	github := &apitest.TourGitHub{Answers: map[string]http.HandlerFunc{}}
	githubURL := callerWritesGitHub(t, github)
	secrets := apitest.NewTourSecretsBroker(t)
	brokerTokens := ciphertokentest.NewStubBroker(t)
	stand := modeltest.New(t,
		modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: `{"body":"Which way does the tour go?","options":[],"multiple":false}`}},
		modeltest.Rule{Contains: apitest.DefineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"tour","meaning":"The way the tour goes.","links":[]}]}`}},
	)
	agentStream := agentstream.NewMemory()
	agentStream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	statements := &apitest.StatementCounter{}
	signIn := &CallerIdentity{
		cookie: identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: peoplestore.NewPgSessionStore(database.Pool)},
		iap:    iap.identity(database),
		header: &apitest.OnePrincipalIdentity{Header: apitest.HeaderIdentity(database), LoginField: apitest.TourPrincipalLogin, PrincipalField: apitest.TourPrincipal},
	}
	handler, traced, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Register:                 RegisterGitHubRoutes,
		Store:                    database,
		TestHooks:                server.Hooks,
		IssueCreateScope:         server.IssueCreateScope,
		EnvoyURL:                 listenerURL,
		App:                      &auth.AppConfig{ClientID: "Iv1.tour", PEM: appKey},
		GithubAPIBase:            githubURL,
		AgentSecretsURL:          secrets.Server.URL,
		BrokerTokens:             apitest.StubBrokerTokens(t, brokerTokens),
		Oidc:                     service.Verifier(t),
		ProjectRepositoryReaders: CallerProjectRepositoryReaders,
		PrivacyStores:            callerPrivacyStores,
		PushPublicKey:            apitest.PushTestPublicKey,
		AccessAccounts:           CallerProjectRepositoryReaders,
		SessionMoveConsumers:     CallerProjectRepositoryReaders,
		Admins:                   config.admins,
		ExclusionRosterReaders:   CallerExclusionRosterReaders,
		ListenerRosterUncached:   true,
		Logger:                   callerQuiet,
		DocumentLogger:           callerQuiet,
		AgentStream:              agentStream,
		RewriteDefine:            api.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(stand.URL), Rules: reviewer.DefaultRules}),
		DashboardAssets:          testserver.HoldingSourceMap(apitest.TourSourceMap),
		Identity:                 signIn,
		Tracer:                   statements,
		CiStamps:                 testserver.StampedCIStamps{},
	})
	if server.Hooks {
		callerHookedDocuments(t, served, &deps, database)
	}
	routes := map[string]core.ApiRouteForTest{}
	for _, route := range api.ServerRoutesForTest(served) {
		if core.ApiRouteV2BoundForTest(route) {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	tour := &testserver.RouteTour{
		Handler: handler, Database: traced, Served: served, Routes: routes,
		Listener: listener, Github: github, Secrets: secrets, BrokerTokens: brokerTokens,
		ServiceTokens:  service,
		AgentStream:    agentStream,
		PersonToken:    testserver.PersonalTokenOwnedBy(t, traced, "alice", model.ScopePerson),
		ScopelessToken: testserver.PersonalTokenOwnedBy(t, traced, "alice"),
		RewriteModel:   stand,
		Statements:     statements,
	}
	world := &CallerWorld{
		Server: server, Handler: handler, Database: traced, Deps: deps, Served: served,
		broker: brokerTokens, key: testserver.NewBrokerCaller(t), session: apitest.TourSession, Tour: tour,
		admin: config.administrator,
		process: ProcessConfig{EnvoyURL: listenerURL, GitHubURL: githubURL, AppClientID: "Iv1.tour", AppKey: appKey,
			SecretsURL: secrets.Server.URL, OIDCIssuer: service.URL(), ModelURL: stand.URL, Administrator: config.administrator},
	}
	world.equip(t, service, iap)
	if config.administrator != "" {
		world.seedProcessSignIns(t)
	}
	return world
}

func (w *CallerWorld) ForCaller(t *testing.T, mount CallerMount, kind CapturedCaller) (*CallerWorld, CallerMount) {
	t.Helper()
	if mount.Pattern != "/api/v2/going-runs/{id}/plan-review" && mount.Pattern != "/api/v2/going-runs/{id}/reversal" {
		return w, mount
	}
	name := "cookie"
	if kind.Id == "iap" {
		name = "iap"
	}
	if w.signIns == nil {
		w.signIns = map[string]*CallerWorld{}
	}
	selected := w.signIns[name]
	if selected == nil {
		identities := w.Deps.Identity.(*CallerIdentity)
		deps := (*api.ServerDepsForTest(w.Served))
		deps.Identity = identities.cookie
		if name == "iap" {
			deps.Identity = identities.iap
		}
		mux := http.NewServeMux()
		served := RegisterGitHubRoutes(mux, (*api.ServerLifetimeForTest(w.Served)), deps)
		testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })
		copy := *w
		copy.Handler, copy.Served, copy.Deps = mux, served, deps
		selected = &copy
		w.signIns[name] = selected
	}
	for _, route := range api.ServerRoutesForTest(selected.Served) {
		if route.Method == mount.Method && route.Pattern == mount.Pattern {
			mount.Route = route
			return selected, mount
		}
	}
	t.Fatalf("the concrete %s server mounts no %s", name, mount.Name())
	return nil, CallerMount{}
}

func callerHookedDocuments(t *testing.T, served *api.ServerForTest, deps *core.Deps, database *store.Store) {
	t.Helper()
	service := docs.New(docs.Deps{
		Store: database, Events: deps.Events, Settle: 20 * time.Millisecond, Origins: text.ServerOrigins(apitest.TestServerURL, nil, nil),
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
	api.ServerDepsForTest(served).Docs = service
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
	mux.HandleFunc("GET /repos/"+apitest.DriveWindowRepo+"/installation",
		callerGitHubJSON(`{"id":77,"app_slug":"dispatch-test","permissions":{"actions":"read","contents":"read"}}`))
	mux.HandleFunc("GET /repos/"+apitest.DriveWindowRepo+"/actions/", callerGitHubJSON(`{"total_count":0,"workflow_runs":[]}`))
	mux.Handle("/", httputil.NewSingleHostReverseProxy(base))
	return githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
}

func callerWritesGitHub(t *testing.T, tour *apitest.TourGitHub) string {
	t.Helper()
	results := &apitest.SpecGitHub{
		CheckRuns: map[int64]apitest.SpecCheckRunAnswer{apitest.SpecResultsCheckRun: {Name: "go-checks", HeadSHA: apitest.SpecResultsCommit}},
		Files:     map[string]map[string]string{apitest.SpecResultsCommit: apitest.SpecResultsFiles},
		Workflows: map[string]map[string]string{apitest.SpecResultsCommit: {apitest.SpecResultsWorkflowPath: apitest.SpecResultsWorkflow}},
	}
	resultsBase, err := url.Parse(results.Serve(t))
	if err != nil {
		t.Fatalf("read the results repository's GitHub address: %v", err)
	}
	arch := (&apitest.FakeGitHubApp{
		Installations: map[string]string{callerArchRepo: "read"},
		Repos:         map[string]*apitest.FakeArchitectureRepo{callerArchRepo: {Commit: apitest.ShaArch, Files: apitest.ArchFiles()}},
		Workflows: map[string]string{
			".github/workflows/deploy.yml":    ".github/workflows/deploy.yml",
			".github/workflows/pr-checks.yml": ".github/workflows/pr-checks.yml",
		},
	}).Handler(t)
	mux := http.NewServeMux()
	mux.Handle("/repos/"+apitest.SpecResultsRepository+"/", httputil.NewSingleHostReverseProxy(resultsBase))
	mux.Handle("POST /app/installations/{id}/access_tokens", arch)
	mux.Handle("/repos/"+callerArchRepo, arch)
	mux.Handle("/repos/"+callerArchRepo+"/", arch)
	mux.HandleFunc("/", tour.Serve)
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

func (w *CallerWorld) equip(t *testing.T, service *apitest.ServiceTokenIssuer, iap *callerIAP) {
	t.Helper()
	w.said, w.personalTokens = map[string]bool{}, map[string]string{}
	w.listener = httptest.NewServer(w.Handler)
	testcleanup.Add(t, w.listener.Close)
	if created := apitest.DispatchRequest(t, w.Handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": CallerOtherProject, "name": "The other project",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create %s: status=%d body=%s", CallerOtherProject, created.Code, apitest.CutBody(created.Body.String()))
	}
	testserver.SeedMember(t, w.Database, w.Deps, callerRestricted, "restricted", CallerOtherProject)
	testserver.SeedMember(t, w.Database, w.Deps, callerOutsider, "full", "")
	sessions := peoplestore.NewPgSessionStore(w.Database.Pool)
	w.cookies = map[string]*http.Cookie{}
	for _, login := range []string{"alice", callerRestricted, callerOutsider} {
		generation, err := sessions.EnsureSession(context.Background(), login)
		if err != nil {
			t.Fatalf("start %s's browser session: %v", login, err)
		}
		cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, apitest.TestSigningKey, false))
		if err != nil {
			t.Fatalf("parse %s's session cookie: %v", login, err)
		}
		w.cookies[login] = cookie
	}
	w.iapAssertion = iap.Assertion(t)
	w.serviceListed = service.Mint(t, service.Signing, service.Claims(apitest.ProjectRepositoryReader, apitest.ServiceTokenAudience))
	w.serviceUnlisted = service.MintMethod(t, apitest.ServiceTokenAudience)
	w.privatize(t)
	w.cut = apitest.DatabaseCut(t, w.Database).String()
}

func (w *CallerWorld) privatize(t *testing.T) []string {
	t.Helper()
	if w.Server.Public {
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
		apitest.AccessWrite(t, w.Database, "make "+key+" private", func(tx pgx.Tx) error {
			if _, _, err := access.SetOwner(ctx, tx, w.Deps.Events, key, "alice", by); err != nil {
				return err
			}
			_, _, err := access.SetVisibility(ctx, tx, w.Deps.Events, key, model.ProjectPrivate, by)
			return err
		})
	}
	return keys
}

func (w *CallerWorld) strings(t *testing.T, statement string, args ...any) []string {
	t.Helper()
	rows, err := w.Database.Pool.Query(context.Background(), statement, args...)
	if err != nil {
		t.Fatalf("read (%s): %v", statement, err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read (%s): %v", statement, err)
	}
	return values
}

type CallerTarget struct {
	project  string
	projects []string
	session  string
	person   bool
}

func (w *CallerWorld) sessionToken(session, scope string, projects []string) string {
	return w.says(ciphertoken.Introspection{
		Active: true, Session: session, Person: "alice", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: projects,
		Scope: scope, ExpiresAt: time.Now().Add(apitest.PastTheRun).Unix(), ClientID: ciphertoken.ExchangeClientID, Thumbprint: w.key.Jkt,
	})
}

func (w *CallerWorld) personSessionToken(session, person string, projects []string, personPod bool) string {
	return w.says(ciphertoken.Introspection{
		Active: true, Session: session, Person: person, ProjectScope: ciphertoken.ProjectScopePerson, Projects: projects,
		Scope: "dispatch.write", PersonPod: personPod, ExpiresAt: time.Now().Add(apitest.PastTheRun).Unix(),
		ClientID: ciphertoken.ExchangeClientID, Thumbprint: w.key.Jkt,
	})
}

func (w *CallerWorld) sessionCaller(session string, target CallerTarget) string {
	if !target.person {
		return w.sessionToken(session, "dispatch.write", []string{target.project})
	}
	return w.personSessionToken(session, "alice", target.projects, false)
}

func (w *CallerWorld) says(answer ciphertoken.Introspection) string {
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
		w.broker.Says(token, answer)
		w.said[token] = true
	}
	return token
}

func (w *CallerWorld) personalToken(t *testing.T, scopes ...string) string {
	t.Helper()
	name := strings.Join(scopes, " ")
	if token, minted := w.personalTokens[name]; minted {
		return token
	}
	token := testserver.PersonalTokenOwnedBy(t, w.Database, "alice", scopes...)
	w.personalTokens[name] = token
	return token
}

func (w *CallerWorld) brokered(t *testing.T, send CallerSend, token string) *http.Request {
	t.Helper()
	signed := w.key.Caller.Signed(t, send.Method, apitest.TestServerURL+send.Target, token)
	return send.Request(t, signed.Header.Get("Authorization"), signed.Header.Get("DPoP"))
}

func (w *CallerWorld) latestProject(t *testing.T) string {
	t.Helper()
	if w.Drive != nil {
		return apitest.DriveProject
	}
	made := w.strings(t, `select key from projects where key <> $1 order by created_at desc, key desc limit 1`, CallerOtherProject)
	if len(made) == 0 {
		return CallerOtherProject
	}
	return made[0]
}

func (w *CallerWorld) projectsOf(t *testing.T) []string {
	t.Helper()
	if w.Drive == nil {
		return nil
	}
	return slices.DeleteFunc(w.strings(t, `select key from projects order by key`), func(key string) bool { return key == CallerOtherProject })
}
