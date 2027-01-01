//go:build testhooks

package checks_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	chunkOfTheStoredMap = "console.log('the chunk')"
	chunkCacheControl   = "public, max-age=31536000, immutable"
	sourceMapOwnCache   = "private, no-cache"
)

type sourceMapCaller struct {
	name string
	send func(*http.Request)
}

type sourceMapRig struct {
	handler http.Handler
	callers []sourceMapCaller
}

type dashboardStore struct{ assets core.DashboardAssets }

func (s dashboardStore) GetAsset(ctx context.Context, keys []string) (string, []byte, error) {
	for _, key := range keys {
		if content, err := s.assets.DashboardAsset(ctx, key); err == nil {
			return key, content, nil
		}
	}
	return "", nil, routes.ErrAssetNotFound
}

func behindTheRouter(t *testing.T, assets core.DashboardAssets) func(*api.ServerForTest) http.Handler {
	t.Helper()
	dist := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dist, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	chunk := filepath.Join(dist, "assets", strings.TrimSuffix(apitest.StoredSourceMapName, ".map"))
	if err := os.WriteFile(chunk, []byte(chunkOfTheStoredMap), 0o600); err != nil {
		t.Fatal(err)
	}
	return func(served *api.ServerForTest) http.Handler {
		deps := api.ServerDepsForTest(served)
		options := routes.AppContextOptions{
			SigningKey: apitest.TestSigningKey, WebDistDir: dist, Lifetime: t.Context(),
			People:   peoplestore.NewPgPeopleStore(deps.Store.Pool, apitest.TestSigningKey, nil),
			Identity: deps.Identity, Docs: deps.Docs, Events: deps.Events,
		}
		if assets != nil {
			options.AssetStore = dashboardStore{assets}
		}
		application, err := routes.BuildAppContext(options)
		if err != nil {
			t.Fatalf("build the router's context: %v", err)
		}
		handler, _ := routes.New(application, func(mux api.RouteMux, _ context.Context, _ core.Deps) api.Background {
			for _, route := range api.ServerRoutesForTest(served) {
				mux.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(served, route))
			}
			return api.ServerBackgroundForTest(served)
		}, roles.All)
		return handler
	}
}

func signedInTo(t *testing.T, database *store.Store, login string) func(*http.Request) {
	t.Helper()
	generation, err := peoplestore.NewPgSessionStore(database.Pool).EnsureSession(t.Context(), login)
	if err != nil {
		t.Fatalf("establish the session of %s: %v", login, err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, apitest.TestSigningKey, true))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	return func(request *http.Request) { request.AddCookie(cookie) }
}

func bearing(token string) func(*http.Request) {
	return func(request *http.Request) { request.Header.Set("Authorization", "Bearer "+token) }
}

func sourceMapOptions(t *testing.T, database *store.Store, assets core.DashboardAssets) testserver.TestServerOptions {
	t.Helper()
	return testserver.TestServerOptions{
		Store: database, DashboardAssets: assets, Serve: behindTheRouter(t, assets),
		Identity: identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: peoplestore.NewPgSessionStore(database.Pool)},
	}
}

func newSourceMapRig(t *testing.T, assets core.DashboardAssets, onClock clock.Clock) sourceMapRig {
	t.Helper()
	database := storetest.Open(t)
	options := sourceMapOptions(t, database, assets)
	options.Clock = onClock
	handler, _, _ := testserver.NewTestServer(t, options)
	const login = "alice@d.example"
	apitest.SeedPeople(t, database, login)
	return sourceMapRig{handler: handler, callers: []sourceMapCaller{
		{name: "a person's sign-in cookie", send: signedInTo(t, database, login)},
		{name: "a bearer token", send: bearing("agent-token")},
	}}
}

func (rig sourceMapRig) Request(t *testing.T, file string, caller sourceMapCaller, etag string) *http.Request {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/assets/"+file, nil)
	if caller.send != nil {
		caller.send(request)
	}
	if etag != "" {
		request.Header.Set("If-None-Match", etag)
	}
	return request
}

