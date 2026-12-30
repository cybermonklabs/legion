//go:build testhooks

package github_test

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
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
	mu                  sync.Mutex
	visibility          string
	denied              map[string]bool
	arrivals            []snippetAuthorityArrival
	holdToken           string
	arrived             chan struct{}
	release             chan struct{}
	installationLookups atomic.Int64
	installationMints   atomic.Int64
	totalRequests       atomic.Int64
}

func (g *snippetAuthorityGitHub) Serve(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/installation"):
			g.installationLookups.Add(1)
			fmt.Fprint(w, `{"id":77,"permissions":{"contents":"read"}}`)
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			g.installationMints.Add(1)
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
					commit = snippetBranchHead
				}
				found[fmt.Sprint("c", index)] = map[string]any{"oid": commit, "file": map[string]any{"object": map[string]any{
					"byteSize": len(snippetLines(30)), "text": snippetLines(30), "isBinary": false, "isTruncated": false,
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
	base := githubtest.Server(t, githubtest.Spec{
		Record: func(*http.Request) { fake.totalRequests.Add(1) },
		Handle: fake.Serve(t),
	})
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
	apitest.SeedExec(t, database, "repository filter", `update projects set default_repo = $1 where key = 'AUTH'`, snippetRepository)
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

func (rig *snippetAuthorityRig) response(t *testing.T, process int, person, ref, path string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, rig.handlers[process], http.MethodGet, snippetTarget(snippetRepository, ref, path, 10, 12), nil, person)
}

func TestGitHubSnippetPublicOnlyReaders(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.Connect(t, "alice", 10)
	answer, _ := snippetAnswer(t, rig.response(t, 0, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	for _, process := range []int{0, 1} {
		for _, person := range []string{"bob", "header-only"} {
			answer, body := snippetAnswer(t, rig.response(t, process, person, snippetCommit, "main.go"))
			requireNoSnippet(t, person, answer, body)
		}
		request := apitest.NewDispatchRequest(t, http.MethodGet, snippetTarget(snippetRepository, snippetCommit, "main.go", 10, 12), nil, "alice")
		request.Header.Set("Authorization", "Bearer agent-token")
		response := httptest.NewRecorder()
		rig.handlers[process].ServeHTTP(response, request)
		answer, body := snippetAnswer(t, response)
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
		response := rig.response(t, process, "alice", snippetCommit, "main.go")
		answer, _ := snippetAnswer(t, response)
		requireLines(t, answer, snippetCommit, 10, 12)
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
	answer, body := snippetAnswer(t, rig.response(t, 0, "alice", snippetCommit, "main.go"))
	requireNoSnippet(t, "missing visibility", answer, body)
	rig.github.mu.Lock()
	rig.github.visibility = "PUBLIC"
	rig.github.mu.Unlock()
	before := rig.github.Count()
	answer, body = snippetAnswer(t, rig.response(t, 1, "alice", snippetCommit, "main.go"))
	requireNoSnippet(t, "fresh null decision", answer, body)
	if rig.github.Count() != before {
		t.Fatal("fresh null decision was rechecked")
	}
	apitest.SeedExec(t, rig.database, "aged denial", `update github_repository_visibility set validated_at = now() - interval '61 seconds'`)
	answer, _ = snippetAnswer(t, rig.response(t, 1, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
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
						ref = snippetBranchHead
					}
					path := []string{"main.go", "other.go"}[index%2]
					request := apitest.NewDispatchRequest(t, http.MethodGet, snippetTarget(snippetRepository, ref, path, 10, 12), nil, "alice")
					handler := rig.handlers[(index/4)%2]
					go func() {
						response := httptest.NewRecorder()
						handler.ServeHTTP(response, request)
						answers <- result{response}
					}()
				}
				for range 20 {
					got := testwait.Receive(t, "snippet response", answers)
					answer, _ := snippetAnswer(t, got.response)
					requireLines(t, answer, snippetBranchHead, 10, 12)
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
						answer, _ := snippetAnswer(t, rig.response(t, process, "alice", snippetBranchHead, path))
						requireLines(t, answer, snippetBranchHead, 10, 12)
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
	principal := auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}
	apitest.LinkGitHub(t, store.NewGitHubConnections(rig.database.Pool, apitest.TestSigningKey), "alice", principal, githuboauth.User{ID: 10, Login: "alice"},
		githuboauth.Tokens{AccessToken: "ghu_expired", RefreshToken: "ghr_first", AccessExpiresIn: time.Hour, RefreshExpiresIn: apitest.PastTheRun})
	apitest.SeedExec(t, rig.database, "the expired token", `update github_connections set access_expires_at = clock_timestamp() - interval '1 second'`)
	connection := func() (state string, generation int64) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(t.Context(), `select state, token_generation from github_connections`).Scan(&state, &generation); err != nil {
			t.Fatalf("read the connection: %v", err)
		}
		return state, generation
	}
	_, before := connection()
	answer, _ := snippetAnswer(t, rig.response(t, 0, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	if state, after := connection(); state != "connected" || after != before+1 {
		t.Errorf("after the read the connection is %s at token generation %d, want connected at %d", state, after, before+1)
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
	answer, _ := snippetAnswer(t, rig.response(t, 0, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	apitest.SeedExec(t, rig.database, "expired visibility", `update github_repository_visibility set validated_at = now() - interval '25 hours'`)
	before := rig.github.Count()
	arrived, release := rig.github.Hold("*")
	defer release()
	responses := make(chan *httptest.ResponseRecorder, 20)
	for index := range 20 {
		request := apitest.NewDispatchRequest(t, http.MethodGet, snippetTarget(snippetRepository, snippetCommit, "main.go", 10, 12), nil, "alice")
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
		answer, _ := snippetAnswer(t, testwait.Receive(t, "shared answer", responses))
		requireLines(t, answer, snippetCommit, 10, 12)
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
		request := apitest.NewDispatchRequest(t, http.MethodGet, snippetTarget(snippetRepository, snippetCommit, "main.go", 10, 12), nil, person)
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
		answer, _ := snippetAnswer(t, testwait.Receive(t, "reader answer", responses))
		if answer.Snippet != nil {
			grants++
		}
	}
	if grants != 1 {
		t.Fatalf("readers receiving lines = %d, want Alice alone", grants)
	}
	answer, body := snippetAnswer(t, rig.response(t, 1, "bob", snippetCommit, "main.go"))
	requireNoSnippet(t, "Bob on the other process", answer, body)
}

func TestGitHubSnippetHeldResultCannotRestoreInvalidation(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	arrived, release := rig.github.Hold("*")
	defer release()
	responses := make(chan *httptest.ResponseRecorder, 1)
	request := apitest.NewDispatchRequest(t, http.MethodGet, snippetTarget(snippetRepository, snippetCommit, "main.go", 10, 12), nil, "alice")
	go func() {
		response := httptest.NewRecorder()
		rig.handlers[0].ServeHTTP(response, request)
		responses <- response
	}()
	testwait.Receive(t, "public read at GitHub", arrived)
	apitest.SeedExec(t, rig.database, "repository invalidation", `update github_repository_generations set generation = generation + 1 where repository = $1`, snippetRepository)
	rig.github.mu.Lock()
	rig.github.visibility = "PRIVATE"
	rig.github.mu.Unlock()
	release()
	answer, body := snippetAnswer(t, testwait.Receive(t, "late answer", responses))
	requireNoSnippet(t, "invalidated in-flight PUBLIC answer", answer, body)
	for _, process := range []int{0, 1} {
		answer, body := snippetAnswer(t, rig.response(t, process, "alice", snippetCommit, "main.go"))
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

func TestPublicSnippetUsesTheSameColdInstallationReadsDuringRevocationCutoffOutage(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	rig.Connect(t, "alice", 10)
	answer, _ := snippetAnswer(t, rig.response(t, 0, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)

	restore, acknowledged, _ := deliverSnippetRevocationDuringCutoffOutage(t, rig, snippetRevocationEnvelope(t))
	lookups, mints := rig.github.installationLookups.Load(), rig.github.installationMints.Load()
	total, user := rig.github.Count(), snippetUserGraphQL(rig, "alice")
	answer, _ = snippetAnswer(t, rig.response(t, 1, "alice", snippetCommit, "cold.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	lookupCount, mintCount := rig.github.installationLookups.Load()-lookups, rig.github.installationMints.Load()-mints
	graphQLCount, userCount := rig.github.Count()-total, snippetUserGraphQL(rig, "alice")-user
	t.Logf("public snippet with a cold App installation made %d lookups, %d mints and %d GraphQL requests (%d with Alice's token)",
		lookupCount, mintCount, graphQLCount, userCount)
	if lookupCount != 1 || mintCount != 1 || graphQLCount != 1 || userCount != 0 {
		t.Error("want one installation lookup, one token mint and one App-token GraphQL request")
	}
	restore()
	acknowledged()
}

func TestColdPublicSnippetAddsNoReadsDuringAnOrdinaryRevocationWriteFailure(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	rig.Connect(t, "alice", 10)
	answer, _ := snippetAnswer(t, rig.response(t, 0, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	apitest.SeedExec(t, rig.database, "refuse and count application of the revocation", `
		create sequence ordinary_revocation_attempts;
		create function refuse_public_snippet_revocation() returns trigger language plpgsql as $$
		begin
			perform nextval('ordinary_revocation_attempts');
			raise exception 'the fixture refuses the connection update';
		end $$;
		create trigger refuse_public_snippet_revocation before update on github_connections
			for each statement execute function refuse_public_snippet_revocation()`)

	envelope := snippetRevocationEnvelope(t)
	publisher, stop := startSnippetRevocationIntake(t, rig, delivery.WithTestAuthorityParkAge(time.Nanosecond))
	item, err := publisher.PublishAckWithin(testwait.Context(t), envelope)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the failed revocation to park and be acknowledged", func() bool {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.AckFloor.Stream >= item.Sequence
	})
	var parked bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select is_called
		and exists (select from delivery_owed_envelopes where delivery_guid = $1)
		and exists (select from github_revocations_pending where delivery_guid = $1)
		from ordinary_revocation_attempts`, envelope.SourceEventID).Scan(&parked); err != nil || !parked {
		t.Fatalf("control: the failed ordinary revocation parked with its marker=%t error=%v", parked, err)
	}
	stop()
	if err := publisher.JS().DeleteMsg(bus.Stream, item.Sequence); err != nil {
		t.Fatalf("remove the revocation from the stream: %v", err)
	}
	apitest.SeedExec(t, rig.database, "make the owed table unreadable",
		`alter table delivery_owed_envelopes rename to delivery_owed_envelopes_unavailable`)

	lookups, mints := rig.github.installationLookups.Load(), rig.github.installationMints.Load()
	total, user := rig.github.Count(), snippetUserGraphQL(rig, "alice")
	answer, _ = snippetAnswer(t, rig.response(t, 1, "alice", snippetCommit, "cold.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	lookupCount, mintCount := rig.github.installationLookups.Load()-lookups, rig.github.installationMints.Load()-mints
	graphQLCount, userCount := rig.github.Count()-total, snippetUserGraphQL(rig, "alice")-user
	t.Logf("cold public snippet made %d lookups, %d mints and %d GraphQL requests (%d with Alice's token)",
		lookupCount, mintCount, graphQLCount, userCount)
	if lookupCount+mintCount+int64(graphQLCount) != 1 {
		t.Error("want one GitHub request total")
	}
}
