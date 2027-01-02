//go:build testhooks

package github_test

import (
	"context"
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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	githubrows "github.com/sjawhar/envoy/internal/dispatch/github/githubtest"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const snippetMember = "bob@example.com"

type snippetPrincipalIdentity struct{ header identity.HeaderIdentity }

func (i *snippetPrincipalIdentity) Login(r *http.Request) (string, error) { return i.header.Login(r) }
func (i *snippetPrincipalIdentity) Principal(_ *http.Request, person string) (auth.Principal, bool, error) {
	return auth.Principal{Issuer: "https://issuer.example", Subject: person}, person == "alice" || person == "bob" || person == snippetMember, nil
}

type snippetAuthorityArrival struct {
	token string
	file  bool
}
type snippetAuthorityGitHub struct {
	mu             sync.Mutex
	visibility     string
	denied         map[string]bool
	arrivals       []snippetAuthorityArrival
	holdToken      string
	slow           func(path string)
	repositoryID   int64
	failsAfter     int
	arrived        chan struct{}
	release        chan struct{}
	refreshRefused bool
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
			if !g.Wait(r, "refresh") {
				return
			}
			g.mu.Lock()
			refused := g.refreshRefused
			g.mu.Unlock()
			if refused {
				fmt.Fprint(w, `{"error":"bad_refresh_token"}`)
				return
			}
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
			visibility, denied, id := g.visibility, g.denied[token], g.repositoryID
			fails := g.failsAfter > 0 && len(g.arrivals) > g.failsAfter
			g.mu.Unlock()
			found := map[string]any{}
			if id != 0 {
				found["databaseId"] = id
			}
			text := apitest.SnippetLines(30)
			if id == laterRepositoryID {
				text = strings.ReplaceAll(text, "line", "later")
			}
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
					"byteSize": len(text), "text": text, "isBinary": false, "isTruncated": false,
				}}}
			}
			body := map[string]any{"data": map[string]any{"repository": found}}
			if denied {
				body = map[string]any{"data": map[string]any{"repository": nil}, "errors": []any{map[string]any{"type": "NOT_FOUND", "path": []string{"repository"}}}}
			}
			if fails {
				body = map[string]any{"data": nil, "errors": []any{map[string]any{"type": "INTERNAL", "message": "GitHub fails"}}}
			}
			if !g.Wait(r, token) {
				return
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

func (g *snippetAuthorityGitHub) Wait(r *http.Request, token string) bool {
	g.mu.Lock()
	arrived, release := g.arrived, g.release
	if g.holdToken != "*" && g.holdToken != token {
		arrived, release = nil, nil
	}
	g.mu.Unlock()
	if arrived == nil {
		return true
	}
	select {
	case arrived <- struct{}{}:
	case <-r.Context().Done():
		return false
	}
	select {
	case <-release:
		return true
	case <-r.Context().Done():
		return false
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
	return newSnippetAuthorityRigWithTracers(t, visibility, [2]pgx.QueryTracer{})
}

func newSnippetAuthorityRigWithTracers(t *testing.T, visibility string, tracers [2]pgx.QueryTracer) *snippetAuthorityRig {
	t.Helper()
	return newSnippetAuthorityRigOn(t, visibility, [2]testserver.TestServerOptions{{Tracer: tracers[0]}, {Tracer: tracers[1]}})
}

func newSnippetAuthorityRigOn(t *testing.T, visibility string, processes [2]testserver.TestServerOptions) *snippetAuthorityRig {
	t.Helper()
	fake := &snippetAuthorityGitHub{visibility: visibility, repositoryID: 3130, denied: map[string]bool{}}
	base := githubtest.Server(t, githubtest.Spec{Handle: fake.Serve(t)})
	person := &snippetPrincipalIdentity{}
	for index := range processes {
		options := &processes[index]
		options.App, options.GithubAPIBase = &auth.AppConfig{ClientID: "Iv1.authority", PEM: apitest.FixtureAppPEM(t)}, base
		options.Identity, options.TestHooks, options.Metrics = person, true, metrics.New()
		options.GithubOAuth = githuboauth.New("Iv1.authority", "not-a-secret", base, base)
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, processes[0])
	person.header = apitest.HeaderIdentity(database)
	processes[1].Store = database
	other, _, _, second := testserver.NewRegisteredTestServer(t, processes[1])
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
	rig.linkExpired(t, "alice", 10)
}

func (rig *snippetAuthorityRig) linkExpired(t *testing.T, person string, id int64) {
	t.Helper()
	principal := auth.Principal{Issuer: "https://issuer.example", Subject: person}
	githubrows.Link(t, dispatchgithub.NewConnections(rig.database.Pool, apitest.TestSigningKey), principal, githuboauth.User{ID: id, Login: person},
		githuboauth.Tokens{AccessToken: principal.Subject + "_expired_not_a_secret", RefreshToken: principal.Subject + "_refresh_not_a_secret", AccessExpiresIn: time.Hour, RefreshExpiresIn: apitest.PastTheRun})
	githubrows.ExpireAccessToken(t, rig.database.Pool, principal.Issuer, principal.Subject)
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

//nolint:paralleltest // logtest.SetDefault replaces the process's logger.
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
	rig.github.Slow(clock, "/graphql", apitest.AlmostDeclaredFor(dispatchgithub.SnippetReadTimeout))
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
	if visibility == string(dispatchgithub.Public) {
		t.Fatal("late read restored PUBLIC authority")
	}
}

// TestGitHubSnippetWaitsCountEachRequestAndExcludeAccess holds each GitHub wait after arrival,
// including claim and authority statements inside recheck. A shared recheck must observe both
// requests, including a request that loses another process's claim, and failed calls must still
// be observed. Removing either call site's timer loses its count; timing only the shared work
// loses the local waiter's observation. Timing either held statement as access leaves a span open.
// The authority SQL also runs as request access, so its hold selects the detached recheck's
// bounded context. Tracers go in before the servers start, since their background goroutines read
// the store.
func TestGitHubSnippetWaitsCountEachRequestAndExcludeAccess(t *testing.T) {
	t.Parallel()
	t.Run("two_rechecks_in_one_request", func(t *testing.T) {
		rig := newSnippetAuthorityRig(t, "PRIVATE")
		rig.Connect(t, "alice", 10)
		answer, _ := testserver.SnippetAnswer(t, rig.response(t, 0, "alice", apitest.SnippetCommit, "main.go"))
		requireLines(t, answer, apitest.SnippetCommit, 10, 12)
		for _, operation := range []string{"refresh_token", "recheck_authority", "other"} {
			if count := apitest.GitHubSnippetWaitValue(t, api.ServerDepsForTest(rig.servers[0]).Metrics, "_count", `operation="`+operation+`"`); count != 0 {
				t.Fatalf("the first read observed %v %s waits, want none", count, operation)
			}
		}
		apitest.SeedExec(t, rig.database, "expired repository visibility", `update github_repository_visibility set validated_at = now() - interval '25 hours'`)
		apitest.SeedExec(t, rig.database, "expired reader proofs", `delete from github_reader_proofs`)
		rechecks := func() (count int) {
			rig.github.mu.Lock()
			defer rig.github.mu.Unlock()
			for _, arrival := range rig.github.arrivals {
				if !arrival.file {
					count++
				}
			}
			return count
		}
		before := rechecks()
		answer, _ = testserver.SnippetAnswer(t, rig.response(t, 0, "alice", apitest.SnippetCommit, "main.go"))
		requireLines(t, answer, apitest.SnippetCommit, 10, 12)
		if asked := rechecks() - before; asked != 2 {
			t.Fatalf("the request asked GitHub %d times, want 2 (visibility, then proof)", asked)
		}
		for _, row := range []struct {
			operation string
			count     float64
		}{{"refresh_token", 0}, {"recheck_authority", 2}, {"other", 0}} {
			if count := apitest.GitHubSnippetWaitValue(t, api.ServerDepsForTest(rig.servers[0]).Metrics, "_count", `operation="`+row.operation+`"`); count != row.count {
				t.Errorf("the request observed %v %s waits, want %v", count, row.operation, row.count)
			}
		}
	})
	for _, row := range []struct {
		name, operation, statement string
		fail, shared, otherProcess bool
	}{
		{name: "refresh/success", operation: "refresh_token"},
		{name: "refresh/error", operation: "refresh_token", fail: true},
		{name: "refresh/shared/success", operation: "refresh_token", shared: true, otherProcess: true},
		{name: "refresh/shared/error", operation: "refresh_token", fail: true, shared: true, otherProcess: true},
		{name: "recheck/success", operation: "recheck_authority"},
		{name: "recheck/error", operation: "recheck_authority", fail: true},
		{name: "recheck/shared/success", operation: "recheck_authority", shared: true},
		{name: "recheck/shared/error", operation: "recheck_authority", fail: true, shared: true},
		{name: "recheck/other_process", operation: "recheck_authority", shared: true, otherProcess: true},
		{name: "recheck/held_statement", operation: "recheck_authority", statement: "insert into duty_holds "},
		{name: "recheck/held_authority_statement", operation: "recheck_authority", statement: "select clock_timestamp(), coalesce(g.generation, 0)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var held, refreshJoined *apitest.HeldStatement
			var tracers [2]pgx.QueryTracer
			if row.statement != "" {
				held = apitest.NewHeldStatement(t, row.statement)
				held.When = func(ctx context.Context, conn *pgx.Conn) bool {
					_, bounded := ctx.Deadline()
					return bounded && testserver.InARequest(ctx, conn)
				}
				tracers[0] = held
			}
			if row.operation == "refresh_token" && row.shared {
				refreshJoined = apitest.NewHeldStatement(t, "coalesce(refresh_claim_until > clock_timestamp(), false)")
				tracers[1] = refreshJoined
			}
			rig := newSnippetAuthorityRigWithTracers(t, "PUBLIC", tracers)
			for process := range rig.servers {
				answer, _ := testserver.SnippetAnswer(t, rig.response(t, process, "alice", apitest.SnippetCommit, "main.go"))
				requireLines(t, answer, apitest.SnippetCommit, 10, 12)
			}
			hold := "*"
			if row.operation == "refresh_token" {
				principal := auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}
				githubrows.Link(t, dispatchgithub.NewConnections(rig.database.Pool, apitest.TestSigningKey), principal,
					githuboauth.User{ID: 10, Login: "alice"}, githuboauth.Tokens{
						AccessToken: "ghu_expired", RefreshToken: "ghr_first",
						AccessExpiresIn: time.Hour, RefreshExpiresIn: apitest.PastTheRun,
					})
				githubrows.ExpireAccessToken(t, rig.database.Pool, principal.Issuer, principal.Subject)
				rig.github.mu.Lock()
				rig.github.refreshRefused = row.fail
				rig.github.mu.Unlock()
				hold = "refresh"
			} else {
				apitest.SeedExec(t, rig.database, "expired repository visibility", `update github_repository_visibility set validated_at = now() - interval '25 hours'`)
				rig.github.mu.Lock()
				rig.github.denied["ghs_authority"] = row.fail
				rig.github.mu.Unlock()
			}
			lost := make(chan struct{}, 1)
			if refreshJoined != nil {
				refreshJoined.Armed.Store(true)
			}
			for _, served := range rig.servers {
				(*core.GitHubSnippetFilesLostForTest(api.ServerGithubSnippetsForTest(served))) = func(key string) {
					if strings.HasPrefix(key, "visibility ") {
						select {
						case lost <- struct{}{}:
						default:
						}
					}
				}
			}
			beforeCounts := make([]map[core.AuthCredentialForTest]int64, len(rig.servers))
			beforeAccess := make([]float64, len(rig.servers))
			for process, served := range rig.servers {
				beforeCounts[process] = testserver.AuthCounts(t, api.ServerDepsForTest(served).Metrics)
				beforeAccess[process] = testserver.AuthSum(t, api.ServerDepsForTest(served).Metrics, core.AuthNoneForTest)
			}
			type result struct {
				process  int
				response *httptest.ResponseRecorder
				elapsed  time.Duration
			}
			responses := make(chan result, 2)
			start := func(process int) (*core.AuthTimeForTest, uint64) {
				request := apitest.NewDispatchRequest(t, http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12), nil, "alice")
				carried := make(chan *core.AuthTimeForTest, 1)
				handler := api.ServerTimeAuthForTest(rig.servers[process], func(w http.ResponseWriter, r *http.Request) {
					carried <- core.AuthTimeOfForTest(r.Context())
					rig.handlers[process].ServeHTTP(w, r)
				})
				readers := make(chan uint64, 1)
				go func() {
					readers <- goroutinetest.ID()
					response := httptest.NewRecorder()
					began := time.Now()
					handler(response, request)
					responses <- result{process, response, time.Since(began)}
				}()
				return testwait.Receive(t, "the request's access timer", carried), <-readers
			}
			var arrived <-chan struct{}
			var release func()
			if held != nil {
				held.Armed.Store(true)
				arrived, release = held.Reached, held.Let
			} else {
				arrived, release = rig.github.Hold(hold)
			}
			defer release()
			timer, _ := start(0)
			timers := []*core.AuthTimeForTest{timer}
			testwait.Receive(t, "the request's GitHub call or authority recheck statement", arrived)
			want := []int64{1, 0}
			if row.shared {
				process := 0
				if row.otherProcess {
					process = 1
				}
				timer, reader := start(process)
				timers = append(timers, timer)
				want[process]++
				switch {
				case refreshJoined != nil:
					testwait.Receive(t, "the second request to await the held refresh", refreshJoined.Reached)
				case row.otherProcess:
					testwait.Receive(t, "the second process to lose the held recheck's claim", lost)
				default:
					apitest.AwaitParked(t, "the second request", reader, "select", "(*GitHubSnippetFiles).Shared", func() string {
						if len(responses) > 0 {
							return "a request was answered while GitHub held the recheck"
						}
						return ""
					})
				}
			}
			for _, served := range rig.servers {
				if count := apitest.GitHubSnippetWaitValue(t, api.ServerDepsForTest(served).Metrics, "_count", `operation="`+row.operation+`"`); count != 0 {
					t.Errorf("an unfinished wait has %v observations, want none", count)
				}
			}
			for _, timed := range timers {
				if _, open, _ := testserver.AuthSpent(timed); open != 0 {
					t.Errorf("the request has %d access spans open during its GitHub wait, want none", open)
				}
			}
			testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
			if refreshJoined != nil {
				refreshJoined.Let()
			}
			release()
			elapsed := make([]time.Duration, len(rig.servers))
			for range want[0] + want[1] {
				got := testwait.Receive(t, "the snippet response", responses)
				elapsed[got.process] += got.elapsed
				answer, body := testserver.SnippetAnswer(t, got.response)
				if row.fail && row.operation == "recheck_authority" {
					requireNoSnippet(t, "the failed recheck", answer, body)
				} else {
					requireLines(t, answer, apitest.SnippetCommit, 10, 12)
				}
			}
			for process, served := range rig.servers {
				registry := api.ServerDepsForTest(served).Metrics
				wantCounts := map[core.AuthCredentialForTest]int64{}
				if want[process] > 0 {
					wantCounts[core.AuthNoneForTest] = want[process]
				}
				testserver.RequireAuthMoved(t, "the snippet requests", beforeCounts[process], testserver.AuthCounts(t, registry), wantCounts)
				for _, operation := range []string{"refresh_token", "recheck_authority", "other"} {
					labels := `operation="` + operation + `"`
					expected := int64(0)
					if operation == row.operation {
						expected = want[process]
					}
					if count := apitest.GitHubSnippetWaitValue(t, registry, "_count", labels); count != float64(expected) {
						t.Errorf("process %d observed %v %s waits, want %d", process, count, operation, expected)
					}
				}
				labels := `operation="` + row.operation + `"`
				if spent := apitest.GitHubSnippetWaitValue(t, registry, "_sum", labels); spent < float64(want[process])*apitest.AccessHeld.Seconds() || spent > elapsed[process].Seconds() {
					t.Errorf("process %d observed %.3f s of waits, want at least %d * %s and at most its requests' %s", process, spent, want[process], apitest.AccessHeld, elapsed[process])
				}
				for _, bound := range []struct {
					le    string
					count int64
				}{{"0.4", 0}, {"60", want[process]}, {"+Inf", want[process]}} {
					if count := apitest.GitHubSnippetWaitValue(t, registry, "_bucket", labels+`,le="`+bound.le+`"`); count != float64(bound.count) {
						t.Errorf("process %d's le=%s bucket holds %v waits, want %d", process, bound.le, count, bound.count)
					}
				}
				if spent, allowed := testserver.AuthSum(t, registry, core.AuthNoneForTest)-beforeAccess[process], elapsed[process].Seconds()-float64(want[process])*apitest.AccessHeld.Seconds(); spent > allowed {
					t.Errorf("process %d charged %.3f s to access, want at most %.3f s excluding the held GitHub waits", process, spent, allowed)
				}
			}
			if row.operation == "refresh_token" {
				var state string
				if err := rig.database.Pool.QueryRow(t.Context(), `select state from github_connections`).Scan(&state); err != nil {
					t.Fatal(err)
				}
				wantState := "connected"
				if row.fail {
					wantState = "reconnect_required"
				}
				if state != wantState {
					t.Errorf("the refresh left the connection %q, want %q", state, wantState)
				}
			}
		})
	}
}
