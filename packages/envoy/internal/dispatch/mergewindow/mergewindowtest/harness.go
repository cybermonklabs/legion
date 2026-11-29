package mergewindowtest

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// Repo is the repository the harness's window judges: the origin fixture's, o/r.
const Repo = "o/r"

// Review is one approving review the fake GitHub holds: its reviewer and the commit it was given
// on.
type Review struct{ Reviewer, Commit string }

// Pull is one pull request as the fake GitHub answers the reconcile's reads of it.
type Pull struct {
	Number                        int
	Head, HeadRef, BaseRef, Title string
	Labels                        []string
	Draft, Queued, Closed         bool
	Approvals                     []Review
}

// PostedCheckRun is one create (POST) or patch (PATCH) of a check run the fake GitHub took.
type PostedCheckRun struct {
	Method                           string
	ID                               int64
	Head, Conclusion, Title, Summary string
}

// GitHub is the harness's fake GitHub: the App's installation and token mint, the reconcile's
// queue, search, direct and rules reads, and the check runs the evaluator posts.
type GitHub struct {
	t       *testing.T
	mu      sync.Mutex
	pulls   map[int]Pull
	base    string
	checks  string
	nextRun int64
	runs    map[int64]string // run id -> head
	posted  []PostedCheckRun
}

// SetPull makes p the pull request the fake answers by p.Number.
func (g *GitHub) SetPull(p Pull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[p.Number] = p
}

// SetBase makes sha the default branch's head the fake answers.
func (g *GitHub) SetBase(sha string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.base = sha
}

// SetChecksPermission is the access to Checks each token the fake mints holds ("write" at the
// start; "" for none).
func (g *GitHub) SetChecksPermission(access string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checks = access
}

// CIRecords is the harness's fake of the listener's CI record: every head has a record with
// nothing failed, unless Failed, Absent or Refuse says otherwise.
type CIRecords struct {
	mu      sync.Mutex
	failed  map[string][]string
	absent  map[string]bool
	refused map[string]bool
}

// Failed gives head's record the failed checks names, a record present again.
func (c *CIRecords) Failed(head string, names ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failed[head], c.absent[head], c.refused[head] = names, false, false
}

// Absent makes head's record absent, as before the CI cycle reached it or after it expired.
func (c *CIRecords) Absent(head string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.absent[head], c.refused[head] = true, false
}

// Refuse makes every read of head's record fail.
func (c *CIRecords) Refuse(head string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refused[head] = true
}

// Head answers head's record as delivery.CIRecords does.
func (c *CIRecords) Head(_ context.Context, _, _, _, sha string) (cistore.State, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.refused[sha]:
		return cistore.State{}, false, fmt.Errorf("the CI record of %s cannot be read", sha)
	case c.absent[sha]:
		return cistore.State{}, false, nil
	}
	state := cistore.State{Checks: map[string]cistore.Check{}}
	for _, name := range c.failed[sha] {
		state.Checks[name] = cistore.Check{Name: name, Status: "completed", Conclusion: "failure"}
	}
	return state, true, nil
}

// headRow is what the harness keeps of a pull request's head row, so a later event names its
// branches and its issue as the first one did.
type headRow struct {
	head, headRef, baseRef, issue string
	headRepo                      string
	issueUnread                   bool
	reviewID                      int
}

// Harness is the merge window end to end over a test database: the intake's record of events
// (Deliver), the reconcile (Reconcile), the evaluator (Pass) with a real conflict worker over the
// origin fixture, and a fake GitHub that records what the evaluator posts (Posted).
type Harness struct {
	t         *testing.T
	Store     *store.Store
	Origin    *Origin
	GitHub    *GitHub
	CI        *CIRecords
	Clock     *clocktest.Fake
	Evaluator *mergewindow.Evaluator
	client    *githubapp.Client
	work      string
	mu        sync.Mutex
	heads     map[int]*headRow
	reviews   int
}

