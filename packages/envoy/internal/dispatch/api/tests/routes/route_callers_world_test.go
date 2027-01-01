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

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githuboauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modeltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	keysURL  string
	verifier *oidc.IAPVerifier
}

func newCallerIAP(t *testing.T) *callerIAP {
	t.Helper()
	keys := oidctest.New(t)
	signing := oidctest.NewES256Key(t, "callers-iap-key")
	keys.Publish(signing)
	iap := callerIAPAt(keys.URL() + "/keys")
	iap.keys, iap.signing = keys, signing
	return iap
}

func callerIAPAt(keysURL string) *callerIAP {
	return &callerIAP{keysURL: keysURL, verifier: oidc.NewIAPVerifier(callerIAPAudience, oidc.NewKeysAt(keysURL))}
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
	ended                          map[string]string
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
	upgradeDone                    chan struct{}
	fakes                          callerFakes
	appKey                         string
	armed                          []string
	note                           func(state sidebyside.State)
	aroundSocket                   func(t *testing.T, open func())
}

type callerFakes struct {
	GitHub        string `json:"github"`
	GitHubOAuth   string `json:"github_oauth,omitempty"`
	Envoy         string `json:"envoy"`
	AgentSecrets  string `json:"agent_secrets"`
	Broker        string `json:"broker"`
	ServiceIssuer string `json:"service_issuer"`
	IAPKeys       string `json:"iap_keys"`
	Model         string `json:"model,omitempty"`
}

func callerSignIn(database *store.Store, iapKeys, login string, principal auth.Principal) *callerIdentity {
	return &callerIdentity{
		cookie: identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: peoplestore.NewPgSessionStore(database.Pool)},
		iap:    callerIAPAt(iapKeys).identity(database),
		header: &apitest.OnePrincipalIdentity{Header: apitest.HeaderIdentity(database), LoginField: login, PrincipalField: principal},
	}
}

func callerReadsOptions(t *testing.T, server callerServer, fakes callerFakes, database *store.Store, appKey string) testserver.TestServerOptions {
	t.Helper()
	stream := agentstream.NewMemory()
	stream.SetHistory(apitest.PlannerSessionID, contracts.AgentStreamHistoryProbe, agentstream.Frame(fmt.Sprintf(
		`{"v":%d,"kind":"history","session_id":%q,"frames":[]}`, contracts.AgentStreamProtocol, apitest.PlannerSessionID)))
	return testserver.TestServerOptions{
		Register:                 apptest.RegisterModules,
		Store:                    database,
		TestHooks:                server.hooks,
		IssueCreateScope:         server.issueCreateScope,
		NoCompactionQueue:        true,
		DocumentRoomIdle:         apitest.RepairRoomsNeverIdleOut,
		SearchItemsWorkerRuns:    true,
		App:                      &auth.AppConfig{ClientID: apitest.DriveAppClientID, PEM: appKey},
		GithubAPIBase:            fakes.GitHub,
		Identity:                 callerSignIn(database, fakes.IAPKeys, apitest.DrivePerson, apitest.DrivePrincipal),
		GithubOAuth:              githuboauth.New(apitest.DriveAppClientID, apitest.DriveAppClientSecret, fakes.GitHubOAuth, fakes.GitHubOAuth),
		EnvoyURL:                 fakes.Envoy,
		MergeWindowRepos:         []string{apitest.DriveWindowRepo},
		MergeWindowQueueCaps:     mergewindow.QueueCaps{apitest.DriveWindowRepo: apitest.DriveWindowCap},
		DashboardAssets:          testserver.HoldingSourceMap(apitest.DriveSourceMap),
		CiStamps:                 testserver.StampedCIStamps{},
		Oidc:                     apitest.ServiceVerifierAt(t, fakes.ServiceIssuer),
		ProjectRepositoryReaders: callerProjectRepositoryReaders,
		PrivacyStores:            callerPrivacyStores,
		AccessAccounts:           callerProjectRepositoryReaders,
		SessionMoveConsumers:     callerProjectRepositoryReaders,
		Admins:                   callerAdmins,
		ExclusionRosterReaders:   callerExclusionRosterReaders,
		AgentStream:              stream,
		AgentSecretsURL:          fakes.AgentSecrets,
		BrokerTokens:             apitest.StubBrokerTokensAt(t, fakes.Broker, apitest.ServeDelegationForTest),
		ListenerRosterUncached:   true,
		Logger:                   callerQuiet,
		DocumentLogger:           callerQuiet,
	}
}

