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
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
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
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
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
)

const (
	callerRestricted   = "restricted@example.com"
	callerOutsider     = "outsider@example.com"
	CallerOtherProject = "OTHER"
	callerOtherSession = "ses_caller_other0001"
	callerSentSession  = "ses_caller_sent00001"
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
	Cookie identity.CookieIdentity
	Iap    identity.IAPIdentity
	header *apitest.OnePrincipalIdentity
}

var CallerPrincipal = auth.Principal{Issuer: "https://issuer.callers.example", Subject: "callers-subject-alice"}

func (i *CallerIdentity) Login(r *http.Request) (string, error) {
	switch {
	case auth.HasSessionCookie(r):
		return i.Cookie.Login(r)
	case identity.HasIAPAssertion(r):
		return i.Iap.Login(r)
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
	keysURL  string
	verifier *oidc.IAPVerifier
}

func NewCallerIAP(t *testing.T) *callerIAP {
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

type CallerWorld struct {
	Server                         CallerServer
	Handler                        http.Handler
	Database                       *store.Store
	Deps                           core.Deps
	Served                         *api.ServerForTest
	broker                         *ciphertokentest.StubBroker
	Key                            *testserver.BrokerCaller
	cookies                        map[string]*http.Cookie
	personalTokens                 map[string]string
	Ended                          map[string]string
	iapAssertion                   string
	ServiceListed, serviceUnlisted string
	Cut                            string
	Session                        string
	claimed                        map[string]bool
	said                           map[string]bool
	Drive                          *testserver.DriveWorld
	Tour                           *testserver.RouteTour
	listener                       *httptest.Server
	SignIns                        map[string]*CallerWorld
	Registry                       *metrics.Registry
	upgradeDone                    chan struct{}
	Fakes                          CallerFakes
	AppKey                         string
	Armed                          []string
	Note                           func(state sidebyside.State)
	SocketServed                   func(t *testing.T)
	process                        ProcessConfig
	admin                          string
	principalCookies               map[string]*http.Cookie
	members                        *memberResources
}

type CallerFakes struct {
	GitHub        string `json:"github"`
	GitHubOAuth   string `json:"github_oauth,omitempty"`
	Envoy         string `json:"envoy"`
	AgentSecrets  string `json:"agent_secrets"`
	Broker        string `json:"broker"`
	ServiceIssuer string `json:"service_issuer"`
	IAPKeys       string `json:"iap_keys"`
	Model         string `json:"model,omitempty"`
}

func callerSignIn(database *store.Store, iapKeys, login string, principal auth.Principal) *CallerIdentity {
	return &CallerIdentity{
		Cookie: identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: peoplestore.NewPgSessionStore(database.Pool)},
		Iap:    callerIAPAt(iapKeys).identity(database),
		header: &apitest.OnePrincipalIdentity{Header: apitest.HeaderIdentity(database), LoginField: login, PrincipalField: principal},
	}
}

func CallerReadsOptions(t *testing.T, server CallerServer, fakes CallerFakes, database *store.Store, appKey string) testserver.TestServerOptions {
	t.Helper()
	stream := agentstream.NewMemory()
	stream.SetHistory(apitest.PlannerSessionID, contracts.AgentStreamHistoryProbe, agentstream.Frame(fmt.Sprintf(
		`{"v":%d,"kind":"history","session_id":%q,"frames":[]}`, contracts.AgentStreamProtocol, apitest.PlannerSessionID)))
	return testserver.TestServerOptions{
		Register:                 apptest.RegisterModules,
		Store:                    database,
		TestHooks:                server.Hooks,
		IssueCreateScope:         server.IssueCreateScope,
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
		ProjectRepositoryReaders: CallerProjectRepositoryReaders,
		PrivacyStores:            callerPrivacyStores,
		AccessAccounts:           CallerProjectRepositoryReaders,
		SessionMoveConsumers:     CallerProjectRepositoryReaders,
		Admins:                   CallerAdmins,
		ExclusionRosterReaders:   CallerExclusionRosterReaders,
		AgentStream:              stream,
		AgentSecretsURL:          fakes.AgentSecrets,
		BrokerTokens:             apitest.StubBrokerTokensAt(t, fakes.Broker, apitest.ServeDelegationForTest),
		ListenerRosterUncached:   true,
		Logger:                   CallerQuiet,
		DocumentLogger:           CallerQuiet,
	}
}

func CallerWritesOptions(t *testing.T, server CallerServer, fakes CallerFakes, database *store.Store, appKey string) testserver.TestServerOptions {
	t.Helper()
	agentStream := agentstream.NewMemory()
	agentStream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	return testserver.TestServerOptions{
		Register:                 apptest.RegisterModules,
		Store:                    database,
		TestHooks:                server.Hooks,
		IssueCreateScope:         server.IssueCreateScope,
		NoCompactionQueue:        true,
		DocumentRoomIdle:         apitest.RepairRoomsNeverIdleOut,
		EnvoyURL:                 fakes.Envoy,
		App:                      &auth.AppConfig{ClientID: "Iv1.tour", PEM: appKey},
		GithubAPIBase:            fakes.GitHub,
		AgentSecretsURL:          fakes.AgentSecrets,
		BrokerTokens:             apitest.StubBrokerTokensAt(t, fakes.Broker, apitest.ServeDelegationForTest),
		Oidc:                     apitest.ServiceVerifierAt(t, fakes.ServiceIssuer),
		ProjectRepositoryReaders: CallerProjectRepositoryReaders,
		PrivacyStores:            core.PrivacyStores{CallerProjectRepositoryReaders[0]: "archive", {Subject: apitest.PrivacyTestStoreSubject}: "archive"},
		PushPublicKey:            apitest.PushTestPublicKey,
		AccessAccounts:           append(slices.Clone(CallerProjectRepositoryReaders), core.ServiceSubject{Subject: apitest.TourAccessAccount}),
		SessionMoveConsumers:     append(slices.Clone(CallerProjectRepositoryReaders), core.ServiceSubject{Subject: apitest.SessionMoveWatch}),
		Admins:                   CallerAdmins,
		ExclusionRosterReaders:   map[string]string{apitest.DriveProject: callerRosterService, apitest.TourExclusionProject: apitest.TourExclusionService},
		ListenerRosterUncached:   true,
		Logger:                   CallerQuiet,
		DocumentLogger:           CallerQuiet,
		AgentStream:              agentStream,
		RewriteDefine:            requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(fakes.Model), Rules: reviewer.DefaultRules}),
		DashboardAssets:          testserver.HoldingSourceMap(apitest.TourSourceMap),
		Identity:                 callerSignIn(database, fakes.IAPKeys, apitest.TourPrincipalLogin, apitest.TourPrincipal),
		CiStamps:                 testserver.StampedCIStamps{},
	}
}