// NewHarness starts a harness: a migrated test database whose merge_window_repositories row says
// Repo was read just now at the origin's main with ci-ok required, a conflict worker over the
// origin fixture, and the evaluator of Repo on a held fake clock.
func NewHarness(t *testing.T) *Harness {
	t.Helper()
	database := storetest.Open(t)
	origin := NewOrigin(t)
	worker := httptest.NewServer(conflicts.NewHandler(t.TempDir(), origin.URL(), 4))
	t.Cleanup(worker.Close)
	gh := &GitHub{t: t, pulls: map[int]Pull{}, base: origin.SHA("main"), checks: "write", nextRun: 1000, runs: map[int64]string{}}
	h := &Harness{t: t, Store: database, Origin: origin, GitHub: gh, CI: &CIRecords{failed: map[string][]string{}, absent: map[string]bool{}, refused: map[string]bool{}},
		Clock: clocktest.Held(), heads: map[int]*headRow{}}
	h.client = appClient(t, gh)
	h.Evaluator = &mergewindow.Evaluator{
		Pool: database.Pool, GitHub: h.client, Worker: conflicts.NewClient(worker.URL, worker.Client()), Repos: []string{Repo}, Clock: h.Clock,
		Load: func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
			return delivery.LoadWindowSnapshot(ctx, database.Pool, repo, now)
		},
	}
	h.exec(`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{ci-ok}', now())`, Repo, origin.SHA("main"))
	h.work = filepath.Join(t.TempDir(), "work")
	h.git(filepath.Dir(h.work), "clone", "--quiet", "--no-checkout", origin.URL()+"/o/r.git", "work")
	h.git(h.work, "fetch", "--quiet", "origin", "+refs/fixture/*:refs/fixture/*")
	return h
}

func (h *Harness) exec(statement string, args ...any) {
	h.t.Helper()
	if _, err := h.Store.Pool.Exec(h.t.Context(), statement, args...); err != nil {
		h.t.Fatalf("%s: %v", strings.TrimSpace(statement), err)
	}
}

// Issue writes issue key of project at priority (none for a negative one) and board rank, as a
// new issue or over the one there.
func (h *Harness) Issue(key, project string, priority int, rank string) {
	h.t.Helper()
	var p *int
	if priority >= 0 {
		p = &priority
	}
	number, err := strconv.Atoi(key[strings.LastIndex(key, "-")+1:])
	if err != nil {
		h.t.Fatalf("issue key %q has no number", key)
	}
	h.exec(`insert into projects (key, name, default_assignee) values ($1, $1, 'alice') on conflict do nothing`, project)
	h.exec(`
		insert into issues (key, project_key, number, title, status, priority, created_by, rank)
		values ($1, $2, $3, $1, 'todo', $4, '{"kind":"system","id":"merge-window-test"}', $5)
		on conflict (key) do update set priority = excluded.priority, rank = excluded.rank`, key, project, number, p, rank)
}

// Deliver records one envelope payload of Repo as the intake does: a pr payload first writes the
// pull request's head row (UpsertPullRequestHead), linked to the issue its harness-only field
// issue_key names, a read that found none where that is "", or no read at all where
// issue_unread is "true"; then the payload goes through delivery.RecordWindowEnvelope.
func (h *Harness) Deliver(payload map[string]any) {
	h.t.Helper()
	ctx := h.t.Context()
	payload["repo"] = Repo
	if payload["kind"] == "pr" {
		number, _ := strconv.Atoi(fmt.Sprint(payload["number"]))
		head := delivery.PullRequestHead{
			Repo: Repo, Number: number, HeadSHA: fmt.Sprint(payload["head_sha"]), HeadRef: fmt.Sprint(payload["head_ref"]),
			BaseRef: fmt.Sprint(payload["base_ref"]), State: "open", Title: fmt.Sprint(payload["title"]),
		}
		if payload["action"] == "closed" {
			head.State = "closed"
		}
		if payload["issue_unread"] != "true" {
			now := time.Now()
			head.CheckedAt, head.AttributionComplete = &now, true
			if key, _ := payload["issue_key"].(string); key != "" {
				head.IssueKey = &key
			}
		}
		if err := delivery.UpsertPullRequestHead(ctx, h.Store.Pool, nil, head); err != nil {
			h.t.Fatalf("write the head row of #%d: %v", number, err)
		}
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := delivery.RecordWindowEnvelope(ctx, h.Store.Pool, []string{Repo}, string(encoded)); err != nil {
		h.t.Fatalf("record %s: %v", encoded, err)
	}
}

// pr is a pr payload of pull request n's head row as the harness last wrote it, with action.
func (h *Harness) pr(n int, action string) map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	row := h.heads[n]
	if row == nil {
		h.t.Fatalf("pull request #%d was never opened", n)
	}
	payload := map[string]any{"kind": "pr", "action": action, "number": strconv.Itoa(n), "head_sha": row.head, "head_ref": row.headRef,
		"base_ref": row.baseRef, "draft": "false", "issue_key": row.issue, "title": fmt.Sprintf("feat: pull request %d", n), "head_repo": row.headRepo}
	if row.issueUnread {
		payload["issue_unread"] = "true"
	}
	return payload
}

