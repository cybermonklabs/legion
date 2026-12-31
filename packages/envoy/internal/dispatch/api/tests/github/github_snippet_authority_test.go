//go:build testhooks

package github_test

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type snippetPrincipalIdentity struct{ header identity.HeaderIdentity }

func (i *snippetPrincipalIdentity) Login(r *http.Request) (string, error) { return i.header.Login(r) }
func (i *snippetPrincipalIdentity) Principal(_ *http.Request, person string) (auth.Principal, bool, error) {
	return auth.Principal{Issuer: "https://issuer.example", Subject: person}, person == "alice" || person == "bob", nil
}

type snippetAuthorityArrival struct {
	token string
	file  bool
}
type snippetAuthorityGitHub struct {
	mu         sync.Mutex
	visibility string
	denied     map[string]bool
	arrivals   []snippetAuthorityArrival
	holdToken  string
	slow       func(path string)
	arrived    chan struct{}
	release    chan struct{}
}

func (g *snippetAuthorityGitHub) Serve(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		g.mu.Lock()
		slow := g.slow
		g.mu.Unlock()
		if slow != nil {
			slow(r.URL.Path)
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/installation"):
			fmt.Fprint(w, `{"id":77,"permissions":{"contents":"read"}}`)
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_authority","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case r.URL.Path == "/login/oauth/access_token":
			fmt.Fprint(w, `{"access_token":"ghu_refreshed","expires_in":28800,"refresh_token":"ghr_rotated","refresh_token_expires_in":15897600,"token_type":"bearer"}`)
		case r.URL.Path == "/graphql":
			var query struct {
				Query     string            `json:"query"`
				Variables map[string]string `json:"variables"`
			}
			if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			g.mu.Lock()
			g.arrivals = append(g.arrivals, snippetAuthorityArrival{token: token, file: strings.Contains(query.Query, "object(expression:")})
			visibility, denied := g.visibility, g.denied[token]
			arrived, release := g.arrived, g.release
			if g.holdToken != "*" && g.holdToken != token {
				arrived, release = nil, nil
			}
			g.mu.Unlock()
			found := map[string]any{"databaseId": int64(3130)}
			if visibility != "" {
				found["visibility"] = visibility
			}
			for index := 0; ; index++ {
				ref, ok := query.Variables[fmt.Sprint("e", index)]
				if !ok {
					break
				}
				commit := ref
				if ref == "main" {
					commit = apitest.SnippetBranchHead
				}
				found[fmt.Sprint("c", index)] = map[string]any{"oid": commit, "file": map[string]any{"object": map[string]any{
					"byteSize": len(apitest.SnippetLines(30)), "text": apitest.SnippetLines(30), "isBinary": false, "isTruncated": false,
				}}}
			}
			body := map[string]any{"data": map[string]any{"repository": found}}
			if denied {
				body = map[string]any{"data": map[string]any{"repository": nil}, "errors": []any{map[string]any{"type": "NOT_FOUND", "path": []string{"repository"}}}}
			}
			if arrived != nil {
				select {
				case arrived <- struct{}{}:
				case <-r.Context().Done():
					return
				}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			if err := json.NewEncoder(w).Encode(body); err != nil {
				t.Error(err)
			}
		default:
			githubtest.Unexpected(t, w, r)
		}
	}
}

func (g *snippetAuthorityGitHub) Slow(clock *clocktest.Fake, path string, takes time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.slow = func(asked string) {
		if asked == path {
			clock.Advance(takes)
		}
	}
}

func (g *snippetAuthorityGitHub) Count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.arrivals)
}
func (g *snippetAuthorityGitHub) Hold(token string) (<-chan struct{}, func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.holdToken, g.arrived, g.release = token, make(chan struct{}, 50), make(chan struct{})
	gate := g.release
	var once sync.Once
	return g.arrived, func() { once.Do(func() { close(gate) }) }
}

type snippetAuthorityRig struct {
	handlers []http.Handler
	servers  []*api.ServerForTest
	database *store.Store
	github   *snippetAuthorityGitHub
}

