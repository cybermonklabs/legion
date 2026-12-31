//go:build testhooks

package routes_test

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
	"sync"
	"testing"
	"time"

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
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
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
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	callerRestricted   = "restricted@example.com"
	callerOutsider     = "outsider@example.com"
	callerOtherProject = "OTHER"
	callerOtherSession = "ses_caller_other0001"
	callerSentSession  = "ses_caller_sent00001"
)

const callerArchRepo = "callers/arch"

type callerServer struct{ hooks, issueCreateScope, public bool }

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
	return mount.hook == s.hooks && (!s.issueCreateScope || slices.Contains(callerIssueCreateMounts, mount.Name()) ||
		mount.Name() == "POST /api/v2/projects/{key}/legion-outages")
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

type callerIdentity struct {
	cookie identity.CookieIdentity
	iap    identity.IAPIdentity
	header *apitest.OnePrincipalIdentity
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

type callerWorld struct {
	server                         callerServer
	handler                        http.Handler
	database                       *store.Store
	deps                           core.Deps
	served                         *api.ServerForTest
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
	drive                          *testserver.DriveWorld
	tour                           *testserver.RouteTour
	listener                       *httptest.Server
	signIns                        map[string]*callerWorld
	registry                       *metrics.Registry
	sessions                       map[string]string
	upgradeDone                    chan struct{}
}

var callerQuiet = slog.New(slog.DiscardHandler)

var callerProjectRepositoryReaders = []core.ServiceSubject{{Subject: apitest.ProjectRepositoryReader}}

var callerPrivacyStores = core.PrivacyStores{callerProjectRepositoryReaders[0]: "archive"}

var callerAdmins = []string{"alice"}

const callerRosterService = "roster-reader"

var callerExclusionRosterReaders = map[string]string{apitest.DriveProject: callerRosterService}

var callerReadsSessions = strings.TrimSuffix(apitest.DriveSessionsJSON, "]") + `,{"session_id":"` + callerSentSession +
	`","title":"The session of the broadcast","roles":[],"capabilities":["btw"],"state":"live","last_seen":1763600000000}]`

func newCallerReads(t *testing.T, server callerServer, service *apitest.ServiceTokenIssuer, iap *callerIAP) *callerWorld {
	t.Helper()
	raw := storetest.Open(t)
	drive := &testserver.DriveWorld{Raw: raw, Tracer: &apitest.PoolStatements{}, Github: &testserver.DriveGitHub{}, Values: map[string]string{}}
	githubBase := drive.Github.Serve(t)
	signIn := &callerIdentity{
		cookie: identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: peoplestore.NewPgSessionStore(raw.Pool)},
		iap:    iap.identity(raw),
		header: &apitest.OnePrincipalIdentity{Header: apitest.HeaderIdentity(raw), LoginField: apitest.DrivePerson, PrincipalField: apitest.DrivePrincipal},
	}
	stream := agentstream.NewMemory()
	stream.SetHistory(apitest.PlannerSessionID, contracts.AgentStreamHistoryProbe, agentstream.Frame(fmt.Sprintf(
		`{"v":%d,"kind":"history","session_id":%q,"frames":[]}`, contracts.AgentStreamProtocol, apitest.PlannerSessionID)))
	registry := metrics.New()
	drive.Rig = testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Register:                 apptest.RegisterModules,
		Store:                    raw,
		Metrics:                  registry,
		TestHooks:                server.hooks,
		IssueCreateScope:         server.issueCreateScope,
		SearchItemsWorkerRuns:    true,
		App:                      &auth.AppConfig{ClientID: apitest.DriveAppClientID, PEM: callerAppKey(t)},
		GithubAPIBase:            callerReadsGitHub(t, githubBase),
		Identity:                 signIn,
		GithubOAuth:              githuboauth.New(apitest.DriveAppClientID, apitest.DriveAppClientSecret, githubBase, githubBase),
		EnvoyURL:                 testserver.DriveListener(t, callerReadsSessions, map[string][]string{apitest.DriveSession: {"notifications.dispatch.issue." + apitest.DriveProject + "-1.>", "notifications.dispatch.document." + apitest.DriveProject + ".>"}}),
		MergeWindowRepos:         []string{apitest.DriveWindowRepo},
		MergeWindowQueueCaps:     mergewindow.QueueCaps{apitest.DriveWindowRepo: apitest.DriveWindowCap},
		DashboardAssets:          testserver.HoldingSourceMap(apitest.DriveSourceMap),
		CiStamps:                 testserver.StampedCIStamps{},
		Oidc:                     service.Verifier(t),
		ProjectRepositoryReaders: callerProjectRepositoryReaders,
		PrivacyStores:            callerPrivacyStores,
		AccessAccounts:           callerProjectRepositoryReaders,
		SessionMoveConsumers:     callerProjectRepositoryReaders,
		Admins:                   callerAdmins,
		ExclusionRosterReaders:   callerExclusionRosterReaders,
		AgentStream:              stream,
		AgentSecretsURL:          apitest.NewTourSecretsBroker(t).Server.URL,
		ListenerRosterUncached:   true,
		Logger:                   callerQuiet,
		DocumentLogger:           callerQuiet,
	})
	if server.hooks {
		callerHookedDocuments(t, drive.Rig.Served, &drive.Rig.Deps, raw)
	}
	drive.Caller = testserver.NewBrokerCaller(t)
	apitest.SeedPeople(t, raw, apitest.DrivePerson)
	drive.MintTokens(t)
	drive.Seed(t)
	sent := apitest.PostBroadcast(t, drive.Rig.Handler, map[string]any{
		"body": "Report your state.", "delivery": "btw", "session_ids": []string{callerSentSession},
	}, apitest.DrivePerson)
	if sent.Code != http.StatusCreated {
		t.Fatalf("send the broadcast the callers read: status=%d body=%s", sent.Code, apitest.CutBody(sent.Body.String()))
	}
	testserver.AwaitBackgroundWrites(t, drive.Rig.Served)
	drive.Values["broadcast"] = testserver.IdOf(t, "broadcast the callers read", sent)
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
	seedGoingPlan(t, raw, drive.Values["goingRun"], drive.Values["issue"])
	if server.hooks {
		for _, pause := range []string{"live-write-pauses/after-commit", "socket-pauses/before-token", "write-pauses/after-read", "compaction-pauses/after-fold"} {
			target := "/api/v1/artifacts/" + drive.Values["spec"] + "/_test/" + pause
			if armed := apitest.DispatchRequest(t, drive.Rig.Handler, http.MethodPut, target, nil, "alice"); armed.Code != http.StatusNoContent {
				t.Fatalf("arm the pause %s: status=%d body=%s", target, armed.Code, apitest.CutBody(armed.Body.String()))
			}
		}
	}
	world := &callerWorld{
		server: server, handler: drive.Rig.Handler, database: raw, deps: drive.Rig.Deps, served: drive.Rig.Served,
		broker: drive.Rig.Broker, key: drive.Caller, session: apitest.DriveSession, drive: drive, registry: registry,
	}
	world.placeSession(t, callerSentSession, apitest.DriveProject)
	world.equip(t, service, iap)
	apitest.SeedSession(t, raw, apitest.PlannerSessionID, apitest.DriveProject)
	apitest.SeedExec(t, raw, "tie the agent of the history read to alice",
		`insert into session_owners (session_id, login) values ($1, 'alice')`, apitest.PlannerSessionID)
	world.tieSessions(t, apitest.DriveSession)
	world.keepSessions(t)
	return world
}

