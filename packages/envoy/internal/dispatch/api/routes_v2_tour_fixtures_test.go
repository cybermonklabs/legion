package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	tourExclusionProject = "TOURROSTER"
	tourExclusionService = "roster-reader"
	interruptTestSession = "6aa5f170-2fe7-4444-a65a-01da43530be1"
	tourPrincipalLogin   = "verified-alice"
)

const runReportSubmissionPattern = "/issues/{key}/runs/{run}/reports"

type tourStopSource struct {
	*agentstream.Memory
	mu sync.Mutex
}

func (source *tourStopSource) Interrupt(send, reply context.Context, session, turn string) (agentstream.Frame, error) {
	source.mu.Lock()
	defer source.mu.Unlock()
	frame, err := source.Memory.Interrupt(send, reply, session, turn)
	if answer, valid := agentstream.ParseInterruptAnswer(frame); err == nil && valid && answer.Outcome == agentstream.Stopped {
		source.SetInterrupt(session, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	}
	return frame, err
}

var tourPrincipal = auth.Principal{Issuer: "https://issuer.tour.example", Subject: "tour-subject-alice"}

type routeTour struct {
	handler                     http.Handler
	database                    *store.Store
	served                      *server
	routes                      map[string]apiRoute
	listener                    *fakeListener
	moveRegistrations           *sync.Map
	agentStream                 *agentstream.Memory
	github                      *tourGitHub
	secrets                     *tourSecretsBroker
	brokerTokens                *ciphertokentest.StubBroker
	brokerAnswersMu             sync.Mutex
	brokerAnswers               map[string]ciphertoken.Introspection
	serviceTokens               *serviceTokenIssuer
	personToken, scopelessToken string
	rewriteModel                *modeltest.Model
	statements                  *statementCounter
	keys                        atomic.Int32
	routeRequests               *routeRequests
}

func roleHolderPublication[T any](issue tourIssue, holders []T) tourRequest {
	return tourRequest{
		Path: map[string]string{"key": issue.Key},
		Body: map[string]any{
			"holders": holders,
			"actor":   map[string]any{"kind": "session", "id": legionDaemonSessionOf(issue.Key)},
		},
		As: tourBearer("agent-token"),
	}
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

var routeTourTestHooks bool

const tourAccessAccount = "system:serviceaccount:agent-secrets:broker"

const tourContentWriteInstructions = "Shorten the route probe question."

const tourOAuthClient = "Iv1.tour"

func newRouteTour(t *testing.T) *routeTour {
	t.Helper()
	return newRouteTourTracing(t, nil)
}

func newRouteTourTracing(t *testing.T, queryTracer pgx.QueryTracer) *routeTour {
	t.Helper()
	fakeURL, listener := newFakeListener(t, nil, nil)
	moveRegistrations := &sync.Map{}
	listenerURL := tourDeliveryListener(t, fakeURL, moveRegistrations)
	github := &tourGitHub{answers: map[string]http.HandlerFunc{}}
	githubURL := githubtest.Server(t, githubtest.Spec{Handle: github.counted(github.serve)})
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
	var tracer pgx.QueryTracer = statements
	if queryTracer != nil {
		tracer = multitracer.New(statements, queryTracer)
	}
	agentStream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	principals := &onePrincipalIdentity{login: tourPrincipalLogin, principal: tourPrincipal}
	serviceTokens := newServiceTokenIssuer(t)
	requests := newRouteRequests()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		testHooks:                routeTourTestHooks,
		envoyURL:                 listenerURL,
		app:                      &auth.AppConfig{ClientID: tourOAuthClient, PEM: pemText},
		githubAPIBase:            githubURL,
		githubOAuth:              githuboauth.New(tourOAuthClient, "tour-oauth-secret", githubURL, githubURL),
		agentSecretsURL:          secrets.server.URL,
		brokerTokens:             stubBrokerTokens(t, brokerTokens),
		oidc:                     serviceTokens.verifier(t),
		projectRepositoryReaders: []ServiceSubject{{Subject: projectRepositoryReader}},
		accessAccounts:           []ServiceSubject{{Subject: tourAccessAccount}},
		sessionMoveConsumers:     []ServiceSubject{{Subject: sessionMoveWatch}},
		privacyStores:            privacyTestStores(),
		exclusionRosterReaders:   map[string]string{tourExclusionProject: tourExclusionService, "NOROSTER": tourExclusionService},
		agentStream:              &tourStopSource{Memory: agentStream},
		podView:                  &fakePodReader{},
		rewriteDefine:            NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
		dashboardAssets:          holdingSourceMap(tourSourceMap),
		identity:                 principals,
		admins:                   []string{"alice"},
		tracer:                   tracer,
		ciStamps:                 stampedCIStamps{},
		pushPublicKey:            pushTestPublicKey,
		routeRequests:            requests,
	})
	principals.header = headerIdentity(database)
	tour := &routeTour{
		handler: handler, database: database, served: served, routes: tourRouteIndex(served),
		listener: listener, moveRegistrations: moveRegistrations, github: github, secrets: secrets, brokerTokens: brokerTokens,
		serviceTokens:  serviceTokens,
		agentStream:    agentStream,
		personToken:    personalTokenOwnedBy(t, database, "alice", model.ScopePerson),
		scopelessToken: personalTokenOwnedBy(t, database, "alice"),
		rewriteModel:   stand,
		statements:     statements,
		routeRequests:  requests,
	}
	if _, err := database.Pool.Exec(t.Context(), `update agent_tokens set last_used_at = now() + make_interval(secs => $2) where owner = $1`, "alice", runLeft(t).Seconds()); err != nil {
		t.Fatalf("set the last use of the tour's personal tokens: %v", err)
	}
	return tour
}