func newSnippetAuthorityRig(t *testing.T, visibility string) *snippetAuthorityRig {
	t.Helper()
	fake := &snippetAuthorityGitHub{visibility: visibility, denied: map[string]bool{}}
	base := githubtest.Server(t, githubtest.Spec{Handle: fake.Serve(t)})
	person := &snippetPrincipalIdentity{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		App: &auth.AppConfig{ClientID: "Iv1.authority", PEM: apitest.FixtureAppPEM(t)}, GithubAPIBase: base, Identity: person, TestHooks: true,
		GithubOAuth: githuboauth.New("Iv1.authority", "not-a-secret", base, base),
	})
	person.header = apitest.HeaderIdentity(database)
	other, _, _, second := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: database, App: &auth.AppConfig{ClientID: "Iv1.authority", PEM: apitest.FixtureAppPEM(t)}, GithubAPIBase: base, Identity: person, TestHooks: true,
		GithubOAuth: githuboauth.New("Iv1.authority", "not-a-secret", base, base),
	})
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "AUTH", "name": "Authority"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", created.Code, created.Body.String())
	}
	apitest.SeedExec(t, database, "repository filter", `update projects set default_repo = $1 where key = 'AUTH'`, apitest.SnippetRepository)
	return &snippetAuthorityRig{handlers: []http.Handler{handler, other}, servers: []*api.ServerForTest{served, second}, database: database, github: fake}
}

func (rig *snippetAuthorityRig) Connect(t *testing.T, person string, id int64) {
	t.Helper()
	issuer := "https://issuer.example"
	owner := fmt.Sprintf("%d:%s%d:%s:%d", len(issuer), issuer, len(person), person, id)
	block, err := aes.NewCipher(apitest.TestSigningKey.Derive("dispatch github account tokens v1")[0])
	if err != nil {
		t.Fatal(err)
	}
	seal, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	sealed := "gh1:" + base64.RawURLEncoding.EncodeToString(seal.Seal(nil, nil, []byte("ghu_"+person), []byte("access\x00"+owner)))
	apitest.SeedExec(t, rig.database, "linked connection", `insert into github_connections
		(issuer, subject, state, github_user_id, github_login, access_token) values ($1,$2,'connected',$3,$2,$4)`, issuer, person, id, sealed)
}

func (rig *snippetAuthorityRig) connectExpired(t *testing.T) {
	t.Helper()
	principal := auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}
	apitest.LinkGitHub(t, store.NewGitHubConnections(rig.database.Pool, apitest.TestSigningKey), "alice", principal, githuboauth.User{ID: 10, Login: "alice"},
		githuboauth.Tokens{AccessToken: principal.Subject + "_expired_not_a_secret", RefreshToken: principal.Subject + "_refresh_not_a_secret", AccessExpiresIn: time.Hour, RefreshExpiresIn: apitest.PastTheRun})
	apitest.SeedExec(t, rig.database, "the expired token", `update github_connections set access_expires_at = clock_timestamp() - interval '1 second'`)
}

func (rig *snippetAuthorityRig) response(t *testing.T, process int, person, ref, path string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, rig.handlers[process], http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, ref, path, 10, 12), nil, person)
}

func TestGitHubSnippetPublicOnlyReaders(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.Connect(t, "alice", 10)
	answer, _ := testserver.SnippetAnswer(t, rig.response(t, 0, "alice", apitest.SnippetCommit, "main.go"))
	requireLines(t, answer, apitest.SnippetCommit, 10, 12)
	for _, process := range []int{0, 1} {
		for _, person := range []string{"bob", "header-only"} {
			answer, body := testserver.SnippetAnswer(t, rig.response(t, process, person, apitest.SnippetCommit, "main.go"))
			requireNoSnippet(t, person, answer, body)
		}
		request := apitest.NewDispatchRequest(t, http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12), nil, "alice")
		request.Header.Set("Authorization", "Bearer agent-token")
		response := httptest.NewRecorder()
		rig.handlers[process].ServeHTTP(response, request)
		answer, body := testserver.SnippetAnswer(t, response)
		requireNoSnippet(t, "machine beside Alice's principal", answer, body)
	}
	if rig.github.Count() != 1 {
		t.Fatalf("public-only readers asked GitHub: %d reads", rig.github.Count())
	}
}

