package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// bubbleTestRouter adds a cleanup that lets detached asset reads reach their fetch deadline on
// the bubble's clock. It runs before the cleanups that wait for router work and shut down docs.
func bubbleTestRouter(t testing.TB) (http.Handler, *AppContext) {
	t.Helper()
	handler, ctx := newTestRouter(t)
	t.Cleanup(func() {
		synctest.Wait() // Let any detached read arm its deadline before advancing the clock.
		synctest.Sleep(retainedAssetFetchTimeout)
	})
	return handler, ctx
}

// fakeAssetStore answers from assets, or with err, and records the keys of every call, in order.
type fakeAssetStore struct {
	assets map[string]string
	err    error
	calls  [][]string
}

func (s *fakeAssetStore) GetAsset(_ context.Context, keys []string) (string, []byte, error) {
	s.calls = append(s.calls, slices.Clone(keys))
	if s.err != nil {
		return "", nil, s.err
	}
	for _, key := range keys {
		if asset, ok := s.assets[key]; ok {
			return key, []byte(asset), nil
		}
	}
	return "", nil, ErrAssetNotFound
}

// A local miss under /assets/ is answered from the asset store, and nothing else is: a local file
// wins, pages and other paths never consult it, and a router with no store answers every asset
// miss with a plain 404. Only a hit carries the immutable header. A path no file can have (a NUL
// byte, a name too long, a file where a directory must be) is a miss like any other, except that
// a NUL byte or invalid UTF-8 is never asked of the store, whose Postgres key cannot carry either.
// Nothing but a store failure logs an ERROR. Go's client asks for gzip itself on a GET it sends
// without an Accept-Encoding (http.Transport's DisableCompression), so a JavaScript file's store
// call names its gzip copy before it; a HEAD asks for no encoding.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestStaticHandlerRetainedAssets(t *testing.T) {
	const retained = "console.log('previous build')"
	for _, tc := range []struct {
		name         string
		method       string
		path         string
		store        *fakeAssetStore // nil: the router has no asset store
		status       int
		body         string
		cacheControl string
		contentType  string
		calls        [][]string
	}{
		{
			name: "retained hit", path: "/assets/previous-build.js",
			store:  &fakeAssetStore{assets: map[string]string{"assets/previous-build.js": retained}},
			status: http.StatusOK, body: retained, cacheControl: assetCacheControl,
			contentType: "text/javascript; charset=utf-8", calls: [][]string{{"assets/previous-build.js.gz", "assets/previous-build.js"}},
		},
		{
			name: "retained hit by HEAD", method: http.MethodHead, path: "/assets/previous-build.js",
			store:  &fakeAssetStore{assets: map[string]string{"assets/previous-build.js": retained}},
			status: http.StatusOK, cacheControl: assetCacheControl,
			contentType: "text/javascript; charset=utf-8", calls: [][]string{{"assets/previous-build.js"}},
		},
		{
			name: "local file wins", path: "/assets/current.js",
			store:  &fakeAssetStore{assets: map[string]string{"assets/current.js": "retained"}},
			status: http.StatusOK, body: "current", cacheControl: assetCacheControl,
		},
		{
			name: "absent object", path: "/assets/never-retained.js", store: &fakeAssetStore{},
			status: http.StatusNotFound, calls: [][]string{{"assets/never-retained.js.gz", "assets/never-retained.js"}},
		},
		{
			name: "NUL in an asset name", path: "/assets/foo%00.js",
			store:  &fakeAssetStore{assets: map[string]string{"assets/foo\x00.js": retained}},
			status: http.StatusNotFound,
		},
		{
			name: "NUL in an asset name, no store", path: "/assets/foo%00.js",
			status: http.StatusNotFound,
		},
		{
			// The store answers as Postgres refuses a key that is not UTF-8: asking it would be a
			// 502 and an ERROR for a name no build can hold.
			name: "invalid UTF-8 in an asset name", path: "/assets/%ff.js",
			store:  &fakeAssetStore{err: errors.New(`read dashboard asset "assets/\xff.js": ERROR: invalid byte sequence for encoding "UTF8": 0xff (SQLSTATE ` + pgerrcode.CharacterNotInRepertoire + `)`)},
			status: http.StatusNotFound,
		},
		{
			name: "non-ASCII asset name", path: "/assets/caf%C3%A9.js",
			store:  &fakeAssetStore{assets: map[string]string{"assets/café.js": retained}},
			status: http.StatusOK, body: retained, cacheControl: assetCacheControl,
			contentType: "text/javascript; charset=utf-8", calls: [][]string{{"assets/café.js.gz", "assets/café.js"}},
		},
		{
			name: "asset name too long", path: "/assets/" + strings.Repeat("a", 300) + ".js", store: &fakeAssetStore{},
			status: http.StatusNotFound, calls: [][]string{{"assets/" + strings.Repeat("a", 300) + ".js.gz", "assets/" + strings.Repeat("a", 300) + ".js"}},
		},
		{
			name: "asset below a file", path: "/assets/current.js/more.js", store: &fakeAssetStore{},
			status: http.StatusNotFound, calls: [][]string{{"assets/current.js/more.js.gz", "assets/current.js/more.js"}},
		},
		{
			name: "store failure", path: "/assets/previous-build.js",
			store:  &fakeAssetStore{err: errors.New("object store unavailable")},
			status: http.StatusBadGateway, calls: [][]string{{"assets/previous-build.js.gz", "assets/previous-build.js"}},
		},
		{
			name: "no store", path: "/assets/previous-build.js",
			status: http.StatusNotFound,
		},
		{
			name: "non-asset file", path: "/previous-build.js",
			store:  &fakeAssetStore{assets: map[string]string{"previous-build.js": retained}},
			status: http.StatusNotFound,
		},
		{
			name: "asset root itself", path: "/assets",
			store:  &fakeAssetStore{assets: map[string]string{"assets": retained}},
			status: http.StatusNotFound,
		},
		{
			name: "NUL in a non-asset file", path: "/previous-build%00.js", store: &fakeAssetStore{},
			status: http.StatusNotFound,
		},
		{
			name: "page", path: "/issues/CORE-1",
			store:  &fakeAssetStore{assets: map[string]string{"issues/CORE-1": retained}},
			status: http.StatusOK, body: "<!doctype html>", cacheControl: pageCacheControl,
		},
		{
			name: "NUL in a page", path: "/issues/CORE-1%00", store: &fakeAssetStore{},
			status: http.StatusOK, body: "<!doctype html>", cacheControl: pageCacheControl,
		},
		{
			name: "page name too long", path: "/" + strings.Repeat("a", 300), store: &fakeAssetStore{},
			status: http.StatusOK, body: "<!doctype html>", cacheControl: pageCacheControl,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs logtest.Buffer
			logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))

			webDist := t.TempDir()
			if err := os.MkdirAll(filepath.Join(webDist, "assets"), 0o700); err != nil {
				t.Fatal(err)
			}
			for name, body := range map[string]string{"index.html": "<!doctype html>", "assets/current.js": "current"} {
				if err := os.WriteFile(filepath.Join(webDist, name), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			handler, context := newTestRouter(t)
			context.WebDistDir = webDist
			if tc.store != nil {
				context.AssetStore = tc.store
			}
			server := httptest.NewServer(handler)
			defer testwait.Returns(t, "the asset test server to close", server.Close)

			method := tc.method
			if method == "" {
				method = http.MethodGet
			}
			request, err := http.NewRequest(method, server.URL+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatalf("%s %s: %v", method, tc.path, err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatalf("read %s: %v", tc.path, err)
			}

			if response.StatusCode != tc.status || (tc.body != "" && string(body) != tc.body) {
				t.Fatalf("%s %s: status %d body %q, want %d %q", method, tc.path, response.StatusCode, body, tc.status, tc.body)
			}
			if got := response.Header.Get("Cache-Control"); got != tc.cacheControl {
				t.Errorf("Cache-Control %q, want %q", got, tc.cacheControl)
			}
			if tc.contentType != "" {
				if got := response.Header.Get("Content-Type"); got != tc.contentType {
					t.Errorf("Content-Type %q, want %q", got, tc.contentType)
				}
			}
			if method == http.MethodHead {
				if len(body) != 0 || response.Header.Get("Content-Length") != strconv.Itoa(len(retained)) {
					t.Errorf("HEAD: %d body bytes, Content-Length %q, want none and %d", len(body), response.Header.Get("Content-Length"), len(retained))
				}
			}
			var calls [][]string
			if tc.store != nil {
				calls = tc.store.calls
			}
			if !slices.EqualFunc(calls, tc.calls, slices.Equal) {
				t.Errorf("store asked for %q, want %q", calls, tc.calls)
			}
			if tc.status != http.StatusBadGateway {
				for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
					var record struct {
						Level string `json:"level"`
					}
					if json.Unmarshal([]byte(line), &record) == nil && record.Level == "ERROR" {
						t.Errorf("ERROR record for a %d: %s", tc.status, line)
					}
				}
			}
		})
	}
}

