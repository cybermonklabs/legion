package cancel_test

import (
	"cmp"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	testRepo         = "acme/widgets"
	testWorkflow     = "ci.yaml"
	testAppID        = 4242
	testClientID     = "Iv1.cancel"
	testInstallation = 88
	workerHeader     = "X-Test-Worker"
	repoAPI          = "/repos/" + testRepo
	oversized        = -1
)

type fakeRun struct {
	ID                  int64
	Event               string
	HeadBranch, HeadSHA string
	Status              string
	CreatedAt           time.Time
	DisplayTitle, Actor string
	ReadStatus          string
	ListedFrom          time.Time
	WebhooksLost        bool
	Path                string
}

func (run *fakeRun) event() string {
	if run.Event == "" {
		return "merge_group"
	}
	return run.Event
}

type request struct {
	At           time.Time
	Worker       string
	Method, Path string
	Query        url.Values
	Auth         string
	Kind         string
	Run          int64
	Status       int
}

func (r request) String() string {
	line := fmt.Sprintf("%s %s %s %s", r.At.Sub(t0), r.Worker, r.Method, r.Path)
	if len(r.Query) > 0 {
		line += "?" + r.Query.Encode()
	}
	return line + fmt.Sprintf(" %s %d", r.Auth, r.Status)
}

type fakeGitHub struct {
	t      *testing.T
	clock  *clocktest.Fake
	public *rsa.PublicKey
	server *httptest.Server
	fixtureShapes

	mu           sync.Mutex
	runs         []*fakeRun
	webhooksLost bool
	grant        map[string]string
	refs         map[string]func(now time.Time) string
	merged       map[string]bool
	cancels      map[int64][]int
	tokenLife    time.Duration
	fault        func(req request, attempt int) int
	hold         func(req request) bool
	onCancel     func(run int64)
	tokens       map[string]string
	mints        int
	attempts     map[string]int
	requests     []*request
	closing      chan struct{}
}

var baseSHA = strings.Repeat("ba5e", 10)

type fixtureShapes struct {
	listed, read, ref, compared map[string]any
	missing                     []byte
}

var testdataShapes = sync.OnceValues(func() (fixtureShapes, error) {
	var shapes fixtureShapes
	var page struct {
		WorkflowRuns []map[string]any `json:"workflow_runs"`
	}
	for name, into := range map[string]any{"runs-page.json": &page, "run.json": &shapes.read, "ref.json": &shapes.ref, "compare.json": &shapes.compared} {
		data, err := os.ReadFile("testdata/" + name)
		if err != nil {
			return fixtureShapes{}, err
		}
		if err := json.Unmarshal(data, into); err != nil {
			return fixtureShapes{}, fmt.Errorf("decode testdata/%s: %w", name, err)
		}
	}
	if len(page.WorkflowRuns) != 1 {
		return fixtureShapes{}, fmt.Errorf("testdata/runs-page.json holds %d runs, want the one run each listed run is shaped as", len(page.WorkflowRuns))
	}
	shapes.listed = page.WorkflowRuns[0]
	var err error
	shapes.missing, err = os.ReadFile("testdata/ref-missing.json")
	return shapes, err
})

func startFakeGitHub(t *testing.T, clock *clocktest.Fake, public *rsa.PublicKey) *fakeGitHub {
	t.Helper()
	shapes, err := testdataShapes()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeGitHub{
		t: t, clock: clock, public: public, fixtureShapes: shapes,
		grant:    map[string]string{"actions": "write", "contents": "read", "metadata": "read"},
		refs:     map[string]func(time.Time) string{},
		merged:   map[string]bool{},
		cancels:  map[int64][]int{},
		tokens:   map[string]string{},
		attempts: map[string]int{},
		closing:  make(chan struct{}),
	}
	f.server = githubtest.Serve(t, githubtest.Spec{Handle: f.serve})
	t.Cleanup(func() { close(f.closing) })
	return f
}

func (f *fakeGitHub) add(runs ...*fakeRun) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = append(f.runs, runs...)
}

func (f *fakeGitHub) change(change func(f *fakeGitHub)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func (f *fakeGitHub) sent() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	sent := make([]request, len(f.requests))
	for i, r := range f.requests {
		sent[i] = *r
	}
	return sent
}

func (f *fakeGitHub) of(kind string) []request {
	var of []request
	for _, r := range f.sent() {
		if r.Kind == kind {
			of = append(of, r)
		}
	}
	return of
}

