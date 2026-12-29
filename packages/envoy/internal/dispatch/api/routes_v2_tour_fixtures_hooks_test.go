//go:build testhooks

package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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
	personToken, scopelessToken string
	rewriteModel                *modeltest.Model
	statements                  *statementCounter
	commits                     *tourCommitTracer
	keys                        atomic.Int32
	sharedIssueMu               sync.Mutex
	sharedIssue                 *tourIssue
	routeRequests               *routeRequests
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
	listenerURL := tourDeliveryListener(t, fakeURL)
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
	commits := &tourCommitTracer{statements: statements}
	agentStream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	principals := &onePrincipalIdentity{login: tourPrincipalLogin, principal: tourPrincipal}
	serviceTokens := newServiceTokenIssuer(t)
	requests := newRouteRequests()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		testHooks:                true,
		settle:                   plantedSettle(t),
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
		agentStream:              agentStream,
		podView:                  &fakePodReader{},
		rewriteDefine:            NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
		dashboardAssets:          holdingSourceMap(tourSourceMap),
		identity:                 principals,
		admins:                   []string{"alice"},
		tracer:                   commits,
		ciStamps:                 stampedCIStamps{},
		pushPublicKey:            pushTestPublicKey,
		routeRequests:            requests,
	})
	principals.header = headerIdentity(database)
	tour := &routeTour{
		handler: handler, database: database, served: served, routes: tourRouteIndex(served),
		listener: listener, github: github, secrets: secrets, brokerTokens: brokerTokens,
		serviceTokens:  serviceTokens,
		agentStream:    agentStream,
		personToken:    personalTokenOwnedBy(t, database, "alice", model.ScopePerson),
		scopelessToken: personalTokenOwnedBy(t, database, "alice"),
		rewriteModel:   stand,
		statements:     statements,
		commits:        commits,
		routeRequests:  requests,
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
	tour.awaitSettled(t, issue.Document)
	return issue
}

func (tour *routeTour) readIssue(t *testing.T) tourIssue {
	t.Helper()
	tour.sharedIssueMu.Lock()
	defer tour.sharedIssueMu.Unlock()
	if tour.sharedIssue == nil {
		issue := tour.issue(t)
		tour.sharedIssue = &issue
	}
	return *tour.sharedIssue
}

