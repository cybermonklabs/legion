package main

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/githubappjwt"
	"github.com/sjawhar/envoy/internal/verify"
)

const (
	testOwner        = "o"
	testName         = "r"
	testPrefix       = "legion/T-1-"
	testBranch       = testPrefix + "a"
	testRef          = "refs/heads/" + testBranch
	testInstallation = 77
	testSecret       = "relay-secret"
	testVerdictAppID = "5341240"
	actionsAppID     = 15368
	// fakeToken is the installation token the tests' token command prints. It is made up.
	fakeToken = "fake-installation-token"
)

// tokenCommand writes a token release naming owner's installation with token, good for an hour,
// into a file of the test's own, and returns the shell text that prints it. The release holds
// another entry and another key, which the reader ignores.
func tokenCommand(t *testing.T, owner, token string) string {
	t.Helper()
	return releaseCommand(t, owner, token, time.Hour)
}

// releaseCommand is tokenCommand with a token that expires in expiresIn.
func releaseCommand(t *testing.T, owner, token string, expiresIn time.Duration) string {
	t.Helper()
	release := map[string]any{
		"installations": map[string]any{
			owner:   map[string]any{"installation_id": testInstallation, "token": token, "expires_at": time.Now().Add(expiresIn).UTC().Format(time.RFC3339)},
			"other": "an entry of another shape",
		},
		"minted_by": "a key the reader ignores",
	}
	encoded, err := json.Marshal(release)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "release.json")
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	return "cat '" + path + "'"
}

// fakeGitHub serves one repository's state through the REST routes the relay reads. Each answer
// carries an ETag of its body and GitHub's rate-limit headers, and a request naming the current
// ETag is answered 304, as GitHub answers a conditional request. A test changes the state between
// cycles. A request without the token is answered 401.
type fakeGitHub struct {
	mu          sync.Mutex
	state       repoState
	requests    int
	notModified int
	remaining   int
	// limitPath, when set, is a path answered 403 with GitHub's rate limit message.
	limitPath string
	// onPulls, when set, is called with the count of pull request lists served so far, before the
	// list is answered.
	onPulls     func(served int, state *repoState)
	pullsServed int
}

// repoState is the repository a fakeGitHub serves: the default branch's commit, the run's refs,
// the pull requests as GET /pulls/{n} answers them, and reviews, check suites and check runs.
type repoState struct {
	main    string
	refs    map[string]string
	pulls   []map[string]any
	reviews map[int][]map[string]any
	suites  map[string][]map[string]any
	runs    map[string][]map[string]any
}

func newFakeGitHub(t *testing.T) (*fakeGitHub, *httptest.Server) {
	t.Helper()
	g := &fakeGitHub{remaining: 4999, state: repoState{
		main:    "m0",
		refs:    map[string]string{},
		reviews: map[int][]map[string]any{},
		suites:  map[string][]map[string]any{},
		runs:    map[string][]map[string]any{},
	}}
	server := httptest.NewServer(g)
	t.Cleanup(server.Close)
	return g, server
}

// change edits the state under the lock.
func (g *fakeGitHub) change(edit func(*repoState)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	edit(&g.state)
}

// counts is the requests served and those answered 304.
func (g *fakeGitHub) counts() (requests, notModified int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.requests, g.notModified
}