func tourRouteIndex(served *server) map[string]apiRoute {
	routes := map[string]apiRoute{}
	for _, route := range composedOf(served) {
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

func (tour *routeTour) targetedMessage(t *testing.T, issue tourIssue) string {
	t.Helper()
	created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Is the tour green?", "target": "session:" + tourRecipient, "delivery": "btw",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("post targeted message: %d %s", created.Code, created.Body.String())
	}
	id := decodeBody[model.Message](t, created).ID
	return id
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
	awaitQuietDatabase(t, tour.database, false)
	var count int
	if err := tour.database.Pool.QueryRow(t.Context(), `
		select count(*) from events where type not in ('comment.delivery', 'message.delivery')
	`).Scan(&count); err != nil {
		t.Fatalf("count the events that are no delivery receipt: %v", err)
	}
	return count
}

type stampedCIStamps struct{}

func (stampedCIStamps) Stamp(context.Context, string, string, string, string) (CIStamp, bool, error) {
	return CIStamp{VerifiedRev: 7, VerifiedStream: 11}, true, nil
}

type tourIssue struct {
	Key      string `json:"key"`
	Document string `json:"primary_artifact_id"`
}

func stepWriteOf(issue tourIssue, run string, body map[string]any) tourRequest {
	body["actor"] = map[string]any{"kind": "session", "id": legionDaemonSessionOf(issue.Key)}
	return tourRequest{
		Path: map[string]string{"key": issue.Key, "id": run},
		Body: body,
		As:   tourBearer("agent-token"),
	}
}

func (tour *routeTour) writeStep(t *testing.T, issue tourIssue, run string, body map[string]any) model.StepRecord {
	t.Helper()
	written := tour.send(t, tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}"}),
		stepWriteOf(issue, run, body), "")
	if written.Code != http.StatusOK {
		t.Fatalf("write step %s of %s: %d %s", run, issue.Key, written.Code, written.Body.String())
	}
	return decodeBody[model.StepRecord](t, written)
}

func (tour *routeTour) writePlan(t *testing.T, issue tourIssue, plan string, body map[string]any) model.PlanRecord {
	t.Helper()
	written := tour.send(t, tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/plans/{id}"}),
		stepWriteOf(issue, plan, body), "")
	if written.Code != http.StatusOK {
		t.Fatalf("write plan %s of %s: %d %s", plan, issue.Key, written.Code, written.Body.String())
	}
	return decodeBody[model.PlanRecord](t, written)
}

const tourSourceMap = "index-tour.js.map"

const tourSession = "session-tour-0123456789"

const tourRecipient = "session-tour-recipient"

func tourDeliveryListener(t *testing.T, upstream string, moveRegistrations *sync.Map) string {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatalf("read the fake listener's URL: %v", err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	recipients := `[{"session_id":"` + tourRecipient + `","title":"tour recipient","dir":"/w/tour","machine_id":"m1",` +
		`"roles":[],"capabilities":["aside","btw","steer"]}]`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Query().Get("view") == "live-move-registration":
			registration, live := moveRegistrations.Load(strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
			if !live {
				http.NotFound(w, r)
				return
			}
			WriteJSON(w, http.StatusOK, registration)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			writeSessionRecord(t, w, recipients, strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			WriteJSON(w, http.StatusOK, map[string]string{"event_id": "tour-envelope-" + uuid.NewString(), "recipient": tourRecipient})
		default:
			forward.ServeHTTP(w, r)
		}
	}))
	testcleanup.Add(t, server.Close)
	return server.URL
}