func newCallerWrites(t *testing.T, server callerServer, service *apitest.ServiceTokenIssuer, iap *callerIAP) *callerWorld {
	t.Helper()
	database := storetest.Open(t)
	fakeURL, listener := testserver.NewFakeListener(t, nil, nil)
	moveRegistrations := &sync.Map{}
	listenerURL := testserver.TourDeliveryListener(t, fakeURL, moveRegistrations)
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
	signIn := &callerIdentity{
		cookie: identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: peoplestore.NewPgSessionStore(database.Pool)},
		iap:    iap.identity(database),
		header: &apitest.OnePrincipalIdentity{Header: apitest.HeaderIdentity(database), LoginField: apitest.TourPrincipalLogin, PrincipalField: apitest.TourPrincipal},
	}
	registry := metrics.New()
	handler, traced, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Register:                 apptest.RegisterModules,
		Store:                    database,
		Metrics:                  registry,
		TestHooks:                server.hooks,
		IssueCreateScope:         server.issueCreateScope,
		EnvoyURL:                 listenerURL,
		App:                      &auth.AppConfig{ClientID: "Iv1.tour", PEM: callerAppKey(t)},
		GithubAPIBase:            githubURL,
		AgentSecretsURL:          secrets.Server.URL,
		BrokerTokens:             apitest.StubBrokerTokens(t, brokerTokens),
		Oidc:                     service.Verifier(t),
		ProjectRepositoryReaders: callerProjectRepositoryReaders,
		PrivacyStores:            callerPrivacyStores,
		PushPublicKey:            apitest.PushTestPublicKey,
		AccessAccounts:           callerProjectRepositoryReaders,
		SessionMoveConsumers:     callerProjectRepositoryReaders,
		Admins:                   callerAdmins,
		ExclusionRosterReaders:   callerExclusionRosterReaders,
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
	if server.hooks {
		callerHookedDocuments(t, served, &deps, database)
	}
	routes := map[string]core.ApiRouteForTest{}
	for _, route := range testserver.ServedRoutes(served) {
		if core.ApiRouteV2BoundForTest(route) {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	tour := &testserver.RouteTour{
		Handler: handler, Database: traced, Served: served, Routes: routes,
		Listener: listener, MoveRegistrations: moveRegistrations, Github: github, Secrets: secrets, BrokerTokens: brokerTokens,
		ServiceTokens:  service,
		AgentStream:    agentStream,
		PersonToken:    testserver.PersonalTokenOwnedBy(t, traced, "alice", model.ScopePerson),
		ScopelessToken: testserver.PersonalTokenOwnedBy(t, traced, "alice"),
		RewriteModel:   stand,
		Statements:     statements,
	}
	world := &callerWorld{
		server: server, handler: handler, database: traced, deps: deps, served: served,
		broker: brokerTokens, key: testserver.NewBrokerCaller(t), session: apitest.TourSession, tour: tour, registry: registry,
	}
	world.equip(t, service, iap)
	world.tieSessions(t, apitest.TourSession, apitest.TourRecipient)
	world.keepSessions(t)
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
		deps := (*api.ServerDepsForTest(w.served))
		deps.Identity = identities.cookie
		if name == "iap" {
			deps.Identity = identities.iap
		}
		deps.Metrics = metrics.New()
		mux := http.NewServeMux()
		served := apptest.RegisterModules(mux, (*api.ServerLifetimeForTest(w.served)), deps)
		testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })
		copy := *w
		copy.handler, copy.served, copy.deps, copy.registry = mux, served, deps, deps.Metrics
		selected = &copy
		w.signIns[name] = selected
	}
	for _, route := range testserver.ServedRoutes(selected.served) {
		if route.Method == mount.method && route.Pattern == mount.pattern {
			mount.route = route
			return selected, mount
		}
	}
	t.Fatalf("the concrete %s server mounts no %s", name, mount.Name())
	return nil, callerMount{}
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

