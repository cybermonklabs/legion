//go:build unix

package proctest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
)

// FakeGitHub is the GitHub REST API a test of the reconcile or the reads stands in, on a server of
// its own: each head's check runs, check suites and commit statuses, each pull request by its
// number, each repository's listings of its open and closed pull requests, and captured answers of
// GitHub (Capture), each list paged by its Link header. It records each request it receives, and
// a test can answer a path with a status of its own (AnswerStatus) or act before an answer
// (Before). A head it was told nothing of has no check run, suite or status.
type FakeGitHub struct {
	URL    string
	server *httptest.Server

	mu sync.Mutex
	// heads is each head's lists, by "<owner>/<repo>@<sha>".
	heads map[string]*fakeHead
	// pulls is each pull request's named read, by "<owner>/<repo>#<number>", and pullBodies the
	// body that replaces one.
	pulls      map[string]fakePull
	pullBodies map[string]string
	// listed is each repository's listing of its pull requests, by "<owner>/<repo>" and number.
	listed map[string]map[int64]ListedPull
	// statuses is the status a path answers in place of its answer, by path.
	statuses map[string]int
	// captures is the captured answer a path serves, by path and its page ("<path>|<page>").
	captures map[string]string
	// pageSize is how many objects a page of a list holds.
	pageSize int
	// rate is the rate-limit headers each answer carries, nil for none.
	rate func() http.Header
	// before is called with each request before its answer.
	before func(*http.Request)
	// received is each request, in the order received.
	received []Received
	// now stamps each request.
	now func() time.Time
}

// fakeHead is one head's lists.
type fakeHead struct{ runs, suites, statuses []map[string]any }

// fakePull is one pull request as its named read answers it.
type fakePull struct {
	state, sha string
}

// ListedPull is one pull request as a repository's listing names it.
type ListedPull struct {
	Number    int64
	State     string
	SHA       string
	UpdatedAt time.Time
	ClosedAt  time.Time
}

// Received is one request the fake received.
type Received struct {
	Method, Path, Query string
	At                  time.Time
}

// NewFakeGitHub is a fake GitHub with nothing in it, stamping each request at now, the wall clock
// where nil, until the test ends.
func NewFakeGitHub(t testing.TB, now func() time.Time) *FakeGitHub {
	t.Helper()
	if now == nil {
		now = time.Now
	}
	f := &FakeGitHub{
		heads: map[string]*fakeHead{}, pulls: map[string]fakePull{}, pullBodies: map[string]string{},
		listed: map[string]map[int64]ListedPull{}, statuses: map[string]int{}, captures: map[string]string{},
		pageSize: 100, now: now,
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	f.URL = f.server.URL
	return f
}

// Transport is the transport that reaches the fake.
func (f *FakeGitHub) Transport() http.RoundTripper { return f.server.Client().Transport }

func headKey(owner, repo, sha string) string { return owner + "/" + repo + "@" + sha }

func pullKey(owner, repo string, number int64) string {
	return owner + "/" + repo + "#" + strconv.FormatInt(number, 10)
}

func (f *FakeGitHub) head(owner, repo, sha string) *fakeHead {
	key := headKey(owner, repo, sha)
	if f.heads[key] == nil {
		f.heads[key] = &fakeHead{}
	}
	return f.heads[key]
}

// SetCheckRuns makes runs owner/repo's check runs at sha, each stamped with its head.
func (f *FakeGitHub) SetCheckRuns(owner, repo, sha string, runs ...map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, run := range runs {
		run["head_sha"] = sha
	}
	f.head(owner, repo, sha).runs = runs
}

// SetCheckSuites makes suites owner/repo's check suites at sha.
func (f *FakeGitHub) SetCheckSuites(owner, repo, sha string, suites ...map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, suite := range suites {
		suite["head_sha"] = sha
	}
	f.head(owner, repo, sha).suites = suites
}

// SetStatuses makes statuses owner/repo's commit statuses at sha, newest first.
func (f *FakeGitHub) SetStatuses(owner, repo, sha string, statuses ...map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.head(owner, repo, sha).statuses = statuses
}

// SetPull makes the named read of owner/repo's pull request number answer state at sha, and drops
// any body SetPullBody gave it. It changes no listing (SetListed).
func (f *FakeGitHub) SetPull(owner, repo string, number int64, state, sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pulls[pullKey(owner, repo, number)] = fakePull{state: state, sha: sha}
	delete(f.pullBodies, pullKey(owner, repo, number))
}

// SetPullBody makes the named read of owner/repo's pull request number answer body.
func (f *FakeGitHub) SetPullBody(owner, repo string, number int64, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pullBodies[pullKey(owner, repo, number)] = body
}

// SetListed makes owner/repo's listings name pull: the open listing where its state is open, and
// the closed one otherwise.
func (f *FakeGitHub) SetListed(owner, repo string, pull ListedPull) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := owner + "/" + repo
	if f.listed[key] == nil {
		f.listed[key] = map[int64]ListedPull{}
	}
	f.listed[key][pull.Number] = pull
}

