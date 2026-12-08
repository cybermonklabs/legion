package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// fakeDashboardAssets answers from files by key, as the router's adapter of dashboard.Store
// answers the API what the builds published (routes.BuildAppContext), and a key it does not hold
// with ErrDashboardAssetNotFound. It records every key it is asked for, in order. hold, where set,
// runs at the start of every read with the read's context and key, and the read waits for it to
// return; an error it returns is the read's answer.
type fakeDashboardAssets struct {
	files map[string][]byte
	hold  func(ctx context.Context, key string) error

	mu   sync.Mutex
	read []string
}

func (f *fakeDashboardAssets) DashboardAsset(ctx context.Context, key string) ([]byte, error) {
	f.mu.Lock()
	f.read = append(f.read, key)
	f.mu.Unlock()
	if f.hold != nil {
		if err := f.hold(ctx, key); err != nil {
			return nil, err
		}
	}
	content, held := f.files[key]
	if !held {
		return nil, ErrDashboardAssetNotFound
	}
	return content, nil
}

// keysRead is every key the store has been asked for, in order.
func (f *fakeDashboardAssets) keysRead() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.read)
}

// storedSourceMap is the bytes of a map as the web build writes one: JSON naming each source by
// its path from the repository's root, with no source text.
const storedSourceMap = `{"version":3,"file":"index-a1b2c3.js","sources":["packages/dispatch/web/src/main.tsx"],"names":["createRoot"],"mappings":"AAAA"}`

// storedSourceMapName is the name a test's store holds storedSourceMap under, below source-maps/.
const storedSourceMapName = "index-a1b2c3.js.map"

// holdingSourceMap is a store of the dashboard builds' files that holds storedSourceMap alone,
// under source-maps/<name>.
func holdingSourceMap(name string) *fakeDashboardAssets {
	return &fakeDashboardAssets{files: map[string][]byte{"source-maps/" + name: []byte(storedSourceMap)}}
}

// sourceMapCaller is the credential a read of a map carries.
type sourceMapCaller struct {
	name string
	send func(*http.Request)
}

// sourceMapRig is a server whose people sign in with a session cookie, beside the shared agent
// bearer, reading each map from store: its handler and its two signed-in callers, alice@d.example's
// cookie and the shared token.
type sourceMapRig struct {
	handler http.Handler
	callers []sourceMapCaller
}

// newSourceMapRig builds a sourceMapRig over assets, its server's timers on onClock (nil for the
// real clock).
func newSourceMapRig(t *testing.T, assets DashboardAssets, onClock clock.Clock) sourceMapRig {
	t.Helper()
	database := storetest.Open(t)
	sessions := store.NewPgSessionStore(database.Pool)
	handler, _, _ := newTestServer(t, testServerOptions{
		store: database, identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
		dashboardAssets: assets, clock: onClock,
	})
	const login = "alice@d.example"
	generation, err := sessions.EnsureSession(context.Background(), login)
	if err != nil {
		t.Fatalf("establish the session of %s: %v", login, err)
	}
	seedPeople(t, database, login)
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, testSigningKey, true))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	return sourceMapRig{handler: handler, callers: []sourceMapCaller{
		{name: "a person's sign-in cookie", send: func(request *http.Request) { request.AddCookie(cookie) }},
		{name: "a bearer token", send: func(request *http.Request) { request.Header.Set("Authorization", "Bearer agent-token") }},
	}}
}

// request is GET /api/v2/source-maps/<file>, file written as it goes on the path, carrying the
// credential caller sends (none where caller is the zero value) and an If-None-Match of etag
// where it names one.
func (rig sourceMapRig) request(t *testing.T, file string, caller sourceMapCaller, etag string) *http.Request {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v2/source-maps/"+file, nil)
	if caller.send != nil {
		caller.send(request)
	}
	if etag != "" {
		request.Header.Set("If-None-Match", etag)
	}
	return request
}

// read sends rig.request and answers its response.
func (rig sourceMapRig) read(t *testing.T, file string, caller sourceMapCaller, etag string) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, rig.request(t, file, caller, etag))
	return response
}

