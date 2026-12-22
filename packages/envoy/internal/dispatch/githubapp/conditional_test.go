package githubapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// etagGitHub is a GitHub that mints a token for any installation, and answers every other GET with
// an answer of the path and of the installation whose token asked, under an ETag of that answer.
// It answers 304, with no body, only to a request whose If-None-Match names the ETag it would
// serve that installation for that path, so an ETag kept from another installation's answer, or
// from an answer since changed, gets the whole answer again. A branch's commit read
// (`commits/{ref}`) is answered as GitHub answers it under Accept: application/vnd.github.sha, the
// SHA alone.
type etagGitHub struct {
	mu sync.Mutex
	// noETag answers with no ETag at all, as GitHub answers some reads.
	noETag bool
	// padding is how many bytes each answer is padded with, so a test can size what is kept.
	padding int
	// version, where above 0, is named in each answer's body, so a test changes GitHub's answer,
	// and with it the answer's ETag, by changing it.
	version int
	// remaining, where above 0, is the core budget the next answer names in its X-RateLimit-*
	// headers, 304s included, as GitHub names it: one fewer at each answer, under reset.
	remaining int
	reset     int64
	seen      []etagRequest
}

// etagRequest is one GET the stand-in answered: the If-None-Match it carried, whether it carried
// that field at all (an empty one reads as none), the ETag it served (none where it serves none)
// and the status it answered.
type etagRequest struct {
	ifNoneMatch, etag string
	sentIfNoneMatch   bool
	status            int
}

// newETagGitHub is the stand-in and an App client pointed at it, built with options.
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

// installationOfToken is the installation the stand-in minted the request's token for.
func installationOfToken(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ghs_etag_")
}

// answer answers body under its ETag, which hashes the installation that asked beside the body.
// Its 304 carries what GitHub's carries (ETag, Cache-Control, Date, Last-Modified, Vary and the
// X-RateLimit-* fields where it names them) and no Link, which only its 200 carries.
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

// requests is every GET the stand-in answered so far, in order.
func (f *etagGitHub) requests() []etagRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]etagRequest(nil), f.seen...)
}

// answers counts the stand-in's answers among requests by status.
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

// read reads path with installation's token and fails t unless the client answers 200.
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

// A repeated GET sends the ETag of its last answer as If-None-Match, and GitHub answers it 304.
// The answer is kept by installation: a read of the same path with another installation's token
// sends that installation's own ETag, and none before that installation has an answer.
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

// A 200 to a conditional read replaces the answer kept before it. GitHub's answer changes between
// the first read and the second, so the second sends the first's ETag and is answered 200 under a
// new ETag with a new body; the third sends that new ETag, not the first's, is answered 304, and
// gives the second's body.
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

// A 304 gives the caller the answer kept from the last 200, as that 200 was: status 200, its body
// and its headers. GitHub's 304 carries no Link and no Content-Type, so both come back from the
// kept answer.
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

// An answer GitHub gives no ETag is not kept, so the next read of it sends no If-None-Match.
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

// The architecture import's branch read (Ref) of a branch that has not moved is answered 304 the
// second time, and answers the head both times, and the client logs that 304 in its count of
// them (`github conditional reads`, not_modified).
//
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
		// The store logs at most once a minute (note): its last line is moved back by that minute,
		// as if it had passed between the two reads, so the line the 304 changes is written at once.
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

// A 304 reaches every layer under the conditional reads as GitHub's own answer: the rate counter
// counts no call for it, since GitHub charges none, and the request observer records the 304 it
// was. The caller gets the kept body, with the rate-limit headers of the 304, GitHub's of that
// moment, in place of those the kept 200 carried.
func TestANotModifiedCountsNoCallAndIsObserved(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/pulls/7"
	counter := githubrate.NewCounter()
	client, github := newETagGitHub(t, WithRateCounter(counter))
	github.mu.Lock()
	github.remaining = 4999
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
	ok, notModified := answers(github.requests())
	t.Logf("GitHub's answers to two reads: %d 200, %d 304; core calls counted after each: %v, %v; observed %v", ok, notModified, counted, recounted, observed)
	if ok != 1 || notModified != 1 {
		t.Fatalf("GitHub answered the two reads %d times 200 and %d times 304, want once each", ok, notModified)
	}
	if want := map[string]int{"conditional": 1}; !maps.Equal(counted, want) || !maps.Equal(recounted, want) {
		t.Fatalf("the rate counter counted %v core calls after the 200 and %v after the 304, want %v both times", counted, recounted, want)
	}
	if !slices.Equal(observed, []int{http.StatusOK, http.StatusNotModified}) {
		t.Fatalf("the request observer recorded %v, want the 200 and the 304", observed)
	}
	if string(again) != string(body) {
		t.Fatalf("the read GitHub answered 304 gave %q, want the kept body %q", again, body)
	}
	if first, second := header.Get("X-RateLimit-Remaining"), againHeader.Get("X-RateLimit-Remaining"); first != "4999" || second != "4998" {
		t.Fatalf("the reads gave X-RateLimit-Remaining %q and %q, want the 200's 4999 and the 304's 4998", first, second)
	}
}

// CancelClient.Read keeps its caller's validators and none of its own: its caller's ETag is sent
// as it is given, GitHub's 304 comes back to the caller as the 304 it was, and no answer it reads
// is kept, so a read of the same key after them sends no ETag of the client's.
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

// The merge-group cancel lists runs created in a window that ends at its pass's own moment, so
// no later listing sends the same URL: CancelClient.ReadListPages reads each page unconditionally,
// and the store it shares with the process's other clients keeps nothing of it. A second listing
// of the same URL, which no pass sends but which a kept answer would make conditional, sends no
// If-None-Match though GitHub answered the first with an ETag.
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
	reads := newConditionalReads(conditionalReadsBytes)
	cancel := fake.cancelClient(t, WithConditionalReads(reads))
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
	var sent []string
	fake.mu.Lock()
	for _, request := range fake.requests {
		if strings.HasPrefix(request.line, "GET "+route+"?") {
			sent = append(sent, request.ifNoneMatch)
		}
	}
	fake.mu.Unlock()
	if !slices.Equal(sent, []string{"", ""}) {
		t.Fatalf("the two listings sent If-None-Match %q, want none on either", sent)
	}
	if held := reads.kept.Held(); held != 0 {
		t.Fatalf("the store holds %d bytes after the listings, want none", held)
	}
}

// The cache keys an answer by the Accept the request asks for as well as by its URL: Ref asks a
// branch's commit for the SHA alone where Read asks it for JSON, GitHub answers the two apart
// under ETags of their own, and each second read sends its own representation's ETag and gets its
// own representation back.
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
