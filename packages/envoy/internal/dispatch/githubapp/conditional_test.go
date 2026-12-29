package githubapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

type etagGitHub struct {
	mu        sync.Mutex
	noETag    bool
	padding   int
	version   int
	remaining int
	reset     int64
	seen      []etagRequest
}

type etagRequest struct {
	ifNoneMatch, etag string
	sentIfNoneMatch   bool
	status            int
}

func newETagGitHub(t *testing.T, options ...Option) (*Client, *etagGitHub) {
	t.Helper()
	f := &etagGitHub{reset: time.Now().Add(time.Hour).Unix()}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app/installations/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"id":%s,"permissions":{"contents":"read","metadata":"read"}}`, r.PathValue("id"))
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_etag_%s","expires_at":%q,"permissions":{"contents":"read","metadata":"read"}}`,
			r.PathValue("id"), time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{ref}", func(w http.ResponseWriter, r *http.Request) {
		f.answer(w, r, mainCommit)
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		f.answer(w, r, fmt.Sprintf(`{"path":%q,"installation":%q}`, r.URL.RequestURI(), installationOfToken(r)))
	})
	base := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base, options...)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return client, f
}

func installationOfToken(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ghs_etag_")
}

func (f *etagGitHub) answer(w http.ResponseWriter, r *http.Request, body string) {
	installation := installationOfToken(r)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.version > 0 {
		body = fmt.Sprintf(`{"version":%d,"answer":%s}`, f.version, body)
	}
	body += strings.Repeat(" ", f.padding)
	digest := sha256.Sum256([]byte(installation + "\n" + body))
	etag := `"` + hex.EncodeToString(digest[:8]) + `"`
	_, sent := r.Header["If-None-Match"]
	request := etagRequest{ifNoneMatch: r.Header.Get("If-None-Match"), sentIfNoneMatch: sent, status: http.StatusOK}
	w.Header().Set("Cache-Control", "private, max-age=60, s-maxage=60")
	w.Header().Set("Last-Modified", "Mon, 30 Nov 2026 00:00:00 GMT")
	w.Header().Set("Vary", "Accept, Authorization, Cookie, X-GitHub-OTP")
	if f.remaining > 0 {
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(f.remaining))
		w.Header().Set("X-RateLimit-Used", strconv.Itoa(5000-f.remaining))
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(f.reset, 10))
		f.remaining--
	}
	if !f.noETag {
		request.etag = etag
		w.Header().Set("ETag", etag)
		if request.ifNoneMatch == etag {
			request.status = http.StatusNotModified
		}
	}
	f.seen = append(f.seen, request)
	if request.status == http.StatusNotModified {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Link", `<`+r.URL.RequestURI()+`&page=2>; rel="next"`)
	_, _ = fmt.Fprint(w, body)
}

func (f *etagGitHub) requests() []etagRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]etagRequest(nil), f.seen...)
}

func answers(requests []etagRequest) (ok, notModified int) {
	for _, request := range requests {
		switch request.status {
		case http.StatusOK:
			ok++
		case http.StatusNotModified:
			notModified++
		}
	}
	return ok, notModified
}

func read(t *testing.T, client *Client, installation int64, path string) ([]byte, http.Header) {
	t.Helper()
	token, err := client.Token(context.Background(), installation)
	if err != nil {
		t.Fatalf("mint a token of installation %d: %v", installation, err)
	}
	body, status, header, err := client.Read(context.Background(), token, path)
	if err != nil || status != http.StatusOK {
		t.Fatalf("read %s as installation %d: status %d, %v; want 200", path, installation, status, err)
	}
	return body, header
}

func TestARepeatedGetSendsTheETagOfItsLastAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		reads []int64
	}{
		{name: "one installation", reads: []int64{1, 1}},
		{name: "two installations", reads: []int64{1, 2, 1, 2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, github := newETagGitHub(t)
			served := map[int64]string{}
			for i, installation := range row.reads {
				read(t, client, installation, "/repos/acme/widgets/pulls/7")
				seen := github.requests()
				last := seen[len(seen)-1]
				want := served[installation]
				if last.ifNoneMatch != want {
					t.Fatalf("read %d, as installation %d, sent If-None-Match %q, want %q: the ETag of that installation's last answer, none before its first",
						i+1, installation, last.ifNoneMatch, want)
				}
				if want != "" && last.status != http.StatusNotModified {
					t.Fatalf("read %d, as installation %d, was answered %d, want 304", i+1, installation, last.status)
				}
				if last.status == http.StatusOK {
					served[installation] = last.etag
				}
			}
		})
	}
}

