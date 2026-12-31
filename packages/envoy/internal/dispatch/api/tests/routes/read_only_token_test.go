//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const readWalkRuleRefusal = "the caller rule's own refusal"

const readWalkNoSession = "the caller rule's 400 of a bearer that proves no session"

const readWalkHostedCI = "the hosted CI resolver's refusal"

func notTheCallerRulesRefusal(response *httptest.ResponseRecorder, route core.ApiRouteForTest) string {
	code, _, _, _ := apirefusal.RenderCode(core.ApiRouteRefusalFormForTest(route), core.CallerRuleRefusalCodeForTest(route.Caller), 0)
	return apitest.NotTheGatesRefusal(response, code, "")
}

var readOnlyServiceAloneTokens = []string{"the token narrowed from a pod-entry-no-person"}

func readOnlyWalkTokens(t *testing.T, rig *testserver.BrokerTokenRig, caller *testserver.BrokerCaller) []testserver.ReadOnlyWalkToken {
	t.Helper()
	answers := map[string]ciphertoken.Introspection{"the read entry's token": apitest.ReadOnlyToken(caller.Jkt)}
	for kind, answer := range ciphertokentest.NarrowedAnswers(t, caller.Jkt, apitest.BrokerTestSession, time.Now().Add(time.Hour).Unix()) {
		answers["the token narrowed from a "+kind] = answer
	}
	var tokens []testserver.ReadOnlyWalkToken
	cuts := 0
	for index, name := range slices.Sorted(maps.Keys(answers)) {
		token := fmt.Sprintf("a-read-only-token-walking-the-table-%d", index)
		rig.Broker.Says(token, answers[name])
		actor, _, err := api.ServerBrokerTokenActorForTest(rig.Served, caller.Presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
		if err != nil || actor.Credential == nil || !actor.Credential.ReadOnly {
			t.Fatalf("%s: Dispatch's actor is %+v (%v), want a read-only credential", name, actor, err)
		}
		cut := answers[name].AsOf
		var want time.Time
		if cut != "" {
			parsed, err := time.Parse(time.RFC3339Nano, cut)
			if err != nil {
				t.Fatalf("%s: the broker answered the cut %q, which is no RFC 3339 time: %v", name, cut, err)
			}
			want = parsed
		}
		if !actor.Credential.Cut.Equal(want) {
			t.Fatalf("%s: the broker answered the cut %q and the credential carries %v", name, cut, actor.Credential.Cut)
		}
		if cut != "" {
			cuts++
		}
		tokens = append(tokens, testserver.ReadOnlyWalkToken{Name: name, Token: token, Cut: cut, Actor: actor, Credential: actor.Credential,
			ServesCoveredRepositories: slices.Contains(readOnlyServiceAloneTokens, name)})
	}
	if cuts == 0 {
		t.Fatal("no token the walk sends carries a cut, and one must")
	}
	for _, name := range readOnlyServiceAloneTokens {
		if _, sent := answers[name]; !sent {
			t.Fatalf("readOnlyServiceAloneTokens names %q, which is no token the walk sends", name)
		}
	}
	return append(tokens, testserver.ReadOnlyPersonalTokens(t, rig)...)
}

func readOnlyAnswer(route core.ApiRouteForTest, token testserver.ReadOnlyWalkToken) string {
	if route.Caller.Kind == core.CallerHostedCI {
		return readWalkHostedCI
	}
	if !route.CallerIntrospection {
		if route.Method != http.MethodGet {
			return contracts.DispatchReadOnlyToken
		}
		name := route.Method + " " + route.Pattern
		read := testserver.DeclaredClass(route)
		switch {
		case read.Writes != core.ReadWritesNothingForTest:
			return contracts.DispatchReadOnlyToken
		case token.Cut != "" && read.AsOf != core.AsOfAnswersForTest && name != access.AsOfCallerRowForTest && name != api.AsOfCallerV2RowForTest &&
			name != api.AsOfMemberReadsRowForTest && name != api.AsOfMemberReadsV2RowForTest:
			return contracts.DispatchAsOfTokenNotServed
		case read.RefuseReadOnly:
			return contracts.DispatchReadOnlyToken
		}
	}
	for _, scope := range api.CallerRuleScopesForTest(route.Caller) {
		if !token.Credential.Holds(scope) {
			return apitest.ReadWalkScopeCode
		}
	}
	switch route.Caller.Kind {
	case core.CallerBrowserForTest, core.CallerBrowserSignInForTest, core.CallerPrivacyStoreForTest, core.CallerProjectRepositoryReaderForTest, core.CallerExclusionRosterReaderForTest, core.CallerAccessAccountForTest, core.CallerAdminForTest, core.CallerAdminApproveForTest:
		return readWalkRuleRefusal
	case core.CallerServiceAloneForTest:
		if !token.ServesCoveredRepositories {
			return readWalkRuleRefusal
		}
	case core.CallerUnscopedForTest:
		if !token.Personal && token.Actor.Project != nil && *token.Actor.Project != "" {
			return readWalkRuleRefusal
		}
	case core.CallerReportSessionForTest, core.CallerReportDaemonForTest:
		if token.Personal {
			return readWalkNoSession
		}
		if route.Caller.Kind == core.CallerReportDaemonForTest {
			// The walk's narrowed broker tokens lack the daemon's legion-status scope.
			return readWalkRuleRefusal
		}
	case core.CallerNamedSessionForTest:
		if !token.Personal {
			return readWalkRuleRefusal
		}
	}
	probe := &core.V2RequestForTest{}
	for _, rule := range route.Authorities {
		if !api.HoldsForForTest(rule, probe) {
			continue
		}
		for _, scope := range rule.Scopes {
			if !token.Credential.Holds(scope) {
				return apitest.ReadWalkScopeCode
			}
		}
	}
	return ""
}

func liveSocketAnswer(token testserver.ReadOnlyWalkToken) string {
	if token.Cut != "" {
		return contracts.DispatchAsOfTokenNotServed
	}
	return contracts.DispatchReadOnlyToken
}

type readOnlyTally struct {
	walked, readOnly, cut, scopes, rule, hosted, served int
}

func (tally *readOnlyTally) Count(want string) {
	tally.walked++
	switch want {
	case contracts.DispatchReadOnlyToken:
		tally.readOnly++
	case contracts.DispatchAsOfTokenNotServed:
		tally.cut++
	case apitest.ReadWalkScopeCode:
		tally.scopes++
	case readWalkRuleRefusal, readWalkNoSession:
		tally.rule++
	case readWalkHostedCI:
		tally.hosted++
	case "":
		tally.served++
	}
}

func TestEveryRowAnswersEachReadOnlyTokenByItsClass(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, Register: apptest.RegisterModules})
	caller := testserver.NewBrokerCaller(t)
	tokens := readOnlyWalkTokens(t, rig, caller)
	table := apptest.ReadOnlyTable()
	mounted := len(api.ServerRouteIndexForTest(rig.Served)) + len(api.ServerRouteIndexV2ForTest(rig.Served))

	for _, token := range tokens {
		var tally readOnlyTally
		for _, route := range table {
			name := route.Method + " " + route.Pattern
			ran := 0
			route.Handler = func(w http.ResponseWriter, _ *http.Request) {
				ran++
				w.WriteHeader(http.StatusNoContent)
			}
			response := httptest.NewRecorder()
			api.ServerRouteHandlerForTest(rig.Served, route).ServeHTTP(response, token.Probe(t, caller, route))
			want := readOnlyAnswer(route, token)
			switch want {
			case "":
				if ran != 1 || response.Code != http.StatusNoContent {
					t.Errorf("%s: %s is a read, and its handler ran %d times (status=%d body=%s), want once",
						token.Name, name, ran, response.Code, response.Body.String())
				}
			case apitest.ReadWalkScopeCode:
				if refusal := apitest.GateRefusalOf(response); ran != 0 || response.Code != http.StatusForbidden || refusal.Code != apitest.ReadWalkScopeCode {
					t.Errorf("%s: %s ran its handler %d times and answered %d %s, want its scopes' 403 %s and no handler",
						token.Name, name, ran, response.Code, response.Body.String(), apitest.ReadWalkScopeCode)
				}
			case readWalkRuleRefusal:
				if ran != 0 {
					t.Errorf("%s: %s ran its handler %d times, want none", token.Name, name, ran)
				}
				if why := notTheCallerRulesRefusal(response, route); why != "" {
					t.Errorf("%s: %s %s, want its caller rule's 403 %s with no challenge",
						token.Name, name, why, core.CallerRuleRefusalCodeForTest(route.Caller))
				}
			case readWalkHostedCI:
				if ran != 0 {
					t.Errorf("%s: %s ran its handler %d times, want none", token.Name, name, ran)
				}
				if why := apitest.NotTheHostedCIResolversRefusal(response); why != "" {
					t.Errorf("%s: %s %s, want the hosted CI resolver's refusal, since a hosted CI route reads a GitHub-hosted job's Actions OIDC token alone", token.Name, name, why)
				}
			case readWalkNoSession:
				if refusal := apitest.GateRefusalOf(response); ran != 0 || response.Code != http.StatusBadRequest || refusal.Code != apicode.ActorKind.Name() {
					t.Errorf("%s: %s ran its handler %d times and answered %d %s, want 400 %s and no handler",
						token.Name, name, ran, response.Code, response.Body.String(), apicode.ActorKind)
				}
			default:
				if ran != 0 {
					t.Errorf("%s: %s ran its handler %d times, want none", token.Name, name, ran)
				}
				if why := apitest.NotTheGatesRefusal(response, want, token.Cut); why != "" {
					t.Errorf("%s: %s %s, want 403 %s", token.Name, name, why, want)
				}
			}
			tally.Count(want)
		}

		socketOpened := 0
		live := api.ServerLiveSocketHandlerForTest(rig.Served, func(http.ResponseWriter, *http.Request) { socketOpened++ })
		response := httptest.NewRecorder()
		live.ServeHTTP(response, token.Presenting(t, caller, http.MethodGet, core.LiveSocketPatternForTest, nil))
		if socketOpened != 0 {
			t.Errorf("%s: GET %s opened the socket %d times, want none", token.Name, core.LiveSocketPatternForTest, socketOpened)
		}
		liveWant := liveSocketAnswer(token)
		if why := apitest.NotTheGatesRefusal(response, liveWant, token.Cut); why != "" {
			t.Errorf("%s: GET %s %s, want 403 %s", token.Name, core.LiveSocketPatternForTest, why, liveWant)
		}

		if tally.walked == 0 || tally.walked != mounted {
			t.Fatalf("%s: walked %d rows, want every one of the %d the server mounts", token.Name, tally.walked, mounted)
		}
		if classified := tally.readOnly + tally.cut + tally.scopes + tally.rule + tally.hosted + tally.served; classified != tally.walked {
			t.Fatalf("%s: classified %d of %d walked rows", token.Name, classified, tally.walked)
		}
		t.Logf("%s: walked and classified %d rows: %d read-only refusals, %d cut refusals, %d scope refusals, %d caller-rule refusals, %d hosted CI resolver refusals, %d served",
			token.Name, tally.walked, tally.readOnly, tally.cut, tally.scopes, tally.rule, tally.hosted, tally.served)
	}
}

