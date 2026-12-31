//go:build testhooks

package callerfixture

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type memberResources struct {
	listener            *apitest.FakeListener
	moves               *sync.Map
	github              *apitest.TourGitHub
	secrets             *apitest.TourSecretsBroker
	model               *modeltest.Model
	envoyURL, githubURL string
	bus                 memberBus
	workerURL           string
	origin              *mergewindowtest.Origin
	group               string
}

func proxyMemberURL(t *testing.T, address string) *httputil.ReverseProxy {
	t.Helper()
	parsed, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	return httputil.NewSingleHostReverseProxy(parsed)
}

func newMemberResources(t *testing.T, readListener, readGitHub string) *memberResources {
	t.Helper()
	resources := &memberResources{
		github:  &apitest.TourGitHub{Answers: map[string]http.HandlerFunc{}},
		secrets: apitest.NewTourSecretsBroker(t),
		model: modeltest.New(t,
			modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: `{"body":"Which way does the tour go?","options":[],"multiple":false}`}},
			modeltest.Rule{Contains: apitest.DefineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"tour","meaning":"The way the tour goes.","links":[]}]}`}},
		),
	}
	resources.bus = newMemberBus(t)
	resources.origin = mergewindowtest.NewOrigin(t)
	serverRoot := strings.TrimPrefix(resources.origin.URL(), "file://")
	served := filepath.Join(serverRoot, filepath.FromSlash(apitest.DriveWindowRepo)+".git")
	if err := os.MkdirAll(filepath.Dir(served), 0o700); err != nil {
		t.Fatalf("make the real origin's repository directory: %v", err)
	}
	if err := os.Symlink(filepath.Join(serverRoot, "o", "r.git"), served); err != nil {
		t.Fatalf("serve the real origin as %s: %v", apitest.DriveWindowRepo, err)
	}
	resources.github.Answer(http.MethodGet, "/repos/"+apitest.DriveWindowRepo+"/git/ref/heads/main",
		callerGitHubJSON(fmt.Sprintf(`{"ref":"refs/heads/main","object":{"sha":%q,"type":"commit"}}`, resources.origin.SHA("main"))))
	resources.github.Answer(http.MethodGet, "/repos/"+apitest.DriveWindowRepo,
		callerGitHubJSON(fmt.Sprintf(`{"id":%d,"full_name":%q,"default_branch":"main"}`, apitest.TestRepositoryIDOf(apitest.DriveWindowRepo), apitest.DriveWindowRepo)))
	work := resources.origin.Clone(t)
	resources.origin.Git(t, work, "checkout", "--quiet", "--detach", resources.origin.SHA("main"))
	resources.origin.GitWithEnv(t, work, []string{"GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z"},
		"merge", "--quiet", "--no-ff", "-m", "merge group for pull request 21", resources.origin.SHA("p11"))
	resources.group = resources.origin.Git(t, work, "rev-parse", "HEAD")
	resources.origin.Push(t, work, resources.group)
	worker := httptest.NewServer(conflicts.NewHandler(t.TempDir(), resources.origin.URL(), 1))
	t.Cleanup(worker.Close)
	resources.workerURL = worker.URL
	listenerURL, listener := testserver.NewFakeListener(t, nil, nil)
	resources.listener = listener
	resources.moves = &sync.Map{}
	resources.envoyURL = combineMemberListener(t, readListener, testserver.TourDeliveryListener(t, listenerURL, resources.moves))
	resources.githubURL = combineMemberGitHub(t, readGitHub, callerWritesGitHub(t, resources.github), func(name string) bool {
		resources.github.Mu.Lock()
		defer resources.github.Mu.Unlock()
		_, held := resources.github.Answers[name]
		return held
	})
	return resources
}

func (resources *memberResources) seedWindow(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the real merge-window seed: %v", err)
	}
	defer tx.Rollback(ctx)
	repository, err := tx.Exec(ctx, `update merge_window_repositories set base_sha = $2 where repo = $1`,
		apitest.DriveWindowRepo, resources.origin.SHA("main"))
	if err != nil {
		t.Fatalf("seed the merge window's real base: %v", err)
	}
	if repository.RowsAffected() != 1 {
		t.Fatalf("seed the merge window's real base: changed %d repositories, want 1", repository.RowsAffected())
	}
	queue, err := tx.Exec(ctx, `update merge_window_queues set entries = jsonb_build_array(
		jsonb_build_object('number', 21, 'head', $2::text, 'group', $5::text, 'position', 1, 'state', 'AWAITING_CHECKS'),
		jsonb_build_object('number', 22, 'head', $3::text, 'position', 2, 'state', 'QUEUED'),
		jsonb_build_object('number', 23, 'head', $4::text, 'position', 3, 'state', 'QUEUED', 'against_held', true))
		where repo = $1`, apitest.DriveWindowRepo, resources.origin.SHA("p11"), resources.origin.SHA("p14"),
		resources.origin.SHA("p15"), resources.group)
	if err != nil {
		t.Fatalf("seed the merge queue's real commits: %v", err)
	}
	if queue.RowsAffected() != 1 {
		t.Fatalf("seed the merge queue's real commits: changed %d queues, want 1", queue.RowsAffected())
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the real merge-window seed: %v", err)
	}
	t.Logf("required-members origin: repo=%s base=%s head-21=%s head-22=%s head-23=%s group-21=%s",
		apitest.DriveWindowRepo, resources.origin.SHA("main"), resources.origin.SHA("p11"),
		resources.origin.SHA("p14"), resources.origin.SHA("p15"), resources.group)
}

func combineMemberListener(t *testing.T, readURL, writeURL string) string {
	t.Helper()
	read, write := proxyMemberURL(t, readURL), proxyMemberURL(t, writeURL)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if strings.Contains(request.URL.Path, apitest.DriveSession) || strings.Contains(request.URL.Path, apitest.PlannerSessionID) ||
			request.URL.Path == "/v1/sessions" || request.URL.Path == "/v1/interests/" {
			read.ServeHTTP(w, request)
			return
		}
		write.ServeHTTP(w, request)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// registerMovingSession answers what a session's move asks the listener, the live registration of the session that
// the caller's key proves, and passes every other request on to upstream.
func registerMovingSession(t *testing.T, upstream, thumbprint string) string {
	t.Helper()
	proof := sha256.Sum256([]byte("callers-proof"))
	rest := proxyMemberURL(t, upstream)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		session, named := strings.CutPrefix(request.URL.Path, "/v1/registry/")
		if !named || request.URL.Query().Get("view") != "live-move-registration" {
			rest.ServeHTTP(w, request)
			return
		}
		routing.WriteJSON(w, http.StatusOK, map[string]string{"session_id": session, "registration_principal": "person:alice",
			"proof_hash": hex.EncodeToString(proof[:]), "key_thumbprint": thumbprint})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func combineMemberGitHub(t *testing.T, readURL, writeURL string, holds func(string) bool) string {
	t.Helper()
	read, write := proxyMemberURL(t, readURL), proxyMemberURL(t, writeURL)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if mintForWindowRepository(w, request) {
			return
		}
		if holds(request.Method+" "+request.URL.Path) || strings.Contains(request.URL.Path, apitest.SpecResultsRepository) || strings.Contains(request.URL.Path, callerArchRepo) {
			write.ServeHTTP(w, request)
			return
		}
		read.ServeHTTP(w, request)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func mintForWindowRepository(w http.ResponseWriter, request *http.Request) bool {
	if request.Method != http.MethodPost || !strings.HasSuffix(request.URL.Path, "/access_tokens") {
		return false
	}
	body, err := io.ReadAll(request.Body)
	request.Body = io.NopCloser(bytes.NewReader(body))
	var asked struct {
		RepositoryIDs []int64           `json:"repository_ids"`
		Permissions   map[string]string `json:"permissions"`
	}
	repository := apitest.TestRepositoryIDOf(apitest.DriveWindowRepo)
	if err != nil || json.Unmarshal(body, &asked) != nil || !slices.Equal(asked.RepositoryIDs, []int64{repository}) {
		return false
	}
	routing.WriteJSON(w, http.StatusCreated, map[string]any{
		"token": "ghs_fake_window", "expires_at": time.Now().Add(apitest.PastTheRun).Format(time.RFC3339),
		"permissions": asked.Permissions, "repository_selection": "selected",
		"repositories": []any{map[string]any{"id": repository, "full_name": apitest.DriveWindowRepo}},
	})
	return true
}

func (resources *memberResources) options(options *testserver.TestServerOptions) {
	options.PushPublicKey = apitest.PushTestPublicKey
	options.AgentStream = resources.bus.stream
	options.CiStamps = resources.bus.stamps
	options.ConflictWorker = conflicts.NewClient(resources.workerURL, nil)
	options.RewriteDefine = api.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(resources.model.URL), Rules: reviewer.DefaultRules})
}

// publishSourceMap stores a dashboard build that holds the source map the drive reads.
func (resources *memberResources) publishSourceMap(t *testing.T, database *store.Store) {
	t.Helper()
	dist := t.TempDir()
	for name, content := range map[string]string{
		"index.html":                            "<!doctype html>\n",
		"source-maps/" + apitest.DriveSourceMap: apitest.StoredSourceMap,
	} {
		file := filepath.Join(dist, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := dashboard.Publish(t.Context(), database.Pool, dist); err != nil {
		t.Fatalf("publish the dashboard build of the drive's source map: %v", err)
	}
}

// reserveMove stores the live reservation that a session's move is consumed from, and names it in the request.
func reserveMove(t *testing.T, database *store.Store) map[string]any {
	t.Helper()
	const session, sandbox, person = "ses_members_moving1", "5d1f0c52-7a43-4be1-8f0e-6b2c9d4e7a10", "alice"
	apitest.SeedExec(t, database, "a live reservation of a session's move", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
		values ($1, $2, 'members-box', $3::uuid, now() + interval '1 day')
	`, session, person, sandbox)
	return map[string]any{"session_id": session, "sandbox_uid": sandbox, "person": person}
}