func (f *fakeGitHub) posts() []int64 {
	var posts []int64
	for _, r := range f.of("cancel") {
		posts = append(posts, r.Run)
	}
	return posts
}

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		f.t.Errorf("read the request body: %v", err)
	}
	req := &request{
		At: f.clock.Now(), Worker: r.Header.Get(workerHeader), Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(),
	}
	req.Kind, req.Run = kindOf(r)
	f.mu.Lock()
	req.Auth = f.authLocked(r)
	key := r.Method + " " + r.URL.RequestURI()
	f.attempts[key]++
	attempt := f.attempts[key]
	f.requests = append(f.requests, req)
	fault, hold, onCancel := f.fault, f.hold, f.onCancel
	f.mu.Unlock()
	f.checkAuth(*req)
	answer := 0
	if fault != nil {
		answer = fault(*req, attempt)
	}
	if hold != nil && hold(*req) {
		select {
		case <-r.Context().Done():
		case <-f.closing:
		}
		return
	}
	f.setRateHeaders(w)
	switch {
	case answer > 0:
		f.setStatus(req, answer)
		w.WriteHeader(answer)
		if _, err := fmt.Fprintf(w, `{"message":"fault %d"}`, answer); err != nil && (answer != http.StatusNotModified || !errors.Is(err, http.ErrBodyNotAllowed)) {
			f.t.Errorf("write fault %d's answer to %s: %v", answer, req, err)
		}
		return
	case req.Kind == "installation" || req.Kind == "grant":
		f.mu.Lock()
		grant := maps.Clone(f.grant)
		f.mu.Unlock()
		f.write(w, req, http.StatusOK, map[string]any{"id": testInstallation, "permissions": grant})
	case req.Kind == "mint":
		f.mint(w, req, body)
	case req.Kind == "list":
		f.list(w, req, answer == oversized)
	case req.Kind == "run":
		f.readRun(w, req)
	case req.Kind == "ref":
		f.readRef(w, req)
	case req.Kind == "compare":
		f.compare(w, req)
	case req.Kind == "cancel":
		if onCancel != nil {
			onCancel(req.Run)
		}
		f.forceCancel(w, req)
	default:
		f.setStatus(req, http.StatusNotFound)
		githubtest.Unexpected(f.t, w, r)
	}
}

func kindOf(r *http.Request) (string, int64) {
	path, get, post := r.URL.Path, r.Method == http.MethodGet, r.Method == http.MethodPost
	installation := "/app/installations/" + strconv.Itoa(testInstallation)
	switch {
	case post && path == installation+"/access_tokens":
		return "mint", 0
	case get && path == repoAPI+"/installation":
		return "installation", 0
	case get && path == installation:
		return "grant", 0
	case get && path == repoAPI+"/actions/workflows/"+testWorkflow+"/runs":
		return "list", 0
	case get && strings.HasPrefix(path, repoAPI+"/git/ref/heads/"):
		return "ref", 0
	case get && strings.HasPrefix(path, repoAPI+"/compare/"):
		return "compare", 0
	case strings.HasPrefix(path, repoAPI+"/actions/runs/"):
		id, suffix, _ := strings.Cut(strings.TrimPrefix(path, repoAPI+"/actions/runs/"), "/")
		run, err := strconv.ParseInt(id, 10, 64)
		switch {
		case err != nil:
		case get && suffix == "":
			return "run", run
		case post && suffix == "force-cancel":
			return "cancel", run
		}
	}
	return "unexpected", 0
}

func (f *fakeGitHub) authLocked(r *http.Request) string {
	bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	switch {
	case !ok:
		return "none"
	case strings.Count(bearer, ".") == 2:
		issuer, verified := githubtest.JWTIssuer(bearer, f.public)
		switch {
		case !verified:
			return "a JWT the cancel App's key did not sign"
		case issuer != testClientID:
			return "jwt of " + issuer
		}
		return "jwt"
	case f.tokens[bearer] != "":
		return f.tokens[bearer]
	}
	return "an unminted token"
}

func (f *fakeGitHub) checkAuth(req request) {
	want := map[string]string{
		"installation": "jwt", "grant": "jwt", "mint": "jwt",
		"list": "read", "run": "read", "ref": "read", "compare": "read", "cancel": "write",
	}[req.Kind]
	if want != "" && req.Auth != want {
		f.t.Errorf("%s carried %s, want %s", req, req.Auth, want)
	}
}

func (f *fakeGitHub) setStatus(req *request, status int) {
	f.mu.Lock()
	req.Status = status
	f.mu.Unlock()
}