type tourGitHub struct {
	mu           sync.Mutex
	answers      map[string]http.HandlerFunc
	repositories map[string]http.Handler
	written      int
}

func (g *tourGitHub) counted(serve http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.URL.Path != "/graphql" && !strings.HasSuffix(r.URL.Path, "/access_tokens") {
			g.mu.Lock()
			g.written++
			g.mu.Unlock()
		}
		serve(w, r)
	}
}

func (g *tourGitHub) writes() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.written
}

func (g *tourGitHub) answer(method, path string, handler http.HandlerFunc) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answers[method+" "+path] = handler
}

func (g *tourGitHub) answerRepository(repo string, handler http.Handler) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.repositories == nil {
		g.repositories = map[string]http.Handler{}
	}
	g.repositories[repo] = handler
}

func (g *tourGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	handler, ok := g.answers[r.Method+" "+r.URL.Path]
	if parts := strings.SplitN(r.URL.Path, "/", 5); !ok && len(parts) > 3 && parts[1] == "repos" {
		var repository http.Handler
		if repository, ok = g.repositories[parts[2]+"/"+parts[3]]; ok {
			handler = repository.ServeHTTP
		}
	}
	g.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		return
	}
	handler(w, r)
}

const tourInstallation = 77

func (tour *routeTour) architectureRepo(t *testing.T) string {
	t.Helper()
	repo := fmt.Sprintf("tour/arch-%d", tour.keys.Add(1))
	answerJSON := func(status int, body any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			if err := json.NewEncoder(w).Encode(body); err != nil {
				t.Errorf("encode GitHub's answer: %v", err)
			}
		}
	}
	tour.github.answer(http.MethodGet, "/repos/"+repo+"/installation", answerJSON(http.StatusOK, map[string]any{
		"id": tourInstallation, "app_slug": "dispatch-tour", "permissions": map[string]string{"contents": "read"},
	}))
	tour.github.answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", tourInstallation),
		answerJSON(http.StatusCreated, map[string]any{"token": "ghs_tour", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)}))
	tour.github.answer(http.MethodGet, "/repos/"+repo, answerJSON(http.StatusOK, map[string]any{}))
	tour.github.answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/main", answerJSON(http.StatusOK, map[string]any{
		"ref": "refs/heads/main", "object": map[string]string{"sha": shaOne, "type": "commit"},
	}))
	return repo
}

type tourSecretsBroker struct {
	server      *httptest.Server
	mu          sync.Mutex
	answers     map[string]tourBrokerAnswer
	calls       map[string]int
	effects     map[string]tourBrokerEffect
	stateful    bool
	interrupt   bool
	interrupted string
}

type tourBrokerEffect struct {
	State       string   `json:"state"`
	Approver    string   `json:"approver"`
	Scopes      []string `json:"scopes"`
	Credentials int      `json:"credentials"`
	Events      int      `json:"events"`
}

func tourBrokerMutation(method, path string) bool {
	if method != http.MethodPost {
		return false
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) != 4 || parts[0] != "v1" {
		return false
	}
	switch parts[1] {
	case "credential-requests":
		return parts[3] == "approve" || parts[3] == "deny" || parts[3] == "dismiss"
	case "grants", "launcher-credentials":
		return parts[3] == "revoke-by-approver"
	case "person-signins":
		return parts[3] == "revoke"
	default:
		return false
	}
}

type tourBrokerAnswer struct {
	Status int
	Body   string
}