var CallerQuiet = slog.New(slog.DiscardHandler)

var CallerProjectRepositoryReaders = []core.ServiceSubject{{Subject: apitest.ProjectRepositoryReader}}

var callerPrivacyStores = core.PrivacyStores{CallerProjectRepositoryReaders[0]: "archive"}

var CallerAdmins = []string{"alice"}

const callerRosterService = "roster-reader"

var CallerExclusionRosterReaders = map[string]string{apitest.DriveProject: callerRosterService}

var callerReadsSessions = strings.TrimSuffix(apitest.DriveSessionsJSON, "]") + `,{"session_id":"` + callerSentSession +
	`","title":"The session of the broadcast","roles":[],"capabilities":["btw"],"state":"live","last_seen":1763600000000}]`

func CallerReadsListener(t *testing.T) string {
	t.Helper()
	return testserver.DriveListener(t, callerReadsSessions, map[string][]string{apitest.DriveSession: {
		"notifications.dispatch.issue." + apitest.DriveProject + "-1.>", "notifications.dispatch.document." + apitest.DriveProject + ".>"}})
}

func NewCallerWorld(t *testing.T, server CallerServer, mount CallerMount, service *apitest.ServiceTokenIssuer, iap *callerIAP) *CallerWorld {
	t.Helper()
	if mount.Method == http.MethodGet {
		return NewCallerReads(t, server, service, iap, CallerQuiet)
	}
	return NewCallerWrites(t, server, service, iap, CallerQuiet)
}