func (rig sourceMapRig) Read(t *testing.T, file string, caller sourceMapCaller, etag string) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, rig.Request(t, file, caller, etag))
	return response
}

func sourceMapETag(content string) string {
	sum := sha256.Sum256([]byte(content))
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func requireSourceMapRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code apicode.Code) {
	t.Helper()
	if got, _ := testserver.RefusalOf(t, response); response.Code != status || got != code.Name() {
		t.Fatalf("%s: answered %d %s, want %d %s", what, response.Code, response.Body.String(), status, code.Name())
	}
}

func TestASourceMapAnswersEachSignedInCaller(t *testing.T) {
	t.Parallel()
	assets := testserver.HoldingSourceMap(apitest.StoredSourceMapName)
	rig := newSourceMapRig(t, assets, nil)
	for _, caller := range rig.callers {
		response := rig.Read(t, apitest.StoredSourceMapName, caller, "")
		if response.Code != http.StatusOK || response.Body.String() != apitest.StoredSourceMap {
			t.Fatalf("as %s: answered %d %s, want 200 and the stored map", caller.name, response.Code, response.Body.String())
		}
		header := response.Header()
		if got := header.Get("Content-Type"); got != "application/json" {
			t.Errorf("as %s: Content-Type %q, want application/json", caller.name, got)
		}
		if got := header.Get("Cache-Control"); got != sourceMapOwnCache {
			t.Errorf("as %s: Cache-Control %q, want %s", caller.name, got, sourceMapOwnCache)
		}
		if got, want := header.Get("ETag"), sourceMapETag(apitest.StoredSourceMap); got != want {
			t.Errorf("as %s: ETag %q, want %q, the quoted hex SHA-256 of the map", caller.name, got, want)
		}
	}
	if got, want := assets.KeysRead(), []string{"source-maps/index-a1b2c3.js.map", "source-maps/index-a1b2c3.js.map"}; !slices.Equal(got, want) {
		t.Fatalf("the store was asked for %q, want %q: one read of the map's own key for each caller", got, want)
	}
}

func TestASourceMapRefusesARequestWithNoCredential(t *testing.T) {
	t.Parallel()
	assets := testserver.HoldingSourceMap(apitest.StoredSourceMapName)
	rig := newSourceMapRig(t, assets, nil)
	for what, caller := range map[string]sourceMapCaller{
		"a read with no credential": {}, "a read with a bearer that is no token": {send: bearing("not-a-token")},
	} {
		code := apicode.NoIdentity
		if caller.send != nil {
			code = apicode.Unauthorized
		}
		for _, file := range []string{apitest.StoredSourceMapName, "index-ffffff.js.map"} {
			response := rig.Read(t, file, caller, "")
			requireSourceMapRefusal(t, what+" of "+file, response, http.StatusUnauthorized, code)
			if kept := response.Header().Get("Cache-Control"); kept != "" && !strings.HasPrefix(kept, "private, no-") {
				t.Errorf("%s of %s: the refusal carries Cache-Control %q, which lets a shared cache store it", what, file, kept)
			}
		}
	}
	if read := assets.KeysRead(); len(read) != 0 {
		t.Fatalf("the store was asked for %q before the caller was known", read)
	}
	chunk := rig.Read(t, strings.TrimSuffix(apitest.StoredSourceMapName, ".map"), sourceMapCaller{}, "")
	if chunk.Code != http.StatusOK || chunk.Body.String() != chunkOfTheStoredMap || chunk.Header().Get("Cache-Control") != chunkCacheControl {
		t.Fatalf("the map's chunk with no credential: answered %d %q under Cache-Control %q, want 200, the chunk and %s",
			chunk.Code, chunk.Body.String(), chunk.Header().Get("Cache-Control"), chunkCacheControl)
	}
}