func (f *fakeGitHub) setRateHeaders(w http.ResponseWriter) {
	f.mu.Lock()
	used := len(f.requests)
	f.mu.Unlock()
	w.Header().Set("X-RateLimit-Limit", "15000")
	w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(15000-used))
	w.Header().Set("X-RateLimit-Used", strconv.Itoa(used))
	w.Header().Set("X-RateLimit-Reset", "1796530932")
	w.Header().Set("X-RateLimit-Resource", "core")
}

func (f *fakeGitHub) write(w http.ResponseWriter, req *request, status int, body any) {
	f.setStatus(req, status)
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		f.t.Errorf("encode the answer to %s: %v", req, err)
	}
}

func (f *fakeGitHub) mint(w http.ResponseWriter, req *request, body []byte) {
	var mint struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	}
	if err := json.Unmarshal(body, &mint); err != nil {
		f.t.Errorf("decode the mint body %s: %v", body, err)
	}
	set := ""
	switch {
	case maps.Equal(mint.Permissions, map[string]string{"actions": "read", "contents": "read"}):
		set = "read"
	case maps.Equal(mint.Permissions, map[string]string{"actions": "write"}):
		set = "write"
	}
	if set == "" || !slices.Equal(mint.Repositories, []string{"widgets"}) {
		f.t.Errorf("a mint asked for %s, want widgets alone with the read set or the write set", body)
	}
	f.mu.Lock()
	f.mints++
	token := fmt.Sprintf("ghs_%s_%s_%d", req.Worker, set, f.mints)
	f.tokens[token] = set
	life := cmp.Or(f.tokenLife, time.Hour)
	f.mu.Unlock()
	permissions := maps.Clone(mint.Permissions)
	permissions["metadata"] = "read"
	f.write(w, req, http.StatusCreated, map[string]any{
		"token": token, "expires_at": time.Now().Add(life).UTC(), "permissions": permissions,
		"repository_selection": "selected", "repositories": []map[string]any{{"id": 11, "full_name": testRepo}},
	})
}

func (f *fakeGitHub) list(w http.ResponseWriter, req *request, tooLarge bool) {
	q := req.Query
	since, until, ok := strings.Cut(q.Get("created"), "..")
	from, err1 := time.Parse(time.RFC3339, since)
	to, err2 := time.Parse(time.RFC3339, until)
	perPage, err3 := strconv.Atoi(q.Get("per_page"))
	page, err4 := strconv.Atoi(q.Get("page"))
	if !ok || err1 != nil || err2 != nil || err3 != nil || err4 != nil || perPage != 10 || page < 1 || q.Get("event") == "" {
		f.t.Errorf("%s: a listing names its event, its creation window, ten runs a page and its page", req)
	}
	f.mu.Lock()
	var matched []*fakeRun
	for _, run := range f.runs {
		created := run.CreatedAt.Truncate(time.Second)
		if run.event() != q.Get("event") || q.Has("status") && run.Status != q.Get("status") ||
			q.Has("branch") && run.HeadBranch != q.Get("branch") || q.Has("head_sha") && run.HeadSHA != q.Get("head_sha") ||
			created.Before(from) || created.After(to) || req.At.Before(run.ListedFrom) {
			continue
		}
		matched = append(matched, run)
	}
	f.mu.Unlock()
	slices.SortStableFunc(matched, func(a, b *fakeRun) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return int(b.ID - a.ID)
	})
	served := min(len(matched), 1000)
	start, end := min((page-1)*perPage, served), min(page*perPage, served)
	runs := make([]map[string]any, 0, end-start)
	for _, run := range matched[start:end] {
		shaped := f.shape(f.listed, run, run.Status)
		if tooLarge {
			shaped["head_commit"].(map[string]any)["message"] = strings.Repeat("x", (1<<20)/max(1, end-start)+1)
		}
		runs = append(runs, shaped)
	}
	if end < served {
		link := func(page int) string {
			next := maps.Clone(q)
			next.Set("page", strconv.Itoa(page))
			return "<" + f.server.URL + "/repositories/11/actions/workflows/" + testWorkflow + "/runs?" + next.Encode() + ">"
		}
		w.Header().Set("Link", link(page+1)+`; rel="next", `+link((served+perPage-1)/perPage)+`; rel="last"`)
	}
	f.write(w, req, http.StatusOK, map[string]any{"total_count": len(matched), "workflow_runs": runs})
}

