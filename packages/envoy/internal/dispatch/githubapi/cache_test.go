package githubapi

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestProxyCacheSharesIdenticalReads(t *testing.T) {
	client, fake := newProxyRig(t)
	for range 10 {
		got := proxy(client, http.MethodGet, Prefix+"repos/acme/web/pulls/701")
		if got.Code != 200 || got.Body.String() != `{"state":"open","title":"Ship it"}` {
			t.Fatalf("shared read: status %d body %q", got.Code, got.Body.String())
		}
	}
	if got := len(fake.seen()); got != 1 {
		t.Fatalf("identical reads made %d upstream calls, want 1", got)
	}
}

// readTogether sends readers identical reads of path through the proxy and the cache, and lets
// GitHub answer, by closing release, only once every reader waits in the cache for the shared
// answer: none can then be answered from an entry another reader's read left, so the upstream
// count shows whether they shared one read. It warms the repository's token first, so that a
// reader's first wait on its context is the cache's (joinedCacheContext).
func readTogether(t *testing.T, client *githubapp.Client, cache *responseCache, path string, readers int, release chan struct{}) []*httptest.ResponseRecorder {
	t.Helper()
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	// Registered after the rig's server, so a failed wait below frees the held reads before the
	// server's close waits for them.
	t.Cleanup(free)
	if _, err := client.RepositoryToken(context.Background(), "acme", "web"); err != nil {
		t.Fatal(err)
	}
	responses := make([]*httptest.ResponseRecorder, readers)
	var done sync.WaitGroup
	for i := range responses {
		responses[i] = httptest.NewRecorder()
		waiter := &joinedCacheContext{Context: context.Background(), joined: make(chan struct{})}
		done.Add(1)
		go func() {
			defer done.Done()
			request := httptest.NewRequest(http.MethodGet, Prefix+path, nil)
			proxyREST(responses[i], request.WithContext(githubrate.WithCaller(waiter, api.GitHubProxyCaller)), client, nil, cache)
		}()
		testwait.Receive(t, fmt.Sprintf("reader %d to wait in the cache for the shared answer", i), waiter.joined)
	}
	free()
	done.Wait()
	return responses
}

func TestProxyCacheCoalescesIdenticalReads(t *testing.T) {
	client, fake := newProxyRig(t)
	release := make(chan struct{})
	fake.read = func(w http.ResponseWriter, r *http.Request) {
		<-release
		fmt.Fprint(w, `{"state":"open"}`)
	}
	for i, got := range readTogether(t, client, newResponseCache(), "repos/acme/web/pulls/702", 20, release) {
		if got.Code != 200 || got.Body.String() != `{"state":"open"}` {
			t.Errorf("concurrent read %d: status %d body %s", i, got.Code, got.Body.String())
		}
	}
	if got := len(fake.seen()); got != 1 {
		t.Fatalf("concurrent reads made %d upstream calls, want 1", got)
	}
}

func TestProxyCacheKeepsOnlyTrimmedWorkflowRuns(t *testing.T) {
	client, fake := newProxyRig(t)
	fake.read = answering(`{"total_count":1,"workflow_runs":[{"check_suite_id":6,"event":"push","name":"CI","path":".github/workflows/ci.yml","head_commit":{"message":"private body"}}]}`)
	for range 3 {
		got := proxy(client, http.MethodGet, Prefix+"repos/acme/web/actions/runs?head_sha="+headSHA)
		want := "{\"total_count\":1,\"workflow_runs\":[{\"check_suite_id\":6,\"event\":\"push\",\"path\":\".github/workflows/ci.yml\"}]}\n"
		if got.Code != 200 || got.Body.String() != want || got.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("trimmed read: status %d body %q content-type %q", got.Code, got.Body.String(), got.Header().Get("Content-Type"))
		}
	}
	if got := len(fake.seen()); got != 1 {
		t.Fatalf("trimmed reads made %d upstream calls, want 1", got)
	}
}

func TestProxyCacheDoesNotKeepRefusals(t *testing.T) {
	for _, status := range []int{404, 429} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			client, fake := newProxyRig(t)
			fake.read = func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("If-None-Match") != "" {
					t.Error("refusal was revalidated as a cached success")
				}
				w.Header().Set("Retry-After", "10")
				w.WriteHeader(status)
				fmt.Fprint(w, `{"message":"refused"}`)
			}
			for range 3 {
				got := proxy(client, http.MethodGet, Prefix+"repos/acme/web/pulls/703")
				want := status
				if status == 429 {
					want = 503
				}
				if got.Code != want {
					t.Fatalf("refused read: status %d body %s, want %d", got.Code, got.Body.String(), want)
				}
				if status == 429 && !strings.Contains(got.Body.String(), "GITHUB_RATE_LIMITED") {
					t.Fatalf("rate limit lost: %s", got.Body.String())
				}
			}
			if got := len(fake.seen()); got != 3 {
				t.Fatalf("refused reads made %d upstream calls, want 3", got)
			}
		})
	}
}