// A stat the filesystem itself fails, here in a directory the server may not search, is a 500 and
// never a miss: a build the server cannot read is not a file that is not there, so neither the
// store nor the SPA shell answers for it.
func TestStaticHandlerAnswers500WhenTheFilesystemFails(t *testing.T) {
	t.Parallel()
	webDist := t.TempDir()
	locked := filepath.Join(webDist, "assets", "locked")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	if _, err := os.Stat(filepath.Join(locked, "chunk.js")); !errors.Is(err, os.ErrPermission) {
		t.Skipf("stat in a directory with no permissions answered %v, not a permission error (running as root?)", err)
	}
	store := &fakeAssetStore{}
	handler, context := newTestRouter(t)
	context.WebDistDir = webDist
	context.AssetStore = store

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/assets/locked/chunk.js", nil))

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("unreadable build: status %d body %q, want 500", recorder.Code, recorder.Body.String())
	}
	if len(store.calls) != 0 {
		t.Fatalf("store asked for %q, want nothing", store.calls)
	}
}

// slowClient is a browser on a slow link: each write it is sent takes delay before it lands.
type slowClient struct {
	*httptest.ResponseRecorder
	delay time.Duration
}

func (c slowClient) Write(p []byte) (int, error) {
	// The slow link's own time, on the bubble's clock (clock.Real is the time package's clock, which
	// in a bubble is the bubble's): a span that is the row's subject, a download slower than the
	// fetch bound, and not a wait for a fact. Nothing on the server's side ends it sooner.
	_ = clock.Real().Sleep(context.Background(), c.delay)
	return c.ResponseRecorder.Write(p)
}