func NewCallerReads(t *testing.T, server CallerServer, service *apitest.ServiceTokenIssuer, iap *callerIAP, logs *slog.Logger, options ...Option) *CallerWorld {
	t.Helper()
	raw := storetest.Open(t)
	config := callerConfiguration(t, options)
	drive := &testserver.DriveWorld{Raw: raw, Tracer: &apitest.PoolStatements{}, Github: &testserver.DriveGitHub{}, Values: map[string]string{}}
	githubBase := drive.Github.Serve(t)
	broker := ciphertokentest.NewStubBroker(t)
	fakes := CallerFakes{
		GitHub:        callerReadsGitHub(t, githubBase),
		GitHubOAuth:   githubBase,
		Envoy:         CallerReadsListener(t),
		AgentSecrets:  apitest.NewTourSecretsBroker(t).Server.URL,
		Broker:        broker.Server.URL,
		ServiceIssuer: service.URL(),
		IAPKeys:       iap.keysURL,
	}
	var members *memberResources
	if config.members {
		members = newMemberResources(t, fakes.Envoy, fakes.GitHub)
		fakes.Envoy, fakes.GitHub, fakes.AgentSecrets = members.envoyURL, members.githubURL, members.secrets.Server.URL
	}
	appKey := callerAppKey(t)
	serving := CallerReadsOptions(t, server, fakes, raw, appKey)
	serving.Logger, serving.DocumentLogger = logs, logs
	serving.Metrics = metrics.New()
	serving.Admins = config.admins
	if members != nil {
		members.options(&serving)
	}
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, serving)
	drive.Rig = &testserver.BrokerTokenRig{Handler: handler, Deps: deps, Database: database, Broker: broker, Served: served}
	if server.Hooks {
		CallerHookedDocuments(t, drive.Rig.Served, &drive.Rig.Deps, raw)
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
	if members != nil {
		members.seedWindow(t, raw)
		members.publishSourceMap(t, raw)
		members.bus.verifyHead(t, drive.Values["githubOwner"], drive.Values["githubRepo"])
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
	var armed []string
	if server.Hooks && members == nil {
		armed = CallerPauses(drive.Values["spec"])
		ArmSideBySidePauses(t, drive.Rig.Handler, armed)
	}
	world := &CallerWorld{
		Server: server, Handler: drive.Rig.Handler, Database: raw, Deps: drive.Rig.Deps, Served: drive.Rig.Served,
		broker: drive.Rig.Broker, Key: drive.Caller, Session: apitest.DriveSession, Drive: drive, Fakes: fakes, AppKey: appKey, Armed: armed,
		Registry: serving.Metrics,
		admin:    config.administrator,
		process: ProcessConfig{EnvoyURL: fakes.Envoy, GitHubURL: fakes.GitHub, AppClientID: apitest.DriveAppClientID, AppKey: appKey,
			SecretsURL: fakes.AgentSecrets, OIDCIssuer: service.URL(), Administrator: config.administrator},
	}
	if members != nil {
		world.members = members
		world.Tour = members.tour(t, world, service)
		world.process.ModelURL = members.model.URL
		world.process.NATSURL = members.bus.url
		world.process.MergeWindowWorkerURL = members.workerURL
	}
	world.PlaceSession(t, callerSentSession, apitest.DriveProject)
	world.equip(t, service, iap)
	apitest.SeedSession(t, raw, apitest.PlannerSessionID, apitest.DriveProject)
	apitest.SeedExec(t, raw, "tie the sessions that the reads name to alice, as the last person whose credential proved them",
		`insert into session_owners (session_id, login) values ($1, 'alice'), ($2, 'alice')`, apitest.PlannerSessionID, apitest.DriveSession)
	if config.administrator != "" {
		world.seedProcessSignIns(t)
	}
	return world
}

func CallerPauses(spec string) []string {
	var targets []string
	for _, pause := range []string{"live-write-pauses/after-commit", "socket-pauses/before-token", "write-pauses/after-read", "compaction-pauses/after-fold"} {
		targets = append(targets, "/api/v1/artifacts/"+spec+"/_test/"+pause)
	}
	return targets
}

func ArmSideBySidePauses(t *testing.T, handler http.Handler, targets []string) {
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

func NewCallerWrites(t *testing.T, server CallerServer, service *apitest.ServiceTokenIssuer, iap *callerIAP, logs *slog.Logger, options ...Option) *CallerWorld {
	t.Helper()
	database := storetest.Open(t)
	config := callerConfiguration(t, options)
	appKey := callerAppKey(t)
	fakeURL, listener := testserver.NewFakeListener(t, nil, nil)
	moveRegistrations := &sync.Map{}
	github := &apitest.TourGitHub{Answers: map[string]http.HandlerFunc{}}
	secrets := apitest.NewTourSecretsBroker(t)
	brokerTokens := ciphertokentest.NewStubBroker(t)
	stand := modeltest.New(t,
		modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: `{"body":"Which way does the tour go?","options":[],"multiple":false}`}},
		modeltest.Rule{Contains: apitest.DefineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"tour","meaning":"The way the tour goes.","links":[]}]}`}},
	)
	fakes := CallerFakes{
		GitHub:        callerWritesGitHub(t, github),
		Envoy:         testserver.TourDeliveryListener(t, fakeURL, moveRegistrations),
		AgentSecrets:  secrets.Server.URL,
		Broker:        brokerTokens.Server.URL,
		ServiceIssuer: service.URL(),
		IAPKeys:       iap.keysURL,
		Model:         stand.URL,
	}
	serving := CallerWritesOptions(t, server, fakes, database, appKey)
	serving.Logger, serving.DocumentLogger = logs, logs
	serving.Metrics = metrics.New()
	serving.Admins = config.admins
	statements := &apitest.StatementCounter{}
	serving.Tracer = statements
	handler, traced, deps, served := testserver.NewRegisteredTestServer(t, serving)
	if server.Hooks {
		CallerHookedDocuments(t, served, &deps, database)
	}
	routes := map[string]core.ApiRouteForTest{}
	for _, route := range testserver.ServedRoutes(served) {
		if testserver.Toured(route) || strings.HasPrefix(route.Pattern, "/api/v2/_test/") {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	tour := &testserver.RouteTour{
		Handler: handler, Database: traced, Served: served, Routes: routes,
		Listener: listener, MoveRegistrations: moveRegistrations, Github: github, Secrets: secrets, BrokerTokens: brokerTokens,
		ServiceTokens:  service,
		AgentStream:    serving.AgentStream.(*agentstream.Memory),
		PersonToken:    testserver.PersonalTokenOwnedBy(t, traced, "alice", model.ScopePerson),
		ScopelessToken: testserver.PersonalTokenOwnedBy(t, traced, "alice"),
		RewriteModel:   stand,
		Statements:     statements,
	}
	world := &CallerWorld{
		Server: server, Handler: handler, Database: traced, Deps: deps, Served: served,
		broker: brokerTokens, Key: testserver.NewBrokerCaller(t), Session: apitest.TourSession, Tour: tour, Fakes: fakes, AppKey: appKey,
		Registry: serving.Metrics,
		admin:    config.administrator,
		process: ProcessConfig{EnvoyURL: fakes.Envoy, GitHubURL: fakes.GitHub, AppClientID: "Iv1.tour", AppKey: appKey,
			SecretsURL: fakes.AgentSecrets, OIDCIssuer: service.URL(), ModelURL: fakes.Model, Administrator: config.administrator},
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
	if w.SignIns == nil {
		w.SignIns = map[string]*CallerWorld{}
	}
	selected := w.SignIns[name]
	if selected == nil {
		identities := w.Deps.Identity.(*CallerIdentity)
		deps := (*api.ServerDepsForTest(w.Served))
		deps.Identity = identities.Cookie
		if name == "iap" {
			deps.Identity = identities.Iap
		}
		deps.Metrics = metrics.New()
		mux := http.NewServeMux()
		served := apptest.RegisterModules(mux, (*api.ServerLifetimeForTest(w.Served)), deps)
		testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })
		copy := *w
		copy.Handler, copy.Served, copy.Deps, copy.Registry = mux, served, deps, deps.Metrics
		selected = &copy
		w.SignIns[name] = selected
	}
	for _, route := range testserver.ServedRoutes(selected.Served) {
		if route.Method == mount.Method && route.Pattern == mount.Pattern {
			mount.Route = route
			return selected, mount
		}
	}
	t.Fatalf("the concrete %s server mounts no %s", name, mount.Name())
	return nil, CallerMount{}
}

func CallerHookedDocuments(t *testing.T, served *api.ServerForTest, deps *core.Deps, database *store.Store) {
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

func (w *CallerWorld) equip(t *testing.T, service *apitest.ServiceTokenIssuer, iap *callerIAP) {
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
		w.Handler.ServeHTTP(rw, r)
	}))
	testcleanup.Add(t, w.listener.Close)
	if created := apitest.DispatchRequest(t, w.Handler, http.MethodPost, "/api/v2/projects", map[string]string{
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
	w.ServiceListed = service.Mint(t, service.Signing, service.Claims(apitest.ProjectRepositoryReader, apitest.ServiceTokenAudience))
	w.serviceUnlisted = service.MintMethod(t, apitest.ServiceTokenAudience)
	w.Privatize(t)
	w.Cut = apitest.DatabaseCut(t, w.Database).String()
}

func (w *CallerWorld) Privatize(t *testing.T) []string {
	t.Helper()
	if w.Server.Public {
		if w.claimed == nil {
			w.claimed = map[string]bool{}
		}
		var made []string
		for _, key := range w.Strings(t, `select key from projects order by created_at, key`) {
			if !w.claimed[key] {
				w.claimed[key] = true
				made = append(made, key)
			}
		}
		return made
	}
	ctx := context.Background()
	keys := w.Strings(t, `select key from projects where visibility <> $1 order by created_at, key`, model.ProjectPrivate)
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

// PlaceSession puts session in project alone, tied to a person whom no caller of the world is.
func (w *CallerWorld) PlaceSession(t *testing.T, session, project string) {
	t.Helper()
	apitest.SeedExec(t, w.Database, "place "+session+" in "+project+" alone", `
		with left_before as (
			delete from session_projects where session_id = $1 and project_key <> $2
		)
		insert into session_projects (session_id, project_key) values ($1, $2) on conflict do nothing`, session, project)
	if _, err := access.TieSession(t.Context(), w.Database.Pool, session, apitest.DrivePerson, access.ProofHeld); err != nil {
		t.Fatalf("tie %s to a person who is no caller's: %v", session, err)
	}
}

// SessionPlace answers what puts session back where it stands now after PlaceSession moved it:
// other requests and steps of the same world read whether a caller sees it.
func (w *CallerWorld) SessionPlace(t *testing.T, session string) func() {
	t.Helper()
	projects := w.Strings(t, `select project_key from session_projects where session_id = $1`, session)
	owners := w.Strings(t, `select login from session_owners where session_id = $1`, session)
	return func() {
		apitest.SeedExec(t, w.Database, "put "+session+" back where it stood", `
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