// This driver exercises the same handler as ProxyREST, with a private cache whose clock can
// cross the production window without sleeping or affecting another test's cache. It tags the
// request as the routes package's mount tags every proxy request (api.TagGitHubCalls), so its
// calls to GitHub count under the proxy's kind.
func cacheRequest(client *githubapp.Client, cache *responseCache, path string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, Prefix+path, nil)
	request = request.WithContext(githubrate.WithCaller(request.Context(), api.GitHubProxyCaller))
	proxyREST(response, request, client, nil, cache)
	return response
}

// clockedCache is an empty cache whose clock reads *now, which the test moves.
func clockedCache(now *time.Time) *responseCache {
	cache := newResponseCache()
	cache.clock = func() time.Time { return *now }
	return cache
}

func TestProxyCacheRevalidatesAndDoesNotCountA304(t *testing.T) {
	counter := githubrate.NewCounter()
	client, fake := newProxyRig(t, githubapp.WithRateCounter(counter))
	now := time.Now()
	cache := clockedCache(&now)
	var validators []string
	fake.read = func(w http.ResponseWriter, r *http.Request) {
		validators = append(validators, r.Header.Get("If-None-Match"))
		w.Header().Set("X-RateLimit-Resource", "core")
		if r.Header.Get("If-None-Match") == `W/"pull-1"` {
			// Deliberately no ETag or Content-Type specific to the representation on 304.
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `W/"pull-1"`)
		w.Header().Set("Content-Type", "application/vnd.github+json")
		fmt.Fprint(w, `{"title":"unchanged"}`)
	}
	path := "repos/acme/web/pulls/704"
	for _, step := range []time.Duration{0, 14 * time.Second, time.Second, 14 * time.Second, time.Second} {
		now = now.Add(step)
		got := cacheRequest(client, cache, path)
		if got.Code != 200 || got.Body.String() != `{"title":"unchanged"}` || got.Header().Get("Content-Type") != "application/vnd.github+json" {
			t.Fatalf("revalidated answer: status %d body %q type %q", got.Code, got.Body.String(), got.Header().Get("Content-Type"))
		}
	}
	if len(validators) != 3 || validators[0] != "" || validators[1] != `W/"pull-1"` || validators[2] != `W/"pull-1"` {
		t.Fatalf("revalidation headers = %q, want empty, W/\"pull-1\", W/\"pull-1\"", validators)
	}
	core, _ := counter.Own("11")
	if want := map[string]int{api.GitHubProxyCaller: 1}; !maps.Equal(core, want) {
		t.Fatalf("a 200 and two 304s counted %v core calls by caller kind, want %v", core, want)
	}
}

func TestProxyCacheRevalidatesInsideTheFreshWindow(t *testing.T) {
	counter := githubrate.NewCounter()
	client, fake := newProxyRig(t, githubapp.WithRateCounter(counter))
	now := time.Now()
	cache := clockedCache(&now)
	const validator = `W/"unfurl"`
	var validators []string
	fake.read = func(w http.ResponseWriter, r *http.Request) {
		validators = append(validators, r.Header.Get("If-None-Match"))
		w.Header().Set("X-RateLimit-Resource", "core")
		if r.Header.Get("If-None-Match") == validator {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", validator)
		fmt.Fprint(w, `{"title":"unchanged"}`)
	}
	const path = "repos/acme/web/issues/704"
	read := func(cacheControl string) {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, Prefix+path, nil)
		request.Header.Set("Cache-Control", cacheControl)
		response := httptest.NewRecorder()
		proxyREST(response, request.WithContext(githubrate.WithCaller(request.Context(), api.GitHubProxyCaller)), client, nil, cache)
		if response.Code != http.StatusOK || response.Body.String() != `{"title":"unchanged"}` {
			t.Fatalf("read with Cache-Control %q: %d %s", cacheControl, response.Code, response.Body.String())
		}
	}

	read("")
	now = now.Add(time.Second)
	read("")
	if !slices.Equal(validators, []string{""}) {
		t.Fatalf("plain read inside the fresh window used validators %q, want one initial request", validators)
	}
	read("max-age=0, No-Cache")
	read("")
	if !slices.Equal(validators, []string{"", validator}) {
		t.Fatalf("revalidating read inside the fresh window used validators %q, want empty then %q", validators, validator)
	}
	core, _ := counter.Own("11")
	if want := map[string]int{api.GitHubProxyCaller: 1}; !maps.Equal(core, want) {
		t.Fatalf("a 200 and a 304 counted %v core calls, want %v", core, want)
	}
}