// The fetch bound is the store's, not the browser's: a client that takes longer than the bound to
// receive a retained asset the store answered at once still receives all of it, as it would the
// same file served from the local build.
func TestStaticHandlerDeliversAWholeRetainedAssetToASlowClient(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		body := bytes.Repeat([]byte("/"), 1<<20)
		handler, context := bubbleTestRouter(t)
		context.WebDistDir = t.TempDir()
		context.AssetStore = &countingStore{object: body}

		recorder := httptest.NewRecorder()
		// 32 KiB copies at 120 ms each take about 3.8 s for 1 MiB, past the store's 3 s bound.
		handler.ServeHTTP(slowClient{ResponseRecorder: recorder, delay: 120 * time.Millisecond},
			httptest.NewRequest(http.MethodGet, "/assets/previous-build.js", nil))

		if recorder.Code != http.StatusOK || recorder.Body.Len() != len(body) {
			t.Fatalf("slow client: status %d, received %d of %d bytes", recorder.Code, recorder.Body.Len(), len(body))
		}
	})
}

// A store that stops answering until the shared fetch bound runs out is the same refusal the memory
// cap gives, 503, not a 502 store failure: the store was never shown to be broken, only asked too
// late to answer, and the client never gets a 200 carrying a year's immutable caching.
func TestStaticHandlerAnswers503ForARetainedAssetThatStallsPastTheFetchBound(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		handler, context := bubbleTestRouter(t)
		context.WebDistDir = t.TempDir()
		context.AssetStore = stalledStore{}

		recorder := httptest.NewRecorder()
		testwait.Returns(t, "the request stalled in the store to return", func() {
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/assets/previous-build.js", nil))
		})

		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("stalled store: status %d with %d body bytes, want 503", recorder.Code, recorder.Body.Len())
		}
		if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("stalled store: Cache-Control %q, want no-store", got)
		}
		if got := recorder.Header().Get("Retry-After"); got != "1" {
			t.Fatalf("stalled store: Retry-After %q, want 1", got)
		}
	})
}