func (f *fakeGitHub) shape(template map[string]any, run *fakeRun, status string) map[string]any {
	var shaped map[string]any
	data, _ := json.Marshal(template)
	_ = json.Unmarshal(data, &shaped)
	created := run.CreatedAt.UTC().Format(time.RFC3339)
	title, actor := run.DisplayTitle, run.Actor
	if title == "" {
		title = "CI"
	}
	if actor == "" {
		actor = "acme-queue[bot]"
	}
	var conclusion any
	if status == "completed" {
		conclusion = "cancelled"
	}
	maps.Copy(shaped, map[string]any{
		"id": run.ID, "head_branch": run.HeadBranch, "head_sha": run.HeadSHA, "event": run.event(), "status": status,
		"conclusion": conclusion, "display_title": title, "created_at": created, "updated_at": created, "run_started_at": created,
		"url":      "https://api.github.com/repos/acme/widgets/actions/runs/" + strconv.FormatInt(run.ID, 10),
		"html_url": "https://github.com/acme/widgets/actions/runs/" + strconv.FormatInt(run.ID, 10),
	})
	if run.Path != "" {
		shaped["path"] = run.Path
	}
	shaped["actor"].(map[string]any)["login"] = actor
	shaped["head_commit"].(map[string]any)["id"] = run.HeadSHA
	return shaped
}

func (f *fakeGitHub) readRun(w http.ResponseWriter, req *request) {
	f.mu.Lock()
	var found *fakeRun
	for _, run := range f.runs {
		if run.ID == req.Run {
			found = run
		}
	}
	f.mu.Unlock()
	if found == nil {
		f.write(w, req, http.StatusNotFound, map[string]any{"message": "Not Found"})
		return
	}
	status := cmp.Or(found.ReadStatus, found.Status)
	f.write(w, req, http.StatusOK, f.shape(f.read, found, status))
}

func (f *fakeGitHub) readRef(w http.ResponseWriter, req *request) {
	branch := strings.TrimPrefix(req.Path, repoAPI+"/git/ref/heads/")
	f.mu.Lock()
	answer, named := f.refs[branch]
	f.mu.Unlock()
	sha := ""
	switch {
	case named:
		sha = answer(req.At)
	case branch == "main":
		sha = baseSHA
	}
	switch {
	case strings.HasPrefix(sha, "!"):
		status, _ := strconv.Atoi(sha[1:])
		f.setStatus(req, status)
		w.WriteHeader(status)
		if _, err := fmt.Fprint(w, `{"message":"Server Error"}`); err != nil {
			f.t.Errorf("write the %d answer to %s: %v", status, req, err)
		}
	case sha == "":
		f.setStatus(req, http.StatusNotFound)
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write(f.missing)
	default:
		var shaped map[string]any
		data, _ := json.Marshal(f.ref)
		_ = json.Unmarshal(data, &shaped)
		shaped["ref"] = "refs/heads/" + branch
		shaped["url"] = "https://api.github.com/repos/acme/widgets/git/refs/heads/" + branch
		object := shaped["object"].(map[string]any)
		object["sha"] = sha
		object["url"] = "https://api.github.com/repos/acme/widgets/git/commits/" + sha
		f.write(w, req, http.StatusOK, shaped)
	}
}

func (f *fakeGitHub) compare(w http.ResponseWriter, req *request) {
	head, base, ok := strings.Cut(strings.TrimPrefix(req.Path, repoAPI+"/compare/"), "...")
	if !ok {
		f.t.Errorf("%s compares no head with a base", req)
	}
	f.mu.Lock()
	merged := f.merged[head]
	f.mu.Unlock()
	var shaped map[string]any
	data, _ := json.Marshal(f.compared)
	_ = json.Unmarshal(data, &shaped)
	shaped["url"] = "https://api.github.com/repos/acme/widgets/compare/" + head + "..." + base
	shaped["base_commit"].(map[string]any)["sha"] = head
	shaped["merge_base_commit"].(map[string]any)["sha"] = head
	if merged {
		maps.Copy(shaped, map[string]any{"status": "ahead", "ahead_by": 3, "behind_by": 0})
	} else {
		maps.Copy(shaped, map[string]any{"status": "diverged", "ahead_by": 2, "behind_by": 5})
	}
	f.write(w, req, http.StatusOK, shaped)
}

func (f *fakeGitHub) forceCancel(w http.ResponseWriter, req *request) {
	f.mu.Lock()
	statuses := f.cancels[req.Run]
	status := http.StatusAccepted
	if len(statuses) > 0 {
		status = statuses[0]
		if len(statuses) > 1 {
			f.cancels[req.Run] = statuses[1:]
		}
	}
	f.mu.Unlock()
	switch status {
	case http.StatusAccepted:
		f.setStatus(req, status)
		w.WriteHeader(status)
	case http.StatusConflict:
		f.write(w, req, status, map[string]any{"message": "Cannot cancel a workflow run that is completed."})
	default:
		f.write(w, req, status, map[string]any{"message": "Server Error"})
	}
}