func callerWritesOptions(t *testing.T, server callerServer, fakes callerFakes, database *store.Store, appKey string) testserver.TestServerOptions {
	t.Helper()
	agentStream := agentstream.NewMemory()
	agentStream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	return testserver.TestServerOptions{
		Register:                 apptest.RegisterModules,
		Store:                    database,
		TestHooks:                server.hooks,
		IssueCreateScope:         server.issueCreateScope,
		NoCompactionQueue:        true,
		DocumentRoomIdle:         apitest.RepairRoomsNeverIdleOut,
		EnvoyURL:                 fakes.Envoy,
		App:                      &auth.AppConfig{ClientID: "Iv1.tour", PEM: appKey},
		GithubAPIBase:            fakes.GitHub,
		AgentSecretsURL:          fakes.AgentSecrets,
		BrokerTokens:             apitest.StubBrokerTokensAt(t, fakes.Broker, apitest.ServeDelegationForTest),
		Oidc:                     apitest.ServiceVerifierAt(t, fakes.ServiceIssuer),
		ProjectRepositoryReaders: callerProjectRepositoryReaders,
		PrivacyStores:            core.PrivacyStores{callerProjectRepositoryReaders[0]: "archive", {Subject: apitest.PrivacyTestStoreSubject}: "archive"},
		PushPublicKey:            apitest.PushTestPublicKey,
		AccessAccounts:           append(slices.Clone(callerProjectRepositoryReaders), core.ServiceSubject{Subject: apitest.TourAccessAccount}),
		SessionMoveConsumers:     append(slices.Clone(callerProjectRepositoryReaders), core.ServiceSubject{Subject: apitest.SessionMoveWatch}),
		Admins:                   callerAdmins,
		ExclusionRosterReaders:   map[string]string{apitest.DriveProject: callerRosterService, apitest.TourExclusionProject: apitest.TourExclusionService},
		ListenerRosterUncached:   true,
		Logger:                   callerQuiet,
		DocumentLogger:           callerQuiet,
		AgentStream:              agentStream,
		RewriteDefine:            requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(fakes.Model), Rules: reviewer.DefaultRules}),
		DashboardAssets:          testserver.HoldingSourceMap(apitest.TourSourceMap),
		Identity:                 callerSignIn(database, fakes.IAPKeys, apitest.TourPrincipalLogin, apitest.TourPrincipal),
		CiStamps:                 testserver.StampedCIStamps{},
	}
}

var callerQuiet = slog.New(slog.DiscardHandler)

var callerProjectRepositoryReaders = []core.ServiceSubject{{Subject: apitest.ProjectRepositoryReader}}

var callerPrivacyStores = core.PrivacyStores{callerProjectRepositoryReaders[0]: "archive"}

var callerAdmins = []string{"alice"}

const callerRosterService = "roster-reader"

var callerExclusionRosterReaders = map[string]string{apitest.DriveProject: callerRosterService}

var callerReadsSessions = strings.TrimSuffix(apitest.DriveSessionsJSON, "]") + `,{"session_id":"` + callerSentSession +
	`","title":"The session of the broadcast","roles":[],"capabilities":["btw"],"state":"live","last_seen":1763600000000}]`

func callerReadsListener(t *testing.T) string {
	t.Helper()
	return testserver.DriveListener(t, callerReadsSessions, map[string][]string{apitest.DriveSession: {
		"notifications.dispatch.issue." + apitest.DriveProject + "-1.>", "notifications.dispatch.document." + apitest.DriveProject + ".>"}})
}