func TestTheLiveSocketRefusesAReadOnlyPersonalToken(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	opened := 0
	live := api.ServerLiveSocketHandlerForTest(rig.Served, func(w http.ResponseWriter, _ *http.Request) {
		opened++
		w.WriteHeader(http.StatusNoContent)
	})
	for _, token := range testserver.ReadOnlyPersonalTokens(t, rig) {
		response := httptest.NewRecorder()
		live.ServeHTTP(response, token.Presenting(t, caller, http.MethodGet, core.LiveSocketPatternForTest, nil))
		if opened != 0 {
			t.Fatalf("%s: GET %s opened the socket %d times, want none", token.Name, core.LiveSocketPatternForTest, opened)
		}
		if why := apitest.NotTheGatesRefusal(response, contracts.DispatchReadOnlyToken, ""); why != "" {
			t.Errorf("%s: GET %s %s, want 403 %s", token.Name, core.LiveSocketPatternForTest, why, contracts.DispatchReadOnlyToken)
		}
		if why := apitest.NotTheGatesRefusal(rig.Serve(token.Presenting(t, caller, http.MethodGet, core.LiveSocketPatternForTest, nil)), contracts.DispatchReadOnlyToken, ""); why != "" {
			t.Errorf("%s: GET %s on the mounted server %s, want 403 %s", token.Name, core.LiveSocketPatternForTest, why, contracts.DispatchReadOnlyToken)
		}
	}

	minted := rig.AsPerson(t, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "a writer", "scopes": []string{model.ScopePerson}})
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint a personal token that writes: status=%d body=%s", minted.Code, minted.Body.String())
	}
	response := httptest.NewRecorder()
	live.ServeHTTP(response, apitest.BrokerRequest(t, http.MethodGet, core.LiveSocketPatternForTest, nil, "Bearer "+apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token, ""))
	if opened != 1 {
		t.Fatalf("GET %s under a personal token that writes opened the socket %d times (status=%d body=%s), want once: the chain admits a token that writes",
			core.LiveSocketPatternForTest, opened, response.Code, response.Body.String())
	}
}