// Open delivers pull request n's opening at head, on branch headRef into baseRef, linked to
// issue ("" for a read that found none), from a branch of Repo.
func (h *Harness) Open(n int, issue, head, headRef, baseRef string) {
	h.t.Helper()
	h.OpenFrom(n, issue, head, headRef, baseRef, Repo)
}

// OpenFrom is Open from a branch of headRepo, a fork where it is not Repo.
func (h *Harness) OpenFrom(n int, issue, head, headRef, baseRef, headRepo string) {
	h.t.Helper()
	h.mu.Lock()
	h.heads[n] = &headRow{head: head, headRef: headRef, baseRef: baseRef, issue: issue, headRepo: headRepo}
	h.mu.Unlock()
	h.Deliver(h.pr(n, "opened"))
}

// Push delivers a push of pull request n to head.
func (h *Harness) Push(n int, head string) {
	h.t.Helper()
	h.mu.Lock()
	h.heads[n].head = head
	h.mu.Unlock()
	h.Deliver(h.pr(n, "synchronize"))
}

// Enqueue and Dequeue deliver pull request n's entry to and exit from the merge queue.
func (h *Harness) Enqueue(n int) { h.t.Helper(); h.Deliver(h.pr(n, "enqueued")) }
func (h *Harness) Dequeue(n int) { h.t.Helper(); h.Deliver(h.pr(n, "dequeued")) }

// Stack delivers the listener's read of pull request n's GitHub stack: stack number, with trunk.
func (h *Harness) Stack(n, number int, trunk string) {
	h.t.Helper()
	payload := h.pr(n, "edited")
	payload["stack_read"], payload["stack_number"], payload["stack_base_ref"] = "true", strconv.Itoa(number), trunk
	h.Deliver(payload)
}

// Retitle delivers an edit of pull request n's title and labels.
func (h *Harness) Retitle(n int, title string, labels ...string) {
	h.t.Helper()
	payload := h.pr(n, "edited")
	payload["title"], payload["labels"] = title, labels
	h.Deliver(payload)
}

// Approve delivers alice's approval of pull request n at commit.
func (h *Harness) Approve(n int, commit string) {
	h.t.Helper()
	h.mu.Lock()
	h.reviews++
	id := h.reviews
	h.heads[n].reviewID = id
	h.mu.Unlock()
	h.Deliver(map[string]any{"kind": "review", "action": "submitted", "number": strconv.Itoa(n), "author": "alice", "review_id": strconv.Itoa(id),
		"state": "approved", "commit_id": commit, "head_sha": commit, "submitted_at": time.Now().UTC().Add(time.Duration(id) * time.Millisecond).Format(time.RFC3339Nano)})
}

// Dismiss delivers the dismissal of pull request n's last approval.
func (h *Harness) Dismiss(n int) {
	h.t.Helper()
	h.mu.Lock()
	row := *h.heads[n]
	h.mu.Unlock()
	h.Deliver(map[string]any{"kind": "review", "action": "dismissed", "number": strconv.Itoa(n), "author": "alice", "review_id": strconv.Itoa(row.reviewID), "head_sha": row.head})
}

// Settle delivers the checks settlement of pull request n at head, failed naming its failed
// checks.
func (h *Harness) Settle(n int, head string, failed ...string) {
	h.t.Helper()
	h.Deliver(map[string]any{"kind": "checks", "number": strconv.Itoa(n), "sha": head, "failed": map[string]any{"count": len(failed), "checks": append([]string{}, failed...)}})
}

// PushMain delivers a push of the default branch from before to after.
func (h *Harness) PushMain(before, after string) {
	h.t.Helper()
	h.Deliver(map[string]any{"kind": "push", "ref": "refs/heads/main", "before": before, "after": after})
}

// MergeGroup delivers the checks GitHub asks of a merge group at head.
func (h *Harness) MergeGroup(head string) {
	h.t.Helper()
	h.Deliver(map[string]any{"kind": "merge_group", "action": "checks_requested", "head_sha": head, "head_ref": "gh-readonly-queue/main/pr-1", "base_sha": h.Origin.SHA("main")})
}