// A failing store is otherwise invisible from inside the task: the browser fails the chunk as it
// would a 404. Each failure leaves one ERROR record naming the key, the Go type of the store's
// error and the site that wrote the refusal. The record never holds the error's text.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestStaticHandlerLogsARetainedAssetStoreFailure(t *testing.T) {
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))

	const storeText = "object store unavailable"
	handler, context := newTestRouter(t)
	context.WebDistDir = t.TempDir()
	context.AssetStore = &fakeAssetStore{err: errors.New(storeText)}

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/assets/previous-build.js", nil))

	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("store failure: status %d, want 502", recorder.Code)
	}
	if strings.Contains(recorder.Body.String(), storeText) {
		t.Fatalf("store failure: the answer %q holds the store's error text", recorder.Body.String())
	}
	if strings.Contains(logs.String(), storeText) {
		t.Fatalf("store failure: the log holds the store's error text: %q", logs.String())
	}
	var failures int
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var record struct {
			Level      string   `json:"level"`
			Key        string   `json:"key"`
			ErrorTypes []string `json:"error_types"`
			Site       string   `json:"site"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Level == "ERROR" &&
			record.Key == "assets/previous-build.js" &&
			slices.Equal(record.ErrorTypes, []string{"*errors.errorString"}) &&
			strings.Contains(record.Site, "router.go:") {
			failures++
		}
	}
	if failures != 1 {
		t.Fatalf("store failure: %d ERROR records naming the key, the error type and the site, want 1; log %q", failures, logs.String())
	}
}

// countingStore answers every list of keys with one shared object under the last key, the file
// itself, as a build that published no compressed copy does, and counts the calls.
type countingStore struct {
	object []byte
	calls  atomic.Int32
}

func (s *countingStore) GetAsset(_ context.Context, keys []string) (string, []byte, error) {
	s.calls.Add(1)
	return keys[len(keys)-1], s.object, nil
}

// stalledClient is a browser that stops reading: its first write blocks until the client goes
// away, and then fails, as a write to a closed connection does.
type stalledClient struct {
	header  http.Header
	status  int
	writing chan struct{} // closed at the first write
	gone    chan struct{} // closed when the client goes away
	served  chan struct{} // closed when the handler returns
	once    sync.Once
}

func (c *stalledClient) Header() http.Header    { return c.header }
func (c *stalledClient) WriteHeader(status int) { c.status = status }
func (c *stalledClient) Write([]byte) (int, error) {
	c.once.Do(func() { close(c.writing) })
	<-c.gone
	return 0, errors.New("client went away")
}

// stallRetainedReaders starts n clients that each get a retained asset and stop reading it,
// one at a time, and returns once all n are writing. Each goes away when the test ends.
func stallRetainedReaders(t testing.TB, handler http.Handler, n int) []*stalledClient {
	t.Helper()
	clients := make([]*stalledClient, 0, n)
	t.Cleanup(func() {
		for _, client := range clients {
			select {
			case <-client.gone:
			default:
				close(client.gone)
			}
		}
		for i, client := range clients {
			testwait.Receive(t, fmt.Sprintf("stalled reader %d to return after disconnecting", i), client.served)
		}
	})
	for i := range n {
		client := &stalledClient{header: http.Header{}, writing: make(chan struct{}), gone: make(chan struct{}), served: make(chan struct{})}
		clients = append(clients, client)
		go func() {
			defer close(client.served)
			handler.ServeHTTP(client, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/assets/stalled-%d.js", i), nil))
		}()
		testwait.Receive(t, fmt.Sprintf("stalled reader %d to start receiving its asset", i), client.writing)
		if client.status != http.StatusOK {
			t.Fatalf("stalled reader %d: status %d, want 200", i, client.status)
		}
	}
	return clients
}

// A retained object stays in memory until its client has read it, and nothing bounds how long a
// client takes, so the bytes held at once are capped. A request that finds no room before its
// fetch bound runs out is refused without asking the store: 503, not kept, retried after a second.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestStaticHandlerCapsRetainedBytesHeldAtOnce(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		var logs logtest.Buffer
		logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))

		handler, context := bubbleTestRouter(t)
		context.WebDistDir = t.TempDir()
		store := &countingStore{object: bytes.Repeat([]byte("/"), int(MaxRetainedAssetSize))}
		context.AssetStore = store
		stallRetainedReaders(t, handler, int(maxRetainedBytesHeld/MaxRetainedAssetSize))

		recorder := httptest.NewRecorder()
		testwait.Returns(t, "the request waiting for room at the cap to return", func() {
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/assets/one-more.js", nil))
		})

		if held := int64(store.calls.Load()) * MaxRetainedAssetSize; held > maxRetainedBytesHeld {
			t.Errorf("the store handed out %d bytes still held, past the %d-byte cap", held, maxRetainedBytesHeld)
		}
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("past the cap: status %d with %d body bytes, want 503", recorder.Code, recorder.Body.Len())
		}
		if got := store.calls.Load(); got != int32(maxRetainedBytesHeld/MaxRetainedAssetSize) {
			t.Errorf("past the cap: the store was asked %d times, want %d (no call for the refused request)", got, maxRetainedBytesHeld/MaxRetainedAssetSize)
		}
		if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("past the cap: Cache-Control %q, want no-store", got)
		}
		if got := recorder.Header().Get("Retry-After"); got != "1" {
			t.Errorf("past the cap: Retry-After %q, want 1", got)
		}
		var warnings int
		for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
			var record struct {
				Level string `json:"level"`
				Key   string `json:"key"`
			}
			if json.Unmarshal([]byte(line), &record) == nil && record.Level == "WARN" && record.Key == "assets/one-more.js" {
				warnings++
			}
		}
		if warnings != 1 {
			t.Errorf("past the cap: %d WARN records naming the key, want 1; log %q", warnings, logs.String())
		}
	})
}

// A client that goes away mid-response gives its bytes back, so the next request is served.
func TestStaticHandlerReleasesRetainedBytesWhenAClientGoesAway(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		handler, context := bubbleTestRouter(t)
		context.WebDistDir = t.TempDir()
		store := &countingStore{object: bytes.Repeat([]byte("/"), int(MaxRetainedAssetSize))}
		context.AssetStore = store
		clients := stallRetainedReaders(t, handler, int(maxRetainedBytesHeld/MaxRetainedAssetSize))

		full := httptest.NewRecorder()
		testwait.Returns(t, "the request waiting for room at the cap to return", func() {
			handler.ServeHTTP(full, httptest.NewRequest(http.MethodGet, "/assets/while-full.js", nil))
		})
		if full.Code != http.StatusServiceUnavailable {
			t.Fatalf("at the cap: status %d, want 503", full.Code)
		}

		close(clients[0].gone)
		testwait.Receive(t, "the disconnected reader's request to return", clients[0].served)

		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/assets/after.js", nil))
		if recorder.Code != http.StatusOK || int64(recorder.Body.Len()) != MaxRetainedAssetSize {
			t.Fatalf("after a client went away: status %d with %d body bytes, want 200 with %d", recorder.Code, recorder.Body.Len(), MaxRetainedAssetSize)
		}
	})
}

// A failed read gives back what it reserved: more failures than the cap holds objects, then a hit.
func TestStaticHandlerReleasesRetainedBytesWhenTheStoreFails(t *testing.T) {
	t.Parallel()
	handler, context := newTestRouter(t)
	context.WebDistDir = t.TempDir()
	failing := &fakeAssetStore{err: errors.New("object store unavailable")}
	context.AssetStore = failing
	for i := range int(maxRetainedBytesHeld/MaxRetainedAssetSize) + 1 {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/assets/failing-%d.js", i), nil))
		if recorder.Code != http.StatusBadGateway {
			t.Fatalf("failure %d: status %d, want 502", i, recorder.Code)
		}
	}

	context.AssetStore = &fakeAssetStore{assets: map[string]string{"assets/after.js": "after"}}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/assets/after.js", nil))
	if recorder.Code != http.StatusOK || recorder.Body.String() != "after" {
		t.Fatalf("after the store failed: status %d body %q, want 200 \"after\"", recorder.Code, recorder.Body.String())
	}
}

// stalledStore never answers before the store context's retainedAssetFetchTimeout. It arms no
// timer of its own, so a bubble using it cannot finish if the handler leaves the read unbounded.
type stalledStore struct{}

func (stalledStore) GetAsset(ctx context.Context, _ []string) (string, []byte, error) {
	<-ctx.Done()
	return "", nil, ctx.Err()
}

// latentStore holds concurrent reads for a simulated network delay shorter than
// retainedAssetFetchTimeout, and answers under the last key it is asked for, the file itself. A
// read fails if that production bound expires first.
type latentStore struct {
	delay  time.Duration
	object []byte
}

func (s latentStore) GetAsset(ctx context.Context, keys []string) (string, []byte, error) {
	// The stand-in store's simulated network delay, on the bubble's clock, which the handler's
	// fetch bound reads too (clock.Real is the time package's clock, the bubble's in a bubble): a
	// span that is the row's subject, reads that overlap within the bound, and not a wait for a
	// fact. It ends early, with ctx's error, once the read's bound ends.
	if err := clock.Real().Sleep(ctx, s.delay); err != nil {
		return "", nil, err
	}
	return keys[len(keys)-1], s.object, nil
}

// A stale tab opening a route asks for every chunk the route imports at once (the dashboard's
// issue page imports eight), and another tab can be doing the same. Small chunks hold almost
// nothing of the memory cap, so a burst of them is served rather than refused.
func TestStaticHandlerServesABurstOfSmallRetainedAssets(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		handler, context := bubbleTestRouter(t)
		context.WebDistDir = t.TempDir()
		context.AssetStore = latentStore{delay: 50 * time.Millisecond, object: []byte("console.log('previous build')")}

		const burst = 16
		codes := make([]int, burst)
		var wg sync.WaitGroup
		for i := range burst {
			wg.Add(1)
			go func() {
				defer wg.Done()
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/assets/chunk-%d.js", i), nil))
				codes[i] = recorder.Code
			}()
		}
		testwait.Returns(t, "all requests in the asset burst to return", wg.Wait)

		refused := 0
		for _, code := range codes {
			if code != http.StatusOK {
				refused++
			}
		}
		if refused != 0 {
			t.Fatalf("a burst of %d small retained assets: %d not served (statuses %v), want all 200", burst, refused, codes)
		}
	})
}

// A request keeps only its object's size once it is read, so stalled readers of real chunk sizes
// share the cap rather than each holding the most one object can be: 32 stalled readers of the
// dashboard's largest chunk, 1,747,955 bytes, fit under the cap, and every one is served.
func TestStaticHandlerHoldsOnlyEachRetainedObjectsSize(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		handler, context := bubbleTestRouter(t)
		context.WebDistDir = t.TempDir()
		const size, readers = 1747955, 32
		if size*readers > maxRetainedBytesHeld {
			t.Fatalf("%d readers of %d bytes exceed the %d-byte cap; the test needs them to fit", readers, size, maxRetainedBytesHeld)
		}
		context.AssetStore = &countingStore{object: bytes.Repeat([]byte("/"), size)}

		stallRetainedReaders(t, handler, readers)
	})
}

// A fetch that runs out of the shared three-second bound before the store answers — most often
// because most of it was already spent waiting for memory-cap room, leaving the store call only
// milliseconds to finish — is the same 503 the cap's own refusal gives, not a 502 store failure:
// the store was never actually unhealthy, only asked too late to answer in time. The request's own
// context carries a deadline shorter than retainedAssetFetchTimeout, standing in for a bound that
// ran out mostly waiting on the memory cap, so the fetch's shared ctx expires in milliseconds
// rather than the full three seconds.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestStaticHandlerAnswers503WhenTheFetchRunsOutOfTheSharedBound(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		var logs logtest.Buffer
		logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))

		handler, appContext := bubbleTestRouter(t)
		appContext.WebDistDir = t.TempDir()
		appContext.AssetStore = stalledStore{}

		recorder := httptest.NewRecorder()
		const remaining = 20 * time.Millisecond
		started := time.Now()
		shortBound, cancel := context.WithTimeout(context.Background(), remaining)
		defer cancel()
		req := httptest.NewRequest(http.MethodGet, "/assets/late-joiner.js", nil).WithContext(shortBound)
		handler.ServeHTTP(recorder, req)

		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("fetch past the shared bound: status %d with %d body bytes, want 503", recorder.Code, recorder.Body.Len())
		}
		if elapsed := time.Since(started); elapsed != remaining {
			t.Errorf("fetch past the shared bound: returned after %v, want the request's remaining %v", elapsed, remaining)
		}
		if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("fetch past the shared bound: Cache-Control %q, want no-store", got)
		}
		if got := recorder.Header().Get("Retry-After"); got != "1" {
			t.Errorf("fetch past the shared bound: Retry-After %q, want 1", got)
		}
		var warnings, errorRecords int
		for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
			var record struct {
				Level string `json:"level"`
				Key   string `json:"key"`
			}
			if json.Unmarshal([]byte(line), &record) != nil || record.Key != "assets/late-joiner.js" {
				continue
			}
			switch record.Level {
			case "WARN":
				warnings++
			case "ERROR":
				errorRecords++
			}
		}
		if warnings != 1 {
			t.Errorf("fetch past the shared bound: %d WARN records naming the key, want 1; log %q", warnings, logs.String())
		}
		if errorRecords != 0 {
			t.Errorf("fetch past the shared bound: %d ERROR records naming the key, want 0; log %q", errorRecords, logs.String())
		}
	})
}

// neverWrittenResponseWriter fails the test the moment anything is written to it: a canceled
// request has nobody left to answer, so the handler must never call WriteHeader or Write.
type neverWrittenResponseWriter struct {
	t      *testing.T
	header http.Header
}

func (w *neverWrittenResponseWriter) Header() http.Header { return w.header }

func (w *neverWrittenResponseWriter) WriteHeader(status int) {
	w.t.Fatalf("client gone while queued: WriteHeader(%d) called, want no response", status)
}

func (w *neverWrittenResponseWriter) Write(p []byte) (int, error) {
	w.t.Fatalf("client gone while queued: Write(%q) called, want no response", p)
	return 0, nil
}

// A client that disconnects while its request is still queued for memory-cap room is not a cap
// refusal: the cap can be entirely empty, there is nobody left to answer, and the handler writes
// nothing and logs no WARN (the cap-refusal line would otherwise double as a false capacity alarm
// on every ordinary aborted page load).
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestStaticHandlerWritesNoResponseWhenTheClientCancelsWhileQueuedForTheMemoryCap(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	handler, appContext := newTestRouter(t)
	appContext.WebDistDir = t.TempDir()
	appContext.AssetStore = &fakeAssetStore{}

	req := httptest.NewRequest(http.MethodGet, "/assets/aborted.js", nil).WithContext(canceled)
	handler.ServeHTTP(&neverWrittenResponseWriter{t: t, header: http.Header{}}, req)

	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if line == "" {
			continue
		}
		var record struct {
			Level string `json:"level"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Level == "WARN" {
			t.Fatalf("client gone while queued: a WARN was logged, want none; log %q", logs.String())
		}
	}
}