func TestAChangedAnswerReplacesTheKeptOne(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/pulls/7"
	client, github := newETagGitHub(t)
	answerVersion := func(version int) {
		github.mu.Lock()
		github.version = version
		github.mu.Unlock()
	}
	answerVersion(1)
	first, _ := read(t, client, 1, path)
	answerVersion(2)
	second, _ := read(t, client, 1, path)
	third, _ := read(t, client, 1, path)
	seen := github.requests()
	if len(seen) != 3 {
		t.Fatalf("GitHub was sent %d reads, want 3: %+v", len(seen), seen)
	}
	if seen[0].ifNoneMatch != "" || seen[1].ifNoneMatch != seen[0].etag || seen[1].status != http.StatusOK || seen[1].etag == seen[0].etag {
		t.Fatalf("GitHub was sent %+v, want the first read with no If-None-Match and the second with the first's ETag, answered 200 under a new ETag", seen)
	}
	if seen[2].ifNoneMatch != seen[1].etag || seen[2].status != http.StatusNotModified {
		t.Fatalf("the third read sent If-None-Match %q and was answered %d, want the second answer's ETag %s, not the first's %s, answered 304",
			seen[2].ifNoneMatch, seen[2].status, seen[1].etag, seen[0].etag)
	}
	if string(second) == string(first) || string(third) != string(second) {
		t.Fatalf("the reads gave %q, %q and %q, want the third to give the second's body, which is not the first's", first, second, third)
	}
}

func TestANotModifiedAnswerGivesTheKeptAnswer(t *testing.T) {
	t.Parallel()
	client, github := newETagGitHub(t)
	body, header := read(t, client, 1, "/repos/acme/widgets/pulls/7?per_page=100")
	again, againHeader := read(t, client, 1, "/repos/acme/widgets/pulls/7?per_page=100")
	if seen := github.requests(); seen[len(seen)-1].status != http.StatusNotModified {
		t.Fatalf("GitHub answered the second read %d, want 304", seen[len(seen)-1].status)
	}
	if string(again) != string(body) {
		t.Fatalf("the second read answered %q, want the kept answer %q", again, body)
	}
	for _, name := range []string{"ETag", "Link", "Content-Type"} {
		if againHeader.Get(name) != header.Get(name) || header.Get(name) == "" {
			t.Fatalf("the second read answered %s %q, want the kept answer's %q", name, againHeader.Get(name), header.Get(name))
		}
	}
}