func newCallerReads(t *testing.T, server callerServer, service *apitest.ServiceTokenIssuer, iap *callerIAP, logs *slog.Logger) *callerWorld {
	t.Helper()
	raw := storetest.Open(t)
	drive := &testserver.DriveWorld{Raw: raw, Tracer: &apitest.PoolStatements{}, Github: &testserver.DriveGitHub{}, Values: map[string]string{}}
	githubBase := drive.Github.Serve(t)
	broker := ciphertokentest.NewStubBroker(t)
	fakes := callerFakes{
		GitHub:        callerReadsGitHub(t, githubBase),
		GitHubOAuth:   githubBase,
		Envoy:         callerReadsListener(t),
		AgentSecrets:  apitest.NewTourSecretsBroker(t).Server.URL,
		Broker:        broker.Server.URL,
		ServiceIssuer: service.URL(),
		IAPKeys:       iap.keysURL,
	}
	appKey := callerAppKey(t)
	options := callerReadsOptions(t, server, fakes, raw, appKey)
	options.Logger, options.DocumentLogger = logs, logs
	options.Metrics = metrics.New()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	drive.Rig = &testserver.BrokerTokenRig{Handler: handler, Deps: deps, Database: database, Broker: broker, Served: served}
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
	var armed []string
	if server.hooks {
		armed = callerPauses(drive.Values["spec"])
		armSideBySidePauses(t, drive.Rig.Handler, armed)
	}
	world := &callerWorld{
		server: server, handler: drive.Rig.Handler, database: raw, deps: drive.Rig.Deps, served: drive.Rig.Served,
		broker: drive.Rig.Broker, key: drive.Caller, session: apitest.DriveSession, drive: drive, fakes: fakes, appKey: appKey, armed: armed,
		registry: options.Metrics,
	}
	world.placeSession(t, callerSentSession, apitest.DriveProject)
	world.equip(t, service, iap)
	apitest.SeedSession(t, raw, apitest.PlannerSessionID, apitest.DriveProject)
	apitest.SeedExec(t, raw, "tie the agent of the history read to alice",
		`insert into session_owners (session_id, login) values ($1, 'alice')`, apitest.PlannerSessionID)
	return world
}

func callerPauses(spec string) []string {
	var targets []string
	for _, pause := range []string{"live-write-pauses/after-commit", "socket-pauses/before-token", "write-pauses/after-read", "compaction-pauses/after-fold"} {
		targets = append(targets, "/api/v1/artifacts/"+spec+"/_test/"+pause)
	}
	return targets
}

func armSideBySidePauses(t *testing.T, handler http.Handler, targets []string) {
	t.Helper()
	testcleanup.Add(t, func() {
		for _, target := range targets {
			apitest.DispatchRequest(t, handler, http.MethodDelete, target, nil, "alice")
		}
	})
	for _, target := range targets {
		if armed := apitest.DispatchRequest(t, handler, http.MethodPut, target, nil, "alice"); armed.Code != http.StatusNoContent {
			t.Fatalf("arm the pause %s: status=%d body=%s", target, armed.Code, apitest.CutBody(armed.Body.String()))
		}
	}
}