// A navigation cancels the chunks the page was still loading. A request whose client goes away
// while the store reads its object is answered nothing and logs no ERROR: the store did not fail,
// and a store failure line on every navigation would be a false alarm. The read it started still
// finishes, for the next request of the same chunk.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestStaticHandlerWritesNoResponseWhenTheClientCancelsWhileTheStoreReads(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		var logs logtest.Buffer
		logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))

		handler, appContext := bubbleTestRouter(t)
		appContext.WebDistDir = t.TempDir()
		const object = "console.log('lib')"
		store := &gatedStore{object: []byte(object), reading: make(chan struct{}), release: make(chan struct{})}
		releaseStore := sync.OnceFunc(func() { close(store.release) })
		defer releaseStore()
		appContext.AssetStore = store
		navigatedAway, cancel := context.WithCancel(context.Background())
		defer cancel()

		// A zero status distinguishes no response from an implicit 200 on Write.
		answered := &httptest.ResponseRecorder{Body: new(bytes.Buffer)}
		served := make(chan struct{})
		go func() {
			defer close(served)
			handler.ServeHTTP(answered, httptest.NewRequest(http.MethodGet, "/assets/lib.js", nil).WithContext(navigatedAway))
		}()
		testwait.Receive(t, "the store to begin reading the chunk", store.reading)
		cancel()
		testwait.Receive(t, "the canceled request to return while the store still reads", served)
		if answered.Code != 0 || answered.Body.Len() != 0 {
			t.Fatalf("client gone while the store read: status %d and body %q written, want no response", answered.Code, answered.Body.String())
		}

		for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
			var record struct {
				Level string `json:"level"`
			}
			if json.Unmarshal([]byte(line), &record) == nil && (record.Level == "ERROR" || record.Level == "WARN") {
				t.Fatalf("client gone while the store read: a %s was logged, want none; log %q", record.Level, logs.String())
			}
		}
		releaseStore()
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/assets/lib.js", nil))
		if recorder.Code != http.StatusOK || recorder.Body.String() != object {
			t.Fatalf("the next request: status %d body %q, want 200 with the object", recorder.Code, recorder.Body.String())
		}
		if got := store.calls.Load(); got != 1 {
			t.Errorf("the next request needed another store read: got %d calls, want 1", got)
		}
	})
}

