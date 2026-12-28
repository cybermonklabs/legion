//go:build testhooks

package api

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/listenerwire"
)

type routeTour struct {
	handler                     http.Handler
	database                    *store.Store
	served                      *server
	routes                      map[string]apiRoute
	listener                    *fakeListener
	agentStream                 *agentstream.Memory
	github                      *tourGitHub
	secrets                     *tourSecretsBroker
	brokerTokens                *ciphertokentest.StubBroker
	brokerAnswersMu             sync.Mutex
	brokerAnswers               map[string]ciphertoken.Introspection
	serviceTokens               *serviceTokenIssuer
	moves                       *tourMoveRegistrations
	personToken, scopelessToken string
	rewriteModel                *modeltest.Model
	statements                  *statementCounter
	keys                        atomic.Int32
}

func (tour *routeTour) brokerSays(token string, answer ciphertoken.Introspection) {
	tour.brokerTokens.Says(token, answer)
	tour.brokerAnswersMu.Lock()
	defer tour.brokerAnswersMu.Unlock()
	if tour.brokerAnswers == nil {
		tour.brokerAnswers = make(map[string]ciphertoken.Introspection)
	}
	tour.brokerAnswers[token] = answer
}

func (tour *routeTour) brokerAnswer(token string) (ciphertoken.Introspection, bool) {
	tour.brokerAnswersMu.Lock()
	defer tour.brokerAnswersMu.Unlock()
	answer, told := tour.brokerAnswers[token]
	return answer, told
}

func (tour *routeTour) expectedTie(token string) string {
	answer, told := tour.brokerAnswer(token)
	if !told || answer.Person == "" || answer.ProjectScope == ciphertoken.ProjectScopeResults {
		return ""
	}
	return answer.Session + " " + answer.Person
}

const tourContentWriteInstructions = "Shorten the route probe question."