// sourceMapETag is the ETag a map's bytes are answered under: their SHA-256 in lower-case hex,
// quoted.
func sourceMapETag(content string) string {
	sum := sha256.Sum256([]byte(content))
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// requireSourceMapRefusal fails unless response is status with the refusal code.
func requireSourceMapRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code apicode.Code) {
	t.Helper()
	if got, _ := refusalOf(t, response); response.Code != status || got != code.Name() {
		t.Fatalf("%s: answered %d %s, want %d %s", what, response.Code, response.Body.String(), status, code.Name())
	}
}

// A map a build stored is answered whole to a person signed in at a browser and to a bearer token
// alike: the stored bytes, as JSON a shared cache keeps none of, under the ETag of those bytes.
// It is read from the store under source-maps/<file>, and from nowhere else.
func TestASourceMapAnswersEachSignedInCaller(t *testing.T) {
	t.Parallel()
	assets := holdingSourceMap(storedSourceMapName)
	rig := newSourceMapRig(t, assets, nil)
	for _, caller := range rig.callers {
		response := rig.read(t, storedSourceMapName, caller, "")
		if response.Code != http.StatusOK || response.Body.String() != storedSourceMap {
			t.Fatalf("as %s: answered %d %s, want 200 and the stored map", caller.name, response.Code, response.Body.String())
		}
		header := response.Header()
		if got := header.Get("Content-Type"); got != "application/json" {
			t.Errorf("as %s: Content-Type %q, want application/json", caller.name, got)
		}
		if got := header.Get("Cache-Control"); got != "private, no-cache" {
			t.Errorf("as %s: Cache-Control %q, want private, no-cache", caller.name, got)
		}
		if got, want := header.Get("ETag"), sourceMapETag(storedSourceMap); got != want {
			t.Errorf("as %s: ETag %q, want %q, the quoted hex SHA-256 of the map", caller.name, got, want)
		}
	}
	if got, want := assets.keysRead(), []string{"source-maps/index-a1b2c3.js.map", "source-maps/index-a1b2c3.js.map"}; !slices.Equal(got, want) {
		t.Fatalf("the store was asked for %q, want %q: one read of the map's own key for each caller", got, want)
	}
}

// A request that carries no credential is refused by the API's caller check, 401 NO_IDENTITY,
// before the store is asked for anything.
func TestASourceMapRefusesARequestWithNoCredential(t *testing.T) {
	t.Parallel()
	assets := holdingSourceMap(storedSourceMapName)
	rig := newSourceMapRig(t, assets, nil)
	response := rig.read(t, storedSourceMapName, sourceMapCaller{}, "")
	requireSourceMapRefusal(t, "a read with no credential", response, http.StatusUnauthorized, apicode.NoIdentity)
	if read := assets.keysRead(); len(read) != 0 {
		t.Fatalf("the store was asked for %q before the caller was known", read)
	}
}

// A name no build stored a map under is 404 SOURCE_MAP_NOT_FOUND, after the store was asked for it,
// and so is every name on a server that holds no store, as the Go test rigs are.
func TestASourceMapThatNoBuildStoredIsNotFound(t *testing.T) {
	t.Parallel()
	assets := holdingSourceMap(storedSourceMapName)
	rig := newSourceMapRig(t, assets, nil)
	for _, caller := range rig.callers {
		requireSourceMapRefusal(t, "a map no build stored, as "+caller.name, rig.read(t, "index-ffffff.js.map", caller, ""),
			http.StatusNotFound, apicode.SourceMapNotFound)
	}
	if got, want := assets.keysRead(), []string{"source-maps/index-ffffff.js.map", "source-maps/index-ffffff.js.map"}; !slices.Equal(got, want) {
		t.Fatalf("the store was asked for %q, want %q", got, want)
	}
	storeless := newSourceMapRig(t, nil, nil)
	requireSourceMapRefusal(t, "a map on a server with no store", storeless.read(t, storedSourceMapName, storeless.callers[0], ""),
		http.StatusNotFound, apicode.SourceMapNotFound)
}