// gatedStore reports the first read and holds all reads until the test releases them or the
// production fetch context ends, then answers under the last key it is asked for, the file itself.
type gatedStore struct {
	object  []byte
	reading chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (s *gatedStore) GetAsset(ctx context.Context, keys []string) (string, []byte, error) {
	if s.calls.Add(1) == 1 {
		close(s.reading)
	}
	select {
	case <-s.release:
		return keys[len(keys)-1], s.object, nil
	case <-ctx.Done():
		return "", nil, ctx.Err()
	}
}

// blockingStore holds every read until release is closed, then answers a file under
// assets/missing- with ErrAssetNotFound and any other with object, under the file's own key, the
// last of the read's keys. It reports each read's file on arrived as the read starts, and records
// the most reads it held at once.
type blockingStore struct {
	object  []byte
	arrived chan string
	release chan struct{}

	mu          sync.Mutex
	inFlight    int
	maxInFlight int
}

func (s *blockingStore) GetAsset(_ context.Context, keys []string) (string, []byte, error) {
	s.mu.Lock()
	s.inFlight++
	s.maxInFlight = max(s.maxInFlight, s.inFlight)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.inFlight--
		s.mu.Unlock()
	}()
	file := keys[len(keys)-1]
	s.arrived <- file
	<-s.release
	if strings.HasPrefix(file, "assets/missing-") {
		return "", nil, ErrAssetNotFound
	}
	return file, s.object, nil
}

