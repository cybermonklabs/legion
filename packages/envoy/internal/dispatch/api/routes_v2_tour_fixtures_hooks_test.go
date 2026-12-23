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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// routeTour is the server the route tour (TestV2RouteTour) drives, and that other /api/v2
// tests needing its fakes drive too (TestV2DeclaredAuthority, TestV2Retries and TestV2LogPositions
// among them), on a database of its own, with the services Dispatch calls faked as the package's
// other tests fake it. A step's setup makes what its request names through it (project, issue,
// ask, comment), and tells a fake what to answer where its route calls one.
type routeTour struct {
	handler  http.Handler
	database *store.Store
	served   *server
	// routes are the /api/v2 routes the rules of /api/v2 bind (apiRoute.v2Bound), by "<method>
	// <pattern>": every route but the rows of the INFRA-979 tree and the test hooks.
	routes map[string]apiRoute
	// listener is the Envoy listener Dispatch asks about sessions (newFakeListener), behind the
	// delivery routes tourDeliveryListener answers for tourRecipient.
	listener    *fakeListener
	agentStream *agentstream.Memory
	// github is GitHub, behind an App key Dispatch holds.
	github *tourGitHub
	// secrets is the secrets broker the credential pages relay to.
	secrets *tourSecretsBroker
	// brokerTokens decides a broker-issued token a step presents (ciphertokentest).
	brokerTokens *ciphertokentest.StubBroker
	// brokerAnswersMu guards brokerAnswers, what a step told brokerTokens to answer for each
	// token it presents (brokerSays), which the undeclared-key probe reads for the one session tie
	// a refused request may write (expectedTie).
	brokerAnswersMu sync.Mutex
	brokerAnswers   map[string]ciphertoken.Introspection
	// serviceTokens signs the service-account tokens the server verifies, among them the
	// projectRepositoryReader's, which the server lists as a project repository reader.
	serviceTokens *serviceTokenIssuer
	// personToken and scopelessToken are alice's personal tokens, one holding the person scope
	// and one holding no scope: an agent of alice's acting with and without her authority.
	personToken, scopelessToken string
	// rewriteModel is the stand-in model of Rewrite and Define's group, which rewrites the tour's
	// ask as it stands and defines `tour`.
	rewriteModel *modeltest.Model
	// statements is every statement the tour's server sends, for a test that counts what one
	// request reads (TestTheMountedServerHoldsAHiddenViewerOnEveryRow).
	statements *statementCounter
	// keys numbers the projects the fixtures make, so each is a project of its own.
	keys atomic.Int32
}

// brokerSays tells the tour's broker to answer answer for token, and keeps the answer for
// expectedTie.
func (tour *routeTour) brokerSays(token string, answer ciphertoken.Introspection) {
	tour.brokerTokens.Says(token, answer)
	tour.brokerAnswersMu.Lock()
	defer tour.brokerAnswersMu.Unlock()
	if tour.brokerAnswers == nil {
		tour.brokerAnswers = make(map[string]ciphertoken.Introspection)
	}
	tour.brokerAnswers[token] = answer
}

// expectedTie is the session_owners row ("<session> <person>") that presenting token may write
// before its route answers (recordSessionToken): its session's tie to the person it names. It is
// empty for a token the tour told the broker nothing of, one that names no person, and a results
// token, none of which ties a session.
func (tour *routeTour) expectedTie(token string) string {
	tour.brokerAnswersMu.Lock()
	answer, told := tour.brokerAnswers[token]
	tour.brokerAnswersMu.Unlock()
	if !told || answer.Person == "" || answer.ProjectScope == ciphertoken.ProjectScopeResults {
		return ""
	}
	return answer.Session + " " + answer.Person
}

// newRouteTour builds the tour's server: the package's own test server (newRegisteredTestServer)
// on a database of its own, its test hooks in, with the listener, GitHub, the secrets broker, the
// broker that decides a broker-issued token, Rewrite and Define's model and the store of the
// dashboard builds' files faked.
func newRouteTour(t *testing.T) *routeTour {
	t.Helper()
	fakeURL, listener := newFakeListener(t, nil, nil)
	listenerURL := tourDeliveryListener(t, fakeURL)
	github := &tourGitHub{answers: map[string]http.HandlerFunc{}}
	githubURL := githubtest.Server(t, githubtest.Spec{Handle: github.serve})
	secrets := newTourSecretsBroker(t)
	brokerTokens := ciphertokentest.NewStubBroker(t)
	pemText := fixtureAppPEM(t)
	stand := modeltest.New(t,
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
		exclusionRosterReaders:   map[string]string{tourExclusionProject: tourExclusionService, "NOROSTER": tourExclusionService},
		agentStream:              agentStream,
		rewriteDefine:            NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
		dashboardAssets:          holdingSourceMap(tourSourceMap),
		identity:                 principals,
		// alice, every step's person, is the tour's administrator, so the member routes and every
		// project's access record answer her (routes_v2_tour_access_test.go).
		admins:   []string{"alice"},
		tracer:   statements,
		ciStamps: stampedCIStamps{},
	})
	// The database exists once the server does, and no request has been sent yet.
	principals.header = headerIdentity(database)
	routes := map[string]apiRoute{}
	for _, route := range served.routes() {
		if route.v2Bound() {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	return &routeTour{
		handler: handler, database: database, served: served, routes: routes,
		listener: listener, github: github, secrets: secrets, brokerTokens: brokerTokens,
		serviceTokens:  serviceTokens,
		agentStream:    agentStream,
		personToken:    personalTokenOwnedBy(t, database, "alice", model.ScopePerson),
		scopelessToken: personalTokenOwnedBy(t, database, "alice"),
		rewriteModel:   stand,
		statements:     statements,
	}
}

// requireMounted is the route /api/v2 serves at method and pattern (version-free), and fails t for
// one it does not walk: a route the server does not mount, a row of the INFRA-979 tree, or a test
// hook. The route tour and every test that sends through a route it looks up here fail for a
// renamed route by its name; a test that sends to a literal /api/v2 path meets the route's 404
// instead.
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

// project makes a project of the tour's own, answering its key.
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

// issue makes an issue with a spec in a project of its own, answering it once the spec owes no
// settlement: the settlement writes after the create answers, and a step's write that lands
// between the two fingerprints of unknown-keys would read as the refused request's.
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

// ask makes an open ask on issue, asked by tourSession under the shared agent token, answering its
// id.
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

// comment makes a comment on issue by alice, answering its id.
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

// eventCount is how many events the issue's log holds of eventType, or of every type where
// eventType is "". Where issue is "" it counts the whole event log: every issue's events, and those
// of no issue, so a caller that compares two counts sees a write anywhere.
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

// eventsBesideReceipts is how many events the whole log holds that no delivery receipt is. The
// relay settles the delivery intents a write commits after that write has answered, and each
// settle appends its attempt's receipt (dispatch://INFRA-7343), so a count taken to say what a
// request wrote leaves those out: a receipt that lands between two counts is the first write's,
// never the repeat's.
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