func (w *CallerWorld) Strings(t *testing.T, statement string, args ...any) []string {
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
	Project  string
	Projects []string
	Session  string
	Person   bool
}

func (w *CallerWorld) SessionToken(session, scope string, projects []string) string {
	return w.Says(ciphertoken.Introspection{
		Active: true, Session: session, Person: "alice", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: projects,
		Scope: scope, ExpiresAt: time.Now().Add(apitest.PastTheRun).Unix(), ClientID: ciphertoken.ExchangeClientID, Thumbprint: w.Key.Jkt,
	})
}

func (w *CallerWorld) PersonSessionToken(session, person string, projects []string, personPod bool) string {
	return w.Says(ciphertoken.Introspection{
		Active: true, Session: session, Person: person, ProjectScope: ciphertoken.ProjectScopePerson, Projects: projects,
		Scope: "dispatch.write", PersonPod: personPod, ExpiresAt: time.Now().Add(apitest.PastTheRun).Unix(),
		ClientID: ciphertoken.ExchangeClientID, Thumbprint: w.Key.Jkt,
	})
}

func (w *CallerWorld) SessionCaller(session string, target CallerTarget) string {
	if !target.Person {
		return w.SessionToken(session, "dispatch.write", []string{target.Project})
	}
	return w.PersonSessionToken(session, "alice", target.Projects, false)
}