func TestEachLimitedCallerReadsASourceMapOnlyWhereAnAPIReadAdmitsIt(t *testing.T) {
	t.Parallel()
	assets := testserver.HoldingSourceMap(apitest.StoredSourceMapName)
	database := storetest.Open(t)
	rig := testserver.NewBrokerTokenRigOn(t, sourceMapOptions(t, database, assets), apitest.ServeDelegationForTest)
	broker := testserver.NewBrokerCaller(t)
	const person = "alice@d.example"
	apitest.SeedPeople(t, database, person, apitest.BrokerTestPerson)
	testserver.SeedMember(t, database, rig.Deps, apitest.AccessRestricted, string(model.MemberRestricted), "")
	signedIn := signedInTo(t, database, person)

	path := "/assets/" + apitest.StoredSourceMapName
	plain := func(send func(*http.Request)) func() *http.Request {
		return func() *http.Request {
			request := httptest.NewRequest(http.MethodGet, path, nil)
			send(request)
			return request
		}
	}
	proved := func(token string, answer ciphertoken.Introspection) func() *http.Request {
		rig.Broker.Says(token, answer)
		return func() *http.Request { return broker.Presenting(t, http.MethodGet, path, token, nil) }
	}
	ofService := func(service string) ciphertoken.Introspection {
		answer := apitest.ReadOnlyToken(broker.Jkt)
		answer.Service = service
		return answer
	}
	rig.Broker.SaysRaw("a-delegation-only-token", apitest.DelegationWireAnswer(t, broker.Jkt, apitest.BrokerTestSession))
	for _, caller := range []struct {
		name    string
		request func() *http.Request
		status  int
		code    string
	}{
		{name: "a limited member's sign-in", request: plain(signedInTo(t, database, apitest.AccessRestricted)), status: http.StatusOK},
		{name: "a limited member's personal token", request: plain(bearing(testserver.PersonalTokenOwnedBy(t, database, apitest.AccessRestricted))), status: http.StatusOK},
		{name: "a person's sign-in, in a request that another site starts", request: plain(func(request *http.Request) {
			signedIn(request)
			request.Header.Set("Origin", "https://other.example")
			request.Header.Set("Sec-Fetch-Site", "cross-site")
		}), status: http.StatusOK},
		{name: "a read-only token", request: proved("a-read-only-token", apitest.ReadOnlyToken(broker.Jkt)), status: http.StatusOK},
		{name: "a delegation-only token", request: func() *http.Request {
			return broker.Presenting(t, http.MethodGet, path, "a-delegation-only-token", nil)
		}, status: http.StatusOK},
		{name: "a read-only token with a cut", request: proved("a-token-with-a-cut", apitest.CutTokenAnswer(t, broker.Jkt, apitest.DatabaseCut(t, database))),
			status: http.StatusForbidden, code: "AS_OF_TOKEN_NOT_SERVED"},
		{name: "a deploys-only token", request: proved("a-deploys-only-token", apitest.DeploysOnlyToken(broker.Jkt)),
			status: http.StatusForbidden, code: "DEPLOYS_ONLY_TOKEN"},
		{name: "an approve-only token", request: proved("an-approve-only-token", apitest.ApproveOnlyAnswer(broker.Jkt)),
			status: http.StatusForbidden, code: "APPROVE_ONLY_TOKEN"},
		{name: "a results-only token", request: proved("a-results-only-token", apitest.ResultsOnlyToken(broker.Jkt, apitest.ResultsTokenProject)),
			status: http.StatusForbidden, code: "RESULTS_ONLY_TOKEN"},
		{name: "the Legion publisher's token", request: proved("the-publishers-token", ofService(core.LegionPublisherService)),
			status: http.StatusForbidden, code: "READ_ONLY_TOKEN"},
		{name: "the Dispatch judge's token", request: proved("the-judges-token", ofService(oauthwire.DispatchJudge)),
			status: http.StatusUnauthorized, code: "UNAUTHORIZED"},
	} {
		before := len(assets.KeysRead())
		response := rig.Serve(caller.request())
		read := len(assets.KeysRead()) - before
		if caller.status != http.StatusOK {
			if code, _ := testserver.RefusalOf(t, response); response.Code != caller.status || code != caller.code || read != 0 {
				t.Errorf("%s: answered %d %s after %d reads of the store, want %d %s and no read", caller.name, response.Code, response.Body.String(), read, caller.status, caller.code)
			}
			if kept := response.Header().Get("Cache-Control"); kept != "" && !strings.HasPrefix(kept, "private, no-") {
				t.Errorf("%s: the refusal carries Cache-Control %q, which lets a shared cache store it", caller.name, kept)
			}
			continue
		}
		if response.Code != http.StatusOK || response.Body.String() != apitest.StoredSourceMap || read != 1 {
			t.Errorf("%s: answered %d %s after %d reads of the store, want 200, the stored map and one read", caller.name, response.Code, response.Body.String(), read)
		}
		if kept := response.Header().Get("Cache-Control"); kept != sourceMapOwnCache {
			t.Errorf("%s: Cache-Control %q, want %s", caller.name, kept, sourceMapOwnCache)
		}
		if opened := response.Header().Get("Access-Control-Allow-Origin"); opened != "" {
			t.Errorf("%s: Access-Control-Allow-Origin %q lets another site's page read the map", caller.name, opened)
		}
	}
}

