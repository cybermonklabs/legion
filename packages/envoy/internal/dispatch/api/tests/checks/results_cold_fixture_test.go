//go:build testhooks

package checks_test

import (
	"encoding/json"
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

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	coldRepo      = "acme/widgets"
	coldOtherRepo = "bolt/gadgets"
	coldSession   = "ses_cold"
	coldWriter    = "a-cold-token-that-writes"
	coldReader    = "a-cold-token-narrowed-to-reading"
	coldBranch    = "main"
)

var coldProjects = map[string]string{coldRepo: "CLDA", coldOtherRepo: "CLDB"}

var coldInstallations = map[string]int64{"acme": 77, "bolt": 78}

var coldMergedAt = time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)

const coldOpenChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
	"The server records a result against a check.\n" +
	":::\n\n" +
	":::check{#c1 " + apitest.CiCheckKept + "}\n" +
	"The server builds at the head.\n" +
	":::\n"

const coldCreditedChecks = ":::check{#k9 when=\"after_merge\"}\n" +
	"The other work answers at its merged commit.\n" +
	":::\n"

type coldToken struct {
	name, token string
}

var coldTokens = []coldToken{{"a writer token", coldWriter}, {"a read-only token", coldReader}}

type coldRoute struct {
	name, format string
}

func (r coldRoute) path(issue string) string {
	return fmt.Sprintf(r.format, issue)
}

var coldRoutes = []coldRoute{
	{"v1 results", "/api/v1/issues/%s/results"},
	{"v2 checks", "/api/v2/issues/%s/checks"},
}

type coldPull struct {
	repo   string
	number int
	issue  string
	head   string
	merge  string
	at     time.Time
}

func (p coldPull) headRef() string { return "legion/" + p.issue }

func (p coldPull) title() string { return p.issue + ": the work" }

func (p coldPull) url() string { return fmt.Sprintf("https://github.com/%s/pull/%d", p.repo, p.number) }

func (p coldPull) answer() map[string]any {
	repositoryID, pullID := apitest.TestPullIDs(p.repo, p.number)
	answer := map[string]any{
		"id": pullID, "number": p.number, "title": p.title(), "body": "", "html_url": p.url(),
		"user": map[string]any{"login": "alice"}, "labels": []any{},
		"created_at": coldMergedAt.Add(-time.Hour).Format(time.RFC3339),
		"updated_at": p.at.Format(time.RFC3339),
		"head":       map[string]any{"ref": p.headRef(), "sha": p.head, "repo": map[string]any{"id": repositoryID, "full_name": p.repo}},
		"base":       map[string]any{"ref": coldBranch, "repo": map[string]any{"id": repositoryID, "full_name": p.repo}},
		"state":      "open", "merged": false, "merged_at": nil, "merge_commit_sha": nil,
	}
	if p.merge != "" {
		answer["state"], answer["merged"] = "closed", true
		answer["merged_at"], answer["merge_commit_sha"] = p.at.Format(time.RFC3339), p.merge
	}
	return answer
}

type coldRepository struct {
	parents map[string][]string
	order   []string
	main    []string
	pulls   []coldPull
	merges  int
}

func (r *coldRepository) tip() string { return r.main[len(r.main)-1] }

func (r *coldRepository) resolve(ref string) (string, bool) {
	if ref == coldBranch {
		return r.tip(), true
	}
	_, known := r.parents[ref]
	return ref, known
}

func (r *coldRepository) ancestors(sha string) map[string]bool {
	seen := map[string]bool{}
	for walk := []string{sha}; len(walk) > 0; {
		next := walk[len(walk)-1]
		walk = walk[:len(walk)-1]
		if seen[next] {
			continue
		}
		seen[next] = true
		walk = append(walk, r.parents[next]...)
	}
	return seen
}

func (r *coldRepository) message(sha string) string {
	for _, pull := range r.pulls {
		if pull.head == sha {
			return pull.title()
		}
	}
	return "A commit of the work"
}

type coldHold struct {
	entered  chan struct{}
	released chan struct{}
	once     sync.Once
}

func (h *coldHold) release() { h.once.Do(func() { close(h.released) }) }

type coldGitHub struct {
	counter *githubtest.Counter
	mu      sync.Mutex
	minted  int
	repos   map[string]*coldRepository
	holds   map[string]*coldHold
}