// Unlist drops owner/repo's pull request number from its listings.
func (f *FakeGitHub) Unlist(owner, repo string, number int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.listed[owner+"/"+repo], number)
}

// AnswerStatus answers each request of path with status and a message, in place of its answer;
// status 0 answers the path again.
func (f *FakeGitHub) AnswerStatus(path string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if status == 0 {
		delete(f.statuses, path)
		return
	}
	f.statuses[path] = status
}

// Capture serves the captured answer of GitHub in file, a file of internal/intake/github/testdata
// (its status line, its headers and its body, as curl -i printed them), at path's page page, each
// api.github.com URL of its headers pointed at the fake.
func (f *FakeGitHub) Capture(path string, page int, file string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.captures[path+"|"+strconv.Itoa(page)] = file
}

// SetPageSize makes each page of a list hold size objects.
func (f *FakeGitHub) SetPageSize(size int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pageSize = size
}

// SetRate makes each answer carry the headers rate answers then; nil carries none.
func (f *FakeGitHub) SetRate(rate func() http.Header) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rate = rate
}

// Before calls before with each request ahead of its answer, on the server's goroutine; nil calls
// nothing.
func (f *FakeGitHub) Before(before func(*http.Request)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.before = before
}

// Received is each request received so far, in order.
func (f *FakeGitHub) Received() []Received {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.received)
}

// Count is how many requests of path the fake received.
func (f *FakeGitHub) Count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, request := range f.received {
		if request.Path == path {
			n++
		}
	}
	return n
}

// CountWhere is how many requests the fake received that holds of.
func (f *FakeGitHub) CountWhere(holds func(Received) bool) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, request := range f.received {
		if holds(request) {
			n++
		}
	}
	return n
}