func newRouteTour(t *testing.T) *routeTour {
	t.Helper()
	fakeURL, listener := newFakeListener(t, nil, nil)
	moves := &tourMoveRegistrations{live: map[string]listenerwire.LiveMoveRegistration{}}
	listenerURL := tourDeliveryListener(t, fakeURL, moves)
	github := &tourGitHub{answers: map[string]http.HandlerFunc{}}
	githubURL := githubtest.Server(t, githubtest.Spec{Handle: github.serve})
	secrets := newTourSecretsBroker(t)
	brokerTokens := ciphertokentest.NewStubBroker(t)
	pemText := fixtureAppPEM(t)
	stand := modeltest.New(t,
		modeltest.Rule{Contains: tourContentWriteInstructions, Reply: modeltest.Reply{Text: `{
			"body":"Which store keeps these records?",
			"options":[
				{"label":"Postgres","description":"The store Dispatch runs on."},
				{"label":"Files","description":"A directory beside it."}
			],"multiple":false,"kept":[]
		}`}},
		modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: `{"body":"Which way does the tour go?","options":[],"multiple":false}`}},
		modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"tour","meaning":"The way the tour goes.","links":[]}]}`}},
	)
	agentStream := agentstream.NewMemory()
	statements := &statementCounter{}
	agentStream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	principals := &onePrincipalIdentity{login: tourPrincipalLogin, principal: tourPrincipal}
	serviceTokens := newServiceTokenIssuer(t)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		testHooks:                true,
		envoyURL:                 listenerURL,
		app:                      &auth.AppConfig{ClientID: "Iv1.tour", PEM: pemText},
		githubAPIBase:            githubURL,
		agentSecretsURL:          secrets.server.URL,
		brokerTokens:             stubBrokerTokens(t, brokerTokens),
		oidc:                     serviceTokens.verifier(t),
		projectRepositoryReaders: []ServiceSubject{{Subject: projectRepositoryReader}},
		accessAccounts:           []ServiceSubject{{Subject: tourAccessAccount}},
		privacyStores:            privacyTestStores(),
		exclusionRosterReaders:   map[string]string{tourExclusionProject: tourExclusionService, "NOROSTER": tourExclusionService},
		sessionMoveConsumers:     []ServiceSubject{{Subject: tourSessionMoveWatch}},
		agentStream:              agentStream,
		podView:                  &fakePodReader{},
		rewriteDefine:            NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
		dashboardAssets:          holdingSourceMap(tourSourceMap),
		identity:                 principals,
		admins:                   []string{"alice"},
		tracer:                   statements,
		ciStamps:                 stampedCIStamps{},
		pushPublicKey:            pushTestPublicKey,
		files:                    filestest.NewMemory(),
	})
	principals.header = headerIdentity(database)
	tour := &routeTour{
		handler: handler, database: database, served: served, routes: tourRouteIndex(served),
		listener: listener, github: github, secrets: secrets, brokerTokens: brokerTokens,
		serviceTokens:  serviceTokens,
		moves:          moves,
		agentStream:    agentStream,
		personToken:    personalTokenOwnedBy(t, database, "alice", model.ScopePerson),
		scopelessToken: personalTokenOwnedBy(t, database, "alice"),
		rewriteModel:   stand,
		statements:     statements,
	}
	if _, err := database.Pool.Exec(t.Context(), `update agent_tokens set last_used_at = now() + make_interval(secs => $2) where owner = $1`, "alice", runLeft(t).Seconds()); err != nil {
		t.Fatalf("set the last use of the tour's personal tokens: %v", err)
	}
	return tour
}

func tourRouteIndex(served *server) map[string]apiRoute {
	routes := map[string]apiRoute{}
	for _, route := range served.routes() {
		if route.v2Bound() {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	return routes
}

func (tour *routeTour) requireMounted(t *testing.T, method, pattern string) apiRoute {
	t.Helper()
	name := method + " /api/v2" + pattern
	route, mounted := tour.routes[name]
	if !mounted {
		t.Fatalf("the test calls %s, which is no /api/v2 route the tour walks: a route the server does not mount, "+
			"a row of the INFRA-979 tree, or a test hook", name)
	}
	return route
}

func (tour *routeTour) project(t *testing.T) string {
	t.Helper()
	key := fmt.Sprintf("TOUR%d", tour.keys.Add(1))
	if created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": key, "name": key + " project",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: %d %s", key, created.Code, created.Body.String())
	}
	return key
}

func (tour *routeTour) issue(t *testing.T) tourIssue {
	t.Helper()
	created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": tour.project(t), "title": "A toured issue", "spec": "# Spec\n\nA passage the tour reads.",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: %d %s", created.Code, created.Body.String())
	}
	issue := decodeBody[tourIssue](t, created)
	awaitSettled(t, tour.database, issue.Document)
	return issue
}

func (tour *routeTour) ask(t *testing.T, issue tourIssue) string {
	t.Helper()
	created := sessionRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which way does the tour go?",
		"actor":    map[string]any{"kind": "session", "id": tourSession},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask: %d %s", created.Code, created.Body.String())
	}
	return decodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
}

func (tour *routeTour) comment(t *testing.T, issue tourIssue) string {
	t.Helper()
	created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "A toured comment.",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create comment: %d %s", created.Code, created.Body.String())
	}
	return decodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
}

func (tour *routeTour) eventCount(t *testing.T, issue, eventType string) int {
	t.Helper()
	awaitBackgroundWrites(t, tour.served)
	var count int
	if err := tour.database.Pool.QueryRow(t.Context(), `
		select count(*) from events where ($1 = '' or issue_key = $1) and ($2 = '' or type = $2)`,
		issue, eventType).Scan(&count); err != nil {
		t.Fatalf("count events: %v", err)
	}
	return count
}

func (tour *routeTour) eventsBesideReceipts(t *testing.T) int {
	t.Helper()
	awaitBackgroundWrites(t, tour.served)
	var count int
	if err := tour.database.Pool.QueryRow(t.Context(), `
		select count(*) from events where type not in ('comment.delivery', 'message.delivery')
	`).Scan(&count); err != nil {
		t.Fatalf("count the events that are no delivery receipt: %v", err)
	}
	return count
}

func (tour *routeTour) walking(table []apiRoute) *routeTour {
	tour.routes = v2BoundRoutes(table)
	return tour
}