func registerRefusal(t *testing.T) string {
	t.Helper()
	return testserver.RegisterRefusalOf(t, core.PackageRegistriesForTest())
}

type routeChange struct {
	route  string
	change func(*core.RouteDeclForTest)
}

func plantedRefusal(t *testing.T, changes ...routeChange) string {
	t.Helper()
	planted := slices.Clone(core.RouteRegistriesDeclarationsForTest(core.PackageRegistriesForTest()))
	for _, change := range changes {
		index := slices.IndexFunc(planted, func(route core.RouteDeclForTest) bool { return route.Method+" "+route.Pattern == change.route })
		if index < 0 {
			t.Fatalf("no route declares %s", change.route)
		}
		change.change(&planted[index])
	}
	return testserver.RegisterRefusalOf(t, testserver.WithRouteRegistry(planted))
}

func TestRegisterRefusesARouteThatIsNotClassed(t *testing.T) {
	t.Parallel()
	if refusal := registerRefusal(t); refusal != "" {
		t.Fatalf("api.Register refused the read classes as they stand: %s", refusal)
	}
	const (
		unclassed = access.AsOfCallerRowForTest
		unknown   = "GET /api/v1/limits"
		unnoted   = "GET /api/v1/going/capability"
		write     = "POST /api/v1/issues/{key}/comments"
	)
	changes := []struct {
		why string
		routeChange
	}{
		{"a GET route stating no class", routeChange{unclassed, func(route *core.RouteDeclForTest) { route.Read = core.ReadEntryForTest{} }}},
		{"a class that is no class", routeChange{unknown, func(route *core.RouteDeclForTest) { route.Read.Writes = api.ReadWritesForTest(99) }}},
		{"a GET that writes with no WriteNote", routeChange{unnoted, func(route *core.RouteDeclForTest) {
			route.Read = core.ReadEntryForTest{Writes: core.ReadWritesStateForTest, AsOf: core.AsOfNoHistoryForTest}
		}}},
		{"a write stating a class", routeChange{write, func(route *core.RouteDeclForTest) {
			route.Read = core.ReadEntryForTest{Writes: core.ReadWritesNothingForTest}
		}}},
	}
	refused := func(t *testing.T, refusal, route string) {
		t.Helper()
		if !strings.Contains(refusal, "read class") || !strings.Contains(refusal, route+":") {
			t.Fatalf("api.Register refused %q, want a refusal of the read class naming %s", refusal, route)
		}
	}
	all := make([]routeChange, 0, len(changes))
	for _, change := range changes {
		all = append(all, change.routeChange)
		t.Run(change.why, func(t *testing.T) { refused(t, plantedRefusal(t, change.routeChange), change.route) })
	}
	t.Run("all four at once", func(t *testing.T) {
		refusal := plantedRefusal(t, all...)
		for _, change := range all {
			refused(t, refusal, change.route)
		}
	})
}