// Commit commits files, each path with its content, on parent in the origin, and answers its SHA.
func (h *Harness) Commit(parent, message string, files map[string]string) string {
	h.t.Helper()
	h.git(h.work, "checkout", "--quiet", "--detach", parent)
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(h.work, name), []byte(content), 0o600); err != nil {
			h.t.Fatal(err)
		}
	}
	h.git(h.work, "add", "-A")
	h.git(h.work, "commit", "--quiet", "-m", message)
	sha := h.git(h.work, "rev-parse", "HEAD")
	h.git(h.work, "push", "--quiet", "origin", sha+":refs/fixture/"+sha)
	return sha
}

// git runs git in dir with none of the caller's git settings.
func (h *Harness) git(dir string, args ...string) string {
	h.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=CI test", "-c", "user.email=ci-test@example.com"}, args...)...)
	cmd.Dir = dir
	env := make([]string, 0, len(os.Environ())+6)
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "GIT_") {
			env = append(env, v)
		}
	}
	cmd.Env = append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=protocol.file.allow", "GIT_CONFIG_VALUE_0=always")
	out, err := cmd.CombinedOutput()
	if err != nil {
		h.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// Reconcile runs one pass of the window reconcile of Repo against the fake GitHub and CIRecords.
func (h *Harness) Reconcile() {
	h.t.Helper()
	if err := delivery.NewWindowReconcile(h.Store.Pool, h.client, h.CI, []string{Repo}, nil).Pass(h.t.Context()); err != nil {
		h.t.Fatalf("the window reconcile: %v", err)
	}
}

// Pass runs one pass of the evaluator and answers when it says the next is due.
func (h *Harness) Pass() time.Time {
	h.t.Helper()
	return h.Evaluator.Pass(h.t.Context())
}

// Posted is every create and patch the fake GitHub took, in order.
func (h *Harness) Posted() []PostedCheckRun {
	h.GitHub.mu.Lock()
	defer h.GitHub.mu.Unlock()
	return append([]PostedCheckRun(nil), h.GitHub.posted...)
}

// appClient is a GitHub App client, signed with a key made for the test, of the fake gh.
func appClient(t *testing.T, gh *GitHub) *githubapp.Client {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate the App's key: %v", err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.mergewindow", PEM: pemText}, githubtest.Server(t, githubtest.Spec{Handle: gh.serve}))
	if err != nil || client == nil {
		t.Fatalf("the App client: %v", err)
	}
	return client
}

// serve is the fake GitHub's switch.
func (g *GitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/installation"):
		g.encode(w, http.StatusOK, map[string]any{"id": 1, "app_slug": "merge-window-test", "permissions": map[string]string{"contents": "read", "pull_requests": "read", "checks": g.checks}})
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/app/installations/") && strings.HasSuffix(path, "/access_tokens"):
		permissions := map[string]string{"contents": "read", "pull_requests": "read"}
		if g.checks != "" {
			permissions["checks"] = g.checks
		}
		g.encode(w, http.StatusCreated, map[string]any{"token": "ghs_merge_window", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "permissions": permissions})
	case r.Method == http.MethodPost && path == "/graphql":
		g.graphQL(w, r)
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/rules/branches/main"):
		g.encode(w, http.StatusOK, []any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "ci-ok"}}}}})
	case r.Method == http.MethodPost && path == "/repos/o/r/check-runs":
		var run struct {
			Name, Status, Conclusion string
			HeadSHA                  string `json:"head_sha"`
			Output                   struct{ Title, Summary string }
		}
		if err := json.NewDecoder(r.Body).Decode(&run); err != nil || run.Name != mergewindow.CheckRunName || run.Status != "completed" || len(run.HeadSHA) != 40 {
			g.t.Errorf("a check run create the window should not make: %+v, %v", run, err)
		}
		g.nextRun++
		g.runs[g.nextRun] = run.HeadSHA
		g.posted = append(g.posted, PostedCheckRun{Method: http.MethodPost, ID: g.nextRun, Head: run.HeadSHA, Conclusion: run.Conclusion, Title: run.Output.Title, Summary: run.Output.Summary})
		g.encode(w, http.StatusCreated, map[string]any{"id": g.nextRun})
	case r.Method == http.MethodPatch && strings.HasPrefix(path, "/repos/o/r/check-runs/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, "/repos/o/r/check-runs/"), 10, 64)
		var patch struct {
			Output struct{ Title, Summary string }
		}
		head, ok := g.runs[id]
		if err := json.NewDecoder(r.Body).Decode(&patch); err != nil || !ok {
			g.t.Errorf("a patch of run %d: %v (known run %v)", id, err, ok)
		}
		g.posted = append(g.posted, PostedCheckRun{Method: http.MethodPatch, ID: id, Head: head, Title: patch.Output.Title, Summary: patch.Output.Summary})
		g.encode(w, http.StatusOK, map[string]any{"id": id})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/o/r/pulls/"):
		g.encode(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	default:
		githubtest.Unexpected(g.t, w, r)
	}
}

