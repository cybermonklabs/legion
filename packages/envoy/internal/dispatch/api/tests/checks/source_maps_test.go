//go:build testhooks

package checks_test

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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type sourceMapCaller struct {
	name string
	send func(*http.Request)
}

type sourceMapRig struct {
	handler http.Handler
	callers []sourceMapCaller
}

func newSourceMapRig(t *testing.T, assets core.DashboardAssets, onClock clock.Clock) sourceMapRig {
	t.Helper()
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store: database, Identity: identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions},
		DashboardAssets: assets, Clock: onClock,
	})
	const login = "alice@d.example"
	generation, err := sessions.EnsureSession(context.Background(), login)
	if err != nil {
		t.Fatalf("establish the session of %s: %v", login, err)
	}
	apitest.SeedPeople(t, database, login)
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, apitest.TestSigningKey, true))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	return sourceMapRig{handler: handler, callers: []sourceMapCaller{
		{name: "a person's sign-in cookie", send: func(request *http.Request) { request.AddCookie(cookie) }},
		{name: "a bearer token", send: func(request *http.Request) { request.Header.Set("Authorization", "Bearer agent-token") }},
	}}
}

func (rig sourceMapRig) Request(t *testing.T, file string, caller sourceMapCaller, etag string) *http.Request {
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
		if got := header.Get("Cache-Control"); got != "private, no-cache" {
			t.Errorf("as %s: Cache-Control %q, want private, no-cache", caller.name, got)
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
	response := rig.Read(t, apitest.StoredSourceMapName, sourceMapCaller{}, "")
	requireSourceMapRefusal(t, "a read with no credential", response, http.StatusUnauthorized, apicode.NoIdentity)
	if read := assets.KeysRead(); len(read) != 0 {
		t.Fatalf("the store was asked for %q before the caller was known", read)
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
	assets := &testserver.FakeDashboardAssets{Files: map[string][]byte{
		"source-maps/index.js":    []byte("console.log(1)"),
		"source-maps/../x.js.map": []byte(apitest.StoredSourceMap),
		"source-maps/x.map":       []byte(apitest.StoredSourceMap),
	}}
	rig := newSourceMapRig(t, assets, nil)
	for _, file := range []string{"index.js", "..%2Fx.js.map", "x.map"} {
		requireSourceMapRefusal(t, "GET /api/v2/source-maps/"+file, rig.Read(t, file, rig.callers[0], ""),
			http.StatusNotFound, apicode.SourceMapNotFound)
	}
	if read := assets.KeysRead(); len(read) != 0 {
		t.Fatalf("the store was asked for %q, a name that is no chunk's map", read)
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
		if got := again.Header().Get("Cache-Control"); got != "private, no-cache" {
			t.Errorf("as %s: the 304 carries Cache-Control %q, want private, no-cache", caller.name, got)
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