func newColdGitHub(t *testing.T) *coldGitHub {
	t.Helper()
	g := &coldGitHub{repos: map[string]*coldRepository{}, holds: map[string]*coldHold{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", g.installation)
	mux.HandleFunc("GET /app/installations/{id}", g.grant)
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", g.token)
	mux.HandleFunc("GET /repos/{owner}/{repo}", g.repository)
	mux.HandleFunc("GET /repos/{owner}/{repo}/branches/{branch}", g.branch)
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/ref/heads/{branch}", g.ref)
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", g.commit)
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", g.commitPulls)
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", g.pull)
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", g.pullCommits)
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", g.compare)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { coldNotFound(w) })
	g.counter = githubtest.NewCounter(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if g.held(r) {
			mux.ServeHTTP(w, r)
		}
	}})
	g.add(coldRepo)
	g.add(coldOtherRepo)
	return g
}

func coldNotFound(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNotFound)
	fmt.Fprint(w, `{"message":"Not Found"}`)
}

func coldAnswer(w http.ResponseWriter, status int, answer any) {
	body, err := json.Marshal(answer)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (g *coldGitHub) held(r *http.Request) bool {
	g.mu.Lock()
	hold := g.holds[r.URL.Path]
	g.mu.Unlock()
	if hold == nil {
		return true
	}
	select {
	case hold.entered <- struct{}{}:
	default:
	}
	select {
	case <-hold.released:
		return true
	case <-r.Context().Done():
		return false
	}
}

func (g *coldGitHub) hold(t *testing.T, path string) *coldHold {
	t.Helper()
	hold := &coldHold{entered: make(chan struct{}, 16), released: make(chan struct{})}
	testcleanup.Add(t, hold.release)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.holds[path] = hold
	return hold
}

func (g *coldGitHub) add(repo string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	root := g.mintLocked(0x0e)
	g.repos[repo] = &coldRepository{parents: map[string][]string{root: nil}, order: []string{root}, main: []string{root}}
}

func (g *coldGitHub) mintLocked(kind byte) string {
	g.minted++
	return fmt.Sprintf("%02x%038x", kind, g.minted)
}

func (g *coldGitHub) commitLocked(repo string, kind byte, parents ...string) string {
	sha := g.mintLocked(kind)
	held := g.repos[repo]
	held.parents[sha] = parents
	held.order = append(held.order, sha)
	return sha
}

func (g *coldGitHub) stray(repo string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.commitLocked(repo, 0xc0, g.repos[repo].tip())
}

func (g *coldGitHub) opened(repo, issue string, number int) coldPull {
	g.mu.Lock()
	defer g.mu.Unlock()
	held := g.repos[repo]
	pull := coldPull{repo: repo, number: number, issue: issue, head: g.commitLocked(repo, 0xa0, held.tip()),
		at: coldMergedAt.Add(-time.Minute)}
	held.pulls = append(held.pulls, pull)
	return pull
}

func (g *coldGitHub) merged(repo, issue string, number int) coldPull {
	g.mu.Lock()
	defer g.mu.Unlock()
	held := g.repos[repo]
	tip := held.tip()
	head := g.commitLocked(repo, 0xa1, tip)
	merge := g.commitLocked(repo, 0xb0, tip, head)
	held.main = append(held.main, merge)
	held.merges++
	pull := coldPull{repo: repo, number: number, issue: issue, head: head, merge: merge,
		at: coldMergedAt.Add(time.Duration(held.merges) * time.Minute)}
	held.pulls = append(held.pulls, pull)
	return pull
}

func (g *coldGitHub) mark() int {
	return len(g.counter.Requests())
}

func (g *coldGitHub) since(mark int) []githubtest.Request {
	return g.counter.Requests()[mark:]
}

func coldRepoOf(r *http.Request) string {
	return strings.ToLower(r.PathValue("owner") + "/" + r.PathValue("repo"))
}

func (g *coldGitHub) known(r *http.Request) (*coldRepository, bool) {
	held, known := g.repos[coldRepoOf(r)]
	return held, known
}

var coldGranted = map[string]any{"contents": "read", "pull_requests": "read", "metadata": "read"}

func (g *coldGitHub) installation(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	_, known := g.known(r)
	g.mu.Unlock()
	id, installed := coldInstallations[strings.ToLower(r.PathValue("owner"))]
	if !known || !installed {
		coldNotFound(w)
		return
	}
	coldAnswer(w, http.StatusOK, map[string]any{"id": id, "app_slug": "dispatch-test", "permissions": coldGranted})
}

func coldInstallationOf(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && slices.Contains(slices.Collect(maps.Values(coldInstallations)), id)
}

func (g *coldGitHub) grant(w http.ResponseWriter, r *http.Request) {
	id, installed := coldInstallationOf(r)
	if !installed {
		coldNotFound(w)
		return
	}
	coldAnswer(w, http.StatusOK, map[string]any{"id": id, "app_slug": "dispatch-test", "permissions": coldGranted})
}

func (g *coldGitHub) token(w http.ResponseWriter, r *http.Request) {
	id, installed := coldInstallationOf(r)
	if !installed {
		coldNotFound(w)
		return
	}
	coldAnswer(w, http.StatusCreated, map[string]any{"token": fmt.Sprintf("ghs_cold_%d", id),
		"expires_at": time.Now().Add(apitest.PastTheRun).Format(time.RFC3339)})
}

func (g *coldGitHub) repository(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	_, known := g.known(r)
	g.mu.Unlock()
	if !known {
		coldNotFound(w)
		return
	}
	coldAnswer(w, http.StatusOK, map[string]any{"id": apitest.TestRepositoryIDOf(coldRepoOf(r)), "full_name": coldRepoOf(r), "default_branch": coldBranch})
}

func (g *coldGitHub) branch(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	held, known := g.known(r)
	if !known || r.PathValue("branch") != coldBranch {
		coldNotFound(w)
		return
	}
	coldAnswer(w, http.StatusOK, map[string]any{"name": coldBranch, "commit": map[string]any{"sha": held.tip()}})
}

func (g *coldGitHub) ref(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	held, known := g.known(r)
	if !known || r.PathValue("branch") != coldBranch {
		coldNotFound(w)
		return
	}
	coldAnswer(w, http.StatusOK, map[string]any{"ref": "refs/heads/" + coldBranch, "object": map[string]any{"sha": held.tip(), "type": "commit"}})
}

func (g *coldGitHub) commit(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	held, known := g.known(r)
	if !known {
		coldNotFound(w)
		return
	}
	sha := r.PathValue("sha")
	if _, holds := held.parents[sha]; !holds {
		coldAnswer(w, http.StatusUnprocessableEntity, map[string]any{"message": "No commit found for SHA: " + sha})
		return
	}
	_, _ = fmt.Fprint(w, sha)
}

func (g *coldGitHub) commitPulls(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	held, known := g.known(r)
	if !known {
		coldNotFound(w)
		return
	}
	pulls := []any{}
	for _, pull := range held.pulls {
		if pull.head == r.PathValue("sha") {
			pulls = append(pulls, pull.answer())
		}
	}
	coldAnswer(w, http.StatusOK, pulls)
}

func (g *coldGitHub) pullOf(r *http.Request) (coldPull, bool) {
	held, known := g.known(r)
	number, err := strconv.Atoi(r.PathValue("number"))
	if !known || err != nil {
		return coldPull{}, false
	}
	for _, pull := range held.pulls {
		if pull.number == number {
			return pull, true
		}
	}
	return coldPull{}, false
}

func (g *coldGitHub) pull(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull, found := g.pullOf(r)
	if !found {
		coldNotFound(w)
		return
	}
	coldAnswer(w, http.StatusOK, pull.answer())
}

func (g *coldGitHub) pullCommits(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull, found := g.pullOf(r)
	if !found {
		coldNotFound(w)
		return
	}
	coldAnswer(w, http.StatusOK, []any{map[string]any{"sha": pull.head, "commit": map[string]any{"message": pull.title()}}})
}

func (g *coldGitHub) compare(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	held, known := g.known(r)
	if !known {
		coldNotFound(w)
		return
	}
	baseRef, headRef, _ := strings.Cut(r.PathValue("basehead"), "...")
	base, baseKnown := held.resolve(baseRef)
	head, headKnown := held.resolve(headRef)
	if !baseKnown || !headKnown {
		coldNotFound(w)
		return
	}
	fromBase, fromHead := held.ancestors(base), held.ancestors(head)
	status := "diverged"
	switch {
	case base == head:
		status = "identical"
	case fromBase[head]:
		status = "behind"
	case fromHead[base]:
		status = "ahead"
	}
	var ahead []any
	behind := 0
	for _, sha := range held.order {
		switch {
		case fromHead[sha] && !fromBase[sha]:
			ahead = append(ahead, map[string]any{"sha": sha, "commit": map[string]any{"message": held.message(sha)}})
		case fromBase[sha] && !fromHead[sha]:
			behind++
		}
	}
	if ahead == nil {
		ahead = []any{}
	}
	coldAnswer(w, http.StatusOK, map[string]any{"status": status, "ahead_by": len(ahead), "behind_by": behind,
		"total_commits": len(ahead), "commits": ahead})
}

func coldComparePath(repo, commit, merge string) string {
	return "/repos/" + repo + "/compare/" + commit + "..." + merge
}

func coldRequestText(request githubtest.Request) string {
	if request.Query == "" {
		return request.Method + " " + request.Path
	}
	return request.Method + " " + request.Path + "?" + request.Query
}

func coldRequestsText(requests []githubtest.Request) string {
	if len(requests) == 0 {
		return "none"
	}
	texts := make([]string, len(requests))
	for index, request := range requests {
		texts[index] = coldRequestText(request)
	}
	return strings.Join(texts, ", ")
}

func coldCompares(requests []githubtest.Request) []githubtest.Request {
	var compares []githubtest.Request
	for _, request := range requests {
		if strings.Contains(request.Path, "/compare/") {
			compares = append(compares, request)
		}
	}
	return compares
}

type coldRig struct {
	database         *store.Store
	github           *coldGitHub
	appKey           string
	caller           *testserver.BrokerCaller
	writing, reading ciphertoken.Introspection
	keyed, keyless   http.Handler
	ci               *apitest.CiRecordRig
	projects         map[string]bool
	landings         map[string]int
}

func newColdRig(t *testing.T) *coldRig {
	t.Helper()
	database := storetest.Open(t)
	r := &coldRig{database: database, github: newColdGitHub(t), appKey: apitest.FixtureAppPEM(t), caller: testserver.NewBrokerCaller(t),
		ci: apitest.NewCIRecordRig(t), projects: map[string]bool{}, landings: map[string]int{}}
	r.reading = ciphertokentest.NarrowedAnswers(t, r.caller.Jkt, coldSession, time.Now().Add(apitest.PastTheRun).Unix())["machine-login"]
	r.writing = r.reading
	r.writing.ProjectScope, r.writing.Scope = ciphertoken.ProjectScopePerson, ""
	options := testserver.TestServerOptions{
		Store:             database,
		GithubTestOptions: apitest.GithubTestOptions{App: &auth.AppConfig{ClientID: "Iv1.test", PEM: r.appKey}, GithubAPIBase: r.github.counter.URL()},
	}
	options.CiRecord = r.ci
	r.keyed, _, _, _ = testserver.NewRegisteredTestServer(t, options)
	r.keyless, _, _ = testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	return r
}

type coldRateCalls struct {
	mu    sync.Mutex
	calls []githubrate.Call
}

func (c *coldRateCalls) record(call githubrate.Call) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, call)
}