// A name that is no chunk's map is 404 SOURCE_MAP_NOT_FOUND before the store is read, even where
// the store holds a file under source-maps/ and that name: a chunk itself, a name with a path in
// it, sent escaped so that the route and not the mux reads it, and a map of no chunk.
func TestASourceMapNameThatNamesNoChunkMapIsNotFound(t *testing.T) {
	t.Parallel()
	assets := &fakeDashboardAssets{files: map[string][]byte{
		"source-maps/index.js":    []byte("console.log(1)"),
		"source-maps/../x.js.map": []byte(storedSourceMap),
		"source-maps/x.map":       []byte(storedSourceMap),
	}}
	rig := newSourceMapRig(t, assets, nil)
	for _, file := range []string{"index.js", "..%2Fx.js.map", "x.map"} {
		requireSourceMapRefusal(t, "GET /api/v2/source-maps/"+file, rig.read(t, file, rig.callers[0], ""),
			http.StatusNotFound, apicode.SourceMapNotFound)
	}
	if read := assets.keysRead(); len(read) != 0 {
		t.Fatalf("the store was asked for %q, a name that is no chunk's map", read)
	}
}

// A read whose If-None-Match names the map's own ETag is answered 304 with no body, under the same
// ETag and Cache-Control; one naming another tag is answered the map.
func TestASourceMapAnswers304ToItsOwnETag(t *testing.T) {
	t.Parallel()
	assets := holdingSourceMap(storedSourceMapName)
	rig := newSourceMapRig(t, assets, nil)
	for _, caller := range rig.callers {
		first := rig.read(t, storedSourceMapName, caller, "")
		etag := first.Header().Get("ETag")
		if first.Code != http.StatusOK || etag != sourceMapETag(storedSourceMap) {
			t.Fatalf("as %s: the first read answered %d under ETag %q, want 200 under %q", caller.name, first.Code, etag, sourceMapETag(storedSourceMap))
		}
		again := rig.read(t, storedSourceMapName, caller, etag)
		if again.Code != http.StatusNotModified || again.Body.Len() != 0 {
			t.Fatalf("as %s: the read under its own ETag answered %d %q, want 304 and no body", caller.name, again.Code, again.Body.String())
		}
		if got := again.Header().Get("ETag"); got != etag {
			t.Errorf("as %s: the 304 carries ETag %q, want %q", caller.name, got, etag)
		}
		if got := again.Header().Get("Cache-Control"); got != "private, no-cache" {
			t.Errorf("as %s: the 304 carries Cache-Control %q, want private, no-cache", caller.name, got)
		}
		other := rig.read(t, storedSourceMapName, caller, sourceMapETag("another map"))
		if other.Code != http.StatusOK || other.Body.String() != storedSourceMap {
			t.Fatalf("as %s: the read under another ETag answered %d %s, want 200 and the map", caller.name, other.Code, other.Body.String())
		}
	}
}

// A process runs at most maxSourceMapReads map reads at once. With that many held in the store, the
// next read waits sourceMapReadWait on the server's clock and is answered 503 SOURCE_MAPS_BUSY with
// Retry-After: 1, having asked the store nothing; once the held reads end, each is answered its
// map, and the next read takes a slot they gave back. The held reads' own bounds on their store
// calls (sourceMapStoreReadTimeout) pass in the same move of the clock, so the store holds each
// until the test releases it, whatever its context says, and then answers it its map: a held read
// that ended at the move would give its slot back while the fifth read still waited for one.
func TestASourceMapReadPastFourAtOnceAnswers503AfterItsWait(t *testing.T) {
	t.Parallel()
	entered := make(chan string, maxSourceMapReads+1)
	release := make(chan struct{})
	var once sync.Once
	releaseAll := func() { once.Do(func() { close(release) }) }
	t.Cleanup(releaseAll)
	assets := holdingSourceMap(storedSourceMapName)
	assets.hold = func(_ context.Context, key string) error {
		entered <- key
		<-release
		return nil
	}
	fake := clocktest.New(time.Now())
	rig := newSourceMapRig(t, assets, fake)
	caller := rig.callers[0]

	answers := make(chan *httptest.ResponseRecorder, maxSourceMapReads)
	for range maxSourceMapReads {
		request := rig.request(t, storedSourceMapName, caller, "")
		go func() {
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request)
			answers <- response
		}()
	}
	for range maxSourceMapReads {
		testwait.Receive(t, "a held read to reach the store", entered)
	}

	// The fifth read's wait is due sourceMapReadWait from the fake's moment, which stands still; the
	// held reads' bounds on their store calls, and any timer of the server's own, that are due then
	// are counted first, so the move waits for the read's wait itself.
	due := fake.Now().Add(sourceMapReadWait)
	armedAtDue := 0
	for _, at := range fake.Armed() {
		if at.Equal(due) {
			armedAtDue++
		}
	}
	request := rig.request(t, storedSourceMapName, caller, "")
	refused := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		refused <- response
	}()
	fake.AwaitArmedCountAt(t, "the fifth read's wait for a slot", due, armedAtDue+1)
	fake.Advance(sourceMapReadWait)
	busy := testwait.Receive(t, "the fifth read's answer", refused)
	requireSourceMapRefusal(t, "a fifth read while four are held", busy, http.StatusServiceUnavailable, apicode.SourceMapsBusy)
	if got := busy.Header().Get("Retry-After"); got != "1" {
		t.Errorf("the 503 carries Retry-After %q, want 1", got)
	}
	if read := len(assets.keysRead()); read != maxSourceMapReads {
		t.Fatalf("the store was asked %d times, want %d: the refused read asks it nothing", read, maxSourceMapReads)
	}

	releaseAll()
	for range maxSourceMapReads {
		if held := testwait.Receive(t, "a held read's answer", answers); held.Code != http.StatusOK || held.Body.String() != storedSourceMap {
			t.Fatalf("a held read answered %d %s once released, want 200 and the map", held.Code, held.Body.String())
		}
	}
	if after := rig.read(t, storedSourceMapName, caller, ""); after.Code != http.StatusOK || after.Body.String() != storedSourceMap {
		t.Fatalf("a read after the held ones ended answered %d %s, want 200 and the map", after.Code, after.Body.String())
	}
}