func newCallerWrites(t *testing.T, server callerServer, service *apitest.ServiceTokenIssuer, iap *callerIAP, logs *slog.Logger) *callerWorld {
	t.Helper()
	database := storetest.Open(t)
	fakeURL, listener := testserver.NewFakeListener(t, nil, nil)
	moveRegistrations := &sync.Map{}
	github := &apitest.TourGitHub{Answers: map[string]http.HandlerFunc{}}
	secrets := apitest.NewTourSecretsBroker(t)
	brokerTokens := ciphertokentest.NewStubBroker(t)
	stand := modeltest.New(t,
		modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: `{"body":"Which way does the tour go?","options":[],"multiple":false}`}},
		modeltest.Rule{Contains: apitest.DefineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"tour","meaning":"The way the tour goes.","links":[]}]}`}},
	)
	fakes := callerFakes{
		GitHub:        callerWritesGitHub(t, github),
		Envoy:         testserver.TourDeliveryListener(t, fakeURL, moveRegistrations),
		AgentSecrets:  secrets.Server.URL,
		Broker:        brokerTokens.Server.URL,
		ServiceIssuer: service.URL(),
		IAPKeys:       iap.keysURL,
		Model:         stand.URL,
	}
	appKey := callerAppKey(t)
	options := callerWritesOptions(t, server, fakes, database, appKey)
	options.Logger, options.DocumentLogger = logs, logs
	options.Metrics = metrics.New()
	statements := &apitest.StatementCounter{}
	options.Tracer = statements
	handler, traced, deps, served := testserver.NewRegisteredTestServer(t, options)
	if server.hooks {
		callerHookedDocuments(t, served, &deps, database)
	}
	routes := map[string]core.ApiRouteForTest{}
	for _, route := range testserver.ServedRoutes(served) {
		if core.ApiRouteV2BoundForTest(route) || strings.HasPrefix(route.Pattern, "/api/v2/_test/") {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	tour := &testserver.RouteTour{
		Handler: handler, Database: traced, Served: served, Routes: routes,
		Listener: listener, MoveRegistrations: moveRegistrations, Github: github, Secrets: secrets, BrokerTokens: brokerTokens,
		ServiceTokens:  service,
		AgentStream:    options.AgentStream.(*agentstream.Memory),
		PersonToken:    testserver.PersonalTokenOwnedBy(t, traced, "alice", model.ScopePerson),
		ScopelessToken: testserver.PersonalTokenOwnedBy(t, traced, "alice"),
		RewriteModel:   stand,
		Statements:     statements,
	}
	world := &callerWorld{
		server: server, handler: handler, database: traced, deps: deps, served: served,
		broker: brokerTokens, key: testserver.NewBrokerCaller(t), session: apitest.TourSession, tour: tour, fakes: fakes, appKey: appKey,
		registry: options.Metrics,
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
		Logger: deps.Logger, TestHooks: true, RoomIdleTimeout: apitest.RepairRoomsNeverIdleOut, NoCompactionQueue: true,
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
	watchQuietDocuments(apitest.CleanupsOf(t), database, served, service)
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
	if created := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v2/projects", map[string]string{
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
		for _, key := range w.strings(t, `select key from projects order by created_at, key`) {
			if !w.claimed[key] {
				w.claimed[key] = true
				made = append(made, key)
			}
		}
		return made
	}
	ctx := context.Background()
	keys := w.strings(t, `select key from projects where visibility <> $1 order by created_at, key`, model.ProjectPrivate)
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
		with left_before as (
			delete from session_projects where session_id = $1 and project_key <> $2
		)
		insert into session_projects (session_id, project_key) values ($1, $2) on conflict do nothing`, session, project)
	if err := access.TieSession(t.Context(), w.database.Pool, session, apitest.DrivePerson); err != nil {
		t.Fatalf("tie %s to a person who is no caller's: %v", session, err)
	}
}

// sessionPlace answers what puts session back where it stands now after placeSession moved it:
// other requests and steps of the same world read whether a caller sees it.
func (w *callerWorld) sessionPlace(t *testing.T, session string) func() {
	t.Helper()
	projects := w.strings(t, `select project_key from session_projects where session_id = $1`, session)
	owners := w.strings(t, `select login from session_owners where session_id = $1`, session)
	return func() {
		apitest.SeedExec(t, w.database, "put "+session+" back where it stood", `
			with left_behind as (
				delete from session_projects where session_id = $1 and project_key <> all($2::text[])
			), untied as (
				delete from session_owners where session_id = $1 and login <> all($3::text[])
			)
			insert into session_projects (session_id, project_key)
			select $1::text, unnest($2::text[]) except select session_id, project_key from session_projects`,
			session, projects, owners)
	}
}

func TestASessionThatASweepPlacedIsPutBackWhereItStood(t *testing.T) {
	w := &callerWorld{database: storetest.Open(t)}
	for _, project := range []string{"STOOD", "SWEPT"} {
		apitest.SeedExec(t, w.database, "the project "+project, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project)
	}
	apitest.SeedExec(t, w.database, "place the session", `insert into session_projects (session_id, project_key) values ('placed', 'STOOD')`)
	state := func() []string {
		return w.strings(t, `
			select 'in ' || project_key from session_projects union all select 'tied to ' || login from session_owners
			union all select 'the pairs are filled' from session_projects_filled order by 1`)
	}
	before := state()
	putBack := w.sessionPlace(t, "placed")
	w.placeSession(t, "placed", "SWEPT")
	if swept := state(); !slices.Contains(swept, "in SWEPT") || slices.Contains(swept, "in STOOD") {
		t.Fatalf("a placed session leaves %q, want it in SWEPT alone", swept)
	}
	putBack()
	if after := state(); !slices.Equal(after, before) {
		t.Errorf("a session put back leaves %q, want %q as before", after, before)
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
		key := w.tour.Project(t)
		w.privatize(t)
		return key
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