// TestRegisterRefusesTargetsPathIssueOnARouteThatIsNoCommentCreate: a route that states
// TargetsPathIssue and creates no comment on an issue (issueTargetRows) is refused at start, by name.
// The sight gate leaves the issue of such a route to what runs behind the hidden-target check, and
// only the comment creates ask there whether their caller sees it: a claim that stated the fact would
// claim a private project's issue for a caller that does not see it.
func TestRegisterRefusesTargetsPathIssueOnARouteThatIsNoCommentCreate(t *testing.T) {
	t.Parallel()
	for _, route := range []string{
		"POST /api/v1/issues/{key}/claim", "GET /api/v1/issues/{key}/comments", "GET /api/v1/issues/{key}",
		"POST /api/v1/projects/{key}/artifacts", "POST /api/v1/priorities",
		"GET /api/v1/asks/{id}", "POST /api/v1/asks/{id}/answer", "PUT /api/v1/me/threads/{id}/read",
	} {
		refusal := plantedRefusal(t, routeChange{route, func(declaration *core.RouteDeclForTest) { declaration.TargetsPathIssue = true }})
		if !strings.Contains(refusal, "states TargetsPathIssue") || !strings.Contains(refusal, route) {
			t.Errorf("api.Register refused %q, want a refusal of a stated TargetsPathIssue naming %s", refusal, route)
		}
	}
}