func (g *GitHub) encode(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		g.t.Errorf("encode the fake GitHub's answer: %v", err)
	}
}

// node is p as the reconcile's selection reads a pull request.
func (p Pull) node() map[string]any {
	state := "OPEN"
	if p.Closed {
		state = "CLOSED"
	}
	reviews := make([]any, len(p.Approvals))
	for i, a := range p.Approvals {
		reviews[i] = map[string]any{"databaseId": 100*p.Number + i + 1, "state": "APPROVED", "submittedAt": "2026-01-01T00:00:00Z",
			"author": map[string]any{"login": a.Reviewer}, "commit": map[string]any{"oid": a.Commit}}
	}
	return map[string]any{"number": p.Number, "state": state, "headRefOid": p.Head, "headRefName": p.HeadRef, "baseRefName": p.BaseRef,
		"isCrossRepository": false, "isDraft": p.Draft, "isInMergeQueue": p.Queued, "stack": nil, "stackEntry": nil,
		"title": p.Title, "labels": map[string]any{"nodes": labelNodes(p.Labels)},
		"latestOpinionatedReviews": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": reviews}}
}

// labelNodes is names as GraphQL's label nodes.
func labelNodes(names []string) []any {
	nodes := make([]any, len(names))
	for i, name := range names {
		nodes[i] = map[string]any{"name": name}
	}
	return nodes
}

// graphQL answers the reconcile's three queries: the queue, the search of approved open pull
// requests, and the direct read of numbered ones.
func (g *GitHub) graphQL(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		g.t.Errorf("decode a GraphQL request: %v", err)
	}
	data := map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}
	var errs []any
	switch {
	case strings.Contains(body.Query, "mergeQueue"):
		var entries []any
		for _, p := range g.sorted() {
			if p.Queued && !p.Closed {
				group := fmt.Sprintf("%x", sha1.Sum([]byte("merge group of "+p.Head)))
				entries = append(entries, map[string]any{"headCommit": map[string]any{"oid": group}, "pullRequest": map[string]any{"number": p.Number, "headRefOid": p.Head}})
			}
		}
		data["repository"] = map[string]any{"nameWithOwner": Repo, "defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": g.base}},
			"mergeQueue": map[string]any{"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": entries}}}
	case strings.Contains(body.Query, "search("):
		var nodes []any
		for _, p := range g.sorted() {
			if !p.Closed && len(p.Approvals) > 0 {
				nodes = append(nodes, p.node())
			}
		}
		data["search"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}
	default:
		repository := map[string]any{}
		for i := 0; ; i++ {
			n, ok := body.Variables[fmt.Sprintf("n%d", i)].(float64)
			if !ok {
				break
			}
			alias := fmt.Sprintf("p%d", i)
			if p, found := g.pulls[int(n)]; found {
				repository[alias] = p.node()
				continue
			}
			repository[alias] = nil
			errs = append(errs, map[string]any{"type": "NOT_FOUND", "message": fmt.Sprintf("Could not resolve to a PullRequest with the number of %d.", int(n)), "path": []any{"repository", alias}})
		}
		data["repository"] = repository
	}
	response := map[string]any{"data": data}
	if errs != nil {
		response["errors"] = errs
	}
	g.encode(w, http.StatusOK, response)
}

// sorted is the fake's pull requests in number order.
func (g *GitHub) sorted() []Pull {
	var pulls []Pull
	for n := 0; len(pulls) < len(g.pulls); n++ {
		if p, ok := g.pulls[n]; ok {
			pulls = append(pulls, p)
		}
	}
	return pulls
}