func (w *callerWorld) equip(t *testing.T, service *apitest.ServiceTokenIssuer, iap *callerIAP) {
	t.Helper()
	w.said, w.personalTokens = map[string]bool{}, map[string]string{}
	w.upgradeDone = make(chan struct{}, 1)
	w.listener = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		defer func() {
			select {
			case w.upgradeDone <- struct{}{}:
			default:
			}
		}()
		w.handler.ServeHTTP(rw, r)
	}))
	testcleanup.Add(t, w.listener.Close)
	if created := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": callerOtherProject, "name": "The other project",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create %s: status=%d body=%s", callerOtherProject, created.Code, apitest.CutBody(created.Body.String()))
	}
	testserver.SeedMember(t, w.database, w.deps, callerRestricted, "restricted", callerOtherProject)
	testserver.SeedMember(t, w.database, w.deps, callerOutsider, "full", "")
	sessions := peoplestore.NewPgSessionStore(w.database.Pool)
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
	w.cut = apitest.DatabaseCut(t, w.database).String()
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
		apitest.AccessWrite(t, w.database, "make "+key+" private", func(tx pgx.Tx) error {
			if _, _, err := access.SetOwner(ctx, tx, w.deps.Events, key, "alice", by); err != nil {
				return err
			}
			_, _, err := access.SetVisibility(ctx, tx, w.deps.Events, key, model.ProjectPrivate, by)
			return err
		})
	}
	return keys
}