// A navigation, or a client that means harm, abandons each request the moment it reaches the
// store. The read it started runs on (readRetainedAsset), and its reservation stays until that read
// ends, so abandoned requests for distinct missing chunks never hold more store reads at once than
// the memory cap has room for. Once those reads end, every reservation comes back: the cap's whole
// room is served again.
func TestStaticHandlerHoldsTheReservationOfAnAbandonedRequestUntilItsReadEnds(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		handler, appContext := bubbleTestRouter(t)
		appContext.WebDistDir = t.TempDir()
		const requests = 20
		store := &blockingStore{
			object:  bytes.Repeat([]byte("/"), int(MaxRetainedAssetSize)),
			arrived: make(chan string, requests+int(maxRetainedBytesHeld/MaxRetainedAssetSize)),
			release: make(chan struct{}),
		}
		releaseStore := sync.OnceFunc(func() { close(store.release) })
		defer releaseStore()
		appContext.AssetStore = store

		cancels := make(map[string]context.CancelFunc, requests)
		var served sync.WaitGroup
		for i := range requests {
			ctx, cancel := context.WithCancel(context.Background())
			key := fmt.Sprintf("assets/missing-%d.js", i)
			cancels[key] = cancel
			defer cancel()
			served.Add(1)
			go func() {
				defer served.Done()
				handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/"+key, nil).WithContext(ctx))
			}()
		}
		// Abandon each request once its read begins. When every goroutine is blocked and
		// nothing is left to drain, the other requests are waiting for a reservation.
		abandonArrivals := func() {
			for {
				synctest.Wait()
				select {
				case key := <-store.arrived:
					cancels[key]()
				default:
					return
				}
			}
		}
		abandonArrivals()
		// A reservation released early by a timer can let another read start. Check again
		// just before the waiting requests reach their own bound and can no longer read.
		testwait.Idle(t, retainedAssetFetchTimeout-time.Nanosecond,
			"a timer of the handler's own that gives a reservation back early lets another read start only before the waiting requests' fetch bound, retainedAssetFetchTimeout from their start; the span ends a nanosecond short of that bound, so every such timer has fired")
		abandonArrivals()
		for _, cancel := range cancels {
			cancel()
		}
		testwait.Returns(t, "all abandoned requests to return", served.Wait)

		store.mu.Lock()
		most := store.maxInFlight
		store.mu.Unlock()
		if room := int(maxRetainedBytesHeld / MaxRetainedAssetSize); most != room {
			t.Errorf("%d abandoned requests held %d store reads at once, want the cap's room of %d", requests, most, room)
		}

		releaseStore()
		// Each stalled reader holds the most one object can, so all of them together need every byte
		// of the cap back; one still held is a 503 once its fetch bound runs out.
		stallRetainedReaders(t, handler, int(maxRetainedBytesHeld/MaxRetainedAssetSize))
	})
}