func (tour *routeTour) awaitPendingSettlements(t *testing.T) {
	t.Helper()
	var pending []string
	if err := tour.database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(artifact_id::text order by artifact_id), '{}') from doc_settlements_pending
	`).Scan(&pending); err != nil {
		t.Fatalf("read pending settlements: %v", err)
	}
	if len(pending) > 0 {
		tour.awaitSettled(t, pending...)
	}
}

func (tour *routeTour) awaitSettled(t *testing.T, documents ...string) {
	t.Helper()
	if tour.commits == nil {
		awaitSettled(t, tour.database, documents...)
		return
	}
	testwait.UntilChanged(t, fmt.Sprintf("documents %v to owe no settlement (the count of their pending settlements)", documents), func() (int, bool, <-chan struct{}) {
		committed := tour.commits.next()
		var pending int
		if err := tour.database.Pool.QueryRow(context.Background(), `
			select count(*) from doc_settlements_pending where artifact_id = any($1::uuid[])
		`, documents).Scan(&pending); err != nil {
			t.Fatalf("read pending settlements: %v", err)
		}
		return pending, pending == 0, committed
	})
}

type tourCommitTracer struct {
	statements *statementCounter
	mu         sync.Mutex
	committed  chan struct{}
	pending    map[*pgx.Conn][]tourWrite
	watches    []*tourWriteWatch
}

type tourWrite struct {
	watch     *tourWriteWatch
	statement string
}

type tourWriteWatch struct {
	mu      sync.Mutex
	name    string
	written []string
	told    int
}

type tourWatchKey struct{}

type tourStatementKey struct{}

var tourBookkeeping = map[string]bool{
	strings.Join(strings.Fields(`insert into dpop_proofs (jti, htu, expires_at) values ($1, $2, $3)
		on conflict (jti, htu) do update set expires_at = excluded.expires_at
		where dpop_proofs.expires_at <= coalesce($4::timestamptz, now())
		returning true`), " "): true,
	strings.Join(strings.Fields(`update agent_tokens set last_used_at = now()
		where token_hash = $1
		  and revoked_at is null
		  and expires_at > now()
		  and (last_used_at is null or last_used_at < now() - interval '1 minute')`), " "): true,
	strings.Join(strings.Fields(`
		with locked as (
			select pg_advisory_xact_lock_shared(hashtext($3), hashtext($2::text))
		), written as (
			insert into session_owners (session_id, login)
			select $1, $2 from locked
			where not exists (
				select 1 from session_owners recorded where recorded.session_id = $1 and recorded.login = $2)
			returning 1
		)
		select count(*), (select `+events.AnnounceSessionAccess+` from written limit 1) from written`), " "): true,
}

var (
	tourWritingWith = regexp.MustCompile(`(?is)^\s*with\b.*\b(?:insert\s+into|update\s+\S+(?:\s+(?:as\s+)?\w+)?\s+set|delete\s+from|merge\s+into)\b`)
	tourDollarTag   = regexp.MustCompile(`^\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$`)
)

func tourSQLWords(statement string) string {
	var words strings.Builder
	afterWord := false
	for at := 0; at < len(statement); {
		rest := statement[at:]
		tag := ""
		if !afterWord && rest[0] == '$' {
			tag = tourDollarTag.FindString(rest)
		}
		switch {
		case strings.HasPrefix(rest, "--"):
			if end := strings.IndexByte(rest, '\n'); end >= 0 {
				at += end
			} else {
				at = len(statement)
			}
			words.WriteByte(' ')
		case strings.HasPrefix(rest, "/*"):
			for depth := 0; ; {
				switch {
				case at >= len(statement):
				case strings.HasPrefix(statement[at:], "/*"):
					depth, at = depth+1, at+2
					continue
				case strings.HasPrefix(statement[at:], "*/"):
					depth, at = depth-1, at+2
				default:
					at++
					continue
				}
				if depth <= 0 || at >= len(statement) {
					break
				}
			}
			words.WriteByte(' ')
		case rest[0] == '\'' || rest[0] == '"':
			quote := rest[0]
			for at++; at < len(statement); at++ {
				if statement[at] == quote {
					if at+1 < len(statement) && statement[at+1] == quote {
						at++
						continue
					}
					at++
					break
				}
			}
			if quote == '"' {
				words.WriteString(" q ")
			} else {
				words.WriteByte(' ')
			}
		case tag != "":
			if end := strings.Index(rest[len(tag):], tag); end >= 0 {
				at += len(tag) + end + len(tag)
			} else {
				at = len(statement)
			}
			words.WriteByte(' ')
		default:
			character := rest[0]
			words.WriteByte(character)
			afterWord = character == '_' || character == '$' || '0' <= character && character <= '9' ||
				'a' <= character|0x20 && character|0x20 <= 'z'
			at++
			continue
		}
		afterWord = false
	}
	return words.String()
}

var tourWrittenTable = regexp.MustCompile(`(?is)\b(?:insert\s+into|update|delete\s+from|merge\s+into|copy\s+into)\s+(?:only\s+)?(?:"?[a-z_][a-z0-9_]*"?\s*\.\s*)?"?([a-z_][a-z0-9_]*)`)

func (tour *routeTour) sendWatched(t *testing.T, route apiRoute, request tourRequest) *httptest.ResponseRecorder {
	t.Helper()
	return tour.serveWatched(t, tour.request(t, route, request, ""))
}

func (tour *routeTour) serveWatched(t *testing.T, sending *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	if tour.commits == nil {
		return tour.serve(sending)
	}
	watch := tour.commits.watch(t.Name())
	response := tour.serve(sending.WithContext(context.WithValue(sending.Context(), tourWatchKey{}, watch)))
	for _, problem := range watch.problems() {
		t.Errorf("%s", problem)
	}
	return response
}

func (c *tourCommitTracer) next() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.committed == nil {
		c.committed = make(chan struct{})
	}
	return c.committed
}

func (c *tourCommitTracer) watch(name string) *tourWriteWatch {
	watch := &tourWriteWatch{name: name}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.watches = append(c.watches, watch)
	return watch
}

func (c *tourCommitTracer) untold() []string {
	c.mu.Lock()
	watches := slices.Clone(c.watches)
	c.mu.Unlock()
	var problems []string
	for _, watch := range watches {
		for _, problem := range watch.problems() {
			problems = append(problems, watch.name+": "+problem)
		}
	}
	return problems
}