func TestAHeadOfASourceMapAnswersAsItsGetWithNoBody(t *testing.T) {
	t.Parallel()
	rig := newSourceMapRig(t, testserver.HoldingSourceMap(apitest.StoredSourceMapName), nil)
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	head := func(send func(*http.Request)) (*http.Response, []byte) {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), http.MethodHead, server.URL+"/assets/"+apitest.StoredSourceMapName, nil)
		if err != nil {
			t.Fatal(err)
		}
		if send != nil {
			send(request)
		}
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response, body
	}
	for _, caller := range rig.callers {
		response, body := head(caller.send)
		header := response.Header
		if response.StatusCode != http.StatusOK || len(body) != 0 || header.Get("Content-Type") != "application/json" ||
			header.Get("Cache-Control") != sourceMapOwnCache || header.Get("ETag") != sourceMapETag(apitest.StoredSourceMap) {
			t.Errorf("as %s: HEAD answered %d, %d bytes and %v, want its GET's 200 and headers, and no body", caller.name, response.StatusCode, len(body), header)
		}
	}
	if response, _ := head(nil); response.StatusCode != http.StatusUnauthorized {
		t.Errorf("with no credential: HEAD answered %d, want 401", response.StatusCode)
	}
}

func TestASourceMapThatNoBuildStoredIsNotFound(t *testing.T) {
	t.Parallel()
	assets := testserver.HoldingSourceMap(apitest.StoredSourceMapName)
	rig := newSourceMapRig(t, assets, nil)
	for _, caller := range rig.callers {
		requireSourceMapRefusal(t, "a map no build stored, as "+caller.name, rig.Read(t, "index-ffffff.js.map", caller, ""),
			http.StatusNotFound, apicode.SourceMapNotFound)
	}
	if got, want := assets.KeysRead(), []string{"source-maps/index-ffffff.js.map", "source-maps/index-ffffff.js.map"}; !slices.Equal(got, want) {
		t.Fatalf("the store was asked for %q, want %q", got, want)
	}
	storeless := newSourceMapRig(t, nil, nil)
	requireSourceMapRefusal(t, "a map on a server with no store", storeless.Read(t, apitest.StoredSourceMapName, storeless.callers[0], ""),
		http.StatusNotFound, apicode.SourceMapNotFound)
}