func (f *FakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.received = append(f.received, Received{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, At: f.now()})
	before, rate := f.before, f.rate
	status := f.statuses[r.URL.Path]
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page = max(page, 1)
	capture := f.captures[r.URL.Path+"|"+strconv.Itoa(page)]
	f.mu.Unlock()
	if before != nil {
		before(r)
	}
	if rate != nil {
		for name, values := range rate() {
			w.Header()[name] = values
		}
	}
	if r.Method != http.MethodGet {
		http.Error(w, `{"message":"the fake GitHub answers GET alone"}`, http.StatusMethodNotAllowed)
		return
	}
	switch {
	case status != 0:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"message":"the fake GitHub answers %d"}`, status)
		return
	case capture != "":
		f.serveCapture(w, capture)
		return
	}
	segments := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(segments) < 4 || segments[0] != "repos" {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	owner, repo := segments[1], segments[2]
	switch {
	case len(segments) == 6 && segments[3] == "commits":
		f.serveList(w, r, owner, repo, segments[4], segments[5], page)
	case len(segments) == 5 && segments[3] == "pulls":
		f.servePull(w, owner, repo, segments[4])
	case len(segments) == 4 && segments[3] == "pulls":
		f.serveListing(w, r, owner, repo, page)
	default:
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}
}

// serveList answers one page of a head's list.
func (f *FakeGitHub) serveList(w http.ResponseWriter, r *http.Request, owner, repo, sha, list string, page int) {
	f.mu.Lock()
	head := f.head(owner, repo, sha)
	var items []map[string]any
	field := ""
	switch list {
	case "check-runs":
		items, field = head.runs, "check_runs"
	case "check-suites":
		items, field = head.suites, "check_suites"
	case "statuses":
		items = head.statuses
	default:
		f.mu.Unlock()
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	size := f.pageSize
	from, to := min((page-1)*size, len(items)), min(page*size, len(items))
	body := slices.Clone(items[from:to])
	if body == nil {
		body = []map[string]any{}
	}
	var encoded []byte
	var err error
	if field == "" {
		encoded, err = json.Marshal(body)
	} else {
		encoded, err = json.Marshal(map[string]any{"total_count": len(items), field: body})
	}
	f.mu.Unlock()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if to < len(items) {
		query := r.URL.Query()
		query.Set("page", strconv.Itoa(page+1))
		w.Header().Set("Link", fmt.Sprintf(`<%s%s?%s>; rel="next"`, f.URL, r.URL.Path, query.Encode()))
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(encoded)
}

// servePull answers a pull request's named read.
func (f *FakeGitHub) servePull(w http.ResponseWriter, owner, repo, number string) {
	n, err := strconv.ParseInt(number, 10, 64)
	f.mu.Lock()
	key := pullKey(owner, repo, n)
	body, overridden := f.pullBodies[key]
	pull, known := f.pulls[key]
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case err != nil:
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	case overridden:
		_, _ = w.Write([]byte(body))
	case !known:
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	default:
		encoded, _ := json.Marshal(map[string]any{"number": n, "state": pull.state, "head": map[string]any{"sha": pull.sha}})
		_, _ = w.Write(encoded)
	}
}

// serveListing answers one page of a repository's pull requests: open ones by number,
// closed ones by most recently updated first.
func (f *FakeGitHub) serveListing(w http.ResponseWriter, r *http.Request, owner, repo string, page int) {
	state := r.URL.Query().Get("state")
	f.mu.Lock()
	size := f.pageSize
	var listed []ListedPull
	for _, pull := range f.listed[owner+"/"+repo] {
		if (state == "open") == (pull.State == "open") {
			listed = append(listed, pull)
		}
	}
	f.mu.Unlock()
	slices.SortFunc(listed, func(a, b ListedPull) int {
		if state == "closed" {
			return b.UpdatedAt.Compare(a.UpdatedAt)
		}
		return int(a.Number - b.Number)
	})
	from, to := min((page-1)*size, len(listed)), min(page*size, len(listed))
	items := make([]map[string]any, 0, to-from)
	for _, pull := range listed[from:to] {
		item := map[string]any{"number": pull.Number, "state": pull.State, "head": map[string]any{"sha": pull.SHA},
			"updated_at": pull.UpdatedAt.UTC().Format(time.RFC3339)}
		if !pull.ClosedAt.IsZero() {
			item["closed_at"] = pull.ClosedAt.UTC().Format(time.RFC3339)
		}
		items = append(items, item)
	}
	encoded, _ := json.Marshal(items)
	if to < len(listed) {
		query := r.URL.Query()
		query.Set("page", strconv.Itoa(page+1))
		w.Header().Set("Link", fmt.Sprintf(`<%s%s?%s>; rel="next"`, f.URL, r.URL.Path, query.Encode()))
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(encoded)
}

// serveCapture writes a captured answer of internal/intake/github/testdata.
func (f *FakeGitHub) serveCapture(w http.ResponseWriter, file string) {
	response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(GitHubCapture(file))), nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer response.Body.Close()
	for name, values := range response.Header {
		if strings.EqualFold(name, "Content-Length") {
			continue
		}
		for _, value := range values {
			w.Header().Add(name, strings.ReplaceAll(value, "https://api.github.com", f.URL))
		}
	}
	w.WriteHeader(response.StatusCode)
	_, _ = io.Copy(w, response.Body)
}

// GitHubCapture is a captured answer of GitHub in internal/intake/github/testdata, read whole: its
// status line, its headers and its body, the status line of an answer curl printed as "HTTP/2"
// written "HTTP/2.0", as net/http reads a version. A file that does not read panics, as a test's
// own fixture that is missing is no case to go on with.
func GitHubCapture(file string) []byte {
	_, here, _, _ := runtime.Caller(0)
	data, err := os.ReadFile(testcheckout.Runfile(filepath.Join(filepath.Dir(here), "..", "github", "testdata", file)))
	if err != nil {
		panic(fmt.Sprintf("read the captured GitHub answer %s: %v", file, err))
	}
	if rest, ok := bytes.CutPrefix(data, []byte("HTTP/2 ")); ok {
		data = append([]byte("HTTP/2.0 "), rest...)
	}
	return data
}