func (g *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests++
	w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(g.remaining))
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
	if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+fakeToken {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
		return
	}
	if r.URL.Path == g.limitPath {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"API rate limit exceeded for installation ID 77."}`)
		return
	}
	answer, ok := g.answer(r.URL.Path)
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		return
	}
	body, err := json.Marshal(answer)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	sum := sha256.Sum256(body)
	etag := `W/"` + hex.EncodeToString(sum[:8]) + `"`
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		g.notModified++
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// answer is the answer to path, and whether the fake serves it.
func (g *fakeGitHub) answer(path string) (any, bool) {
	const repo = "/repos/" + testOwner + "/" + testName
	s := &g.state
	switch {
	case path == repo:
		return repositoryObject(), true
	case path == repo+"/pulls":
		g.pullsServed++
		if g.onPulls != nil {
			g.onPulls(g.pullsServed, s)
		}
		// The list form has no merged flag and no merged_by, as GitHub's has not.
		listed := []any{}
		for _, pull := range s.pulls {
			short := map[string]any{}
			for key, value := range pull {
				if key != "merged" && key != "merged_by" {
					short[key] = value
				}
			}
			listed = append(listed, short)
		}
		return listed, true
	case path == repo+"/git/matching-refs/heads/"+testPrefix:
		refs := []any{}
		for _, name := range slices.Sorted(maps.Keys(s.refs)) {
			refs = append(refs, map[string]any{"ref": name, "object": map[string]any{"sha": s.refs[name], "type": "commit"}})
		}
		return refs, true
	case path == repo+"/git/ref/heads/main":
		return map[string]any{"ref": "refs/heads/main", "object": map[string]any{"sha": s.main, "type": "commit"}}, true
	case strings.HasPrefix(path, repo+"/pulls/"):
		number, rest, _ := strings.Cut(strings.TrimPrefix(path, repo+"/pulls/"), "/")
		n, err := strconv.Atoi(number)
		pull := s.pull(n)
		if err != nil || pull == nil {
			return nil, false
		}
		switch rest {
		case "":
			return pull, true
		case "reviews":
			return listOrEmpty(s.reviews[n]), true
		}
	case strings.HasPrefix(path, repo+"/commits/"):
		sha, rest, _ := strings.Cut(strings.TrimPrefix(path, repo+"/commits/"), "/")
		switch rest {
		case "":
			return commitObject(sha), true
		case "check-suites":
			return map[string]any{"total_count": len(s.suites[sha]), "check_suites": listOrEmpty(s.suites[sha])}, true
		case "check-runs":
			return map[string]any{"total_count": len(s.runs[sha]), "check_runs": listOrEmpty(s.runs[sha])}, true
		}
	}
	return nil, false
}

// pull is the pull request numbered n, or nil.
func (s *repoState) pull(n int) map[string]any {
	for _, pull := range s.pulls {
		if pull["number"] == n {
			return pull
		}
	}
	return nil
}

func listOrEmpty(items []map[string]any) []map[string]any {
	if items == nil {
		return []map[string]any{}
	}
	return items
}

func repositoryObject() map[string]any {
	return map[string]any{
		"id":             1,
		"name":           testName,
		"full_name":      testOwner + "/" + testName,
		"owner":          map[string]any{"login": testOwner, "id": 2, "type": "User"},
		"default_branch": "main",
		"html_url":       "https://github.com/" + testOwner + "/" + testName,
		"private":        false,
	}
}

// pullObject is an open run pull request on testBranch at sha, as GET /pulls/{n} answers it.
func pullObject(number int, sha string) map[string]any {
	now := time.Now().UTC().Format(time.RFC3339)
	return map[string]any{
		"number":           number,
		"state":            "open",
		"draft":            false,
		"title":            "T-1: the run's work",
		"body":             "Work for T-1.",
		"html_url":         fmt.Sprintf("https://github.com/%s/%s/pull/%d", testOwner, testName, number),
		"user":             map[string]any{"login": "worker-bot[bot]", "id": 11, "type": "Bot"},
		"head":             map[string]any{"ref": testBranch, "sha": sha, "repo": map[string]any{"full_name": testOwner + "/" + testName}},
		"base":             map[string]any{"ref": "main"},
		"created_at":       now,
		"updated_at":       now,
		"closed_at":        nil,
		"merged_at":        nil,
		"merge_commit_sha": nil,
		"merged":           false,
		"merged_by":        nil,
	}
}

// commitObject is the commit sha as GET /commits/{sha} answers it: its author a GitHub account,
// its committer web-flow.
func commitObject(sha string) map[string]any {
	date := time.Now().UTC().Format(time.RFC3339)
	return map[string]any{
		"sha":      sha,
		"html_url": "https://github.com/" + testOwner + "/" + testName + "/commit/" + sha,
		"commit": map[string]any{
			"message":   "Change " + sha,
			"tree":      map[string]any{"sha": "tree-" + sha},
			"author":    map[string]any{"name": "Pusher", "email": "pusher@example.invalid", "date": date},
			"committer": map[string]any{"name": "GitHub", "email": "noreply@example.invalid", "date": date},
		},
		"author":    map[string]any{"login": "pusher-bot[bot]", "id": 31, "type": "Bot"},
		"committer": map[string]any{"login": "web-flow", "id": 32, "type": "User"},
	}
}

// suiteObject is a GitHub Actions check suite of pull request 7's head, as the REST list answers it.
func suiteObject(id int, sha, status string) map[string]any {
	return map[string]any{
		"id":                      id,
		"head_branch":             testBranch,
		"head_sha":                sha,
		"status":                  status,
		"conclusion":              "success",
		"app":                     map[string]any{"id": actionsAppID, "slug": "github-actions"},
		"pull_requests":           []any{map[string]any{"number": 7}},
		"updated_at":              time.Now().UTC().Format(time.RFC3339),
		"latest_check_runs_count": 1,
	}
}

// runObject is a check run of suite, as the REST list answers it: its check_suite is {id} alone.
func runObject(id, suite int, sha, status string) map[string]any {
	now := time.Now().UTC().Format(time.RFC3339)
	return map[string]any{
		"id":            id,
		"name":          "test",
		"head_sha":      sha,
		"status":        status,
		"conclusion":    "success",
		"html_url":      fmt.Sprintf("https://github.com/%s/%s/runs/%d", testOwner, testName, id),
		"details_url":   fmt.Sprintf("https://github.com/%s/%s/actions/runs/5/job/%d", testOwner, testName, id),
		"started_at":    now,
		"completed_at":  now,
		"app":           map[string]any{"id": actionsAppID, "slug": "github-actions"},
		"check_suite":   map[string]any{"id": suite},
		"pull_requests": []any{map[string]any{"number": 7}},
	}
}

// reviewObject is a review of pull request 7's head, as the REST list answers it.
func reviewObject(id int, state string) map[string]any {
	return map[string]any{
		"id":           id,
		"user":         map[string]any{"login": "reviewer", "id": 41, "type": "User"},
		"body":         "Looks right.",
		"state":        state,
		"html_url":     fmt.Sprintf("https://github.com/%s/%s/pull/7#pullrequestreview-%d", testOwner, testName, id),
		"commit_id":    "h2",
		"submitted_at": time.Now().UTC().Format(time.RFC3339),
	}
}

// hookSink stands in for the listener's GitHub webhook route
// (packages/envoy/internal/webhook/github.go): it refuses a body its secret does not verify with
// 401, as the route does (verify.Github), answers status to a body it takes (200 when zero), and
// feeds each body it takes to what the route feeds it to: GithubCIObservations, then
// GithubEnvelopes for a body with no CI observation, each envelope validated. It records the
// delivery id of every signed post, whatever it answered.
type hookSink struct {
	secret string
	status int
	mu     sync.Mutex
	posts  int
	ids    []string
	got    []hook
}

// hook is one delivery the sink took.
type hook struct {
	header       http.Header
	event        string
	action       string
	body         map[string]any
	envelopes    []contracts.Envelope
	observations []contracts.CIObservation
	invalid      []string
}

func (s *hookSink) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.posts++
	raw, err := io.ReadAll(r.Body)
	if err != nil || !verify.Github(s.secret, raw, r.Header.Get("X-Hub-Signature-256")) {
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	s.ids = append(s.ids, r.Header.Get("X-GitHub-Delivery"))
	if s.status != 0 {
		w.WriteHeader(s.status)
		return
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	event := r.Header.Get("X-GitHub-Event")
	got := hook{header: r.Header.Clone(), event: event, body: body}
	got.action, _ = body["action"].(string)
	got.observations = contracts.GithubCIObservations(event, body, testVerdictAppID)
	if len(got.observations) == 0 {
		got.envelopes = contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
			Event:    event,
			Delivery: r.Header.Get("X-GitHub-Delivery"),
			Body:     body,
			EventID:  "event-id",
			TraceID:  "trace-id",
		}, "@legion")
		for _, envelope := range got.envelopes {
			if err := envelope.Validate(); err != nil {
				got.invalid = append(got.invalid, err.Error())
			}
		}
	}
	s.got = append(s.got, got)
	w.WriteHeader(http.StatusOK)
}

// take is the deliveries the sink took since the last take.
func (s *hookSink) take() []hook {
	s.mu.Lock()
	defer s.mu.Unlock()
	got := s.got
	s.got = nil
	return got
}

// postCount is every post the sink answered, refused ones included.
func (s *hookSink) postCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.posts
}

// answer makes the sink answer status to every signed post from now on (200 when zero).
func (s *hookSink) answer(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = status
}

// takeIDs is the delivery ids of the signed posts since the last takeIDs, in the order posted.
func (s *hookSink) takeIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := s.ids
	s.ids = nil
	return ids
}

// newTestRelay is a relay of o/r reading api and posting to listener, logging to a file of the
// test's own, whose path it returns too.
func newTestRelay(t *testing.T, api, listener string) (*relay, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := relayConfig{
		owner:        testOwner,
		name:         testName,
		headPrefix:   testPrefix,
		listener:     listener,
		secret:       testSecret,
		tokens:       newTokenSource(tokenCommand(t, testOwner, fakeToken), testOwner, io.Discard),
		interval:     time.Millisecond,
		api:          api,
		targetID:     "4242",
		logPath:      filepath.Join(dir, "relay.log"),
		bodies:       filepath.Join(dir, "bodies"),
		minRemaining: 2000,
	}
	r, err := newRelay(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.retryDelay = time.Millisecond
	t.Cleanup(r.close)
	return r, cfg.logPath
}

// entriesOf is the lines of the relay's log of kind.
func entriesOf(t *testing.T, path, kind string) []map[string]any {
	t.Helper()
	var entries []map[string]any
	for _, line := range logLines(t, path) {
		if line["kind"] == kind {
			entries = append(entries, line)
		}
	}
	return entries
}

// logLines is every line of a JSON-lines log.
func logLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("the log line %q is no JSON object: %v", line, err)
		}
		lines = append(lines, entry)
	}
	return lines
}

// kinds names each delivery event/action, in the order taken.
func kinds(got []hook) []string {
	names := make([]string, len(got))
	for i, h := range got {
		names[i] = h.event + "/" + h.action
	}
	return names
}

// onlyPayload is the payload of the one envelope h produced.
func onlyPayload(t *testing.T, h hook) map[string]string {
	t.Helper()
	if len(h.envelopes) != 1 {
		t.Fatalf("the %s/%s delivery produced %d envelopes, want 1", h.event, h.action, len(h.envelopes))
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(h.envelopes[0].Payload), &payload); err != nil {
		t.Fatalf("the %s/%s envelope's payload %q: %v", h.event, h.action, h.envelopes[0].Payload, err)
	}
	return payload
}

// deliveryID is the form of GitHub's X-GitHub-Delivery: a UUID version 4.
var deliveryID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// checkDeliveries checks what every delivery carries: GitHub's headers, the repository, a sender
// and the release's installation, and envelopes the listener's validation takes.
func checkDeliveries(t *testing.T, step string, got []hook) {
	t.Helper()
	for _, h := range got {
		header := h.header
		if !deliveryID.MatchString(header.Get("X-GitHub-Delivery")) {
			t.Errorf("%s: %s/%s X-GitHub-Delivery %q is no UUID v4", step, h.event, h.action, header.Get("X-GitHub-Delivery"))
		}
		if header.Get("Content-Type") != "application/json" || header.Get("User-Agent") != "GitHub-Hookshot/githubrelay" ||
			header.Get("X-GitHub-Hook-ID") != "0" || header.Get("X-GitHub-Hook-Installation-Target-Type") != "integration" ||
			header.Get("X-GitHub-Hook-Installation-Target-ID") != "4242" {
			t.Errorf("%s: %s/%s headers %v, want GitHub's webhook headers", step, h.event, h.action, header)
		}
		if id, _ := integer(h.body, "installation", "id"); id != testInstallation {
			t.Errorf("%s: %s/%s installation.id %d, want %d", step, h.event, h.action, id, testInstallation)
		}
		if str(h.body, "repository", "full_name") != testOwner+"/"+testName || str(h.body, "sender", "login") == "" {
			t.Errorf("%s: %s/%s repository %v sender %v, want o/r and a sender", step, h.event, h.action, h.body["repository"], h.body["sender"])
		}
		if len(h.invalid) > 0 {
			t.Errorf("%s: %s/%s envelopes fail validation: %v", step, h.event, h.action, h.invalid)
		}
	}
}

// setPull edits pull request n of s.
func setPull(s *repoState, n int, edit func(pull map[string]any)) {
	edit(s.pull(n))
}

// The relay turns each change of the repository into the delivery GitHub sends for it, and each
// delivery is one the listener's route takes and maps as production's does: after a baseline that
// delivers nothing, a pull request opening is a pr envelope opened, its head moving a synchronize
// whose sender is the push's, a completed suite and its run CI observations, a review a review
// envelope, and a merge a pr envelope whose summary says merged.
func TestRelayDeliversEachChangeAsGitHubsWebhook(t *testing.T) {
	github, api := newFakeGitHub(t)
	sink := &hookSink{secret: testSecret}
	hooks := httptest.NewServer(sink)
	t.Cleanup(hooks.Close)
	r, logPath := newTestRelay(t, api.URL, hooks.URL)
	github.change(func(s *repoState) {
		other := pullObject(3, "x1")
		other["head"] = map[string]any{"ref": "feature/other", "sha": "x1", "repo": map[string]any{"full_name": testOwner + "/" + testName}}
		s.pulls = []map[string]any{other}
	})
	ctx := t.Context()

	r.cycle(ctx)
	if got := sink.take(); len(got) != 0 {
		t.Fatalf("the baseline delivered %v, want nothing", kinds(got))
	}
	if baselines := entriesOf(t, logPath, "baseline"); len(baselines) != 1 {
		t.Fatalf("the log holds %d baseline lines, want 1", len(baselines))
	}
	r.cycle(ctx)
	if got := sink.take(); len(got) != 0 {
		t.Fatalf("a cycle over an unchanged repository delivered %v, want nothing", kinds(got))
	}
	if _, notModified := github.counts(); notModified == 0 {
		t.Fatal("no read of the unchanged repository was answered 304: the relay sent no If-None-Match")
	}

	for _, step := range []struct {
		name  string
		edit  func(s *repoState)
		want  []string
		check func(t *testing.T, got []hook)
	}{
		{
			name: "a run pull request opens",
			edit: func(s *repoState) {
				s.refs[testRef] = "h1"
				s.pulls = append(s.pulls, pullObject(7, "h1"))
			},
			want: []string{"push/", "pull_request/opened"},
			check: func(t *testing.T, got []hook) {
				if got[0].body["created"] != true || got[0].body["before"] != zeroSHA || got[0].body["after"] != "h1" || got[0].body["ref"] != testRef {
					t.Errorf("the push %v, want the creation of %s at h1", got[0].body, testRef)
				}
				payload := onlyPayload(t, got[1])
				if payload["kind"] != "pr" || payload["action"] != "opened" || payload["number"] != "7" || payload["head_sha"] != "h1" ||
					payload["head_ref"] != testBranch || payload["head_repo"] != testOwner+"/"+testName || payload["state"] != "open" {
					t.Errorf("the opened payload %v, want pull request 7 opened at h1", payload)
				}
				if topic := got[1].envelopes[0].Topic; !strings.HasSuffix(topic, ".pr.7") {
					t.Errorf("the opened envelope's topic %q, want pull request 7's", topic)
				}
			},
		},
		{
			name: "its head moves",
			edit: func(s *repoState) {
				s.refs[testRef] = "h2"
				setPull(s, 7, func(pull map[string]any) { pull["head"].(map[string]any)["sha"] = "h2" })
			},
			want: []string{"push/", "pull_request/synchronize"},
			check: func(t *testing.T, got []hook) {
				push := onlyPayload(t, got[0])
				if push["kind"] != "push" || push["before"] != "h1" || push["after"] != "h2" || push["pusher"] != "pusher-bot[bot]" {
					t.Errorf("the push payload %v, want h1 to h2 by the head commit's author", push)
				}
				payload := onlyPayload(t, got[1])
				if payload["action"] != "synchronize" || payload["before"] != "h1" || payload["head_sha"] != "h2" {
					t.Errorf("the synchronize payload %v, want h1 to h2", payload)
				}
				if payload["sender"] == "" || payload["sender"] != push["sender"] {
					t.Errorf("the synchronize's sender %q and the push's %q differ: the daemon pairs the two by it", payload["sender"], push["sender"])
				}
			},
		},
		{
			name: "its check suite and check run complete",
			edit: func(s *repoState) {
				s.suites["h2"] = []map[string]any{suiteObject(900, "h2", "completed")}
				s.runs["h2"] = []map[string]any{runObject(901, 900, "h2", "completed")}
			},
			want: []string{"check_run/created", "check_run/completed", "check_suite/completed"},
			check: func(t *testing.T, got []hook) {
				for _, h := range got[:2] {
					if len(h.observations) != 1 {
						t.Fatalf("the check_run/%s delivery produced %d CI observations, want 1", h.action, len(h.observations))
					}
					o := h.observations[0]
					if o.CheckName != "test" || o.CheckRunID != 901 || o.SHA != "h2" || o.Number != "7" || o.Status != "completed" || o.AppID != "15368" {
						t.Errorf("the check_run/%s observation %+v, want run 901 of pull request 7 completed", h.action, o)
					}
					if str(h.body, "check_run", "check_suite", "head_branch") != testBranch {
						t.Errorf("the check_run/%s body's check_suite %v, want the full suite", h.action, h.body["check_run"].(map[string]any)["check_suite"])
					}
					if str(h.body, "sender", "login") != "github-actions[bot]" {
						t.Errorf("the check_run/%s sender %v, want the App's bot", h.action, h.body["sender"])
					}
				}
				if len(got[2].observations) != 1 {
					t.Fatalf("the check_suite delivery produced %d CI observations, want 1", len(got[2].observations))
				}
				if o := got[2].observations[0]; o.CheckName != "" || o.SuiteID != "900" || o.AppID != "15368" || o.Status != "completed" || o.Number != "7" || o.SHA != "h2" {
					t.Errorf("the check_suite observation %+v, want suite 900 of pull request 7 completed", o)
				}
			},
		},
		{
			name: "a review is submitted, and another is pending",
			edit: func(s *repoState) {
				s.reviews[7] = []map[string]any{reviewObject(1001, "APPROVED"), reviewObject(1002, "PENDING")}
			},
			want: []string{"pull_request_review/submitted"},
			check: func(t *testing.T, got []hook) {
				payload := onlyPayload(t, got[0])
				if payload["kind"] != "review" || payload["action"] != "submitted" || payload["state"] != "approved" || payload["review_id"] != "1001" ||
					payload["author"] != "reviewer" || payload["commit_id"] != "h2" || payload["head_sha"] != "h2" || payload["number"] != "7" {
					t.Errorf("the review payload %v, want review 1001 approving h2", payload)
				}
				if topic := got[0].envelopes[0].Topic; !strings.HasSuffix(topic, ".pr.7.review") {
					t.Errorf("the review envelope's topic %q, want pull request 7's review topic", topic)
				}
			},
		},
		{
			name: "it is merged and its branch deleted",
			edit: func(s *repoState) {
				now := time.Now().UTC().Format(time.RFC3339)
				setPull(s, 7, func(pull map[string]any) {
					pull["state"], pull["merged"], pull["merged_at"], pull["closed_at"] = "closed", true, now, now
					pull["merged_by"] = map[string]any{"login": "merger", "id": 51, "type": "User"}
					pull["merge_commit_sha"] = "m1"
				})
				s.main = "m1"
				delete(s.refs, testRef)
			},
			want: []string{"push/", "push/", "pull_request/closed"},
			check: func(t *testing.T, got []hook) {
				if got[0].body["ref"] != "refs/heads/main" || got[0].body["before"] != "m0" || got[0].body["after"] != "m1" {
					t.Errorf("the first push %v, want main from m0 to m1", got[0].body)
				}
				if got[1].body["ref"] != testRef || got[1].body["deleted"] != true || got[1].body["before"] != "h2" || got[1].body["after"] != zeroSHA {
					t.Errorf("the second push %v, want the deletion of %s", got[1].body, testRef)
				}
				envelope := got[2].envelopes
				payload := onlyPayload(t, got[2])
				if !strings.Contains(envelope[0].PayloadSummary, "pr merged") || payload["merged"] != "true" || payload["merged_by"] != "merger" ||
					payload["merge_commit_sha"] != "m1" || payload["state"] != "closed" {
					t.Errorf("the closed envelope %q with payload %v, want pull request 7 merged by merger", envelope[0].PayloadSummary, payload)
				}
				if str(got[2].body, "sender", "login") != "merger" {
					t.Errorf("the closed delivery's sender %v, want who merged it", got[2].body["sender"])
				}
			},
		},
	} {
		github.change(step.edit)
		r.cycle(ctx)
		got := sink.take()
		if !slices.Equal(kinds(got), step.want) {
			t.Fatalf("%s: the relay delivered %v, want %v", step.name, kinds(got), step.want)
		}
		checkDeliveries(t, step.name, got)
		step.check(t, got)
	}
	if posts := sink.postCount(); posts != len(entriesOf(t, logPath, "delivery")) {
		t.Errorf("the listener was posted %d times, and the log holds %d delivery lines: each delivery is posted once and logged once", posts, len(entriesOf(t, logPath, "delivery")))
	}
	for _, line := range entriesOf(t, logPath, "delivery") {
		if line["status"] != float64(http.StatusOK) || line["attempts"] != float64(1) || line["error"] != nil {
			t.Errorf("the delivery line %v, want status 200 in one attempt", line)
		}
	}
}

// A delivery the listener refuses is logged once, with its final status and attempts: a 401 (the
// listener holds another secret) after one attempt, since another post cannot change it, and any
// other refusal after hookAttempts. The next cycle posts the second kind again, once each, and the
// first never.
func TestRelayLogsEachDeliveryOnceWithItsAttempts(t *testing.T) {
	for _, tc := range []struct {
		name         string
		sink         *hookSink
		wantStatus   int
		wantAttempts int
		wantReposted int
	}{
		{name: "a listener holding another secret", sink: &hookSink{secret: "another-secret"}, wantStatus: http.StatusUnauthorized, wantAttempts: 1, wantReposted: 0},
		{name: "a listener that fails", sink: &hookSink{secret: testSecret, status: http.StatusServiceUnavailable}, wantStatus: http.StatusServiceUnavailable, wantAttempts: hookAttempts, wantReposted: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github, api := newFakeGitHub(t)
			hooks := httptest.NewServer(tc.sink)
			t.Cleanup(hooks.Close)
			r, logPath := newTestRelay(t, api.URL, hooks.URL)
			r.cycle(t.Context())
			github.change(func(s *repoState) {
				s.refs[testRef] = "h1"
				s.pulls = []map[string]any{pullObject(7, "h1")}
			})
			r.cycle(t.Context())
			deliveries := entriesOf(t, logPath, "delivery")
			if len(deliveries) != 2 {
				t.Fatalf("the log holds %d delivery lines, want 2 (the push and the opened)", len(deliveries))
			}
			for _, line := range deliveries {
				if line["status"] != float64(tc.wantStatus) || line["attempts"] != float64(tc.wantAttempts) || line["error"] == nil || line["retry"] != nil {
					t.Errorf("the delivery line %v, want status %d after %d attempts, with its error", line, tc.wantStatus, tc.wantAttempts)
				}
			}
			posts := tc.sink.postCount()
			if posts != 2*tc.wantAttempts {
				t.Errorf("the listener was posted %d times, want %d", posts, 2*tc.wantAttempts)
			}
			r.cycle(t.Context())
			if reposted := tc.sink.postCount() - posts; reposted != tc.wantReposted {
				t.Errorf("the next cycle posted %d deliveries again, want %d", reposted, tc.wantReposted)
			}
		})
	}
}

// A delivery the listener did not take is posted again, under its own delivery id and ahead of
// the cycle's new deliveries, at the start of each later cycle until the listener takes it; the log
// shows it failed, then delivered on a retry.
func TestRelayPostsADeliveryTheListenerDidNotTakeInTheNextCycle(t *testing.T) {
	github, api := newFakeGitHub(t)
	sink := &hookSink{secret: testSecret}
	hooks := httptest.NewServer(sink)
	t.Cleanup(hooks.Close)
	r, logPath := newTestRelay(t, api.URL, hooks.URL)
	r.cycle(t.Context())

	sink.answer(http.StatusServiceUnavailable)
	github.change(func(s *repoState) {
		s.refs[testRef] = "h1"
		s.pulls = []map[string]any{pullObject(7, "h1")}
	})
	r.cycle(t.Context())
	failed := slices.Compact(sink.takeIDs())
	if len(failed) != 2 {
		t.Fatalf("the failing listener was posted the deliveries %v, want the push's and the opened's, each %d times", failed, hookAttempts)
	}

	sink.answer(0)
	github.change(func(s *repoState) {
		s.refs[testRef] = "h2"
		setPull(s, 7, func(pull map[string]any) { pull["head"].(map[string]any)["sha"] = "h2" })
	})
	r.cycle(t.Context())
	ids := sink.takeIDs()
	if len(ids) != 4 || !slices.Equal(ids[:2], failed) {
		t.Fatalf("the next cycle posted the deliveries %v, want %v again first, then that cycle's push and synchronize", ids, failed)
	}
	if got := kinds(sink.take()); !slices.Equal(got, []string{"push/", "pull_request/opened", "push/", "pull_request/synchronize"}) {
		t.Errorf("the listener took %v, want the queued push and opened, then the new push and synchronize", got)
	}
	lines := entriesOf(t, logPath, "delivery")
	for _, id := range failed {
		var seen []string
		for _, line := range lines {
			if line["delivery"] != id {
				continue
			}
			switch {
			case line["status"] == float64(http.StatusServiceUnavailable) && line["attempts"] == float64(hookAttempts) && line["retry"] == nil:
				seen = append(seen, "failed")
			case line["status"] == float64(http.StatusOK) && line["attempts"] == float64(1) && line["retry"] == true && line["error"] == nil:
				seen = append(seen, "delivered on a retry")
			default:
				seen = append(seen, fmt.Sprint(line))
			}
		}
		if !slices.Equal(seen, []string{"failed", "delivered on a retry"}) {
			t.Errorf("the log of delivery %s shows %v, want it failed, then delivered on a retry", id, seen)
		}
	}

	r.cycle(t.Context())
	if ids := sink.takeIDs(); len(ids) != 0 {
		t.Errorf("a cycle after the queue drained posted %v, want nothing", ids)
	}
}

// At the rate limit the relay reads nothing more until the budget resets: an answer showing fewer
// requests left than --min-remaining, and a 403 that names the rate limit, which is never read as
// data (an empty list of refs would deliver the deletion of the run's branch).
func TestRelayReadsNothingMoreAtTheRateLimit(t *testing.T) {
	for _, tc := range []struct {
		name          string
		limit         func(g *fakeGitHub)
		wantReads     int
		wantRemaining float64
	}{
		{name: "an answer below --min-remaining", limit: func(g *fakeGitHub) { g.remaining = 10 }, wantReads: 1, wantRemaining: 10},
		{
			name: "a 403 that names the rate limit",
			limit: func(g *fakeGitHub) {
				g.limitPath = "/repos/" + testOwner + "/" + testName + "/git/matching-refs/heads/" + testPrefix
			},
			wantReads:     2,
			wantRemaining: 4999,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github, api := newFakeGitHub(t)
			sink := &hookSink{secret: testSecret}
			hooks := httptest.NewServer(sink)
			t.Cleanup(hooks.Close)
			github.change(func(s *repoState) { s.refs[testRef] = "h1" })
			r, logPath := newTestRelay(t, api.URL, hooks.URL)
			r.cycle(t.Context())
			if baselines := entriesOf(t, logPath, "baseline"); len(baselines) != 1 {
				t.Fatalf("the log holds %d baseline lines, want 1", len(baselines))
			}
			github.mu.Lock()
			tc.limit(github)
			github.mu.Unlock()
			before, _ := github.counts()
			r.cycle(t.Context())
			limited, _ := github.counts()
			r.cycle(t.Context())
			after, _ := github.counts()
			if limited-before != tc.wantReads {
				t.Errorf("the cycle that met the limit made %d reads, want %d: none after the answer that met it", limited-before, tc.wantReads)
			}
			if after != limited {
				t.Errorf("the next cycle made %d reads, want none before the reset", after-limited)
			}
			if got := sink.take(); len(got) != 0 {
				t.Errorf("the relay delivered %v, want nothing", kinds(got))
			}
			limits := entriesOf(t, logPath, "rate_limit")
			if len(limits) != 1 || limits[0]["remaining"] != tc.wantRemaining || limits[0]["reset"] == nil {
				t.Errorf("the rate_limit lines %v, want one with remaining %v and the reset", limits, tc.wantRemaining)
			}
		})
	}
}

// `githubrelay relay --once` runs the baseline and one cycle, posts that cycle's deliveries, writes
// each body to --bodies, and ends with no error; its log never holds the token.
func TestRelayOnceRunsTheBaselineAndOneCycle(t *testing.T) {
	github, api := newFakeGitHub(t)
	github.mu.Lock()
	github.onPulls = func(served int, s *repoState) {
		if served == 2 {
			s.refs[testRef] = "h1"
			s.pulls = []map[string]any{pullObject(7, "h1")}
		}
	}
	github.mu.Unlock()
	sink := &hookSink{secret: testSecret}
	hooks := httptest.NewServer(sink)
	t.Cleanup(hooks.Close)
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "secret")
	if err := os.WriteFile(secretFile, []byte(testSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logPath, bodies := filepath.Join(dir, "relay.log"), filepath.Join(dir, "bodies")
	err := run(t.Context(), []string{
		"relay", "--repo", testOwner + "/" + testName, "--head-prefix", testPrefix,
		"--listener", hooks.URL + "/webhook/github", "--secret-file", secretFile,
		"--token-command", tokenCommand(t, testOwner, fakeToken), "--interval", "10ms", "--api", api.URL,
		"--target-id", "4242", "--log", logPath, "--bodies", bodies, "--once",
	}, io.Discard)
	if err != nil {
		t.Fatalf("relay --once: %v", err)
	}
	got := sink.take()
	if want := []string{"push/", "pull_request/opened"}; !slices.Equal(kinds(got), want) {
		t.Fatalf("relay --once delivered %v, want %v", kinds(got), want)
	}
	checkDeliveries(t, "relay --once", got)
	files, err := os.ReadDir(bodies)
	if err != nil {
		t.Fatal(err)
	}
	named := regexp.MustCompile(`^\d{6}-(push-|pull_request-opened)-[0-9a-f-]{36}\.json$`)
	if len(files) != 2 {
		t.Errorf("--bodies holds %d files, want 2", len(files))
	}
	for _, file := range files {
		if !named.MatchString(file.Name()) {
			t.Errorf("the body file %q is not named <seq>-<event>-<action>-<delivery>.json", file.Name())
		}
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), fakeToken) {
		t.Error("the relay's log holds the token")
	}
	if tokens := entriesOf(t, logPath, "token"); len(tokens) != 1 || tokens[0]["object"] != "installation 77" {
		t.Errorf("the token lines %v, want one naming installation 77", tokens)
	}
}

// The relay ends with no error when its context ends, as SIGINT and SIGTERM end it.
func TestRelayEndsWithoutErrorWhenItsContextEnds(t *testing.T) {
	_, api := newFakeGitHub(t)
	hooks := httptest.NewServer(&hookSink{secret: testSecret})
	t.Cleanup(hooks.Close)
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "secret")
	if err := os.WriteFile(secretFile, []byte(testSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	err := run(ctx, []string{
		"relay", "--repo", testOwner + "/" + testName, "--head-prefix", testPrefix, "--listener", hooks.URL,
		"--secret-file", secretFile, "--token-command", tokenCommand(t, testOwner, fakeToken), "--interval", "10ms",
		"--api", api.URL, "--log", filepath.Join(dir, "relay.log"),
	}, io.Discard)
	if err != nil {
		t.Fatalf("relay ended with %v, want no error", err)
	}
}

// The front answers the App routes as the githubapp client reads them, for the run's App JWT alone,
// minting the token command's token with the permissions asked for; refuses every other caller of
// them 401 before it runs the token command; forwards reads to GitHub with their Authorization
// unchanged; and refuses every write, which never reaches GitHub.
func TestFrontAnswersTheAppAndForwardsOnlyReads(t *testing.T) {
	appPermissions := map[string]string{"actions": "read", "checks": "write", "contents": "read", "metadata": "read", "pull_requests": "write"}
	var mu sync.Mutex
	var reached []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/apps/legion-smoke" {
			if r.Header.Get("Authorization") != "" {
				t.Errorf("the App read carries an Authorization header")
			}
			writeJSON(w, http.StatusOK, map[string]any{"id": 5, "slug": "legion-smoke", "permissions": appPermissions})
			return
		}
		mu.Lock()
		reached = append(reached, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("X-RateLimit-Remaining", "4321")
		switch r.URL.Path {
		case "/repos/o/r/pulls":
			w.Header().Set("Link", `<http://`+r.Host+`/repositories/1/pulls?page=2>; rel="next"`)
			writeJSON(w, http.StatusOK, []any{})
		case "/graphql":
			writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"viewer": map[string]any{"login": "worker-bot[bot]"}}})
		default:
			writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		}
	}))
	t.Cleanup(upstream.Close)
	reachedCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(reached)
	}

	appKey, otherKey := appKeys(t)
	now := time.Now()
	appAuth := appJWT(t, appKey, now)
	otherAuth := appJWT(t, otherKey, now)
	expiredAuth := appJWT(t, appKey, now.Add(-20*time.Minute))
	futureAuth := appJWT(t, appKey, now.Add(5*time.Minute))

	dir := t.TempDir()
	portFile, logPath, runs := filepath.Join(dir, "port"), filepath.Join(dir, "front.log"), filepath.Join(dir, "runs")
	// The token has five minutes left, less than tokenRefreshMargin, so every route that takes the
	// installation runs the command, and the runs file counts them.
	tokenRuns := func() int {
		raw, _ := os.ReadFile(runs)
		return strings.Count(string(raw), "run\n")
	}
	args := []string{
		"front", "--port-file", portFile, "--repo", testOwner + "/" + testName,
		"--token-command", "echo run >> '" + runs + "'; " + releaseCommand(t, testOwner, fakeToken, 5*time.Minute),
		"--app-id", "5", "--app-slug", "legion-smoke", "--app-key", writeKey(t, appKey, true),
		"--upstream", upstream.URL, "--log", logPath,
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, args, io.Discard) }()
	base := "http://127.0.0.1:" + waitForPort(t, portFile, done)

	for _, tc := range []struct {
		name          string
		method        string
		path          string
		authorization string
		body          string
		wantStatus    int
		wantForwarded bool
		wantTokenRun  bool
		check         func(t *testing.T, header http.Header, body []byte)
	}{
		{
			name:          "the App",
			method:        http.MethodGet,
			path:          "/app",
			authorization: appAuth,
			wantStatus:    http.StatusOK,
			check: func(t *testing.T, _ http.Header, body []byte) {
				var app struct {
					ID   int64  `json:"id"`
					Slug string `json:"slug"`
				}
				if err := json.Unmarshal(body, &app); err != nil || app.ID != 5 || app.Slug != "legion-smoke" {
					t.Errorf("GET /app answered %s, want App 5 legion-smoke", body)
				}
			},
		},
		{
			name:          "a token mint asking for reads",
			method:        http.MethodPost,
			path:          "/app/installations/77/access_tokens",
			authorization: appAuth,
			body:          `{"permissions":{"contents":"read","pull_requests":"read"}}`,
			wantStatus:    http.StatusCreated,
			wantTokenRun:  true,
			check: func(t *testing.T, _ http.Header, body []byte) {
				checkMint(t, body, map[string]string{"contents": "read", "pull_requests": "read"})
			},
		},
		{
			name:          "a token mint asking for nothing",
			method:        http.MethodPost,
			path:          "/app/installations/77/access_tokens",
			authorization: appAuth,
			wantStatus:    http.StatusCreated,
			wantTokenRun:  true,
			check: func(t *testing.T, _ http.Header, body []byte) {
				checkMint(t, body, appPermissions)
			},
		},
		{name: "a token mint of another installation", method: http.MethodPost, path: "/app/installations/78/access_tokens", authorization: appAuth, wantStatus: http.StatusNotFound, wantTokenRun: true},
		{name: "a token mint with no Authorization", method: http.MethodPost, path: "/app/installations/77/access_tokens", wantStatus: http.StatusUnauthorized},
		{name: "a token mint with a JWT another key signed", method: http.MethodPost, path: "/app/installations/77/access_tokens", authorization: otherAuth, wantStatus: http.StatusUnauthorized},
		{name: "a token mint with an expired JWT", method: http.MethodPost, path: "/app/installations/77/access_tokens", authorization: expiredAuth, wantStatus: http.StatusUnauthorized},
		{name: "a grant read with a JWT issued in the future", method: http.MethodGet, path: "/app/installations/77", authorization: futureAuth, wantStatus: http.StatusUnauthorized},
		{name: "the installations with an installation token", method: http.MethodGet, path: "/app/installations", authorization: "token ghs-forwarded", wantStatus: http.StatusUnauthorized},
		{
			name:          "the installations",
			method:        http.MethodGet,
			path:          "/app/installations?per_page=100&page=1",
			authorization: appAuth,
			wantStatus:    http.StatusOK,
			wantTokenRun:  true,
			check: func(t *testing.T, _ http.Header, body []byte) {
				var installations []struct {
					ID      int64             `json:"id"`
					AppID   int64             `json:"app_id"`
					Account map[string]any    `json:"account"`
					Granted map[string]string `json:"permissions"`
				}
				if err := json.Unmarshal(body, &installations); err != nil || len(installations) != 1 || installations[0].ID != testInstallation ||
					installations[0].AppID != 5 || installations[0].Account["login"] != testOwner || !maps.Equal(installations[0].Granted, appPermissions) {
					t.Errorf("GET /app/installations answered %s, want installation 77 of o with the App's permissions", body)
				}
			},
		},
		{
			name:          "the installations past the first page",
			method:        http.MethodGet,
			path:          "/app/installations?per_page=100&page=2",
			authorization: appAuth,
			wantStatus:    http.StatusOK,
			wantTokenRun:  true,
			check: func(t *testing.T, _ http.Header, body []byte) {
				if strings.TrimSpace(string(body)) != "[]" {
					t.Errorf("the second page answered %s, want none", body)
				}
			},
		},
		{name: "the installation's grant", method: http.MethodGet, path: "/app/installations/77", authorization: appAuth, wantStatus: http.StatusOK, wantTokenRun: true},
		{name: "the repository's installation", method: http.MethodGet, path: "/repos/o/r/installation", authorization: appAuth, wantStatus: http.StatusOK, wantTokenRun: true},
		{name: "another owner's repository", method: http.MethodGet, path: "/repos/someone/r/installation", authorization: appAuth, wantStatus: http.StatusNotFound},
		{
			name:          "the App webhook's deliveries",
			method:        http.MethodGet,
			path:          "/app/hook/deliveries?per_page=100",
			authorization: appAuth,
			wantStatus:    http.StatusOK,
			check: func(t *testing.T, _ http.Header, body []byte) {
				if strings.TrimSpace(string(body)) != "[]" {
					t.Errorf("GET /app/hook/deliveries answered %s, want none", body)
				}
			},
		},
		{
			name:          "a read",
			method:        http.MethodGet,
			path:          "/repos/o/r/pulls?state=open",
			authorization: "token ghs-forwarded",
			wantStatus:    http.StatusOK,
			wantForwarded: true,
			check: func(t *testing.T, header http.Header, _ []byte) {
				mu.Lock()
				last := reached[len(reached)-1]
				mu.Unlock()
				if last != "GET /repos/o/r/pulls?state=open token ghs-forwarded" {
					t.Errorf("GitHub received %q, want the read with its Authorization unchanged", last)
				}
				if link := header.Get("Link"); link != `<`+base+`/repositories/1/pulls?page=2>; rel="next"` {
					t.Errorf("the Link header %q, want GitHub's origin rewritten to the front's", link)
				}
			},
		},
		{
			name:          "a GraphQL query",
			method:        http.MethodPost,
			path:          "/graphql",
			authorization: "bearer ghs-forwarded",
			body:          `{"query":"query($owner: String!) { repository(owner: $owner, name: \"r\") { id } }","variables":{"owner":"o"}}`,
			wantStatus:    http.StatusOK,
			wantForwarded: true,
		},
		{name: "a write", method: http.MethodPatch, path: "/repos/o/r/pulls/1", authorization: "token ghs-forwarded", body: `{"state":"closed"}`, wantStatus: http.StatusForbidden},
		{
			name:          "a GraphQL mutation",
			method:        http.MethodPost,
			path:          "/graphql",
			authorization: "bearer ghs-forwarded",
			body:          `{"query":"mutation { closePullRequest(input: {pullRequestId: \"x\"}) { clientMutationId } }"}`,
			wantStatus:    http.StatusForbidden,
		},
		{name: "a POST to a REST route", method: http.MethodPost, path: "/repos/o/r/issues", authorization: "token ghs-forwarded", body: `{"title":"x"}`, wantStatus: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := http.NewRequestWithContext(t.Context(), tc.method, base+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if tc.authorization != "" {
				request.Header.Set("Authorization", tc.authorization)
			}
			before, runsBefore := reachedCount(), tokenRuns()
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != tc.wantStatus {
				t.Fatalf("%s %s answered %d %s, want %d", tc.method, tc.path, response.StatusCode, body, tc.wantStatus)
			}
			if forwarded := reachedCount() > before; forwarded != tc.wantForwarded {
				t.Errorf("%s %s reached GitHub: %t, want %t", tc.method, tc.path, forwarded, tc.wantForwarded)
			}
			if ran := tokenRuns() > runsBefore; ran != tc.wantTokenRun {
				t.Errorf("%s %s ran the token command: %t, want %t", tc.method, tc.path, ran, tc.wantTokenRun)
			}
			if tc.wantStatus == http.StatusForbidden && !strings.Contains(string(body), frontRefusal) {
				t.Errorf("the refusal %s, want %q", body, frontRefusal)
			}
			if tc.wantStatus == http.StatusUnauthorized && !strings.Contains(string(body), frontNotAppJWT) {
				t.Errorf("the refusal %s, want %q", body, frontNotAppJWT)
			}
			if tc.check != nil {
				tc.check(t, response.Header, body)
			}
		})
	}

	cancel()
	if err := <-done; err != nil {
		t.Errorf("the front ended with %v, want no error", err)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{fakeToken, "ghs-forwarded", appAuth[len("Bearer "):], otherAuth[len("Bearer "):], expiredAuth[len("Bearer "):]} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("the front's log holds the header value %q", secret)
		}
	}
	var refused, read bool
	unauthorized := 0
	for _, line := range logLines(t, logPath) {
		switch {
		case line["method"] == http.MethodPatch:
			refused = line["handled"] == "refused" && line["status"] == float64(http.StatusForbidden)
		case line["path"] == "/repos/o/r/pulls":
			read = line["handled"] == "forwarded" && line["rate_remaining"] == "4321"
		case line["status"] == float64(http.StatusUnauthorized) && line["handled"] == "refused" && line["error"] != nil:
			unauthorized++
		}
	}
	if !refused || !read || unauthorized != 5 {
		t.Errorf("the front's log names the refused write: %t, the forwarded read with its rate remaining: %t, %d App routes refused 401 with why; want both and 5",
			refused, read, unauthorized)
	}
}