func newTourSecretsBroker(t *testing.T) *tourSecretsBroker {
	t.Helper()
	broker := &tourSecretsBroker{answers: map[string]tourBrokerAnswer{}, calls: map[string]int{}, effects: map[string]tourBrokerEffect{}}
	broker.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.Path
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		broker.mu.Lock()
		broker.calls[route]++
		answer, ok := broker.answers[route]
		if !ok {
			answer = tourBrokerAnswer{Status: http.StatusOK, Body: `{"ok":true}`}
		}
		interrupt := false
		if broker.stateful && tourBrokerMutation(r.Method, r.URL.Path) && answer.Status >= 200 && answer.Status < 300 {
			effectKey := route
			if strings.HasSuffix(r.URL.Path, "/approve") || strings.HasSuffix(r.URL.Path, "/deny") {
				effectKey = http.MethodPost + " " + r.URL.Path[:strings.LastIndex(r.URL.Path, "/")] + "/decision"
			}
			prior, changed := broker.effects[effectKey]
			if !changed {
				var input struct {
					Approver string   `json:"approver"`
					Person   string   `json:"person"`
					Scopes   []string `json:"scopes"`
				}
				if err := json.Unmarshal(body, &input); err != nil {
					answer = tourBrokerAnswer{Status: http.StatusBadRequest, Body: `{"code":"INVALID_DECISION","error":"request body must be a JSON object"}`}
				} else {
					state := "revoked"
					switch {
					case strings.HasSuffix(r.URL.Path, "/approve"):
						state = "approved"
					case strings.HasSuffix(r.URL.Path, "/deny"):
						state = "denied"
					case strings.HasSuffix(r.URL.Path, "/dismiss"):
						state = "dismissed"
					}
					credentials := 0
					if state == "approved" {
						credentials = 1
					}
					approver := input.Approver
					if approver == "" {
						approver = input.Person
					}
					broker.effects[effectKey] = tourBrokerEffect{
						State: state, Approver: approver, Scopes: input.Scopes,
						Credentials: prior.Credentials + credentials, Events: prior.Events + 1,
					}
					broker.updateLookup(r.URL.Path, state)
					if broker.interrupt {
						broker.interrupt, interrupt, broker.interrupted = false, true, route
					}
				}
			} else if prior.State == "approved" || prior.State == "denied" {
				answer = tourBrokerAnswer{Status: http.StatusConflict, Body: `{"code":"RECORD_TERMINAL","error":"this machine login has already been decided"}`}
			}
		}
		broker.mu.Unlock()
		if interrupt {
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answer.Status)
		_, _ = io.WriteString(w, answer.Body)
	}))
	testcleanup.Add(t, broker.server.Close)
	return broker
}

func (b *tourSecretsBroker) answer(method, path string, status int, body any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.answers[method+" "+path] = tourBrokerAnswer{Status: status, Body: string(encoded)}
}

func (b *tourSecretsBroker) callsTo(method, path string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls[method+" "+path]
}

func (b *tourSecretsBroker) writes() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	written := 0
	for _, effect := range b.effects {
		written += effect.Events
	}
	return written
}

func (b *tourSecretsBroker) updateLookup(path, state string) {
	if state != "approved" && state != "denied" {
		return
	}
	key := http.MethodPost + " /v1/machine-logins/lookup"
	answer, ok := b.answers[key]
	if !ok {
		return
	}
	var record map[string]any
	if json.Unmarshal([]byte(answer.Body), &record) != nil || record["record_id"] != strings.Split(path, "/")[3] {
		return
	}
	record["state"] = state
	record["decided"] = map[string]any{"event": state, "at": time.Now().UTC(), "credential_id": nil}
	if state == "approved" {
		record["decided"].(map[string]any)["credential_id"] = "tour-credential"
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		panic(err)
	}
	answer.Body = string(encoded)
	b.answers[key] = answer
}

func (b *tourSecretsBroker) useState() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stateful = true
}

func (b *tourSecretsBroker) failAfterChange() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stateful, b.interrupt, b.interrupted = true, true, ""
}

func (b *tourSecretsBroker) interruptedRoute() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.interrupted
}

func (b *tourSecretsBroker) changed() map[string]tourBrokerEffect {
	b.mu.Lock()
	defer b.mu.Unlock()
	found := make(map[string]tourBrokerEffect, len(b.effects))
	for route, effect := range b.effects {
		effect.Scopes = append([]string(nil), effect.Scopes...)
		found[route] = effect
	}
	return found
}

const plannerSessionID = "01a0e090-4848-7473-acc5-fc96e6a646d3"

func outageByItsDaemon(t *testing.T, tour *routeTour, key string, body map[string]any) tourRequest {
	t.Helper()
	caller := newBrokerCaller(t)
	token := "a-tour-outage-daemon-token-" + key
	answer := liveDaemonTokenOf(caller.jkt, key)
	tour.brokerSays(token, answer)
	return tourRequest{
		Path: map[string]string{"key": key},
		Body: body,
		As:   tourCaller{Token: token, Broker: caller},
	}
}