func TestProxyCacheRevalidatingReadWaitsForAnOlderRead(t *testing.T) {
	client, fake := newProxyRig(t)
	now := time.Now()
	cache := clockedCache(&now)
	entered := make(chan struct{})
	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	var calls atomic.Int32
	fake.read = func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
			w.Header().Set("ETag", `"before"`)
			fmt.Fprint(w, `{"title":"before"}`)
			return
		}
		if etag := r.Header.Get("If-None-Match"); etag != `"before"` {
			t.Errorf("the read after the event used validator %q, want before", etag)
		}
		w.Header().Set("ETag", `"after"`)
		fmt.Fprint(w, `{"title":"after"}`)
	}
	if _, err := client.RepositoryToken(t.Context(), "acme", "web"); err != nil {
		t.Fatal(err)
	}
	const path = "repos/acme/web/issues/704"
	before := make(chan *httptest.ResponseRecorder, 1)
	go func() { before <- cacheRequest(client, cache, path) }()
	testwait.Receive(t, "the older read to reach GitHub", entered)

	waiter := &joinedCacheContext{Context: t.Context(), joined: make(chan struct{})}
	after := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		request := httptest.NewRequest(http.MethodGet, Prefix+path, nil)
		request.Header.Set("Cache-Control", "no-cache")
		response := httptest.NewRecorder()
		proxyREST(response, request.WithContext(waiter), client, nil, cache)
		after <- response
	}()
	testwait.Receive(t, "the revalidating read to wait in the cache", waiter.joined)
	free()
	if got := testwait.Receive(t, "the older read to finish", before); got.Code != 200 || got.Body.String() != `{"title":"before"}` {
		t.Fatalf("older read: %d %s", got.Code, got.Body.String())
	}
	if got := testwait.Receive(t, "the read after the event to finish", after); got.Code != 200 || got.Body.String() != `{"title":"after"}` {
		t.Fatalf("read after the event joined the older answer: %d %s", got.Code, got.Body.String())
	}
	if got := cacheRequest(client, cache, path); got.Code != 200 || got.Body.String() != `{"title":"after"}` || calls.Load() != 2 {
		t.Fatalf("plain read of the updated cached answer: %d %s after %d upstream reads", got.Code, got.Body.String(), calls.Load())
	}
}

func TestProxyCacheReplacesAChangedAnswer(t *testing.T) {
	client, fake := newProxyRig(t)
	now := time.Now()
	cache := clockedCache(&now)
	version := 1
	var validators []string
	fake.read = func(w http.ResponseWriter, r *http.Request) {
		validators = append(validators, r.Header.Get("If-None-Match"))
		etag := fmt.Sprintf(`"v%d"`, version)
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(304)
			return
		}
		fmt.Fprintf(w, `{"version":%d}`, version)
	}
	path := "repos/acme/web/pulls/705"
	if got := cacheRequest(client, cache, path); got.Body.String() != `{"version":1}` {
		t.Fatalf("initial answer: %d %s", got.Code, got.Body.String())
	}
	version = 2
	now = now.Add(15 * time.Second)
	for range 2 {
		if got := cacheRequest(client, cache, path); got.Code != 200 || got.Body.String() != `{"version":2}` {
			t.Fatalf("replacement answer: %d %s", got.Code, got.Body.String())
		}
	}
	now = now.Add(15 * time.Second)
	if got := cacheRequest(client, cache, path); got.Code != 200 || got.Body.String() != `{"version":2}` {
		t.Fatalf("unchanged replacement: %d %s", got.Code, got.Body.String())
	}
	if strings.Join(validators, ",") != `,"v1","v2"` {
		t.Fatalf("changed-answer validators = %q, want empty, v1, v2", validators)
	}
}