func (c *coldRateCalls) resultsOf(installation string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	counted := 0
	for _, call := range c.calls {
		if call.Caller == "results" && (call.Installation == installation || strings.HasPrefix(call.Installation, "app-")) {
			counted++
		}
	}
	return counted
}

func (c *coldRateCalls) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	texts := make([]string, len(c.calls))
	for index, call := range c.calls {
		texts[index] = call.Caller + "@" + call.Installation
	}
	return strings.Join(texts, ", ")
}

type coldServer struct {
	rig    *testserver.BrokerTokenRig
	calls  *coldRateCalls
	logged *logtest.Buffer
}

func (r *coldRig) server(t *testing.T, configure func(*testserver.TestServerOptions)) *coldServer {
	t.Helper()
	server := &coldServer{calls: &coldRateCalls{}, logged: &logtest.Buffer{}}
	rate := githubrate.NewCounter()
	rate.SetRecorder(server.calls.record)
	options := testserver.TestServerOptions{
		Store:             r.database,
		GithubTestOptions: apitest.GithubTestOptions{App: &auth.AppConfig{ClientID: "Iv1.test", PEM: r.appKey}, GithubAPIBase: r.github.counter.URL(), GithubRate: rate},
		Logger:            slog.New(slog.NewJSONHandler(server.logged, nil)),
	}
	if configure != nil {
		configure(&options)
	}
	server.rig = testserver.NewBrokerTokenRigOn(t, options)
	server.rig.Broker.Says(coldWriter, r.writing)
	server.rig.Broker.Says(coldReader, r.reading)
	return server
}