func (w *callerWorld) placeSession(t *testing.T, session, project string) {
	t.Helper()
	apitest.SeedExec(t, w.database, "place "+session+" in "+project+" alone", `
		with filled as (
			insert into session_projects_filled default values on conflict do nothing
		), left_before as (
			delete from session_projects where session_id = $1 and project_key <> $2
		)
		insert into session_projects (session_id, project_key) values ($1, $2) on conflict do nothing`, session, project)
	if err := access.TieSession(t.Context(), w.database.Pool, session, apitest.DrivePerson); err != nil {
		t.Fatalf("tie %s to a person who is no caller's: %v", session, err)
	}
}

// tieSessions makes the sessions alice's, as the first request of each does, on a server whose
// projects are public: she reads and answers there what a session of hers wrote.
func (w *callerWorld) tieSessions(t *testing.T, sessions ...string) {
	t.Helper()
	if !w.server.public {
		return
	}
	for _, session := range sessions {
		if err := access.TieSession(t.Context(), w.database.Pool, session, "alice"); err != nil {
			t.Fatalf("tie %s to alice: %v", session, err)
		}
	}
}

// callerSessionTables hold whose each session is and which projects it proved or reached, which
// decide who sees what it wrote. Every request of a session adds to them.
var callerSessionTables = []string{"session_owners", "session_projects", "session_reached_projects", "session_projects_filled"}

// keepSessions reads the rows that restoreSessions puts back before each mount.
func (w *callerWorld) keepSessions(t *testing.T) {
	t.Helper()
	w.sessions = map[string]string{}
	for _, table := range callerSessionTables {
		w.sessions[table] = w.strings(t, `select coalesce(jsonb_agg(to_jsonb(held)), '[]')::text from `+table+` held`)[0]
	}
}

// restoreSessions takes back what the requests before it told the world of its sessions, so that a
// mount is answered alike whichever mounts share its world.
func (w *callerWorld) restoreSessions(t *testing.T) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), w.database.Pool, func(tx pgx.Tx) error {
		for _, table := range callerSessionTables {
			if _, err := tx.Exec(t.Context(), `delete from `+table); err != nil {
				return err
			}
			if _, err := tx.Exec(t.Context(), `insert into `+table+` select * from jsonb_populate_recordset(null::`+table+`, $1::jsonb)`, w.sessions[table]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("put back whose the world's sessions are: %v", err)
	}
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
}

func (w *callerWorld) sessionToken(session, scope string, projects []string) string {
	return w.says(ciphertoken.Introspection{
		Active: true, Session: session, Person: "alice", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: projects,
		Scope: scope, ExpiresAt: time.Now().Add(apitest.PastTheRun).Unix(), ClientID: ciphertoken.ExchangeClientID, Thumbprint: w.key.Jkt,
	})
}

func (w *callerWorld) personSessionToken(session, person string, projects []string, personPod bool) string {
	return w.says(ciphertoken.Introspection{
		Active: true, Session: session, Person: person, ProjectScope: ciphertoken.ProjectScopePerson, Projects: projects,
		Scope: "dispatch.write", PersonPod: personPod, ExpiresAt: time.Now().Add(apitest.PastTheRun).Unix(),
		ClientID: ciphertoken.ExchangeClientID, Thumbprint: w.key.Jkt,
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
		w.broker.Says(token, answer)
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
	token := testserver.PersonalTokenOwnedBy(t, w.database, "alice", scopes...)
	w.personalTokens[name] = token
	return token
}

func (w *callerWorld) brokered(t *testing.T, send callerSend, token string) *http.Request {
	t.Helper()
	signed := w.key.Caller.Signed(t, send.method, apitest.TestServerURL+send.target, token)
	return send.Request(t, signed.Header.Get("Authorization"), signed.Header.Get("DPoP"))
}

func (w *callerWorld) latestProject(t *testing.T) string {
	t.Helper()
	if w.drive != nil {
		return apitest.DriveProject
	}
	made := w.strings(t, `select key from projects where key <> $1 order by created_at desc, key desc limit 1`, callerOtherProject)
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
	return slices.DeleteFunc(w.strings(t, `select key from projects order by key`), func(key string) bool { return key == callerOtherProject })
}