func TestAnAnswerWithNoETagIsNotKept(t *testing.T) {
	t.Parallel()
	reads := newConditionalReads(conditionalReadsBytes)
	client, github := newETagGitHub(t, WithConditionalReads(reads))
	github.mu.Lock()
	github.noETag = true
	github.mu.Unlock()
	read(t, client, 1, "/repos/acme/widgets/pulls/7")
	read(t, client, 1, "/repos/acme/widgets/pulls/7")
	for i, request := range github.requests() {
		if request.sentIfNoneMatch || request.status != http.StatusOK {
			t.Fatalf("read %d sent If-None-Match %v (%q) and was answered %d, want none and 200: an answer with no ETag was kept",
				i+1, request.sentIfNoneMatch, request.ifNoneMatch, request.status)
		}
	}
	if held := reads.kept.Held(); held != 0 {
		t.Fatalf("the store holds %d bytes after two reads of an answer with no ETag, want none", held)
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read that line.
func TestAnUnchangedBranchReadIsANotModified(t *testing.T) {
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	reads := newConditionalReads(conditionalReadsBytes)
	client, github := newETagGitHub(t, WithConditionalReads(reads))
	token, err := client.Token(context.Background(), 1)
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
	for i := range 2 {
		sha, err := client.Ref(context.Background(), token, "legion", "arch", "main")
		if err != nil || sha != mainCommit {
			t.Fatalf("branch read %d answered %q, %v; want %q", i+1, sha, err, mainCommit)
		}
		reads.mu.Lock()
		reads.logged = reads.logged.Add(-conditionalReadsLogEvery)
		reads.mu.Unlock()
	}
	notModified := -1.0
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["msg"] == "github conditional reads" {
			notModified, _ = line["not_modified"].(float64)
		}
	}
	ok, answered := answers(github.requests())
	t.Logf("GitHub's answers to two reads of an unchanged branch: %d 200, %d 304; the client's last line logged not_modified=%v", ok, answered, notModified)
	if ok != 1 || answered != 1 {
		t.Fatalf("GitHub answered two reads of an unchanged branch %d times 200 and %d times 304, want once each", ok, answered)
	}
	if notModified != 1 {
		t.Fatalf("the client's last `github conditional reads` line logged not_modified=%v, want 1: %s", notModified, logs.Lines("github conditional reads"))
	}
}

func TestANotModifiedCountsNoCallAndIsObserved(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/pulls/7"
	counter := githubrate.NewCounter()
	client, github := newETagGitHub(t, WithRateCounter(counter))
	github.mu.Lock()
	github.remaining = 2
	github.mu.Unlock()
	token, err := client.Token(t.Context(), 1)
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
	var observed []int
	ctx := WithRequestObserver(githubrate.WithCaller(t.Context(), "conditional"), func(answer RequestAnswer) {
		observed = append(observed, answer.Answer)
	})
	read := func(n int) ([]byte, http.Header, map[string]int) {
		t.Helper()
		body, status, header, err := client.Read(ctx, token, path)
		if err != nil || status != http.StatusOK {
			t.Fatalf("read %d: status %d, %v; want 200", n, status, err)
		}
		core, _ := counter.Own("1")
		return body, header, core
	}
	body, header, counted := read(1)
	again, againHeader, recounted := read(2)
	third, thirdHeader, thirdCounted := read(3)
	ok, notModified := answers(github.requests())
	t.Logf("GitHub's answers to three reads: %d 200, %d 304; core calls counted after each: %v, %v, %v; observed %v", ok, notModified, counted, recounted, thirdCounted, observed)
	if ok != 1 || notModified != 2 {
		t.Fatalf("GitHub answered the three reads %d times 200 and %d times 304, want one 200 and two 304s", ok, notModified)
	}
	if want := map[string]int{"conditional": 1}; !maps.Equal(counted, want) || !maps.Equal(recounted, want) || !maps.Equal(thirdCounted, want) {
		t.Fatalf("the rate counter counted %v, %v and %v core calls, want %v after every read", counted, recounted, thirdCounted, want)
	}
	if !slices.Equal(observed, []int{http.StatusOK, http.StatusNotModified, http.StatusNotModified}) {
		t.Fatalf("the request observer recorded %v, want the 200 and both 304s", observed)
	}
	if string(again) != string(body) || string(third) != string(body) {
		t.Fatalf("the reads GitHub answered 304 gave %q and %q, want the kept body %q", again, third, body)
	}
	remaining := []string{header.Get("X-RateLimit-Remaining"), againHeader.Get("X-RateLimit-Remaining"), thirdHeader.Get("X-RateLimit-Remaining")}
	if want := []string{"2", "1", "1"}; !slices.Equal(remaining, want) {
		t.Fatalf("the reads gave X-RateLimit-Remaining %q, want %q: the third response omits the field and must retain the second's update", remaining, want)
	}
}

func TestANotModifiedPersistsTheUpdatedWeakETag(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/pulls/7"
	const body = `{"version":1}`
	var mu sync.Mutex
	var sent []string
	client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent = append(sent, r.Header.Get("If-None-Match"))
		number := len(sent)
		mu.Unlock()
		switch number {
		case 1:
			w.Header().Set("ETag", `"r1"`)
			_, _ = fmt.Fprint(w, body)
		case 2:
			w.Header().Set("ETag", `W/"r1"`)
			w.WriteHeader(http.StatusNotModified)
		case 3:
			w.WriteHeader(http.StatusNotModified)
		default:
			t.Errorf("unexpected request %d", number)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	const token = "ghs_conditional"
	client.RegisterInstallationToken(token, 1, time.Now().Add(time.Hour))
	for i, wantETag := range []string{`"r1"`, `W/"r1"`, `W/"r1"`} {
		got, status, header, err := client.Read(t.Context(), token, path)
		if err != nil || status != http.StatusOK || string(got) != body {
			t.Fatalf("read %d: status %d, body %q, %v; want 200 and %s", i+1, status, got, err, body)
		}
		if got := header.Get("ETag"); got != wantETag {
			t.Errorf("read %d returned ETag %q, want %q", i+1, got, wantETag)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"", `"r1"`, `W/"r1"`}; !slices.Equal(sent, want) {
		t.Fatalf("the three reads sent If-None-Match %q, want %q", sent, want)
	}
}

func TestANotModifiedWithoutAMatchingETagLeavesTheCacheUnchanged(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, held, etag string
	}{
		{name: "different strong ETag", held: `"r1"`, etag: `"r2"`},
		{name: "different weak ETag", held: `"r1"`, etag: `W/"r2"`},
		{name: "no ETag", held: `"r1"`},
		{name: "strong ETag after weak", held: `W/"r1"`, etag: `"r1"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const path = "/repos/acme/widgets/pulls/7"
			const body = `{"version":1}`
			var mu sync.Mutex
			var sent []string
			client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				sent = append(sent, r.Header.Get("If-None-Match"))
				number := len(sent)
				mu.Unlock()
				switch number {
				case 1:
					w.Header().Set("ETag", row.held)
					w.Header().Set("X-Metadata", "initial")
					_, _ = fmt.Fprint(w, body)
				case 2:
					if row.etag != "" {
						w.Header().Set("ETag", row.etag)
					}
					w.Header().Set("X-Metadata", "unmatched")
					w.WriteHeader(http.StatusNotModified)
				case 3:
					w.Header().Set("ETag", row.held)
					w.WriteHeader(http.StatusNotModified)
				default:
					t.Errorf("unexpected request %d", number)
					w.WriteHeader(http.StatusInternalServerError)
				}
			})
			const token = "ghs_conditional"
			client.RegisterInstallationToken(token, 1, time.Now().Add(time.Hour))
			for i, wantMetadata := range []string{"initial", "unmatched", "initial"} {
				got, status, header, err := client.Read(t.Context(), token, path)
				if err != nil || status != http.StatusOK || string(got) != body {
					t.Fatalf("read %d: status %d, body %q, %v; want 200 and %s", i+1, status, got, err, body)
				}
				if got := header.Get("X-Metadata"); got != wantMetadata {
					t.Errorf("read %d returned X-Metadata %q, want %q", i+1, got, wantMetadata)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if want := []string{"", row.held, row.held}; !slices.Equal(sent, want) {
				t.Fatalf("the reads sent If-None-Match %q, want %q: an unmatched 304 must leave the cached validator unchanged", sent, want)
			}
		})
	}
}

func TestALateNotModifiedDoesNotReplaceANewerCacheState(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, change, etag, metadata, wantValidator string
		version                                     int
	}{
		{name: "newer 200", change: "replace", etag: `"r2"`, metadata: "newer", wantValidator: `"r2"`, version: 2},
		{name: "newer 200 with the same ETag", change: "replace", etag: `"r1"`, metadata: "newer", wantValidator: `"r1"`, version: 1},
		{name: "evicted entry", change: "evict", etag: `"r1"`, metadata: "fresh", version: 1},
		{name: "dropped entry", change: "drop", metadata: "uncached", version: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const path = "/repos/acme/widgets/pulls/7"
			const other = "/repos/acme/widgets/pulls/8"
			const bound = 8192
			firstBody := `{"version":1}` + strings.Repeat(" ", 4096)
			currentBody := fmt.Sprintf(`{"version":%d}`, row.version) + strings.Repeat(" ", 4096)
			started, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			var mu sync.Mutex
			var sent []string
			client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == other {
					w.Header().Set("ETag", `"other"`)
					_, _ = fmt.Fprint(w, firstBody)
					return
				}
				if r.URL.Path != path {
					http.NotFound(w, r)
					return
				}
				mu.Lock()
				sent = append(sent, r.Header.Get("If-None-Match"))
				number := len(sent)
				mu.Unlock()
				switch number {
				case 1:
					w.Header().Set("ETag", `"r1"`)
					w.Header().Set("X-Metadata", "initial")
					_, _ = fmt.Fprint(w, firstBody)
				case 2:
					close(started)
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
					w.Header().Set("ETag", `W/"r1"`)
					w.Header().Set("X-Metadata", "late")
					w.WriteHeader(http.StatusNotModified)
				default:
					if row.etag != "" {
						w.Header().Set("ETag", row.etag)
					}
					validator := r.Header.Get("If-None-Match")
					intervening := number == 3 && row.change != "evict"
					if !intervening && row.etag != "" && (validator == row.etag || validator == "W/"+row.etag) {
						w.WriteHeader(http.StatusNotModified)
						return
					}
					w.Header().Set("X-Metadata", row.metadata)
					_, _ = fmt.Fprint(w, currentBody)
				}
			})
			reads := newConditionalReads(bound)
			client.conditional = reads
			const token = "ghs_conditional"
			client.RegisterInstallationToken(token, 1, time.Now().Add(time.Hour))
			read := func(target, wantBody string) http.Header {
				t.Helper()
				body, status, header, err := client.Read(t.Context(), token, target)
				if err != nil || status != http.StatusOK || string(body) != wantBody {
					t.Fatalf("read %s: status %d, body %q, %v; want 200 and %q", target, status, body, err, wantBody)
				}
				return header
			}
			read(path, firstBody)
			if held := reads.kept.Held(); held == 0 || held > bound {
				t.Fatalf("the first response holds %d bytes, want between 1 and %d", held, bound)
			}
			type result struct {
				body   []byte
				status int
				header http.Header
				err    error
			}
			done := make(chan result, 1)
			go func() {
				body, status, header, err := client.Read(t.Context(), token, path)
				done <- result{body: body, status: status, header: header, err: err}
			}()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("the validating read did not reach GitHub")
			}
			if row.change == "evict" {
				read(other, firstBody)
			} else {
				header := read(path, currentBody)
				if got := header.Get("X-Metadata"); got != row.metadata {
					t.Fatalf("the intervening 200 returned X-Metadata %q, want %q", got, row.metadata)
				}
			}
			unblock()
			select {
			case answer := <-done:
				if answer.err != nil || answer.status != http.StatusOK || string(answer.body) != firstBody ||
					answer.header.Get("X-Metadata") != "late" || answer.header.Get("ETag") != `W/"r1"` {
					t.Fatalf("the delayed 304 returned status %d, body %q, headers %v, %v; want its original body with its own updated metadata", answer.status, answer.body, answer.header, answer.err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the released validation did not finish")
			}
			if row.change == "drop" && reads.kept.Held() != 0 {
				t.Fatalf("the delayed 304 restored %d bytes after the entry was dropped", reads.kept.Held())
			}
			header := read(path, currentBody)
			if got := header.Get("X-Metadata"); got != row.metadata {
				t.Errorf("the final read returned X-Metadata %q, want %q", got, row.metadata)
			}
			mu.Lock()
			got := slices.Clone(sent)
			mu.Unlock()
			want := []string{"", `"r1"`, `"r1"`, row.wantValidator}
			if row.change == "evict" {
				want = []string{"", `"r1"`, ""}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("the reads sent If-None-Match %q, want %q: the late 304 must not replace the intervening cache state", got, want)
			}
			if held := reads.kept.Held(); held > bound {
				t.Fatalf("the cache holds %d bytes, past its bound of %d", held, bound)
			}
		})
	}
}

func TestACancelClientReadWithItsValidatorIsNotKept(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/web/actions/runs/5"
	const etag = `"run-5"`
	fake := startCancelGitHub(t)
	fake.change(func(f *cancelGitHub) {
		f.answer["GET "+path] = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", etag)
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_, _ = fmt.Fprint(w, `{"id":5,"status":"queued"}`)
		}
	})
	cancel := fake.cancelClient(t)
	for i, read := range []struct {
		validator string
		status    int
	}{{"", http.StatusOK}, {etag, http.StatusNotModified}, {"", http.StatusOK}} {
		body, status, _, err := cancel.Read(t.Context(), "acme", "web", path, read.validator)
		if err != nil || status != read.status || (status == http.StatusNotModified) != (len(body) == 0) {
			t.Fatalf("read %d with validator %q: status %d, %d bytes, %v; want %d", i+1, read.validator, status, len(body), err, read.status)
		}
	}
	var sent []string
	fake.mu.Lock()
	for _, request := range fake.requests {
		if strings.HasPrefix(request.line, "GET "+path+" ") {
			sent = append(sent, request.ifNoneMatch)
		}
	}
	fake.mu.Unlock()
	if !slices.Equal(sent, []string{"", etag, ""}) {
		t.Fatalf("the three reads sent If-None-Match %q, want none, the caller's %s, and none", sent, etag)
	}
}

func TestACancelListingIsReadUnconditionallyAndNotKept(t *testing.T) {
	t.Parallel()
	const route = "/repos/acme/web/actions/workflows/ci.yaml/runs"
	const path = route + "?event=merge_group&created=2026-12-01T00:00:00Z..2026-12-01T01:00:00Z"
	const etag = `"runs-1"`
	fake := startCancelGitHub(t)
	fake.change(func(f *cancelGitHub) {
		f.answer["GET "+route] = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", etag)
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_, _ = fmt.Fprint(w, `{"total_count":1,"workflow_runs":[{"id":5}]}`)
		}
	})
	cancel := fake.cancelClient(t)
	for i := range 2 {
		pages := 0
		err := cancel.ReadListPages(t.Context(), "acme", "web", path, 100, nil, func(body []byte, _ int) (bool, error) {
			pages++
			if !strings.Contains(string(body), `"id":5`) {
				t.Errorf("listing %d visited %s, want the run", i+1, body)
			}
			return false, nil
		})
		if err != nil || pages != 1 {
			t.Fatalf("listing %d: %d pages, %v; want one", i+1, pages, err)
		}
	}
	requests := fake.sent()
	page := strings.Fields(requests[len(requests)-1])
	for i := range 2 {
		if _, status, _, err := cancel.client.Read(t.Context(), page[2], page[1]); err != nil || status != http.StatusOK {
			t.Fatalf("ordinary read %d of the listing's page: status %d, %v; want 200", i+1, status, err)
		}
	}
	var sent []string
	fake.mu.Lock()
	for _, request := range fake.requests {
		if strings.HasPrefix(request.line, "GET "+route+"?") {
			sent = append(sent, request.ifNoneMatch)
		}
	}
	fake.mu.Unlock()
	if want := []string{"", "", "", etag}; !slices.Equal(sent, want) {
		t.Fatalf("two listings, then two ordinary reads of their page, sent If-None-Match %q, want %q: only an ordinary read keeps the page", sent, want)
	}
}

func startRevalidatingGitHub(t *testing.T) *cancelGitHub {
	t.Helper()
	fake := startCancelGitHub(t)
	fake.server = githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		answer := httptest.NewRecorder()
		maps.Copy(answer.Header(), w.Header())
		fake.serve(answer, r)
		status, validator := answer.Code, r.Header.Get("If-None-Match")
		if r.Method == http.MethodGet && status == http.StatusOK {
			digest := sha256.Sum256(answer.Body.Bytes())
			etag := `"` + hex.EncodeToString(digest[:8]) + `"`
			answer.Header().Set("ETag", etag)
			if validator == etag {
				status = http.StatusNotModified
			}
		}
		if validator != "" {
			fake.change(func(f *cancelGitHub) {
				f.requests[len(f.requests)-1].line += fmt.Sprintf(" -> %d", status)
			})
		}
		maps.Copy(w.Header(), answer.Header())
		w.WriteHeader(status)
		if status != http.StatusNotModified {
			_, _ = w.Write(answer.Body.Bytes())
		}
	}})
	return fake
}

func primaryAppClient(t *testing.T, fake *cancelGitHub) *Client {
	t.Helper()
	fake.change(func(f *cancelGitHub) {
		f.installations[primaryTestClientID] = primaryTestInstallation
		f.grants[primaryTestClientID] = map[string]string{"actions": "read", "contents": "read", "metadata": "read"}
	})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: primaryTestClientID, PEM: pemText}, fake.server.URL)
	if err != nil {
		t.Fatalf("new primary client: %v", err)
	}
	return client
}

func TestACancelReadAfterARefusalRevalidatesItsTokensLookups(t *testing.T) {
	t.Parallel()
	const (
		run    = "/repos/acme/web/actions/runs/5"
		runs   = "/repos/acme/web/actions/workflows/ci.yaml/runs"
		lookup = "GET /repos/acme/web/installation jwt " + cancelTestClientID
		mint   = "POST /app/installations/88/access_tokens jwt " + cancelTestClientID
		proof  = "GET /installation/repositories?per_page=2 "
	)
	for _, row := range []struct {
		name, route, target string
		read                func(context.Context, *CancelClient) error
	}{
		{name: "Read", route: "GET " + run, target: "GET " + run + " ", read: func(ctx context.Context, cancel *CancelClient) error {
			body, status, _, err := cancel.Read(ctx, "acme", "web", run, "")
			if err != nil {
				return err
			}
			return checkStatus(status, body)
		}},
		{name: "ReadListPages", route: "GET " + runs, target: "GET " + runs + "?event=merge_group&page=1&per_page=100 ", read: func(ctx context.Context, cancel *CancelClient) error {
			return cancel.ReadListPages(ctx, "acme", "web", runs+"?event=merge_group", 100, nil, func([]byte, int) (bool, error) { return false, nil })
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := startRevalidatingGitHub(t)
			fake.change(func(f *cancelGitHub) {
				f.mintAnswer = func(answer map[string]any) { delete(answer, "repositories") }
			})
			cancel := fake.cancelClient(t)
			refuse := func() {
				t.Helper()
				fake.change(func(f *cancelGitHub) {
					f.answer[row.route] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }
				})
				var refused *StatusError
				if err := row.read(t.Context(), cancel); !errors.As(err, &refused) || refused.Status != http.StatusUnauthorized {
					t.Fatalf("the refused read: %v; want GitHub's 401", err)
				}
				fake.change(func(f *cancelGitHub) { delete(f.answer, row.route) })
			}
			if err := row.read(t.Context(), cancel); err != nil {
				t.Fatalf("the first read: %v", err)
			}

			refuse()
			sent := len(fake.sent())
			if err := row.read(t.Context(), cancel); err != nil {
				t.Fatalf("the read after a refused token: %v", err)
			}
			want := []string{lookup + " -> 304", mint, proof + "ghs_88_read_2 -> 304", row.target + "ghs_88_read_2"}
			if got := fake.since(sent); !slices.Equal(got, want) {
				t.Fatalf("the read after a refused token sent %q, want %q: both lookups revalidated and the read itself unconditional", got, want)
			}

			refuse()
			fake.change(func(f *cancelGitHub) {
				f.grants[cancelTestClientID] = map[string]string{"actions": "read", "metadata": "read"}
			})
			sent = len(fake.sent())
			if err := row.read(t.Context(), cancel); !errors.Is(err, ErrNoContentsRead) {
				t.Fatalf("the read after the grant lost Contents: %v; want ErrNoContentsRead", err)
			}
			if got, want := fake.since(sent), []string{lookup + " -> 200"}; !slices.Equal(got, want) {
				t.Fatalf("the read after the grant lost Contents sent %q, want %q: the changed grant read, and nothing minted", got, want)
			}
		})
	}
}

func TestAnUnconditionalRunListingRevalidatesItsTokensLookups(t *testing.T) {
	t.Parallel()
	const (
		mintRoute = "POST /app/installations/77/access_tokens"
		mint      = mintRoute + " jwt " + primaryTestClientID
		listing   = "GET /repos/acme/web/actions/workflows/deploy.yml/runs?created=2026-12-01T00%3A00%3A00Z..2026-12-01T01%3A00%3A00Z&page=1&per_page=10 "
	)
	since := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name, lookup string
		retry        PageRetry
		forget       func(*testing.T, *cancelGitHub, *Client)
	}{
		{
			name:   "the repository's installation, past its cache's life",
			lookup: "GET /repos/acme/web/installation jwt " + primaryTestClientID,
			forget: func(*testing.T, *cancelGitHub, *Client) {},
		},
		{
			name:   "the installation's grant, forgotten at a refused mint and read under a retry",
			lookup: "GET /app/installations/77 jwt " + primaryTestClientID,
			retry: func(ctx context.Context, ask func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error) {
				return ask(ctx)
			},
			forget: func(t *testing.T, fake *cancelGitHub, client *Client) {
				t.Helper()
				if _, err := client.RepositoryInstallation(t.Context(), "acme", "web"); err != nil {
					t.Fatalf("resolve the repository's installation: %v", err)
				}
				fake.change(func(f *cancelGitHub) {
					f.answer[mintRoute] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnprocessableEntity) }
				})
				if _, err := client.Token(t.Context(), primaryTestInstallation); err == nil {
					t.Fatal("a mint GitHub refused gave a token")
				}
				fake.change(func(f *cancelGitHub) { delete(f.answer, mintRoute) })
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := startRevalidatingGitHub(t)
			clock := &testClock{now: time.Now().UTC().Truncate(time.Second)}
			fake.change(func(f *cancelGitHub) { f.now = clock.Now })
			client := primaryAppClient(t, fake)
			client.now = clock.Now
			list := func() {
				t.Helper()
				ctx := WithInstallationReadRetry(Unconditional(t.Context()), row.retry)
				if _, err := client.ListWorkflowRuns(ctx, "acme", "web", "deploy.yml", "", since, since.Add(time.Hour), WorkflowRunsPageSize, -1, nil, nil,
					func([]byte) (int, int, error) { return 0, 0, nil }); err != nil {
					t.Fatalf("list the workflow's runs: %v", err)
				}
			}
			if _, err := client.Token(t.Context(), primaryTestInstallation); err != nil {
				t.Fatalf("mint the installation's first token: %v", err)
			}
			list()

			clock.advance(time.Hour)
			row.forget(t, fake, client)
			sent := len(fake.sent())
			list()
			if got, want := fake.since(sent), []string{row.lookup + " -> 304", mint, listing + "ghs_77_read_2"}; !slices.Equal(got, want) {
				t.Fatalf("the listing sent %q, want %q: the lookup revalidated and the listing itself unconditional", got, want)
			}

			fake.change(func(f *cancelGitHub) {
				f.grants[primaryTestClientID] = map[string]string{"actions": "read", "checks": "read", "contents": "read", "metadata": "read"}
			})
			clock.advance(time.Hour)
			row.forget(t, fake, client)
			sent = len(fake.sent())
			list()
			if got, want := fake.since(sent), []string{row.lookup + " -> 200", mint, listing + "ghs_77_read_3"}; !slices.Equal(got, want) {
				t.Fatalf("the listing after the grant changed sent %q, want %q", got, want)
			}
			bodies := fake.mintBodies()
			if got, want := bodies[len(bodies)-1], `{"permissions":{"actions":"read","checks":"read","contents":"read","metadata":"read"}}`; got != want {
				t.Fatalf("the listing after the grant changed minted %s, want %s", got, want)
			}
		})
	}
}

func TestAKeptRepositoryListNeverProvesAnotherRepositorysToken(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		installation int64
		start        func(*testing.T, *cancelGitHub) (*Client, func(context.Context, string) error)
		refused      string
		sent         []string
	}{
		{
			name:         "a cancel read's token",
			installation: cancelTestInstallation,
			start: func(t *testing.T, fake *cancelGitHub) (*Client, func(context.Context, string) error) {
				t.Helper()
				cancel := fake.cancelClient(t)
				return cancel.client, func(ctx context.Context, repo string) error {
					_, _, _, err := cancel.Read(ctx, "acme", repo, "/repos/acme/"+repo+"/actions/runs/5", "")
					return err
				}
			},
			refused: "ghs_88_read_2",
			sent: []string{
				"GET /repos/acme/other/installation jwt " + cancelTestClientID,
				"POST /app/installations/88/access_tokens jwt " + cancelTestClientID,
				"GET /installation/repositories?per_page=2 ghs_88_read_2 -> 304",
			},
		},
		{
			name:         "a repository contents token",
			installation: primaryTestInstallation,
			start: func(t *testing.T, fake *cancelGitHub) (*Client, func(context.Context, string) error) {
				t.Helper()
				client := primaryAppClient(t, fake)
				return client, func(ctx context.Context, repo string) error {
					_, _, err := client.RepositoryContentsToken(ctx, "acme", repo)
					return err
				}
			},
			refused: "ghs_77_read_3",
			sent: []string{
				"GET /repos/acme/other/installation jwt " + primaryTestClientID,
				"GET /repos/acme/other ghs_77_read_1",
				"POST /app/installations/77/access_tokens jwt " + primaryTestClientID,
				"GET /installation/repositories?per_page=2 ghs_77_read_3 -> 304",
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := startRevalidatingGitHub(t)
			fake.change(func(f *cancelGitHub) {
				f.mintAnswer = func(answer map[string]any) { delete(answer, "repositories") }
				for path, body := range map[string]string{
					"/repos/acme/web":                  `{"id":11,"full_name":"acme/web"}`,
					"/repos/acme/other":                `{"id":22,"full_name":"acme/other"}`,
					"/repos/acme/other/installation":   fmt.Sprintf(`{"id":%d,"permissions":{"actions":"read","contents":"read","metadata":"read"}}`, row.installation),
					"/repos/acme/other/actions/runs/5": `{"id":5}`,
				} {
					f.answer["GET "+path] = func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, body) }
				}
			})
			client, use := row.start(t, fake)
			if err := use(t.Context(), "web"); err != nil {
				t.Fatalf("the first repository's token: %v", err)
			}
			sent := len(fake.sent())
			if err := use(t.Context(), "other"); err == nil {
				t.Fatal("the first repository's kept list proved the second repository's token")
			}
			if got := fake.since(sent); !slices.Equal(got, row.sent) {
				t.Fatalf("the second repository's token sent %q, want %q: its proof answered 304, and no use of the token after it", got, row.sent)
			}
			if scope := client.TokenScope(row.refused); scope != "" {
				t.Errorf("the refused token %s is registered under %s", row.refused, scope)
			}
			fake.change(func(f *cancelGitHub) {
				f.listAnswer = `{"total_count":1,"repositories":[{"id":22,"full_name":"acme/other"}]}`
			})
			if err := use(t.Context(), "other"); err != nil {
				t.Fatalf("the second repository's token once GitHub lists that repository: %v", err)
			}
		})
	}
}

func TestTheCacheKeysByAcceptHeader(t *testing.T) {
	t.Parallel()
	const path = "/repos/legion/arch/commits/main"
	type sent struct {
		accept, ifNoneMatch string
		status              int
	}
	var mu sync.Mutex
	var requests []sent
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app/installations/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"id":%s,"permissions":{"contents":"read","metadata":"read"}}`, r.PathValue("id"))
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_accept_%s","expires_at":%q,"permissions":{"contents":"read","metadata":"read"}}`,
			r.PathValue("id"), time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
		accept := r.Header.Get("Accept")
		body := fmt.Sprintf(`{"sha":%q}`, mainCommit)
		if accept == mediaTypeSHA {
			body = mainCommit
		}
		digest := sha256.Sum256([]byte(body))
		etag := `"` + hex.EncodeToString(digest[:8]) + `"`
		request := sent{accept: accept, ifNoneMatch: r.Header.Get("If-None-Match"), status: http.StatusOK}
		if request.ifNoneMatch == etag {
			request.status = http.StatusNotModified
		}
		mu.Lock()
		requests = append(requests, request)
		mu.Unlock()
		w.Header().Set("ETag", etag)
		if request.status == http.StatusNotModified {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = fmt.Fprint(w, body)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		githubtest.Unexpected(t, w, r)
	})
	base := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	token, err := client.Token(t.Context(), 1)
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
	answer := fmt.Sprintf(`{"sha":%q}`, mainCommit)
	for i := range 2 {
		body, status, _, err := client.Read(t.Context(), token, path)
		if err != nil || status != http.StatusOK || string(body) != answer {
			t.Fatalf("JSON read %d: status %d, body %q, %v; want 200 and %s", i+1, status, body, err, answer)
		}
		sha, err := client.Ref(t.Context(), token, "legion", "arch", "main")
		if err != nil || sha != mainCommit {
			t.Fatalf("SHA read %d: %q, %v; want %s", i+1, sha, err, mainCommit)
		}
	}
	mu.Lock()
	got := slices.Clone(requests)
	mu.Unlock()
	var jsonETag, shaETag string
	if len(got) == 4 {
		jsonETag, shaETag = got[2].ifNoneMatch, got[3].ifNoneMatch
	}
	want := []sent{
		{accept: mediaTypeJSON, status: http.StatusOK},
		{accept: mediaTypeSHA, status: http.StatusOK},
		{accept: mediaTypeJSON, ifNoneMatch: jsonETag, status: http.StatusNotModified},
		{accept: mediaTypeSHA, ifNoneMatch: shaETag, status: http.StatusNotModified},
	}
	if !slices.Equal(got, want) || jsonETag == "" || shaETag == "" || jsonETag == shaETag {
		t.Fatalf("GitHub was sent %+v, want each Accept's first read with no If-None-Match and its second with its own representation's ETag, answered 304", got)
	}
}