// keepDeliveryFresh dates a message's deliveries after the run, since a session can accept one for a minute only.
func keepDeliveryFresh(t *testing.T, database *store.Store, message string) {
	t.Helper()
	apitest.SeedExec(t, database, "a delivery that stays fresh", `
		update message_deliveries set created_at = now() + interval '1 day' where message_id = $1::uuid
	`, message)
}

func (resources *memberResources) tour(t *testing.T, world *CallerWorld, service *apitest.ServiceTokenIssuer) *testserver.RouteTour {
	t.Helper()
	routes := map[string]core.ApiRouteForTest{}
	for _, route := range api.ServerRoutesForTest(world.Served) {
		if core.ApiRouteV2BoundForTest(route) || strings.HasPrefix(route.Pattern, "/api/v2/_test/") {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	tour := &testserver.RouteTour{
		Handler: world.Handler, Database: world.Database, Served: world.Served, Routes: routes,
		Listener: resources.listener, MoveRegistrations: resources.moves, Github: resources.github, Secrets: resources.secrets,
		BrokerTokens: world.broker, ServiceTokens: service,
		PersonToken:    testserver.PersonalTokenOwnedBy(t, world.Database, "alice", model.ScopePerson),
		ScopelessToken: testserver.PersonalTokenOwnedBy(t, world.Database, "alice"),
		RewriteModel:   resources.model, Statements: &apitest.StatementCounter{},
	}
	// The drive names projects by a tour of its own, so it seeds them all before this one goes on after them.
	world.Drive.SeedOutsideGrantRead(t)
	var named int32
	if err := world.Database.Pool.QueryRow(t.Context(), `select coalesce(max(substring(key from '^TOUR([0-9]+)$')::int), 0) from projects`).Scan(&named); err != nil {
		t.Fatalf("read the last project a tour named: %v", err)
	}
	tour.Keys.Store(named)
	return tour
}