func TestAReadOnlyTokenIsRefusedBeforeTheIdempotencyKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const named = "a-named-token-that-writes"
	tokens := readOnlyWalkTokens(t, rig, caller)
	rig.Broker.Says(named, apitest.LiveNamedToken(caller.Jkt))
	own := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	if held := apitest.CountRequestKeys(t, rig.Database); held != 0 {
		t.Fatalf("the seed left %d request keys, want none before the test's own requests", held)
	}

	path := "/api/v1/issues/" + own.Issue + "/comments"
	const key, body = "read-only-comment-press-1", "Written under the key a read-only token was refused under."
	comment := map[string]any{"body": body}
	post := func(request *http.Request, key string) *httptest.ResponseRecorder {
		t.Helper()
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}

	for _, token := range tokens {
		if why := apitest.NotTheGatesRefusal(post(token.Presenting(t, caller, http.MethodPost, path, comment), key), contracts.DispatchReadOnlyToken, token.Cut); why != "" {
			t.Fatalf("%s: a comment under a key %s, want 403 %s", token.Name, why, contracts.DispatchReadOnlyToken)
		}
		if held := apitest.CountRequestKeys(t, rig.Database); held != 0 {
			t.Fatalf("%s: the refused request left %d request keys, want none", token.Name, held)
		}
		if why := apitest.NotTheGatesRefusal(post(token.Presenting(t, caller, http.MethodPost, path, comment), "not a key"), contracts.DispatchReadOnlyToken, token.Cut); why != "" {
			t.Fatalf("%s: a comment under a malformed key %s, want 403 %s and not the key layer's %s",
				token.Name, why, contracts.DispatchReadOnlyToken, contracts.IdempotencyKeyInvalid)
		}
		if held := apitest.CountRequestKeys(t, rig.Database); held != 0 {
			t.Fatalf("%s: the refused request left %d request keys, want none", token.Name, held)
		}
	}

	written := post(caller.Presenting(t, http.MethodPost, path, named, comment), key)
	if written.Code != http.StatusCreated {
		t.Fatalf("the named token's comment under the same key: status=%d body=%s, want 201", written.Code, written.Body.String())
	}
	var comments int
	if err := rig.Database.Pool.QueryRow(context.Background(),
		`select count(*) from comments where issue_key = $1 and body = $2`, own.Issue, body).Scan(&comments); err != nil {
		t.Fatalf("count the comment: %v", err)
	}
	if comments != 1 {
		t.Fatalf("the issue holds %d of the comment, want the named token's one", comments)
	}
	if held := apitest.CountRequestKeys(t, rig.Database); held != 1 {
		t.Fatalf("the named token's write left %d request keys, want its own one: the key layer ran for it", held)
	}
	t.Logf("%d read-only tokens were refused a keyed comment under a sound key and a malformed one, and claimed no key", len(tokens))
}

