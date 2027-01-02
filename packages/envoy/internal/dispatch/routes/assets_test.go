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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func bubbleTestRouter(t testing.TB) (http.Handler, *AppContext) {
	t.Helper()
	handler, ctx := newTestRouter(t)
	t.Cleanup(func() {
		synctest.Wait()
		synctest.Sleep(retainedAssetRoomTimeout + retainedAssetFetchTimeout)
	})
	return handler, ctx
}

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

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestStaticHandlerRetainedAssets(t *testing.T) {
	const retained = "console.log('previous build')"
	for _, tc := range []struct {
		name         string
		method       string
		path         string
		store        *fakeAssetStore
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

type slowClient struct {
	*httptest.ResponseRecorder
	delay time.Duration
}

func (c slowClient) Write(p []byte) (int, error) {
	_ = clock.Real().Sleep(context.Background(), c.delay)
	return c.ResponseRecorder.Write(p)
}

func TestStaticHandlerDeliversAWholeRetainedAssetToASlowClient(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		body := bytes.Repeat([]byte("/"), 1<<20)
		handler, context := bubbleTestRouter(t)
		context.WebDistDir = t.TempDir()
		context.AssetStore = &countingStore{object: body}

		recorder := httptest.NewRecorder()
		handler.ServeHTTP(slowClient{ResponseRecorder: recorder, delay: 120 * time.Millisecond},
			httptest.NewRequest(http.MethodGet, "/assets/previous-build.js", nil))

		if recorder.Code != http.StatusOK || recorder.Body.Len() != len(body) {
			t.Fatalf("slow client: status %d, received %d of %d bytes", recorder.Code, recorder.Body.Len(), len(body))
		}
	})
}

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
			strings.Contains(record.Site, "dashboard_files.go:") {
			failures++
		}
	}
	if failures != 1 {
		t.Fatalf("store failure: %d ERROR records naming the key, the error type and the site, want 1; log %q", failures, logs.String())
	}
}

type countingStore struct {
	object []byte
	calls  atomic.Int32
}

func (s *countingStore) GetAsset(_ context.Context, keys []string) (string, []byte, error) {
	s.calls.Add(1)
	return keys[len(keys)-1], s.object, nil
}

type stalledClient struct {
	header  http.Header
	status  int
	writing chan struct{}
	gone    chan struct{}
	served  chan struct{}
	once    sync.Once
}

func (c *stalledClient) Header() http.Header    { return c.header }
func (c *stalledClient) WriteHeader(status int) { c.status = status }
func (c *stalledClient) Write([]byte) (int, error) {
	c.once.Do(func() { close(c.writing) })
	<-c.gone
	return 0, errors.New("client went away")
}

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

		recorder, asked := httptest.NewRecorder(), time.Now()
		testwait.Returns(t, "the request waiting for room at the cap to return", func() {
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/assets/one-more.js", nil))
		})
		if took := time.Since(asked); took+connwait.DefaultBounds.First > 2*time.Second {
			t.Errorf("the request waited %s for room, which leaves it no time to be refused a connection within 2 s", took)
		}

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

type stalledStore struct{}

func (stalledStore) GetAsset(ctx context.Context, _ []string) (string, []byte, error) {
	<-ctx.Done()
	return "", nil, ctx.Err()
}

type latentStore struct {
	delay  time.Duration
	object []byte
}

func (s latentStore) GetAsset(ctx context.Context, keys []string) (string, []byte, error) {
	if err := clock.Real().Sleep(ctx, s.delay); err != nil {
		return "", nil, err
	}
	return keys[len(keys)-1], s.object, nil
}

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

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestStaticHandlerRefusesWithNoWarningWhenTheClientCancelsWhileQueuedForTheMemoryCap(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	handler, appContext := newTestRouter(t)
	appContext.WebDistDir = t.TempDir()
	appContext.AssetStore = &fakeAssetStore{}

	req := httptest.NewRequest(http.MethodGet, "/assets/aborted.js", nil).WithContext(canceled)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	requireCodedRefusal(t, "client gone while queued", response, http.StatusServiceUnavailable, apicode.AssetStoreBusy.ServerName())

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

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestStaticHandlerRefusesWithNoErrorWhenTheClientCancelsWhileTheStoreReads(t *testing.T) {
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

		answered := httptest.NewRecorder()
		served := make(chan struct{})
		go func() {
			defer close(served)
			handler.ServeHTTP(answered, httptest.NewRequest(http.MethodGet, "/assets/lib.js", nil).WithContext(navigatedAway))
		}()
		testwait.Receive(t, "the store to begin reading the chunk", store.reading)
		cancel()
		testwait.Receive(t, "the canceled request to return while the store still reads", served)
		if answered.Code != http.StatusBadGateway || !strings.Contains(answered.Body.String(), apicode.AssetStoreUnavailable.ServerName()) {
			t.Fatalf("client gone while the store read: status %d and body %q, want 502 %s", answered.Code, answered.Body.String(), apicode.AssetStoreUnavailable.ServerName())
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

type unconnectedStore struct{}

func (unconnectedStore) GetAsset(ctx context.Context, _ []string) (string, []byte, error) {
	read := connwait.SharedOf(ctx)
	read.Begin(connwait.DefaultBounds)
	defer read.End(false)
	<-ctx.Done()
	return "", nil, ctx.Err()
}

func TestRefusedAssetReadsGiveTheirRoomToTheNextRequest(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		handler, appContext := bubbleTestRouter(t)
		appContext.WebDistDir = t.TempDir()
		appContext.AssetStore = unconnectedStore{}
		refused := func(name string) {
			recorder, asked := httptest.NewRecorder(), time.Now()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/assets/"+name+".js", nil))
			requireCodedRefusal(t, name, recorder, apicode.Overloaded.V1Status(), apicode.Overloaded.V1Name())
			if took := time.Since(asked); took != connwait.DefaultBounds.First {
				t.Errorf("%s was refused after %s, want %s", name, took, connwait.DefaultBounds.First)
			}
		}
		var filled sync.WaitGroup
		for i := range int(maxRetainedBytesHeld / MaxRetainedAssetSize) {
			filled.Go(func() { refused(fmt.Sprintf("filling-%d", i)) })
		}
		testwait.Returns(t, "the reads that fill the cap to be refused", filled.Wait)
		refused("next")
	})
}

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
		testwait.Idle(t, retainedAssetRoomTimeout-time.Nanosecond,
			"a timer of the handler's own that gives a reservation back early lets another read start only before the waiting requests' bound for room, retainedAssetRoomTimeout from their start; the span ends a nanosecond short of that bound, so every such timer has fired")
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
		stallRetainedReaders(t, handler, int(maxRetainedBytesHeld/MaxRetainedAssetSize))
	})
}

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

func TestAssetCacheKeepsAtMostItsLimitEvictingTheLeastRecentlyUsed(t *testing.T) {
	t.Parallel()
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