func (r *coldRig) issue(t *testing.T, repo, title, verification string) string {
	t.Helper()
	project := coldProjects[repo]
	if r.projects[repo] {
		return apitest.IssueOfProject(t, r.keyed, project, title, verification)
	}
	r.projects[repo] = true
	key := testserver.IssueInRepository(t, r.keyed, project, repo, title).Key
	apitest.UploadDocument(t, r.keyed, "/api/v1/issues/"+key, "verification.md", verification)
	return key
}

func (r *coldRig) store(t *testing.T, pull coldPull) {
	t.Helper()
	issue, read := pull.issue, time.Now()
	repositoryID, pullID := apitest.TestPullIDs(pull.repo, pull.number)
	head := delivery.PullRequestHead{
		Repo: pull.repo, Number: pull.number, PullRepositoryID: repositoryID, PullRequestID: pullID, HeadSHA: pull.head, HeadRef: pull.headRef(), BaseRef: coldBranch,
		State: "open", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
		Title: pull.title(), URL: pull.url(), EventAt: &pull.at, CheckedAt: &read,
	}
	if pull.merge != "" {
		head.State, head.MergeCommitSHA, head.MergedAt = "merged", pull.merge, &pull.at
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), r.database.Pool, nil, head); err != nil {
		t.Fatalf("store %s#%d at %s: %v", pull.repo, pull.number, pull.head, err)
	}
}