func TestAnUnresolvedBearerKeepsTheAnswerItHadBeforeTheGate(t *testing.T) {
	t.Parallel()
	marked := &testserver.MarkedStatements{}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: marked, IdentityCacheOff: true})

	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "An issue an unresolved bearer reads",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	minted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{"name": "revoked"}, "alice")
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint agent token: status=%d body=%s", minted.Code, minted.Body.String())
	}
	revoked := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted)
	if response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/me/agent-tokens/"+revoked.ID, nil, "alice"); response.Code != http.StatusNoContent {
		t.Fatalf("revoke agent token: status=%d body=%s", response.Code, response.Body.String())
	}
	revokedReader := apitest.MintPersonalToken(t, handler, "alice", "revoked-reader", []string{model.ScopeRead, model.ScopePerson})
	if response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/me/agent-tokens/"+revokedReader.ID, nil, "alice"); response.Code != http.StatusNoContent {
		t.Fatalf("revoke the read-only agent token: status=%d body=%s", response.Code, response.Body.String())
	}
	unknown, _ := access.NewAgentTokenForTest()

	rows := []struct {
		method, path string
		body         string
		public       bool
	}{
		{http.MethodGet, "/api/v1", "", true},
		{http.MethodGet, "/api/v1/schema/blocks", "", true},
		{http.MethodGet, "/api/v2/openapi", "", true},
		{http.MethodGet, "/api/v1/limits", "", false},
		{http.MethodGet, "/api/v1/issues/" + issue, "", false},
		{http.MethodPost, "/api/v1/issues", `{"project":"TEST","title":"Never created"}`, false},
	}
	bearers := []struct {
		name, token, code string
	}{
		{"an unknown dsp_ bearer", unknown, "UNAUTHORIZED"},
		{"a revoked dsp_ bearer", revoked.Token, "TOKEN_REVOKED"},
		{"a revoked read-only dsp_ bearer", revokedReader.Token, "TOKEN_REVOKED"},
	}
	for _, bearer := range bearers {
		for _, row := range rows {
			marked.Take()
			request := httptest.NewRequestWithContext(context.WithValue(t.Context(), apitest.CountedRead{}, true),
				row.method, row.path, strings.NewReader(row.body))
			request.Header.Set("Authorization", "Bearer "+bearer.token)
			if row.body != "" {
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, "an-unresolved-bearer-creates-nothing")
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			name := bearer.name + " on " + row.method + " " + row.path
			if row.public {
				if response.Code != http.StatusOK {
					t.Errorf("%s: status=%d body=%s, want 200: the row takes no credential", name, response.Code, response.Body.String())
				}
			} else if refusal := apitest.GateRefusalOf(response); response.Code != http.StatusUnauthorized || refusal.Code != bearer.code {
				t.Errorf("%s: status=%d body=%s, want 401 %s", name, response.Code, response.Body.String(), bearer.code)
			}
			lookups := 0
			for _, statement := range marked.Take() {
				if writes, readable := apitest.WritesOf(statement); len(writes) > 0 || !readable {
					t.Errorf("%s: the request wrote %v: %s", name, writes, statement)
				}
				if apitest.AgentTokenLookup.MatchString(statement) {
					lookups++
				}
			}
			if lookups != 1 {
				t.Errorf("%s: the request looked the token up %d times, want once", name, lookups)
			}
		}
	}
}

func TestReadAuditDistinguishesQuotedMergeEvidenceFromWrites(t *testing.T) {
	for _, example := range []struct {
		name, statement string
		writes          []string
	}{
		{name: "only reads", statement: `select jsonb_build_object('merge', head, 'notes', 'don''t update it') from pull_request_heads`},
		{name: "writes despite a quoted verb", statement: `with held as (update issues set title = 'merge' returning key) select key from held`,
			writes: []string{"update issues"}},
		{name: "writes inside a dollar-quoted body", statement: `do $$ begin delete from issues where title = 'merge'; end $$`,
			writes: []string{"delete issues"}},
	} {
		t.Run(example.name, func(t *testing.T) {
			writes, readable := apitest.WritesOf(example.statement)
			if !readable || !slices.Equal(writes, example.writes) {
				t.Fatalf("writes = %v, readable = %t, want %v and readable", writes, readable, example.writes)
			}
		})
	}
}