// A read whose store call does not end within sourceMapStoreReadTimeout on the server's clock, while
// its caller still waits, is answered 503 SOURCE_MAPS_BUSY with Retry-After: 1 once the clock
// passes that bound, as a read that took no slot in time is. The store answers such a call with
// its context's error, as a Postgres read does. The read gives its slot back as it returns: then
// maxSourceMapReads reads held in the store at once each reach it, which each can do only in a
// slot of its own, and once released each is answered its map.
func TestASourceMapWhoseStoreReadPassesItsBoundAnswers503(t *testing.T) {
	t.Parallel()
	entered := make(chan string, maxSourceMapReads)
	release := make(chan struct{})
	var once sync.Once
	releaseAll := func() { once.Do(func() { close(release) }) }
	t.Cleanup(releaseAll)
	// One stall: the first read to reach the store takes it, and every later read is held until
	// the test releases it.
	stall := make(chan struct{}, 1)
	stall <- struct{}{}
	assets := holdingSourceMap(storedSourceMapName)
	assets.hold = func(ctx context.Context, key string) error {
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
	request := rig.request(t, storedSourceMapName, caller, "")
	go func() {
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		stalled <- response
	}()
	testwait.Receive(t, "the stalled read to reach the store", entered)
	// The read armed its bound before it called the store, so the bound is pending now.
	fake.Advance(sourceMapStoreReadTimeout)
	busy := testwait.Receive(t, "the stalled read's answer", stalled)
	requireSourceMapRefusal(t, "a read whose store call passed its bound", busy, http.StatusServiceUnavailable, apicode.SourceMapsBusy)
	if got := busy.Header().Get("Retry-After"); got != "1" {
		t.Errorf("the 503 carries Retry-After %q, want 1", got)
	}

	answers := make(chan *httptest.ResponseRecorder, maxSourceMapReads)
	for range maxSourceMapReads {
		request := rig.request(t, storedSourceMapName, caller, "")
		go func() {
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request)
			answers <- response
		}()
	}
	for range maxSourceMapReads {
		testwait.Receive(t, "a later read to reach the store, in a slot of its own", entered)
	}
	releaseAll()
	for range maxSourceMapReads {
		if held := testwait.Receive(t, "a later read's answer", answers); held.Code != http.StatusOK || held.Body.String() != storedSourceMap {
			t.Fatalf("a later read answered %d %s once released, want 200 and the map", held.Code, held.Body.String())
		}
	}
	if read := len(assets.keysRead()); read != 1+maxSourceMapReads {
		t.Fatalf("the store was asked %d times, want %d: the stalled read and each later one", read, 1+maxSourceMapReads)
	}
}