func TestASourceMapNameThatNamesNoChunkMapIsNotFound(t *testing.T) {
	t.Parallel()
	files := map[string][]byte{}
	for _, key := range []string{
		"index.js", "../x.js.map", "x.js.map", "x.map", "x.css.map", "x.js.map.gz", "x.js.map.br", "x.js.MAP", "a/x.js.map", "an x.js.map", ".js.map",
	} {
		files["source-maps/"+key] = []byte(apitest.StoredSourceMap)
	}
	assets := &testserver.FakeDashboardAssets{Files: files}
	rig := newSourceMapRig(t, assets, nil)
	const noMap, noFile = "SOURCE_MAP_NOT_FOUND", "STATIC_NOT_FOUND"
	for _, tc := range []struct{ file, code string }{
		{"an%20x.js.map", noMap}, {".js.map", noMap},
		{"index.js", noFile}, {"..%2Fx.js.map", noFile}, {"..%2Fassets%2Fx.js.map", noFile},
		{"a%2Fx.js.map", noFile}, {"a/x.js.map", noFile}, {"x.map", noFile},
		{"x.css.map", noFile}, {"x.js.MAP", noFile},
		{"x.js.map.gz", noFile}, {"x.js.map.br", noFile},
	} {
		response := rig.Read(t, tc.file, rig.callers[0], "")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusNotFound || code != tc.code {
			t.Errorf("GET /assets/%s: answered %d %s, want 404 %s", tc.file, response.Code, response.Body.String(), tc.code)
		}
	}
	if read := assets.KeysRead(); slices.ContainsFunc(read, func(key string) bool { return strings.HasPrefix(key, "source-maps/") }) {
		t.Fatalf("the store was asked for %q, with a name that is no chunk's map", read)
	}
}

func TestASourceMapAnswers304ToItsOwnETag(t *testing.T) {
	t.Parallel()
	assets := testserver.HoldingSourceMap(apitest.StoredSourceMapName)
	rig := newSourceMapRig(t, assets, nil)
	for _, caller := range rig.callers {
		first := rig.Read(t, apitest.StoredSourceMapName, caller, "")
		etag := first.Header().Get("ETag")
		if first.Code != http.StatusOK || etag != sourceMapETag(apitest.StoredSourceMap) {
			t.Fatalf("as %s: the first read answered %d under ETag %q, want 200 under %q", caller.name, first.Code, etag, sourceMapETag(apitest.StoredSourceMap))
		}
		again := rig.Read(t, apitest.StoredSourceMapName, caller, etag)
		if again.Code != http.StatusNotModified || again.Body.Len() != 0 {
			t.Fatalf("as %s: the read under its own ETag answered %d %q, want 304 and no body", caller.name, again.Code, again.Body.String())
		}
		if got := again.Header().Get("ETag"); got != etag {
			t.Errorf("as %s: the 304 carries ETag %q, want %q", caller.name, got, etag)
		}
		if got := again.Header().Get("Cache-Control"); got != sourceMapOwnCache {
			t.Errorf("as %s: the 304 carries Cache-Control %q, want %s", caller.name, got, sourceMapOwnCache)
		}
		other := rig.Read(t, apitest.StoredSourceMapName, caller, sourceMapETag("another map"))
		if other.Code != http.StatusOK || other.Body.String() != apitest.StoredSourceMap {
			t.Fatalf("as %s: the read under another ETag answered %d %s, want 200 and the map", caller.name, other.Code, other.Body.String())
		}
	}
}