// Every tab of another build asks for the same chunks, and a stale tab asks again on each route it
// opens, so what the store answered once is kept: a second request for it is served from memory
// without asking the store, and without a reservation, so it is served even while stalled readers
// hold every byte of the cap and a miss would be refused.
func TestStaticHandlerServesACachedAssetWithoutTheStore(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		handler, context := bubbleTestRouter(t)
		context.WebDistDir = t.TempDir()
		store := &countingStore{object: bytes.Repeat([]byte("/"), int(MaxRetainedAssetSize))}
		context.AssetStore = store
		readers := int(maxRetainedBytesHeld / MaxRetainedAssetSize)
		stallRetainedReaders(t, handler, readers)

		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/assets/stalled-0.js", nil))

		if recorder.Code != http.StatusOK || int64(recorder.Body.Len()) != MaxRetainedAssetSize {
			t.Fatalf("a cached asset at the cap: status %d with %d body bytes, want 200 with %d", recorder.Code, recorder.Body.Len(), MaxRetainedAssetSize)
		}
		if got := recorder.Header().Get("Cache-Control"); got != assetCacheControl {
			t.Errorf("a cached asset: Cache-Control %q, want %q", got, assetCacheControl)
		}
		if got := recorder.Header().Get("Content-Type"); got != "text/javascript; charset=utf-8" {
			t.Errorf("a cached asset: Content-Type %q, want text/javascript", got)
		}
		if got := store.calls.Load(); got != int32(readers) {
			t.Errorf("the store was asked %d times, want %d (none for the cached asset)", got, readers)
		}
	})
}

// A route of a stale tab, or many tabs of one build at once, ask for one chunk together before the
// store has answered any of them: the store is read once and every request is answered with it.
func TestStaticHandlerReadsTheStoreOnceForConcurrentMisses(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		handler, context := bubbleTestRouter(t)
		context.WebDistDir = t.TempDir()
		const object = "console.log('another build')"
		requests := int(maxRetainedBytesHeld / MaxRetainedAssetSize)
		store := &gatedStore{object: []byte(object), reading: make(chan struct{}), release: make(chan struct{})}
		releaseStore := sync.OnceFunc(func() { close(store.release) })
		defer releaseStore()
		context.AssetStore = store

		recorders := make([]*httptest.ResponseRecorder, requests)
		var wg sync.WaitGroup
		for i := range recorders {
			recorders[i] = httptest.NewRecorder()
			wg.Add(1)
			go func() {
				defer wg.Done()
				handler.ServeHTTP(recorders[i], httptest.NewRequest(http.MethodGet, "/assets/shared.js", nil))
			}()
		}
		testwait.Receive(t, "the first read of the shared asset to begin", store.reading)
		// Every request must reach the shared flight (or start its own read) before
		// the store can fill the cache. Waiting here does not advance the bubble's clock.
		synctest.Wait()
		releaseStore()
		testwait.Returns(t, "all concurrent asset requests to return", wg.Wait)

		for i, recorder := range recorders {
			if recorder.Code != http.StatusOK || recorder.Body.String() != object {
				t.Errorf("request %d: status %d body %q, want 200 %q", i, recorder.Code, recorder.Body.String(), object)
			}
		}
		if got := store.calls.Load(); got != 1 {
			t.Errorf("%d concurrent misses of one asset read the store %d times, want once", requests, got)
		}
	})
}

// The cache keeps at most maxCachedAssetBytes however much it is handed, and evicts the object used
// least recently: one read again since it was stored stays, so the chunks a tab is still opening
// are not the ones lost. That the bytes it counts are the bytes it holds is the shared cache's
// own invariant (bytelru).
func TestAssetCacheKeepsAtMostItsLimitEvictingTheLeastRecentlyUsed(t *testing.T) {
	t.Parallel()
	// alone is the entry of a file asked for with no compressed copy, which answered itself.
	alone := func(name string) assetCacheKey { return assetCacheKey{keys: name, answered: name} }
	cache := newAssetCache(maxCachedAssetBytes)
	sizes := []int64{MaxRetainedAssetSize, 3 << 20, 1, MaxRetainedAssetSize - 1, 5 << 20, 1747955}
	for i := range 60 {
		cache.Put(alone(fmt.Sprintf("assets/chunk-%d.js", i)), make([]byte, sizes[i%len(sizes)]))
		if held := cache.Held(); held > maxCachedAssetBytes {
			t.Fatalf("after %d objects the cache holds %d bytes, want at most %d", i+1, held, maxCachedAssetBytes)
		}
	}

	cache = newAssetCache(maxCachedAssetBytes)
	full := int(maxCachedAssetBytes / MaxRetainedAssetSize)
	for i := range full {
		cache.Put(alone(fmt.Sprintf("assets/chunk-%d.js", i)), make([]byte, MaxRetainedAssetSize))
	}
	if _, ok := cache.Get(alone("assets/chunk-0.js")); !ok {
		t.Fatal("the first object was evicted from a cache it fits in")
	}
	cache.Put(alone("assets/one-more.js"), make([]byte, MaxRetainedAssetSize))
	if _, ok := cache.Get(alone("assets/chunk-0.js")); !ok {
		t.Error("the object read most recently was evicted")
	}
	if _, ok := cache.Get(alone("assets/chunk-1.js")); ok {
		t.Error("the object used least recently was kept past the limit")
	}
	if _, ok := cache.Get(alone("assets/one-more.js")); !ok {
		t.Error("the newest object was not kept")
	}
}