func (w *CallerWorld) Says(answer ciphertoken.Introspection) string {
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

func (w *CallerWorld) PersonalToken(t *testing.T, scopes ...string) string {
	t.Helper()
	name := strings.Join(scopes, " ")
	if token, minted := w.personalTokens[name]; minted {
		return token
	}
	token := testserver.PersonalTokenOwnedBy(t, w.Database, "alice", scopes...)
	w.personalTokens[name] = token
	return token
}

func (w *CallerWorld) Brokered(t *testing.T, send CallerSend, token string) *http.Request {
	t.Helper()
	signed := w.Key.Caller.Signed(t, send.Method, apitest.TestServerURL+send.Target, token)
	return send.Request(t, signed.Header.Get("Authorization"), signed.Header.Get("DPoP"))
}

func (w *CallerWorld) latestProject(t *testing.T) string {
	t.Helper()
	if w.Drive != nil {
		return apitest.DriveProject
	}
	made := w.Strings(t, `select key from projects where key <> $1 order by created_at desc, key desc limit 1`, CallerOtherProject)
	if len(made) == 0 {
		key := w.Tour.Project(t)
		w.Privatize(t)
		return key
	}
	return made[0]
}

func (w *CallerWorld) projectsOf(t *testing.T) []string {
	t.Helper()
	if w.Drive == nil {
		return nil
	}
	return slices.DeleteFunc(w.Strings(t, `select key from projects order by key`), func(key string) bool { return key == CallerOtherProject })
}