func (r *coldRig) land(t *testing.T, c coldCase) string {
	t.Helper()
	r.landings[c.repo]++
	pull := r.github.merged(c.repo, c.c, 1000+r.landings[c.repo])
	r.store(t, pull)
	return pull.merge
}

func (r *coldRig) recordOn(t *testing.T, handler http.Handler, issue, check, commit, what string) string {
	t.Helper()
	body := apitest.ResultBody(check, "pass", commit, nil)
	delete(body, "role")
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("record %s's pass of %s at %s on %s: status=%d body=%s", issue, check, commit, what, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
}

func (r *coldRig) recordKeyed(t *testing.T, issue, check, commit string) string {
	t.Helper()
	return r.recordOn(t, r.keyed, issue, check, commit, "the server with the App key")
}

func (r *coldRig) recordKeyless(t *testing.T, issue, check, commit string) string {
	t.Helper()
	return r.recordOn(t, r.keyless, issue, check, commit, "the server with no App key")
}

type coldFixture struct {
	rig        *coldRig
	repo       string
	pair       int
	openHead   bool
	afterMerge bool
}

type coldCase struct {
	repo       string
	a, b, c    string
	h, o       string
	m1, m2, c2 string
}

func seedColdCase(t *testing.T, f coldFixture) coldCase {
	t.Helper()
	r, c := f.rig, coldCase{repo: f.repo}
	if f.openHead {
		c.a = r.issue(t, f.repo, "Open work whose head CI passed", coldOpenChecks)
		open := r.github.opened(f.repo, c.a, 41+100*f.pair)
		r.store(t, open)
		c.h, c.o = open.head, r.github.stray(f.repo)
		apitest.DeliverCIRuns(t, r.ci, f.repo, c.h, []map[string]any{apitest.CompletedRun(int64(4100+f.pair), apitest.CiCheckRun, "success")})
	}
	if f.afterMerge {
		c.b = r.issue(t, f.repo, "Work merged into the default branch", apitest.AfterMergeChecks)
		c.c = r.issue(t, f.repo, "Other work merged after it", coldCreditedChecks)
		first := r.github.merged(f.repo, c.b, 51+100*f.pair)
		r.store(t, first)
		second := r.github.merged(f.repo, c.c, 52+100*f.pair)
		r.store(t, second)
		c.m1, c.m2, c.c2 = first.merge, second.merge, r.github.stray(f.repo)
	}
	return c
}

type coldRead struct {
	what   string
	checks map[string]displaymodel.CheckBlock
	sent   []githubtest.Request
	logID  string
	lines  []map[string]any
}

func (r *coldRig) request(t *testing.T, path, token string) *http.Request {
	t.Helper()
	return r.caller.Presenting(t, http.MethodGet, path, token, nil)
}

func (r *coldRig) read(t *testing.T, server *coldServer, path, token, what string) coldRead {
	t.Helper()
	request := r.request(t, path, token)
	mark, logged := r.github.mark(), server.logged.Len()
	response := server.rig.Serve(request)
	read := coldAnswered(t, server, what, path, response, logged)
	read.sent = r.github.since(mark)
	return read
}

func coldAnswered(t *testing.T, server *coldServer, what, path string, response *httptest.ResponseRecorder, logged int) coldRead {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	read := coldRead{what: what, checks: map[string]displaymodel.CheckBlock{},
		lines: logtest.JSONLines(t, server.logged.String()[logged:])}
	var body struct {
		Checks []displaymodel.CheckBlock `json:"checks"`
		Items  []displaymodel.CheckBlock `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: decode the answer: %v (body %s)", what, err, response.Body.String())
	}
	checks := body.Checks
	if strings.HasPrefix(path, "/api/v2/") {
		checks = body.Items
	}
	for _, check := range checks {
		read.checks[check.BlockID] = check
	}
	if len(read.checks) == 0 {
		t.Fatalf("%s: the answer holds no check: %s", what, response.Body.String())
	}
	served, _, _ := strings.Cut(path, "?")
	for _, line := range slices.Backward(read.lines) {
		if line["msg"] == accesslog.Message && line["path"] == served {
			read.logID, _ = line["log_id"].(string)
			break
		}
	}
	return read
}

func coldNoSends(t *testing.T, read coldRead) {
	t.Helper()
	if len(read.sent) != 0 {
		t.Errorf("%s sent GitHub %d requests, want none: %s", read.what, len(read.sent), coldRequestsText(read.sent))
	}
}

func coldCheckOf(t *testing.T, read coldRead, block string) (displaymodel.CheckBlock, bool) {
	t.Helper()
	check, held := read.checks[block]
	if !held {
		t.Errorf("%s holds no check %s", read.what, block)
	}
	return check, held
}

func coldStands(t *testing.T, read coldRead, block, resultID, commit, answer, reason string) {
	t.Helper()
	check, held := coldCheckOf(t, read, block)
	if !held {
		return
	}
	for _, result := range check.Results {
		if result.ID != resultID {
			continue
		}
		if result.CommitStands == nil {
			t.Errorf("%s: %s's result at %s carries no commit_stands, want %s (reason %q)", read.what, block, commit, answer, reason)
			return
		}
		if result.CommitStands.Answer != answer || result.CommitStands.Reason != reason {
			t.Errorf("%s: %s's result at %s stands %s (reason %q), want %s (reason %q)",
				read.what, block, commit, result.CommitStands.Answer, result.CommitStands.Reason, answer, reason)
		}
		return
	}
	t.Errorf("%s: %s holds no result %s at %s", read.what, block, resultID, commit)
}

func coldPassStands(t *testing.T, read coldRead, block, answer, reason string) {
	t.Helper()
	check, held := coldCheckOf(t, read, block)
	if held && (check.PassStands.Answer != answer || check.PassStands.Reason != reason) {
		t.Errorf("%s: %s's pass stands %s (reason %q), want %s (reason %q)",
			read.what, block, check.PassStands.Answer, check.PassStands.Reason, answer, reason)
	}
}

func coldCIState(t *testing.T, read coldRead, block, state string) {
	t.Helper()
	check, held := coldCheckOf(t, read, block)
	if !held {
		return
	}
	if check.CI == nil || check.CI.State != state {
		t.Errorf("%s: %s's CI is %+v, want the state %s", read.what, block, check.CI, state)
	}
}

func coldCause(t *testing.T, read coldRead, want causeWant) {
	t.Helper()
	if read.logID == "" {
		t.Errorf("%s: the log holds no request line of the read, so no cause line can be joined to it", read.what)
		return
	}
	if len(causeLines(read.lines, read.logID, want)) > 0 {
		return
	}
	written := make([]string, len(read.lines))
	for index, line := range read.lines {
		written[index] = fmt.Sprint(line)
	}
	t.Errorf("%s: no line of log_id %s names the dependency %q, %v and an error holding %q; the read wrote:\n%s",
		read.what, read.logID, want.dependency, want.fields, want.errorPart, strings.Join(written, "\n"))
}

type causeWant struct {
	dependency string
	fields     map[string]any
	errorPart  string
}

func causeLines(lines []map[string]any, logID string, want causeWant) []map[string]any {
	var found []map[string]any
	for _, line := range lines {
		if line["log_id"] != logID || line["dependency"] != want.dependency || line["level"] == slog.LevelDebug.String() {
			continue
		}
		matches := true
		for name, value := range want.fields {
			matches = matches && line[name] == value
		}
		text, _ := line["error"].(string)
		if matches && strings.Contains(text, want.errorPart) {
			found = append(found, line)
		}
	}
	return found
}