func TestAProxyMissReadSendsNoClientETag(t *testing.T) {
	t.Parallel()
	client, fake := newProxyRig(t)
	var validators []string
	fake.read = func(w http.ResponseWriter, r *http.Request) {
		validators = append(validators, r.Header.Get("If-None-Match"))
		w.Header().Set("ETag", `"pull-706"`)
		if r.Header.Get("If-None-Match") == `"pull-706"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = fmt.Fprint(w, `{"title":"unchanged"}`)
	}
	path := "repos/acme/web/pulls/706"
	for i := range 2 {
		if got := cacheRequest(client, newResponseCache(), path); got.Code != http.StatusOK || got.Body.String() != `{"title":"unchanged"}` {
			t.Fatalf("read %d: status %d body %q, want GitHub's 200", i+1, got.Code, got.Body.String())
		}
	}
	if len(validators) != 2 || validators[0] != "" || validators[1] != "" {
		t.Fatalf("the two reads GitHub was sent carried If-None-Match %q, want none on either", validators)
	}
}

func TestProxyCacheEvictsTheLeastRecentlyUsedEntry(t *testing.T) {
	client, fake := newProxyRig(t)
	now := time.Now()
	cache := clockedCache(&now)
	for i := range proxyCacheEntries {
		if got := cacheRequest(client, cache, fmt.Sprintf("repos/acme/web/pulls/%d", i)); got.Code != 200 {
			t.Fatalf("populate entry %d: %d %s", i, got.Code, got.Body.String())
		}
	}
	// Touch the oldest, then overflow the bound: entry 1, not entry 0, must leave.
	cacheRequest(client, cache, "repos/acme/web/pulls/0")
	cacheRequest(client, cache, "repos/acme/web/pulls/999")
	cacheRequest(client, cache, "repos/acme/web/pulls/0")
	cacheRequest(client, cache, "repos/acme/web/pulls/1")
	if len(cache.entries) != proxyCacheEntries || cache.lru.Len() != proxyCacheEntries || len(fake.seen()) != proxyCacheEntries+2 {
		t.Fatalf("LRU: %d entries, %d list nodes, %d upstream calls; want %d, %d, %d", len(cache.entries), cache.lru.Len(), len(fake.seen()), proxyCacheEntries, proxyCacheEntries, proxyCacheEntries+2)
	}
}

func TestProxyCachePassesThroughBodiesLargerThanItsBound(t *testing.T) {
	client, fake := newProxyRig(t)
	cache := newResponseCache()
	for _, size := range []int{proxyCacheBodyLimit, proxyCacheBodyLimit + 1} {
		fake.read = answering(strings.Repeat("x", size))
		for range 2 {
			got := cacheRequest(client, cache, fmt.Sprintf("repos/acme/web/pulls/%d", size))
			if got.Code != 200 || got.Body.Len() != size {
				t.Fatalf("body of %d bytes: status %d size %d", size, got.Code, got.Body.Len())
			}
		}
	}
	if len(fake.seen()) != 3 || len(cache.entries) != 1 {
		t.Fatalf("body bound: %d calls, %d entries; want 3 calls and 1 entry", len(fake.seen()), len(cache.entries))
	}
}

func TestProxyCacheStillChecksTheInstallation(t *testing.T) {
	client, fake := newProxyRig(t)
	// The fake's token is already near expiry, so the next RepositoryToken must mint again.
	// A refused mint forgets the cached installation, and the next lookup now sees it gone.
	fake.expiresIn = time.Second
	cache := newResponseCache()
	path := "repos/acme/web/pulls/706"
	if got := cacheRequest(client, cache, path); got.Code != 200 || len(cache.entries) != 1 {
		t.Fatalf("prime cache: status %d, %d entries", got.Code, len(cache.entries))
	}
	fake.mint = func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}
	delete(fake.installations, "acme/web")
	if got := cacheRequest(client, cache, path); got.Code != 502 {
		t.Fatalf("refused mint with a cached body: status %d, want 502", got.Code)
	}
	got := cacheRequest(client, cache, path)
	if got.Code != 404 || errorCode(t, got) != "GITHUB_APP_NOT_INSTALLED" || len(fake.seen()) != 1 {
		t.Fatalf("removed installation with a cached body: status %d body %s, %d reads; want 404 and 1 read", got.Code, got.Body.String(), len(fake.seen()))
	}
}

func TestProxyCacheSeparatesQueriesAndClients(t *testing.T) {
	cache := newResponseCache()
	for range 2 {
		client, fake := newProxyRig(t)
		for _, page := range []string{"1", "2", "1"} {
			cacheRequest(client, cache, "repos/acme/web/commits/abcdef0/check-runs?page="+page)
		}
		if len(fake.seen()) != 2 {
			t.Fatalf("distinct query pages and App clients: %d calls, want 2", len(fake.seen()))
		}
	}
}

func TestProxyCacheCoalescesAnExpiredEntry(t *testing.T) {
	client, fake := newProxyRig(t)
	now := time.Now()
	cache := clockedCache(&now)
	path := "repos/acme/web/pulls/707"
	answer := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		if r.Header.Get("If-None-Match") != `"v1"` {
			fmt.Fprint(w, `{"state":"open"}`)
			return
		}
		w.WriteHeader(304)
	}
	fake.read = answer
	cacheRequest(client, cache, path)
	now = now.Add(15 * time.Second)
	release := make(chan struct{})
	fake.read = func(w http.ResponseWriter, r *http.Request) {
		<-release
		answer(w, r)
	}
	for i, got := range readTogether(t, client, cache, path, 20, release) {
		if got.Code != 200 || got.Body.String() != `{"state":"open"}` {
			t.Errorf("coalesced revalidation %d: %d %s", i, got.Code, got.Body.String())
		}
	}
	if len(fake.seen()) != 2 {
		t.Fatalf("concurrent revalidation made %d calls, want 2 including the initial read", len(fake.seen()))
	}
}

// A commit with many check runs has a page larger than the cache keeps of any one answer as GitHub
// sends it (each run carries its App, about 1.4 KB, and its output), and those are the busiest
// heads. The proxy trims the page to the members the web app reads, so it is kept and forwarded
// trimmed, and a second read asks GitHub nothing.
func TestProxyCacheKeepsATrimmedPageOfManyCheckRuns(t *testing.T) {
	client, fake := newProxyRig(t)
	app := `{"id":15368,"slug":"github-actions","node_id":"MDM6QXBwMTUzNjg=","name":"GitHub Actions",` +
		`"owner":{"login":"github","id":9919,"type":"Organization","site_admin":false},` +
		`"description":"` + strings.Repeat("Automate your workflow from idea to production. ", 40) + `",` +
		`"permissions":{"actions":"write","checks":"write","contents":"write","metadata":"read"},"events":["check_run","push"]}`
	runs := make([]string, 150)
	for i := range runs {
		status, conclusion := `"completed"`, `"success"`
		if i == 0 {
			status, conclusion = `"in_progress"`, "null"
		}
		runs[i] = fmt.Sprintf(`{"id":%d,"name":"check %d","node_id":"CR_%d","head_sha":"%s","status":%s,"conclusion":%s,`+
			`"started_at":"2026-11-29T10:00:00Z","completed_at":null,"html_url":"https://github.com/acme/web/runs/%d",`+
			`"output":{"title":null,"summary":"%s","text":null,"annotations_count":0},"check_suite":{"id":%d},"app":%s,"pull_requests":[]}`,
			7000+i, i, i, headSHA, status, conclusion, 7000+i, strings.Repeat("s", 600), 900+i, app)
	}
	body := `{"total_count":150,"check_runs":[` + strings.Join(runs, ",") + `]}`
	if len(body) <= proxyCacheBodyLimit {
		t.Fatalf("fixture is %d bytes, want more than the %d the cache keeps of one answer", len(body), proxyCacheBodyLimit)
	}
	fake.read = answering(body)
	now := time.Now()
	cache := clockedCache(&now)
	path := "repos/acme/web/commits/" + headSHA + "/check-runs?per_page=100&page=1"
	for read := range 2 {
		got := cacheRequest(client, cache, path)
		var page map[string]json.RawMessage
		var runs []map[string]json.RawMessage
		if got.Code != 200 || got.Header().Get("Content-Type") != "application/json" || json.Unmarshal(got.Body.Bytes(), &page) != nil || json.Unmarshal(page["check_runs"], &runs) != nil {
			t.Fatalf("read %d: status %d type %q body %.200s, want 200 and a JSON page", read, got.Code, got.Header().Get("Content-Type"), got.Body.String())
		}
		// Nothing reads total_count, so the trim drops it with every other member it does not read.
		if keys := slices.Sorted(maps.Keys(page)); len(keys) != 1 || len(runs) != 150 {
			t.Fatalf("read %d: members %v, %d runs; want only check_runs, and 150", read, keys, len(runs))
		}
		for i, run := range runs {
			keys := slices.Sorted(maps.Keys(run))
			if strings.Join(keys, ",") != "app,check_suite,conclusion,id,name,status" || string(run["app"]) != `{"id":15368}` {
				t.Fatalf("read %d run %d: members %v app %s, want only what the web app reads", read, i, keys, run["app"])
			}
		}
		if string(runs[0]["conclusion"]) != "null" || string(runs[1]["check_suite"]) != `{"id":901}` {
			t.Fatalf("read %d: first run's conclusion %s, second's suite %s; want null and {\"id\":901}", read, runs[0]["conclusion"], runs[1]["check_suite"])
		}
	}
	if len(fake.seen()) != 1 || len(cache.entries) != 1 {
		t.Fatalf("a trimmed page of 150 runs: %d upstream reads, %d cached answers; want 1 and 1", len(fake.seen()), len(cache.entries))
	}
}

// The bodies the cache keeps are bounded together, not only by count and each by size: answers
// near the per-answer bound reach the byte bound with far fewer entries than the count allows, and
// the least recently used then leaves.
func TestProxyCacheBoundsTheBytesItKeeps(t *testing.T) {
	client, fake := newProxyRig(t)
	fake.read = answering(strings.Repeat("x", proxyCacheBodyLimit))
	now := time.Now()
	cache := clockedCache(&now)
	fill := proxyCacheBytes / proxyCacheBodyLimit
	if fill >= proxyCacheEntries {
		t.Fatalf("%d answers at the per-answer bound fill the byte bound, at or past the %d the count allows", fill, proxyCacheEntries)
	}
	for i := range fill {
		if got := cacheRequest(client, cache, fmt.Sprintf("repos/acme/web/pulls/%d", i)); got.Code != 200 {
			t.Fatalf("populate entry %d: %d %s", i, got.Code, got.Body.String())
		}
	}
	// Touch the oldest, then pass the byte bound: entry 1, not entry 0, must leave.
	cacheRequest(client, cache, "repos/acme/web/pulls/0")
	cacheRequest(client, cache, fmt.Sprintf("repos/acme/web/pulls/%d", fill))
	cacheRequest(client, cache, "repos/acme/web/pulls/0")
	cacheRequest(client, cache, "repos/acme/web/pulls/1")
	kept := 0
	for _, element := range cache.entries {
		kept += len(element.Value.(*cachedResponse).answer.body)
	}
	if len(cache.entries) != fill || kept != cache.bytes || kept > proxyCacheBytes || len(fake.seen()) != fill+2 {
		t.Fatalf("byte bound: %d entries holding %d bytes (counted %d), %d upstream calls; want %d entries, at most %d bytes, %d calls",
			len(cache.entries), kept, cache.bytes, len(fake.seen()), fill, proxyCacheBytes, fill+2)
	}
}

// The web app reads a commit's check runs, then the workflow runs it joins them to by check suite.
// A 200 that changes the check runs marks that commit's kept workflow runs stale, so their next
// read asks GitHub with their ETag rather than answering from before the change, when a new run's
// check would be keyed without its workflow. An unchanged answer (a 304) leaves them fresh, and so
// does a change of another commit's check runs.
func TestProxyCacheStalesTheWorkflowRunsOfChangedCheckRuns(t *testing.T) {
	for _, changed := range []bool{true, false} {
		t.Run(fmt.Sprintf("check runs changed %v", changed), func(t *testing.T) {
			client, fake := newProxyRig(t)
			now := time.Now()
			cache := clockedCache(&now)
			checks := "repos/acme/web/commits/" + headSHA + "/check-runs?per_page=100&page=1"
			runs := "repos/acme/web/actions/runs?head_sha=" + headSHA + "&per_page=100&page=1"
			otherRuns := "repos/acme/web/actions/runs?head_sha=" + strings.Repeat("f", 40) + "&per_page=100&page=1"
			version := 1
			var runsValidators []string
			fake.read = func(w http.ResponseWriter, r *http.Request) {
				checkRuns := strings.HasSuffix(r.URL.Path, "/check-runs")
				etag := `"runs"`
				if checkRuns {
					etag = fmt.Sprintf(`"checks-%d"`, version)
				} else {
					runsValidators = append(runsValidators, r.Header.Get("If-None-Match"))
				}
				w.Header().Set("ETag", etag)
				switch {
				case r.Header.Get("If-None-Match") == etag:
					w.WriteHeader(http.StatusNotModified)
				case checkRuns:
					fmt.Fprintf(w, `{"check_runs":[{"id":%d,"name":"build","status":"completed","conclusion":"success","app":{"id":1},"check_suite":{"id":%d}}]}`, version, version)
				default:
					fmt.Fprint(w, `{"total_count":1,"workflow_runs":[{"check_suite_id":1,"event":"push","name":"CI","path":".github/workflows/ci.yml"}]}`)
				}
			}
			read := func(path string) {
				t.Helper()
				if got := cacheRequest(client, cache, path); got.Code != http.StatusOK {
					t.Fatalf("GET %s: status %d body %s", path, got.Code, got.Body.String())
				}
			}
			read(checks)
			now = now.Add(10 * time.Second)
			read(runs)
			read(otherRuns)
			// The check runs are past their window; the workflow runs read since are not.
			now = now.Add(5 * time.Second)
			if changed {
				version = 2
			}
			read(checks)
			read(runs)
			read(otherRuns)
			want := []string{"", ""}
			if changed {
				want = append(want, `"runs"`)
			}
			if strings.Join(runsValidators, ",") != strings.Join(want, ",") {
				t.Fatalf("workflow-runs reads asked GitHub with validators %q, want %q", runsValidators, want)
			}
		})
	}
}

// A workflow-runs read already out when the check runs change may bring runs from before the
// change. Its answer still reaches its readers, but is kept due for validation, not fresh for 15 s:
// the next read asks GitHub with its ETag.
func TestProxyCacheStalesAWorkflowRunsReadInFlight(t *testing.T) {
	client, fake := newProxyRig(t)
	now := time.Now()
	cache := clockedCache(&now)
	checks := "repos/acme/web/commits/" + headSHA + "/check-runs?per_page=100&page=1"
	runs := "repos/acme/web/actions/runs?head_sha=" + headSHA + "&per_page=100&page=1"
	var mu sync.Mutex
	version, holdRuns := 1, true
	var runsValidators []string
	runsAsked, releaseRuns := make(chan struct{}, 1), make(chan struct{})
	var release sync.Once
	// Registered after the rig's server, so a failed wait frees the held read before the server's
	// close waits for it.
	t.Cleanup(func() { release.Do(func() { close(releaseRuns) }) })
	fake.read = func(w http.ResponseWriter, r *http.Request) {
		checkRuns := strings.HasSuffix(r.URL.Path, "/check-runs")
		mu.Lock()
		answered, hold := version, false
		if !checkRuns {
			runsValidators = append(runsValidators, r.Header.Get("If-None-Match"))
			hold, holdRuns = holdRuns, false
		}
		mu.Unlock()
		if hold {
			runsAsked <- struct{}{}
			<-releaseRuns
		}
		etag := `"runs"`
		if checkRuns {
			etag = fmt.Sprintf(`"checks-%d"`, answered)
		}
		w.Header().Set("ETag", etag)
		switch {
		case r.Header.Get("If-None-Match") == etag:
			w.WriteHeader(http.StatusNotModified)
		case checkRuns:
			fmt.Fprintf(w, `{"check_runs":[{"id":%d,"name":"build","status":"completed","conclusion":"success","app":{"id":1},"check_suite":{"id":%d}}]}`, answered, answered)
		default:
			fmt.Fprint(w, `{"total_count":1,"workflow_runs":[{"check_suite_id":1,"event":"push","name":"CI","path":".github/workflows/ci.yml"}]}`)
		}
	}
	read := func(path string) {
		t.Helper()
		if got := cacheRequest(client, cache, path); got.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d body %s", path, got.Code, got.Body.String())
		}
	}
	read(checks)
	now = now.Add(proxyFreshWindow)
	inFlight := make(chan *httptest.ResponseRecorder, 1)
	go func() { inFlight <- cacheRequest(client, cache, runs) }()
	testwait.Receive(t, "the workflow-runs read to reach GitHub", runsAsked)
	mu.Lock()
	version = 2
	mu.Unlock()
	read(checks)
	release.Do(func() { close(releaseRuns) })
	if got := testwait.Receive(t, "the workflow-runs read in flight to answer", inFlight); got.Code != http.StatusOK {
		t.Fatalf("workflow-runs read in flight: status %d body %s", got.Code, got.Body.String())
	}
	read(runs)
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"", `"runs"`}; strings.Join(runsValidators, ",") != strings.Join(want, ",") {
		t.Fatalf("workflow-runs reads asked GitHub with validators %q, want %q", runsValidators, want)
	}
}

func TestProxyCacheLetsACancelledWaiterLeave(t *testing.T) {
	key := responseKey{path: "/waiting"}
	cache := newResponseCache()
	cache.pending[key] = &pendingResponse{done: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waiter := &joinedCacheContext{Context: ctx, joined: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := cache.read(waiter, key, false, nil, nil)
		done <- err
	}()
	testwait.Receive(t, "the caller to join the shared read", waiter.joined)
	cancel()
	if err := testwait.Receive(t, "the cancelled waiter to stop waiting", done); err != context.Canceled {
		t.Fatalf("cancelled waiter: %v, want context.Canceled", err)
	}
}

func TestProxyCacheDoesNotKeepMalformedWorkflowAnswers(t *testing.T) {
	client, fake := newProxyRig(t)
	cache := newResponseCache()
	fake.read = answering(`{`)
	path := "repos/acme/web/actions/runs?head_sha=" + headSHA
	for range 2 {
		got := cacheRequest(client, cache, path)
		if got.Code != 502 || errorCode(t, got) != "GITHUB_UPSTREAM" {
			t.Fatalf("malformed workflow runs: %d %s", got.Code, got.Body.String())
		}
	}
	if len(fake.seen()) != 2 || len(cache.entries) != 0 {
		t.Fatalf("failed reads: %d upstream calls, %d cached answers; want 2 and 0", len(fake.seen()), len(cache.entries))
	}
}

// The first Done call marks a caller that waits in the cache's select: proxyREST's warm
// RepositoryToken never calls it, so a test can act once the caller has joined a shared read.
type joinedCacheContext struct {
	context.Context
	joined chan struct{}
	once   sync.Once
}

func (c *joinedCacheContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.joined) })
	return c.Context.Done()
}

func TestProxyCacheDoesNotShareCallerCancellation(t *testing.T) {
	client, fake := newProxyRig(t)
	if _, err := client.RepositoryToken(context.Background(), "acme", "web"); err != nil {
		t.Fatal(err)
	}
	cache := newResponseCache()
	entered, release := make(chan struct{}), make(chan struct{}, 1)
	defer close(release)
	fake.read = func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-release:
		case <-r.Context().Done():
		}
		fmt.Fprint(w, `{"state":"open"}`)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	path := Prefix + "repos/acme/web/pulls/708"
	leaderDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		proxyREST(response, httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx), client, nil, cache)
		leaderDone <- response
	}()
	testwait.Receive(t, "the first caller to reach GitHub", entered)
	waiter := &joinedCacheContext{Context: context.Background(), joined: make(chan struct{})}
	waiterDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		proxyREST(response, httptest.NewRequest(http.MethodGet, path, nil).WithContext(waiter), client, nil, cache)
		waiterDone <- response
	}()
	testwait.Receive(t, "the second caller to join the shared read", waiter.joined)
	cancel()
	testwait.Receive(t, "the cancelled first caller to stop waiting for GitHub", leaderDone)
	release <- struct{}{}
	if got := testwait.Receive(t, "the live caller to receive the shared answer", waiterDone); got.Code != 200 || got.Body.String() != `{"state":"open"}` || len(fake.seen()) != 1 {
		t.Fatalf("live caller after another leaves: status %d body %s, %d upstream reads; want 200 and 1 read", got.Code, got.Body.String(), len(fake.seen()))
	}
}

// stallingLimits answers the shared rate-limit read at once until stall is set, then holds it
// until its caller's context ends, as a database connection that stopped answering does.
// Closing released lets every held read go.
type stallingLimits struct {
	stall    atomic.Bool
	released chan struct{}
}

func (l *stallingLimits) Wait(ctx context.Context, _ string) (time.Duration, time.Time, error) {
	if !l.stall.Load() {
		return 0, time.Time{}, nil
	}
	select {
	case <-ctx.Done():
		return 0, time.Time{}, ctx.Err()
	case <-l.released:
		return 0, time.Time{}, nil
	}
}

func (l *stallingLimits) SharedWait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	return l.Wait(ctx, scope)
}

func (*stallingLimits) Record(context.Context, string, time.Duration, ratelimit.Cause) (ratelimit.Limit, error) {
	return ratelimit.Limit{}, nil
}

func (*stallingLimits) RecordRESTPrimary(context.Context, string, time.Duration, ratelimit.Cause) (ratelimit.Limit, error) {
	return ratelimit.Limit{}, nil
}

func (*stallingLimits) Strike(context.Context, string, time.Duration, ratelimit.Cause) (ratelimit.Limit, error) {
	return ratelimit.Limit{}, nil
}

// No caller's cancellation ends a shared read, so the read ends at a bound of its own: one stalled
// before the client's GitHub request timeout applies must not hold its path for later readers.
func TestProxyCacheBoundsASharedReadNoCallerEnds(t *testing.T) {
	limits := &stallingLimits{released: make(chan struct{})}
	client, fake := newProxyRig(t, githubapp.WithLimits(limits))
	// Registered after the rig's server, so it runs first and no held read outlives the test.
	t.Cleanup(func() { close(limits.released) })
	if _, err := client.RepositoryToken(context.Background(), "acme", "web"); err != nil {
		t.Fatal(err)
	}
	cache := newResponseCache()
	cache.readTimeout = 50 * time.Millisecond
	path := "repos/acme/web/pulls/709"
	limits.stall.Store(true)
	stalled := make(chan *httptest.ResponseRecorder, 1)
	go func() { stalled <- cacheRequest(client, cache, path) }()
	if got := testwait.Receive(t, "the shared read stalled before GitHub to end at its bound and release its path", stalled); got.Code != http.StatusBadGateway || errorCode(t, got) != "GITHUB_UPSTREAM" {
		t.Fatalf("stalled shared read: status %d body %s, want 502 GITHUB_UPSTREAM", got.Code, got.Body.String())
	}
	limits.stall.Store(false)
	if got := cacheRequest(client, cache, path); got.Code != http.StatusOK || len(fake.seen()) != 1 {
		t.Fatalf("read after the stalled one ended: status %d body %s, %d upstream reads; want 200 and 1", got.Code, got.Body.String(), len(fake.seen()))
	}
}