func TestASourceMapReadPastFourAtOnceAnswers503AfterItsWait(t *testing.T) {
	t.Parallel()
	entered := make(chan string, platform.MaxSourceMapReadsForTest+1)
	release := make(chan struct{})
	var once sync.Once
	releaseAll := func() { once.Do(func() { close(release) }) }
	testcleanup.Add(t, releaseAll)
	assets := testserver.HoldingSourceMap(apitest.StoredSourceMapName)
	assets.Hold = func(_ context.Context, key string) error {
		entered <- key
		<-release
		return nil
	}
	fake := clocktest.New(time.Now())
	rig := newSourceMapRig(t, assets, fake)
	caller := rig.callers[0]

	answers := make(chan *httptest.ResponseRecorder, platform.MaxSourceMapReadsForTest)
	for range platform.MaxSourceMapReadsForTest {
		request := rig.Request(t, apitest.StoredSourceMapName, caller, "")
		go func() {
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request)
			answers <- response
		}()
	}
	for range platform.MaxSourceMapReadsForTest {
		testwait.Receive(t, "a held read to reach the store", entered)
	}

	due := fake.Now().Add(platform.SourceMapReadWaitForTest)
	armedAtDue := 0
	for _, at := range fake.Armed() {
		if at.Equal(due) {
			armedAtDue++
		}
	}
	request := rig.Request(t, apitest.StoredSourceMapName, caller, "")
	refused := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		refused <- response
	}()
	fake.AwaitArmedCountAt(t, "the fifth read's wait for a slot", due, armedAtDue+1)
	fake.Advance(platform.SourceMapReadWaitForTest)
	busy := testwait.Receive(t, "the fifth read's answer", refused)
	requireSourceMapRefusal(t, "a fifth read while four are held", busy, http.StatusServiceUnavailable, apicode.SourceMapsBusy)
	if got := busy.Header().Get("Retry-After"); got != "1" {
		t.Errorf("the 503 carries Retry-After %q, want 1", got)
	}
	if read := len(assets.KeysRead()); read != platform.MaxSourceMapReadsForTest {
		t.Fatalf("the store was asked %d times, want %d: the refused read asks it nothing", read, platform.MaxSourceMapReadsForTest)
	}

	releaseAll()
	for range platform.MaxSourceMapReadsForTest {
		if held := testwait.Receive(t, "a held read's answer", answers); held.Code != http.StatusOK || held.Body.String() != apitest.StoredSourceMap {
			t.Fatalf("a held read answered %d %s once released, want 200 and the map", held.Code, held.Body.String())
		}
	}
	if after := rig.Read(t, apitest.StoredSourceMapName, caller, ""); after.Code != http.StatusOK || after.Body.String() != apitest.StoredSourceMap {
		t.Fatalf("a read after the held ones ended answered %d %s, want 200 and the map", after.Code, after.Body.String())
	}
}

func TestASourceMapWhoseStoreReadPassesItsBoundAnswers503(t *testing.T) {
	t.Parallel()
	entered := make(chan string, platform.MaxSourceMapReadsForTest)
	release := make(chan struct{})
	var once sync.Once
	releaseAll := func() { once.Do(func() { close(release) }) }
	testcleanup.Add(t, releaseAll)
	stall := make(chan struct{}, 1)
	stall <- struct{}{}
	assets := testserver.HoldingSourceMap(apitest.StoredSourceMapName)
	assets.Hold = func(ctx context.Context, key string) error {
		entered <- key
		select {
		case <-stall:
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-release:
				return errors.New("the test released the stalled read before its bound passed")
			}
		default:
		}
		<-release
		return nil
	}
	fake := clocktest.New(time.Now())
	rig := newSourceMapRig(t, assets, fake)
	caller := rig.callers[0]

	stalled := make(chan *httptest.ResponseRecorder, 1)
	request := rig.Request(t, apitest.StoredSourceMapName, caller, "")
	go func() {
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		stalled <- response
	}()
	testwait.Receive(t, "the stalled read to reach the store", entered)
	fake.Advance(platform.SourceMapStoreReadTimeoutForTest)
	busy := testwait.Receive(t, "the stalled read's answer", stalled)
	requireSourceMapRefusal(t, "a read whose store call passed its bound", busy, http.StatusServiceUnavailable, apicode.SourceMapsBusy)
	if got := busy.Header().Get("Retry-After"); got != "1" {
		t.Errorf("the 503 carries Retry-After %q, want 1", got)
	}

	answers := make(chan *httptest.ResponseRecorder, platform.MaxSourceMapReadsForTest)
	for range platform.MaxSourceMapReadsForTest {
		request := rig.Request(t, apitest.StoredSourceMapName, caller, "")
		go func() {
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request)
			answers <- response
		}()
	}
	for range platform.MaxSourceMapReadsForTest {
		testwait.Receive(t, "a later read to reach the store, in a slot of its own", entered)
	}
	releaseAll()
	for range platform.MaxSourceMapReadsForTest {
		if held := testwait.Receive(t, "a later read's answer", answers); held.Code != http.StatusOK || held.Body.String() != apitest.StoredSourceMap {
			t.Fatalf("a later read answered %d %s once released, want 200 and the map", held.Code, held.Body.String())
		}
	}
	if read := len(assets.KeysRead()); read != 1+platform.MaxSourceMapReadsForTest {
		t.Fatalf("the store was asked %d times, want %d: the stalled read and each later one", read, 1+platform.MaxSourceMapReadsForTest)
	}
}