func (c *tourCommitTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return tourStatement(c.statements.TraceQueryStart(ctx, conn, data), data.SQL)
}

func (c *tourCommitTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	statement, _ := ctx.Value(tourStatementKey{}).(string)
	c.ended(ctx, conn, statement, data.CommandTag, data.Err)
}

func (c *tourCommitTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	return c.statements.TraceBatchStart(ctx, conn, data)
}

func (c *tourCommitTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	c.ended(ctx, conn, data.SQL, data.CommandTag, data.Err)
}

func (c *tourCommitTracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	c.ended(ctx, conn, "", pgconn.CommandTag{}, data.Err)
}

func (c *tourCommitTracer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	return tourStatement(ctx, "copy into "+data.TableName.Sanitize())
}

func (c *tourCommitTracer) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromEndData) {
	statement, _ := ctx.Value(tourStatementKey{}).(string)
	c.ended(ctx, conn, statement, data.CommandTag, data.Err)
}

func tourStatement(ctx context.Context, statement string) context.Context {
	if ctx.Value(tourWatchKey{}) == nil {
		return ctx
	}
	return context.WithValue(ctx, tourStatementKey{}, statement)
}

func (c *tourCommitTracer) ended(ctx context.Context, conn *pgx.Conn, statement string, tag pgconn.CommandTag, err error) {
	watch, _ := ctx.Value(tourWatchKey{}).(*tourWriteWatch)
	wrote := watch != nil && err == nil && (tag.RowsAffected() > 0 &&
		(tag.Insert() || tag.Update() || tag.Delete() || strings.HasPrefix(tag.String(), "MERGE") || strings.HasPrefix(statement, "copy into ")) ||
		tag.Select() && tourWritingWith.MatchString(tourSQLWords(statement)))
	c.mu.Lock()
	if wrote {
		if c.pending == nil {
			c.pending = map[*pgx.Conn][]tourWrite{}
		}
		c.pending[conn] = append(c.pending[conn], tourWrite{watch: watch, statement: statement})
	}
	var landed []tourWrite
	switch {
	case tag.String() == "ROLLBACK":
		delete(c.pending, conn)
	case conn.PgConn().TxStatus() == 'I':
		landed = c.pending[conn]
		delete(c.pending, conn)
	}
	var committed chan struct{}
	if tag.String() == "COMMIT" {
		committed, c.committed = c.committed, nil
	}
	c.mu.Unlock()
	for _, write := range landed {
		write.watch.add(write.statement)
	}
	if committed != nil {
		close(committed)
	}
}

func (watch *tourWriteWatch) add(statement string) {
	watch.mu.Lock()
	defer watch.mu.Unlock()
	watch.written = append(watch.written, statement)
}

func (watch *tourWriteWatch) problems() []string {
	watch.mu.Lock()
	defer watch.mu.Unlock()
	var problems []string
	for _, statement := range watch.written[watch.told:] {
		if tourBookkeeping[strings.Join(strings.Fields(statement), " ")] {
			continue
		}
		table := ""
		if match := tourWrittenTable.FindStringSubmatch(statement); match != nil {
			table = strings.ToLower(match[1])
		}
		problems = append(problems, fmt.Sprintf("committed a write to table %q, on the setup contract sends its own request on: %.200s",
			table, strings.Join(strings.Fields(statement), " ")))
	}
	watch.told = len(watch.written)
	return problems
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
	awaitQuietDatabase(t, tour.database, false)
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

const (
	tourExclusionProject = "TOURROSTER"
	tourExclusionService = "roster-reader"
)

const tourSourceMap = "index-tour.js.map"

const tourSession = "session-tour-0123456789"

const tourRecipient = "session-tour-recipient"

func tourDeliveryListener(t *testing.T, upstream string) string {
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
	mu      sync.Mutex
	answers map[string]http.HandlerFunc
}

func (g *tourGitHub) answer(method, path string, handler http.HandlerFunc) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answers[method+" "+path] = handler
}

func (g *tourGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	handler, ok := g.answers[r.Method+" "+r.URL.Path]
	g.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		return
	}
	handler(w, r)
}

func v2BoundRoutes(table []apiRoute) map[string]apiRoute {
	routes := map[string]apiRoute{}
	for _, route := range table {
		if route.v2Bound() {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	return routes
}