// testKeys are two RSA keys of the size `openssl genrsa 2048` makes: the run's App key and another.
// They are made once for every test, since each takes a while to make.
var testKeys = sync.OnceValues(func() ([2]*rsa.PrivateKey, error) {
	var keys [2]*rsa.PrivateKey
	for i := range keys {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return keys, err
		}
		keys[i] = key
	}
	return keys, nil
})

// appKeys is the run's App key and another key.
func appKeys(t *testing.T) (app, other *rsa.PrivateKey) {
	t.Helper()
	keys, err := testKeys()
	if err != nil {
		t.Fatal(err)
	}
	return keys[0], keys[1]
}

// writeKey writes key to a file of the test's own as PEM, PKCS#8 (BEGIN PRIVATE KEY) or PKCS#1
// (BEGIN RSA PRIVATE KEY), and returns its path.
func writeKey(t *testing.T, key *rsa.PrivateKey, pkcs8 bool) string {
	t.Helper()
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	if pkcs8 {
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		block = &pem.Block{Type: "PRIVATE KEY", Bytes: der}
	}
	path := filepath.Join(t.TempDir(), "app.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// appJWT is the Authorization value of the App JWT Dispatch signs with key at now
// (githubappjwt.Sign): iat a minute before now, exp nine minutes after.
func appJWT(t *testing.T, key *rsa.PrivateKey, now time.Time) string {
	t.Helper()
	token, err := githubappjwt.Sign("Iv1.test-client", key, now)
	if err != nil {
		t.Fatal(err)
	}
	return "Bearer " + token
}

// signedJWT is the Authorization value of a JWT with header and claims as given, signed RS256 by
// key, for the JWTs githubappjwt.Sign does not make.
func signedJWT(t *testing.T, key *rsa.PrivateKey, header string, claims map[string]any) string {
	t.Helper()
	encoded, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signing := base64.RawURLEncoding.EncodeToString([]byte(header)) + "." + base64.RawURLEncoding.EncodeToString(encoded)
	digest := sha256.Sum256([]byte(signing))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return "Bearer " + signing + "." + base64.RawURLEncoding.EncodeToString(signature)
}

// verifyAppJWT takes the JWT githubappjwt.Sign makes with the run's App key, its exp and iat each
// up to appJWTSkew off, and an iss of either kind GitHub takes; it refuses every other credential.
func TestVerifyAppJWTTakesOnlyTheRunsAppJWT(t *testing.T) {
	appKey, otherKey := appKeys(t)
	now := time.Now()
	at := func(offset time.Duration) int64 { return now.Add(offset).Unix() }
	const rs256 = `{"alg":"RS256","typ":"JWT"}`
	for _, tc := range []struct {
		name          string
		authorization string
		wantErr       bool
	}{
		{name: "the App's JWT", authorization: appJWT(t, appKey, now)},
		{name: "an exp within the skew", authorization: signedJWT(t, appKey, rs256, map[string]any{"iss": "Iv1.c", "iat": at(-10 * time.Minute), "exp": at(-30 * time.Second)})},
		{name: "an exp past the skew", authorization: signedJWT(t, appKey, rs256, map[string]any{"iss": "Iv1.c", "iat": at(-10 * time.Minute), "exp": at(-90 * time.Second)}), wantErr: true},
		{name: "an iat within the skew", authorization: signedJWT(t, appKey, rs256, map[string]any{"iss": "Iv1.c", "iat": at(30 * time.Second), "exp": at(9 * time.Minute)})},
		{name: "an iat past the skew", authorization: signedJWT(t, appKey, rs256, map[string]any{"iss": "Iv1.c", "iat": at(90 * time.Second), "exp": at(9 * time.Minute)}), wantErr: true},
		{name: "a numeric iss", authorization: signedJWT(t, appKey, rs256, map[string]any{"iss": 5, "iat": at(-time.Minute), "exp": at(9 * time.Minute)})},
		{name: "no iss", authorization: signedJWT(t, appKey, rs256, map[string]any{"iat": at(-time.Minute), "exp": at(9 * time.Minute)}), wantErr: true},
		{name: "no exp", authorization: signedJWT(t, appKey, rs256, map[string]any{"iss": "Iv1.c", "iat": at(-time.Minute)}), wantErr: true},
		{name: "another algorithm", authorization: signedJWT(t, appKey, `{"alg":"none"}`, map[string]any{"iss": "Iv1.c", "iat": at(-time.Minute), "exp": at(9 * time.Minute)}), wantErr: true},
		{name: "another key", authorization: appJWT(t, otherKey, now), wantErr: true},
		{name: "an installation token", authorization: "token ghs-forwarded", wantErr: true},
		{name: "a Bearer credential that is no JWT", authorization: "Bearer a.b", wantErr: true},
		{name: "no credential", wantErr: true},
	} {
		err := verifyAppJWT(&appKey.PublicKey, tc.authorization, now)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: verifyAppJWT = %v, want an error: %t", tc.name, err, tc.wantErr)
		}
		if err != nil && tc.authorization != "" && strings.Contains(err.Error(), strings.TrimPrefix(tc.authorization, "Bearer ")) {
			t.Errorf("%s: the error %q quotes the credential", tc.name, err)
		}
	}
}

// readAppKey takes the App key as `openssl genrsa` writes it, PKCS#8 or PKCS#1, keeps its public
// key, and refuses a file that holds no private key.
func TestReadAppKeyTakesPKCS8AndPKCS1(t *testing.T) {
	appKey, _ := appKeys(t)
	notKey := filepath.Join(t.TempDir(), "not-a-key.pem")
	if err := os.WriteFile(notKey, []byte("not a key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path string
		wantErr    bool
	}{
		{name: "PKCS#8", path: writeKey(t, appKey, true)},
		{name: "PKCS#1", path: writeKey(t, appKey, false)},
		{name: "no key", path: notKey, wantErr: true},
	} {
		key, err := readAppKey(tc.path)
		if tc.wantErr {
			if err == nil {
				t.Errorf("%s: readAppKey took the file", tc.name)
			}
			continue
		}
		if err != nil || !key.Equal(&appKey.PublicKey) {
			t.Errorf("%s: readAppKey = error %v; want the App key's public key", tc.name, err)
		}
	}
}

// checkMint checks an access_tokens answer: the token command's token, an expiry, and exactly the
// permissions want, which the githubapp client takes (it refuses any permission past those asked).
func checkMint(t *testing.T, body []byte, want map[string]string) {
	t.Helper()
	var mint struct {
		Token       string            `json:"token"`
		ExpiresAt   time.Time         `json:"expires_at"`
		Permissions map[string]string `json:"permissions"`
	}
	if err := json.Unmarshal(body, &mint); err != nil {
		t.Fatalf("the mint answered %s: %v", body, err)
	}
	if mint.Token != fakeToken || mint.ExpiresAt.Before(time.Now()) || !maps.Equal(mint.Permissions, want) {
		t.Errorf("the mint answered token %t, expires_at %s, permissions %v; want the command's token, a later expiry and %v",
			mint.Token == fakeToken, mint.ExpiresAt, mint.Permissions, want)
	}
}

// waitForPort is the port the front writes to path once it listens.
func waitForPort(t *testing.T, path string, done <-chan error) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			t.Fatalf("the front ended before it listened: %v", err)
		default:
		}
		if raw, err := os.ReadFile(path); err == nil {
			port := strings.TrimSpace(string(raw))
			if _, err := strconv.Atoi(port); err != nil {
				t.Fatalf("the port file holds %q", raw)
			}
			return port
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the front wrote no port file within 10 s")
	return ""
}

// graphQLWrites finds a mutation or a subscription wherever GraphQL names an operation's type, and
// no word inside a selection, an argument, a string or a comment.
func TestGraphQLWritesFindsEveryOperationThatIsNoQuery(t *testing.T) {
	for _, tc := range []struct {
		document string
		want     bool
	}{
		{`query { viewer { login } }`, false},
		{`{ viewer { login } }`, false},
		{`query Q($q: String = "mutation") { search(query: "mutation { x }") { issueCount } }`, false},
		{"# mutation in a comment\nquery { viewer { mutation: login } }", false},
		{`query { a(text: """a block string's "mutation" and \""" quote""") { b } }`, false},
		{`mutation { addComment(input: {}) { clientMutationId } }`, true},
		{"# a comment\n  mutation Close { closePullRequest(input: {}) { clientMutationId } }", true},
		{`query A { a } mutation B { b }`, true},
		{`subscription { s }`, true},
		{`query { a } } mutation { b }`, true},
		{`query { a`, true},
	} {
		if got := graphQLWrites(tc.document); got != tc.want {
			t.Errorf("graphQLWrites(%q) = %t, want %t", tc.document, got, tc.want)
		}
	}
	if graphQLReadOnly([]byte(`[{"query":"query { a }"}]`)) || graphQLReadOnly([]byte(`{"variables":{}}`)) {
		t.Error("a batch or a body with no query reads as read-only")
	}
}

// The release reader takes the owner's entry, matched without case, and refuses a release that
// names none or a whole one, with an error that never quotes the token.
func TestParseReleaseTakesTheOwnersInstallation(t *testing.T) {
	expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	entry := func(owner, fields string) string {
		return `{"installations":{"` + owner + `":{` + fields + `}},"other":true}`
	}
	for _, tc := range []struct {
		name, output string
		wantErr      bool
	}{
		{name: "the owner's entry", output: entry("o", `"installation_id":77,"token":"secret-token","expires_at":"`+expires+`"`)},
		{name: "the owner's entry in another case", output: entry("O", `"installation_id":77,"token":"secret-token","expires_at":"`+expires+`"`)},
		{name: "no JSON", output: "secret-token", wantErr: true},
		{name: "another owner's entry", output: entry("someone", `"installation_id":77,"token":"secret-token","expires_at":"`+expires+`"`), wantErr: true},
		{name: "an entry with no token", output: entry("o", `"installation_id":77,"expires_at":"`+expires+`"`), wantErr: true},
		{name: "an entry of another shape", output: entry("o", `"installation_id":"77","token":"secret-token","expires_at":"soon"`), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseRelease([]byte(tc.output), testOwner)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseRelease = %+v, want an error", got.ID)
				}
				if strings.Contains(err.Error(), "secret-token") {
					t.Errorf("the error %q quotes the token", err)
				}
				return
			}
			if err != nil || got.ID != testInstallation || got.Token != "secret-token" || got.Expires.IsZero() {
				t.Errorf("parseRelease = installation %d, error %v; want installation 77 and its token", got.ID, err)
			}
		})
	}
}