func TestGitHubSnippetPublicAnswerMakesNoPrivateProof(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	rig.Connect(t, "alice", 10)
	for _, process := range []int{0, 1} {
		response := rig.response(t, process, "alice", apitest.SnippetCommit, "main.go")
		answer, _ := testserver.SnippetAnswer(t, response)
		requireLines(t, answer, apitest.SnippetCommit, 10, 12)
		if response.Header().Get("Cache-Control") != "private, no-store" || response.Header().Get(contracts.GitHubSnippetRepositoryIDHeader) != "3130" || response.Header().Get(contracts.GitHubSnippetValidityMSHeader) == "" {
			t.Fatalf("missing authority headers: %v", response.Header())
		}
	}
	var proofs int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from github_reader_proofs`).Scan(&proofs); err != nil {
		t.Fatal(err)
	}
	if proofs != 0 {
		t.Fatalf("PUBLIC answer made %d private proofs", proofs)
	}
}

func TestGitHubSnippetMissingVisibilityAndDenialRetry(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "")
	answer, body := testserver.SnippetAnswer(t, rig.response(t, 0, "alice", apitest.SnippetCommit, "main.go"))
	requireNoSnippet(t, "missing visibility", answer, body)
	rig.github.mu.Lock()
	rig.github.visibility = "PUBLIC"
	rig.github.mu.Unlock()
	before := rig.github.Count()
	answer, body = testserver.SnippetAnswer(t, rig.response(t, 1, "alice", apitest.SnippetCommit, "main.go"))
	requireNoSnippet(t, "fresh null decision", answer, body)
	if rig.github.Count() != before {
		t.Fatal("fresh null decision was rechecked")
	}
	apitest.SeedExec(t, rig.database, "aged denial", `update github_repository_visibility set validated_at = now() - interval '61 seconds'`)
	answer, _ = testserver.SnippetAnswer(t, rig.response(t, 1, "alice", apitest.SnippetCommit, "main.go"))
	requireLines(t, answer, apitest.SnippetCommit, 10, 12)
	if rig.github.Count() != before+1 {
		t.Fatalf("null recovery made %d rechecks", rig.github.Count()-before)
	}
}

func TestGitHubSnippetTwoAndFourCallBudgetAcrossProcesses(t *testing.T) {
	t.Parallel()
	for _, visibility := range []string{"PUBLIC", "PRIVATE"} {
		for _, mixed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/mixed=%t", visibility, mixed), func(t *testing.T) {
				rig := newSnippetAuthorityRig(t, visibility)
				if visibility == "PRIVATE" {
					rig.Connect(t, "alice", 10)
				}
				type result struct{ response *httptest.ResponseRecorder }
				answers := make(chan result, 20)
				for index := range 20 {
					ref := "main"
					if mixed && index/2%2 == 1 {
						ref = apitest.SnippetBranchHead
					}
					path := []string{"main.go", "other.go"}[index%2]
					request := apitest.NewDispatchRequest(t, http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, ref, path, 10, 12), nil, "alice")
					handler := rig.handlers[(index/4)%2]
					go func() {
						response := httptest.NewRecorder()
						handler.ServeHTTP(response, request)
						answers <- result{response}
					}()
				}
				for range 20 {
					got := testwait.Receive(t, "snippet response", answers)
					answer, _ := testserver.SnippetAnswer(t, got.response)
					requireLines(t, answer, apitest.SnippetBranchHead, 10, 12)
				}
				budget := 2
				if mixed {
					budget = 4
				}
				if reads := rig.github.Count(); reads < 1 || reads > budget {
					t.Fatalf("all preview reads = %d, budget %d", reads, budget)
				}
				before := rig.github.Count()
				for _, process := range []int{0, 1} {
					for _, path := range []string{"main.go", "other.go"} {
						answer, _ := testserver.SnippetAnswer(t, rig.response(t, process, "alice", apitest.SnippetBranchHead, path))
						requireLines(t, answer, apitest.SnippetBranchHead, 10, 12)
					}
				}
				if rig.github.Count() != before {
					t.Fatal("resolved commit reads asked GitHub")
				}
			})
		}
	}
}

func TestASnippetReadRefreshesAnExpiredTokenAndKeepsTheConnection(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.connectExpired(t)
	connection := func() (state string, generation int64) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(t.Context(), `select state, token_generation from github_connections`).Scan(&state, &generation); err != nil {
			t.Fatalf("read the connection: %v", err)
		}
		return state, generation
	}
	_, before := connection()
	answer, _ := testserver.SnippetAnswer(t, rig.response(t, 0, "alice", apitest.SnippetCommit, "main.go"))
	requireLines(t, answer, apitest.SnippetCommit, 10, 12)
	if state, after := connection(); state != "connected" || after != before+1 {
		t.Errorf("after the read the connection is %s at token generation %d, want connected at %d", state, after, before+1)
	}
}

func TestASnippetReadWhoseTokenRefreshOutlivesTheDefaultSendsItsLines(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.connectExpired(t)
	clock := clocktest.New(time.Now())
	takes := apitest.AlmostDeclaredFor(githuboauth.Timeout)
	rig.github.Slow(clock, "/login/oauth/access_token", takes)
	release := apitest.HoldLock(t, rig.database, `select from github_connections for update`)
	request := apitest.NewDispatchRequest(t, http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12), nil, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- apitest.ReadOnClock(rig.handlers[0], clock, request) }()
	apitest.WaitForLockWait(t, rig.database, "%set refresh_claimant%", answered)
	clock.Advance(takes)
	release()
	answer, _ := testserver.SnippetAnswer(t, apitest.AwaitAnswer(t, answered, "the snippet whose token was refreshed"))
	requireLines(t, answer, apitest.SnippetCommit, 10, 12)
}

func TestASnippetReadThatTheReadDeadlineEndsWritesNoWarnLine(t *testing.T) {
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.Connect(t, "alice", 10)
	arrived, release := rig.github.Hold("*")
	defer release()
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
	clock := clocktest.New(time.Now())
	request := apitest.NewDispatchRequest(t, http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12), nil, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- apitest.ReadOnClock(rig.handlers[0], clock, request) }()
	testwait.Receive(t, "GitHub's read of the snippet's file", arrived)
	clock.Advance(time.Minute)
	response := apitest.AwaitAnswer(t, answered, "the snippet that the read deadline ended")
	if response.Code != http.StatusServiceUnavailable || strings.Contains(logged.String(), "the file of a GitHub snippet could not be read") {
		t.Fatalf("the snippet that the read deadline ended answered %d and logged %q, want 503 and no line of a failed file read", response.Code, logged.String())
	}
}

func TestEachRecheckOfASnippetsAuthorityHasItsWholeBound(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.Connect(t, "alice", 10)
	answer, _ := testserver.SnippetAnswer(t, rig.response(t, 0, "alice", apitest.SnippetCommit, "main.go"))
	requireLines(t, answer, apitest.SnippetCommit, 10, 12)
	apitest.SeedExec(t, rig.database, "expired visibility", `update github_repository_visibility set validated_at = now() - interval '25 hours'`)
	apitest.SeedExec(t, rig.database, "expired proof", `update github_reader_proofs set validated_at = now() - interval '25 hours'`)
	clock := clocktest.New(time.Now())
	rig.github.Slow(clock, "/graphql", apitest.AlmostDeclaredFor(store.GitHubSnippetReadTimeout))
	before := rig.github.Count()
	request := apitest.NewDispatchRequest(t, http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12), nil, "alice")
	answer, _ = testserver.SnippetAnswer(t, apitest.ReadOnClock(rig.handlers[0], clock, request))
	requireLines(t, answer, apitest.SnippetCommit, 10, 12)
	if got := rig.github.Count() - before; got != 2 {
		t.Errorf("the read asked GitHub %d times, want one recheck of the visibility and one of the proof", got)
	}
}

func TestGitHubSnippetExpiredAuthoritySharesOneWinner(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	var lost atomic.Bool
	for _, served := range rig.servers {
		(*core.GitHubSnippetFilesLostForTest(api.ServerGithubSnippetsForTest(served))) = func(key string) {
			if strings.HasPrefix(key, "visibility ") {
				lost.Store(true)
			}
		}
	}
	answer, _ := testserver.SnippetAnswer(t, rig.response(t, 0, "alice", apitest.SnippetCommit, "main.go"))
	requireLines(t, answer, apitest.SnippetCommit, 10, 12)
	apitest.SeedExec(t, rig.database, "expired visibility", `update github_repository_visibility set validated_at = now() - interval '25 hours'`)
	before := rig.github.Count()
	arrived, release := rig.github.Hold("*")
	defer release()
	responses := make(chan *httptest.ResponseRecorder, 20)
	for index := range 20 {
		request := apitest.NewDispatchRequest(t, http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12), nil, "alice")
		handler := rig.handlers[index%2]
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			responses <- response
		}()
	}
	testwait.Receive(t, "one visibility recheck", arrived)
	testwait.Eventually(t, "the other process to lose the recheck's claim or reach GitHub", func() bool {
		return lost.Load() || rig.github.Count()-before > 1
	})
	release()
	for range 20 {
		answer, _ := testserver.SnippetAnswer(t, testwait.Receive(t, "shared answer", responses))
		requireLines(t, answer, apitest.SnippetCommit, 10, 12)
	}
	if got := rig.github.Count() - before; got != 1 {
		t.Fatalf("expiry rechecks = %d, want 1", got)
	}
}

func TestGitHubSnippetAnotherReadersInflightReadGrantsNothing(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.Connect(t, "alice", 10)
	rig.Connect(t, "bob", 20)
	rig.github.denied["ghu_bob"] = true
	arrived, release := rig.github.Hold("ghu_alice")
	defer release()
	responses := make(chan *httptest.ResponseRecorder, 2)
	for _, person := range []string{"alice", "bob"} {
		request := apitest.NewDispatchRequest(t, http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12), nil, person)
		handler := rig.handlers[0]
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			responses <- response
		}()
		if person == "alice" {
			testwait.Receive(t, "Alice's held read", arrived)
		}
	}
	release()
	grants := 0
	for range 2 {
		answer, _ := testserver.SnippetAnswer(t, testwait.Receive(t, "reader answer", responses))
		if answer.Snippet != nil {
			grants++
		}
	}
	if grants != 1 {
		t.Fatalf("readers receiving lines = %d, want Alice alone", grants)
	}
	answer, body := testserver.SnippetAnswer(t, rig.response(t, 1, "bob", apitest.SnippetCommit, "main.go"))
	requireNoSnippet(t, "Bob on the other process", answer, body)
}

func TestGitHubSnippetHeldResultCannotRestoreInvalidation(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	arrived, release := rig.github.Hold("*")
	defer release()
	responses := make(chan *httptest.ResponseRecorder, 1)
	request := apitest.NewDispatchRequest(t, http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12), nil, "alice")
	go func() {
		response := httptest.NewRecorder()
		rig.handlers[0].ServeHTTP(response, request)
		responses <- response
	}()
	testwait.Receive(t, "public read at GitHub", arrived)
	apitest.SeedExec(t, rig.database, "repository invalidation", `update github_repository_generations set generation = generation + 1 where repository = $1`, apitest.SnippetRepository)
	rig.github.mu.Lock()
	rig.github.visibility = "PRIVATE"
	rig.github.mu.Unlock()
	release()
	answer, body := testserver.SnippetAnswer(t, testwait.Receive(t, "late answer", responses))
	requireNoSnippet(t, "invalidated in-flight PUBLIC answer", answer, body)
	for _, process := range []int{0, 1} {
		answer, body := testserver.SnippetAnswer(t, rig.response(t, process, "alice", apitest.SnippetCommit, "main.go"))
		requireNoSnippet(t, "retained bytes", answer, body)
	}
	var visibility string
	if err := rig.database.Pool.QueryRow(t.Context(), `select visibility from github_repository_visibility`).Scan(&visibility); err != nil {
		t.Fatal(err)
	}
	if visibility == string(githubauthority.Public) {
		t.Fatal("late read restored PUBLIC authority")
	}
}