// The token source runs the command again only when the token has less than tokenRefreshMargin
// left, or after GitHub refused it.
func TestTokenSourceRunsTheCommandOnlyWhenItMust(t *testing.T) {
	for _, tc := range []struct {
		name      string
		expiresIn time.Duration
		expire    string
		wantRuns  int
	}{
		{name: "a token with an hour left", expiresIn: time.Hour, wantRuns: 1},
		{name: "a token with five minutes left", expiresIn: 5 * time.Minute, wantRuns: 2},
		{name: "a token GitHub refused", expiresIn: time.Hour, expire: fakeToken, wantRuns: 2},
		{name: "a token the source never handed out", expiresIn: time.Hour, expire: "app-jwt", wantRuns: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs := filepath.Join(t.TempDir(), "runs")
			source := newTokenSource("echo run >> '"+runs+"'; "+releaseCommand(t, testOwner, fakeToken, tc.expiresIn), testOwner, io.Discard)
			for i := range 2 {
				owned, err := source.get(t.Context())
				if err != nil || owned.Token != fakeToken || owned.ID != testInstallation {
					t.Fatalf("get %d = installation %d, error %v; want installation 77 and its token", i, owned.ID, err)
				}
				if i == 0 {
					source.expire(tc.expire)
				}
			}
			raw, err := os.ReadFile(runs)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(string(raw), "run\n"); got != tc.wantRuns {
				t.Errorf("the command ran %d times, want %d", got, tc.wantRuns)
			}
		})
	}
}
