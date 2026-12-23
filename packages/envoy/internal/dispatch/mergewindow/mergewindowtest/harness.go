//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7179
package mergewindowtest

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const Repo = "o/r"

type Review struct {
	Reviewer, Commit string
	WriteAccess      bool
	State            string
	ID               int64
	SubmittedAt      time.Time
	Dismissed        bool
}

type PullStack struct {
	Number int
	Trunk  string
}

type Pull struct {
	Number                              int
	Head, HeadRef, BaseRef, Title, Body string
	Commits                             []string
	Labels                              []string
	Cross, Queued                       bool
	Stack                               *PullStack
	Approvals                           []Review
	MoreReviewPages                     bool
	Mergeable                           string
}

type PostedCheckRun struct {
	Method                                              string
	Name, Status                                        string
	ID                                                  int64
	Head, Conclusion, Title, Summary, Token, ExternalID string
	CompletedAt                                         time.Time
}

type GitHub struct {
	t                                              *testing.T
	mu                                             sync.Mutex
	pulls                                          map[int]Pull
	base                                           string
	private                                        bool
	checks                                         string
	nextRun                                        int64
	runs                                           map[int64]string
	runApps                                        map[int64]int64
	runReadStatus                                  int
	runReads                                       int
	appReadStatus                                  int
	posted                                         []PostedCheckRun
	failMethod                                     string
	failStatus                                     int
	failCount                                      int
	failBody                                       string
	writers                                        map[string]bool
	scopedRepos                                    []string
	attempts                                       int
	minted                                         map[string]bool
	servePulls                                     bool
	pullReads                                      []PullRead
	pullGates                                      map[int]chan struct{}
	queueFailures                                  int
	queuePullsHidden, staleSearch                  bool
	checkCreateFault                               *CheckCreateFault
	publicationReads                               int
	publicationReadStatus, publicationReadFailures int
	publicationAppReads                            int
	checkMintRepo                                  string
	checkMintStatus, checkMintFailures             int
	checkMintRetryAfter                            time.Duration
	checkMints                                     map[string]int
	installations                                  map[string]int64

	requiredChecks []string
	codeOwners     string
	changedFiles   func(base, head string) ([]string, error)
}

func (g *GitHub) CheckMints(repo string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.checkMints[repo]
}

func (g *GitHub) SetInstallation(owner string, id int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.installations == nil {
		g.installations = map[string]int64{}
	}
	g.installations[owner] = id
}

func (g *GitHub) FailQueueReads(n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.queueFailures = n
}

func (g *GitHub) HideQueuePulls() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.queuePullsHidden = true
}

func (g *GitHub) StaleSearch() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.staleSearch = true
}

func (g *GitHub) SetPull(p Pull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[p.Number] = p
}

func (g *GitHub) update(n int, change func(*Pull)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.pulls[n]
	p.Number = n
	change(&p)
	g.pulls[n] = p
}

func (g *GitHub) SetChecksPermission(access string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checks = access
}

func (g *GitHub) RefuseWrites(method string, status, count int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failMethod, g.failStatus, g.failCount, g.failBody = method, status, count, ""
}

func (g *GitHub) RefuseWritesWithBody(method string, status, count int, body string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failMethod, g.failStatus, g.failCount, g.failBody = method, status, count, body
}

func (g *GitHub) SetRunApp(id, appID int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.runApps == nil {
		g.runApps = make(map[int64]int64)
	}
	g.runApps[id] = appID
}

func (g *GitHub) RefuseRunRead(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runReadStatus = status
}

func (g *GitHub) RefuseAppRead(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.appReadStatus = status
}

func (g *GitHub) RunReads() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.runReads
}

func (g *GitHub) runApp(id int64) int64 {
	if appID, ok := g.runApps[id]; ok {
		return appID
	}
	return 1
}

func (g *GitHub) RefusePublicationReads(status, count int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.publicationReadStatus, g.publicationReadFailures = status, count
}

func (g *GitHub) RefuseCheckMints(repo string, status, count int) {
	g.RefuseCheckMintsAfter(repo, status, 0, count)
}

func (g *GitHub) RefuseCheckMintsAfter(repo string, status int, wait time.Duration, count int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checkMintRepo, g.checkMintStatus, g.checkMintRetryAfter, g.checkMintFailures = repo, status, wait, count
}

func (g *GitHub) Attempts() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.attempts
}

type CheckCreateFault struct {
	Head, Conclusion string
	Before, After    func()
	LoseResponse     bool
	Status           int
}

func (g *GitHub) FaultNextCheckCreate(fault CheckCreateFault) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checkCreateFault = &fault
}

func (g *GitHub) LatestCheckRun(head string) (PostedCheckRun, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.latestCheckRun(head)
}

func (g *GitHub) PublicationRequests() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.publicationReads + g.publicationAppReads
}

func (g *GitHub) PublicationReads() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.publicationReads
}

func (g *GitHub) latestCheckRun(head string) (PostedCheckRun, bool) {
	var latest PostedCheckRun
	for _, p := range g.posted {
		if p.Head != head {
			continue
		}
		if p.Method == http.MethodPost && p.ID > latest.ID {
			latest = p
		} else if p.Method == http.MethodPatch && p.ID == latest.ID {
			latest.Title, latest.Summary = p.Title, p.Summary
			if p.Conclusion != "" {
				latest.Conclusion = p.Conclusion
			}
		}
	}
	return latest, latest.ID != 0
}

type PullRead struct{ Path, Token string }

func (g *GitHub) ServePullReads() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.servePulls = true
}

func (g *GitHub) Edit(n int, change func(*Pull)) { g.update(n, change) }

func (g *GitHub) HoldPullReads(n int) (release func()) {
	gate := make(chan struct{})
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pullGates == nil {
		g.pullGates = map[int]chan struct{}{}
	}
	g.pullGates[n] = gate
	return sync.OnceFunc(func() { close(gate) })
}

func (g *GitHub) PullReads() []PullRead {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.pullReads)
}

func (g *GitHub) Minted(token string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.minted[token]
}

func (g *GitHub) recordPullRead(r *http.Request) {
	number, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/repos/"+Repo+"/pulls/"), "/")
	n, _ := strconv.Atoi(number)
	g.mu.Lock()
	g.pullReads = append(g.pullReads, PullRead{Path: r.URL.Path, Token: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")})
	gate := g.pullGates[n]
	g.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-r.Context().Done():
		}
	}
}

func (g *GitHub) pullAnswer(w http.ResponseWriter, path string) {
	number, tail, _ := strings.Cut(strings.TrimPrefix(path, "/repos/"+Repo+"/pulls/"), "/")
	n, err := strconv.Atoi(number)
	p, held := g.pulls[n]
	switch {
	case !g.servePulls || err != nil || !held || (tail != "" && tail != "commits" && tail != "files"):
		g.encode(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	case tail == "commits":
		commits := make([]any, len(p.Commits))
		for i, message := range p.Commits {
			commits[i] = map[string]any{"commit": map[string]any{"message": message, "author": map[string]any{"date": "2026-01-01T00:00:00Z"}}}
		}
		g.encode(w, http.StatusOK, commits)
	case tail == "files" && g.changedFiles == nil:
		g.encode(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	case tail == "files":
		names, err := g.changedFiles(g.base, p.Head)
		if err != nil {
			g.t.Errorf("list the files of #%d at %s: %v", n, p.Head, err)
			g.encode(w, http.StatusInternalServerError, map[string]any{"message": err.Error()})
			return
		}
		files := make([]any, len(names))
		for i, name := range names {
			files[i] = map[string]any{"filename": name, "status": "modified"}
		}
		g.encode(w, http.StatusOK, files)
	default:
		headRepo := Repo
		if p.Cross {
			headRepo = "fork/r"
		}
		g.encode(w, http.StatusOK, map[string]any{
			"number": n, "title": p.Title, "body": p.Body, "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", Repo, n),
			"state": "open", "merged": false, "updated_at": "2026-01-01T00:00:00Z",
			"head": map[string]any{"ref": p.HeadRef, "sha": p.Head, "repo": map[string]any{"full_name": headRepo}},
			"base": map[string]any{"ref": p.BaseRef},
		})
	}
}

type CIRecords struct {
	mu      sync.Mutex
	states  map[string]cistore.State
	next    cistore.Check
	absent  map[string]bool
	refused map[string]bool
}

func (c *CIRecords) Failed(head string, names ...string) {
	c.give(head, "ci-ok", names, func(check *cistore.Check) { check.Conclusion = "failure" })
}

func (c *CIRecords) Running(head string, names ...string) {
	c.give(head, "ci-ok", names, func(check *cistore.Check) { check.Status, check.Conclusion = "in_progress", "" })
}

func (c *CIRecords) Lacks(head string, names ...string) {
	c.give(head, "lint", names, nil)
}

func (c *CIRecords) give(head, always string, names []string, named func(*cistore.Check)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.states[head]
	if state.Checks == nil {
		state.Checks = map[string]cistore.Check{}
	}
	for _, name := range append([]string{always}, names...) {
		if _, known := state.Checks[name]; !known {
			c.next.CheckRunID++
			state.Checks[name] = cistore.Check{Name: name, CheckRunID: c.next.CheckRunID}
		}
	}
	for name, check := range state.Checks {
		check.Status, check.Conclusion = "completed", "success"
		if slices.Contains(names, name) {
			if named == nil {
				delete(state.Checks, name)
				continue
			}
			named(&check)
		}
		state.Checks[name] = check
	}
	state.Generation++
	state.Owner, state.Repo, state.SHA = "o", "r", head
	c.states[head], c.absent[head], c.refused[head] = state, false, false
}

func (c *CIRecords) Absent(head string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.absent[head], c.refused[head] = true, false
}

func (c *CIRecords) Refuse(head string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refused[head] = true
}

func (c *CIRecords) Head(_ context.Context, _, _, _, sha string) (cistore.State, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.refused[sha]:
		return cistore.State{}, false, fmt.Errorf("the CI record of %s cannot be read", sha)
	case c.absent[sha]:
		return cistore.State{}, false, nil
	}
	state, found := c.states[sha]
	if !found {
		return cistore.State{}, false, nil
	}
	state.Checks = maps.Clone(state.Checks)
	return state, true, nil
}

type headRow struct {
	head, headRef, baseRef, issue string
	headRepo                      string
	reviewID                      int
}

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

func NewPublicationGitHub(t *testing.T) (*GitHub, *githubapp.Client) {
	t.Helper()
	gh := &GitHub{t: t, checks: "write", nextRun: 1000, runs: map[int64]string{}}
	return gh, appClient(t, gh)
}

func NewHarness(t *testing.T, database *store.Store) *Harness {
	t.Helper()
	origin := NewOrigin(t)
	worker := httptest.NewServer(conflicts.NewHandler(t.TempDir(), origin.URL(), 4))
	t.Cleanup(worker.Close)
	gh := &GitHub{t: t, pulls: map[int]Pull{}, base: origin.SHA("main"), checks: "write", nextRun: 1000, runs: map[int64]string{}, requiredChecks: []string{"ci-ok"}}
	h := &Harness{t: t, Store: database, Origin: origin, GitHub: gh, CI: &CIRecords{states: map[string]cistore.State{}, absent: map[string]bool{}, refused: map[string]bool{}},
		Clock: clocktest.Held(), heads: map[int]*headRow{}}
	h.client = appClient(t, gh)
	attributor := delivery.NewAttributor()
	h.Evaluator = &mergewindow.Evaluator{
		Pool: database.Pool, GitHub: h.client, Worker: conflicts.NewClient(worker.URL, worker.Client()), Repos: []string{Repo}, Clock: h.Clock,
		Load: func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
			return attributor.LoadWindowSnapshot(ctx, database.Pool, repo, now)
		},
	}
	h.Exec(`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, $3, now())`, Repo, origin.SHA("main"), gh.requiredChecks)
	return h
}

func (h *Harness) Exec(statement string, args ...any) pgconn.CommandTag {
	h.t.Helper()
	tag, err := h.Store.Pool.Exec(h.t.Context(), statement, args...)
	if err != nil {
		h.t.Fatalf("%s: %v", strings.TrimSpace(statement), err)
	}
	return tag
}

func (h *Harness) RequireChecks(names ...string) {
	h.t.Helper()
	names = append([]string{}, names...)
	h.GitHub.mu.Lock()
	h.GitHub.requiredChecks = names
	h.GitHub.mu.Unlock()
	h.Exec(`update merge_window_repositories set required_checks = $2 where repo = $1`, Repo, names)
}

func (h *Harness) RequireCodeOwnerReview(codeOwners string) {
	h.t.Helper()
	h.GitHub.mu.Lock()
	defer h.GitHub.mu.Unlock()
	h.GitHub.codeOwners, h.GitHub.servePulls = codeOwners, true
	h.GitHub.changedFiles = func(base, head string) ([]string, error) {
		out, err := h.Origin.run(context.Background(), h.Origin.Repository(), nil, "diff", "-z", "--name-only", base+"..."+head)
		return slices.DeleteFunc(strings.Split(out, "\x00"), func(name string) bool { return name == "" }), err
	}
}

func (h *Harness) Issue(key, project string, priority int, rank string) {
	h.t.Helper()
	number, err := strconv.Atoi(key[strings.LastIndex(key, "-")+1:])
	if err != nil {
		h.t.Fatalf("issue key %q has no number", key)
	}
	var stored *int
	if priority >= 0 {
		stored = &priority
	}
	h.Exec(`insert into projects (key, name, default_assignee, default_repo) values ($1, $1, 'alice', $2) on conflict do nothing`, project, Repo)
	h.Exec(`
		insert into issues (key, project_key, number, title, status, priority, created_by, rank)
		values ($1, $2, $3, $1, 'todo', $4, '{"kind":"system","id":"merge-window-test"}', $5)
		on conflict (key) do update set priority = excluded.priority, rank = excluded.rank`, key, project, number, stored, rank)
}

func (h *Harness) SetPrivate(private bool) {
	h.t.Helper()
	h.GitHub.mu.Lock()
	h.GitHub.private = private
	h.GitHub.mu.Unlock()
	h.Exec(`update merge_window_repositories set private = $2 where repo = $1`, Repo, private)
}

func (h *Harness) BlockedBy(issue string, targets ...string) {
	h.t.Helper()
	h.Exec(`insert into issue_links (issue_key, kind, target_key) select $1, 'blocked_by', unnest($2::text[])`, issue, targets)
}

func (h *Harness) Done(key string) {
	h.t.Helper()
	h.Exec(`update issues set status = 'done', closed_at = now() where key = $1`, key)
}

func (h *Harness) Dependents(issue, project string, n int) {
	h.t.Helper()
	h.Exec(`insert into projects (key, name, default_assignee) values ($1, $1, 'alice') on conflict do nothing`, project)
	h.Exec(`
		insert into issues (key, project_key, number, title, status, created_by, rank)
		select $1::text || '-' || n, $1::text, n, 'dependent ' || n, 'todo', '{"kind":"system","id":"merge-window-test"}', 'z' || lpad(n::text, 8, '0')
		from generate_series(1, $2::int) n`, project, n)
	h.Exec(`
		insert into issue_links (issue_key, kind, target_key)
		select $1::text || '-' || n, 'blocked_by', $3::text from generate_series(1, $2::int) n`, project, n, issue)
}

func (h *Harness) Deliver(payload map[string]any) {
	h.t.Helper()
	ctx := h.t.Context()
	payload["repo"] = Repo
	if payload["kind"] == "pr" {
		number, _ := strconv.Atoi(fmt.Sprint(payload["number"]))
		head := delivery.PullRequestHead{
			Repo: Repo, Number: number, HeadSHA: fmt.Sprint(payload["head_sha"]), HeadRef: fmt.Sprint(payload["head_ref"]),
			BaseRef: fmt.Sprint(payload["base_ref"]), State: "open", Title: fmt.Sprint(payload["title"]),
			URL: fmt.Sprintf("https://github.com/%s/pull/%d", Repo, number),
		}
		now := time.Now()
		head.CheckedAt, head.AttributionComplete = &now, true
		if key, _ := payload["issue_key"].(string); key != "" {
			head.IssueKey = &key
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

func (h *Harness) pr(n int, action string) map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	row := h.heads[n]
	if row == nil {
		h.t.Fatalf("pull request #%d was never opened", n)
	}
	payload := map[string]any{"kind": "pr", "action": action, "number": strconv.Itoa(n), "head_sha": row.head, "head_ref": row.headRef,
		"base_ref": row.baseRef, "draft": "false", "issue_key": row.issue, "title": fmt.Sprintf("feat: pull request %d", n), "head_repo": row.headRepo}
	return payload
}

func (h *Harness) Open(n int, issue, head, headRef, baseRef string) {
	h.t.Helper()
	h.OpenFrom(n, issue, head, headRef, baseRef, Repo)
}

func (h *Harness) OpenLinked(n int, issue, head, headRef, baseRef string) {
	h.t.Helper()
	h.Open(n, issue, head, headRef, baseRef)
	h.Exec(`insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		issue, fmt.Sprintf("https://github.com/%s/pull/%d", Repo, n))
}

func (h *Harness) OpenFrom(n int, issue, head, headRef, baseRef, headRepo string) {
	h.t.Helper()
	h.mu.Lock()
	h.heads[n] = &headRow{head: head, headRef: headRef, baseRef: baseRef, issue: issue, headRepo: headRepo}
	h.mu.Unlock()
	h.GitHub.update(n, func(p *Pull) {
		p.Head, p.HeadRef, p.BaseRef, p.Cross = head, headRef, baseRef, headRepo != Repo
	})
	h.Deliver(h.pr(n, "opened"))
}

func (h *Harness) Push(n int, head string) {
	h.t.Helper()
	if h.PushUnread(n, head) {
		h.refresh()
	}
}

func (h *Harness) PushUnread(n int, head string) bool {
	h.t.Helper()
	h.mu.Lock()
	h.heads[n].head = head
	h.mu.Unlock()
	var queued bool
	h.GitHub.update(n, func(p *Pull) { queued, p.Head, p.Queued = p.Queued, head, false })
	h.Deliver(h.pr(n, "synchronize"))
	return queued
}

func (h *Harness) Enqueue(n int) string {
	h.queue(n, true)
	return queueGroupHead(h.pr(n, "enqueued")["head_sha"].(string))
}
func (h *Harness) Dequeue(n int) { h.queue(n, false) }

func (h *Harness) queue(n int, queued bool) {
	h.t.Helper()
	if err := h.TryQueue(n, queued); err != nil {
		h.t.Fatalf("refresh the window's reads: %v", err)
	}
}

func (h *Harness) TryQueue(n int, queued bool) error {
	h.t.Helper()
	h.MoveUnread(n, queued)
	return delivery.NewWindowReconcile(h.Store.Pool, h.client, h.CI, []string{Repo}, nil).Refresh(h.t.Context())
}

func (h *Harness) MoveUnread(n int, queued bool) {
	h.t.Helper()
	payload := h.pr(n, "enqueued")
	if !queued {
		payload["action"] = "dequeued"
	}
	head := payload["head_sha"].(string)
	h.GitHub.update(n, func(p *Pull) { p.Head, p.Queued = head, queued })
	h.Deliver(payload)
}

func (h *Harness) Stack(n, number int, trunk string) {
	h.t.Helper()
	h.GitHub.update(n, func(p *Pull) { p.Stack = &PullStack{Number: number, Trunk: trunk} })
	payload := h.pr(n, "edited")
	payload["stack_read"], payload["stack_number"], payload["stack_base_ref"] = "true", strconv.Itoa(number), trunk
	h.Deliver(payload)
}

func (h *Harness) Retarget(n int, base string) {
	h.t.Helper()
	h.mu.Lock()
	h.heads[n].baseRef = base
	h.mu.Unlock()
	h.GitHub.update(n, func(p *Pull) { p.BaseRef, p.Queued = base, false })
	h.Deliver(h.pr(n, "edited"))
}

func (h *Harness) Retitle(n int, title string, labels ...string) {
	h.t.Helper()
	payload := h.pr(n, "edited")
	payload["title"], payload["labels"] = title, labels
	h.Deliver(payload)
}

func (h *Harness) Approve(n int, commit string) {
	h.t.Helper()
	h.ApproveAs(n, "alice", commit)
}

func (h *Harness) ApproveAs(n int, reviewer, commit string) {
	h.t.Helper()
	h.review(n, reviewer, commit, "APPROVED")
	h.refresh()
}

func (h *Harness) RequestChanges(n int, reviewer, commit string) {
	h.t.Helper()
	h.review(n, reviewer, commit, "CHANGES_REQUESTED")
	h.refresh()
}

func (h *Harness) ApproveUnread(n int, commit string) {
	h.t.Helper()
	h.review(n, "alice", commit, "APPROVED")
}

func (h *Harness) review(n int, reviewer, commit, state string) {
	h.t.Helper()
	h.mu.Lock()
	h.reviews++
	id := h.reviews
	h.heads[n].reviewID = id
	h.mu.Unlock()
	at := time.Now().UTC().Add(time.Duration(id) * time.Millisecond)
	h.GitHub.update(n, func(p *Pull) {
		others := slices.DeleteFunc(slices.Clone(p.Approvals), func(r Review) bool { return r.Reviewer == reviewer })
		p.Approvals = append(others, Review{Reviewer: reviewer, Commit: commit, WriteAccess: true, State: state, ID: int64(id), SubmittedAt: at})
	})
	h.Deliver(map[string]any{"kind": "review", "action": "submitted", "number": strconv.Itoa(n), "author": reviewer, "review_id": strconv.Itoa(id),
		"state": strings.ToLower(state), "commit_id": commit, "head_sha": commit, "submitted_at": at.Format(time.RFC3339Nano)})
}

func (h *Harness) Refresh() {
	h.t.Helper()
	h.refresh()
}

func (h *Harness) Dismiss(n int) {
	h.t.Helper()
	h.mu.Lock()
	id := int64(h.heads[n].reviewID)
	h.mu.Unlock()
	h.dismiss(n, id, func(r Review) bool { return r.ID == id })
}

func (h *Harness) DismissOf(n int, reviewer string) {
	h.t.Helper()
	h.dismiss(n, 0, func(r Review) bool { return r.Reviewer == reviewer })
}

func (h *Harness) dismiss(n int, id int64, which func(Review) bool) {
	h.t.Helper()
	h.mu.Lock()
	head := h.heads[n].head
	h.mu.Unlock()
	reviewer := "alice"
	h.GitHub.update(n, func(p *Pull) {
		p.Approvals = slices.Clone(p.Approvals)
		for i := range p.Approvals {
			if which(p.Approvals[i]) {
				p.Approvals[i].Dismissed = true
				id, reviewer = p.Approvals[i].ID, p.Approvals[i].Reviewer
			}
		}
	})
	h.Deliver(map[string]any{"kind": "review", "action": "dismissed", "number": strconv.Itoa(n), "author": reviewer, "review_id": strconv.FormatInt(id, 10), "head_sha": head})
}

func (h *Harness) Settle(n int, head string, failed ...string) {
	h.t.Helper()
	h.CI.Failed(head, failed...)
	h.SettleAsRecorded(n, head)
}

func (h *Harness) SettleAsRecorded(n int, head string) {
	h.t.Helper()
	state, _, _ := h.CI.Head(h.t.Context(), "o", "r", strconv.Itoa(n), head)
	summary := cistore.SummaryOf(state)
	summary.Number = strconv.Itoa(n)
	raw, err := json.Marshal(summary)
	if err != nil {
		h.t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		h.t.Fatal(err)
	}
	h.Deliver(payload)
}

func (h *Harness) PushMain(before, after string) {
	h.t.Helper()
	h.GitHub.mu.Lock()
	h.GitHub.base = after
	h.GitHub.mu.Unlock()
	h.Deliver(map[string]any{"kind": "push", "ref": "refs/heads/main", "before": before, "after": after})
}

func (h *Harness) MergeGroup(head string) {
	h.t.Helper()
	h.Deliver(map[string]any{"kind": "merge_group", "action": "checks_requested", "head_sha": head, "head_ref": "gh-readonly-queue/main/pr-1", "base_sha": h.Origin.SHA("main")})
}

func (h *Harness) Work() string {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.work == "" {
		h.work = h.Origin.Clone(h.t)
	}
	return h.work
}

func (h *Harness) Commit(parent, message string, files map[string]string) string {
	h.t.Helper()
	h.mu.Lock()
	if h.work == "" {
		defer h.mu.Unlock()
		return h.Origin.commitOnOrigin(h.t, parent, message, files)
	}
	h.mu.Unlock()
	return h.Origin.Commit(h.t, h.Work(), parent, message, files)
}

func (h *Harness) TryReconcile() error {
	h.t.Helper()
	return delivery.NewWindowReconcile(h.Store.Pool, h.client, h.CI, []string{Repo}, nil).Pass(h.t.Context())
}

func (h *Harness) Reconcile() {
	h.t.Helper()
	if err := delivery.NewWindowReconcile(h.Store.Pool, h.client, h.CI, []string{Repo}, nil).Pass(h.t.Context()); err != nil {
		h.t.Fatalf("the window reconcile: %v", err)
	}
}

func (h *Harness) refresh() {
	h.t.Helper()
	if err := delivery.NewWindowReconcile(h.Store.Pool, h.client, h.CI, []string{Repo}, nil).Refresh(h.t.Context()); err != nil {
		h.t.Fatalf("refresh the window's reads: %v", err)
	}
}

func (h *Harness) Pass() time.Time {
	h.t.Helper()
	return h.Evaluator.Pass(h.t.Context())
}

func (h *Harness) Posted() []PostedCheckRun {
	return h.GitHub.Posted()
}

func (g *GitHub) LandLatePatch(run PostedCheckRun) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.posted = append(g.posted, run)
}

func (g *GitHub) Posted() []PostedCheckRun {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.posted)
}

func appClient(t *testing.T, gh *GitHub, options ...githubapp.Option) *githubapp.Client {
	return appClientWithID(t, gh, 1, options...)
}

func appClientWithID(t *testing.T, gh *GitHub, id int64, options ...githubapp.Option) *githubapp.Client {
	t.Helper()
	_, pemText := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ID: id, ClientID: "Iv1.mergewindow", PEM: pemText}, githubtest.Server(t, githubtest.Spec{Handle: gh.serve}), options...)
	if err != nil || client == nil {
		t.Fatalf("the App client: %v", err)
	}
	return client
}

func (h *Harness) GitHubClient(options ...githubapp.Option) *githubapp.Client {
	return appClient(h.t, h.GitHub, options...)
}

func (h *Harness) GitHubClientWithID(id int64) *githubapp.Client {
	return appClientWithID(h.t, h.GitHub, id)
}

func (g *GitHub) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/"+Repo+"/pulls/") {
		g.recordPullRead(r)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if strings.Contains(path, "/check-runs") && (r.Method == http.MethodPost || r.Method == http.MethodPatch) {
		g.attempts++
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		writer, known := g.writers[token]
		if !known {
			g.t.Error("check write did not use a scoped Checks write token")
			g.encode(w, http.StatusForbidden, map[string]any{"message": "read-only token"})
			return
		}
		if !writer {
			g.encode(w, http.StatusUnauthorized, map[string]any{"message": "bad credentials"})
			return
		}
		if g.failCount > 0 && r.Method == g.failMethod {
			g.failCount--
			if g.failStatus == http.StatusUnauthorized {
				g.writers[token] = false
			}
			if g.failStatus == http.StatusNotFound && r.Method == http.MethodPatch {
				id, _ := strconv.ParseInt(path[strings.LastIndex(path, "/")+1:], 10, 64)
				delete(g.runs, id)
			}
			body := g.failBody
			if body == "" {
				body = `{"message":"injected check write refusal"}`
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(g.failStatus)
			_, _ = w.Write([]byte(body))
			return
		}
	}
	switch {
	case r.Method == http.MethodGet && path == "/app":
		g.publicationAppReads++
		if g.appReadStatus != 0 {
			g.encode(w, g.appReadStatus, map[string]any{"message": "App read failed"})
			return
		}
		g.encode(w, http.StatusOK, map[string]any{"id": 1, "slug": "merge-window-test"})
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/check-runs") && strings.Contains(path, "/commits/"):
		g.publicationReads++
		filter := r.URL.Query().Get("filter")
		checkName := r.URL.Query().Get("check_name")
		if (checkName != checknames.MergeWindowCheck && checkName != checknames.DispatchVerificationCheck) || (filter != "latest" && filter != "all") || r.URL.Query().Get("per_page") != "100" {
			g.t.Errorf("unbounded or unfiltered check observation: %s", r.URL)
		}
		if g.publicationReadFailures > 0 {
			g.publicationReadFailures--
			g.encode(w, g.publicationReadStatus, map[string]any{"message": "injected publication read refusal"})
			return
		}
		_, suffix, _ := strings.Cut(path, "/commits/")
		head, _, _ := strings.Cut(suffix, "/")
		accepted := map[int64]PostedCheckRun{}
		var ids []int64
		for _, p := range g.posted {
			if p.Head != head || p.Name != checkName {
				continue
			}
			if appID := r.URL.Query().Get("app_id"); appID != "" && appID != strconv.FormatInt(g.runApp(p.ID), 10) {
				continue
			}
			if _, exists := g.runs[p.ID]; !exists {
				continue
			}
			if p.Method == http.MethodPost {
				accepted[p.ID] = p
				ids = append(ids, p.ID)
			} else {
				run := accepted[p.ID]
				run.Title, run.Summary = p.Title, p.Summary
				if p.Conclusion != "" {
					run.Conclusion = p.Conclusion
				}
				accepted[p.ID] = run
			}
		}
		if filter == "latest" && len(ids) > 0 {
			latest := ids[0]
			for _, id := range ids[1:] {
				a, b := accepted[id], accepted[latest]
				if a.CompletedAt.After(b.CompletedAt) || (a.CompletedAt.Equal(b.CompletedAt) && id > latest) {
					latest = id
				}
			}
			ids = []int64{latest}
		}
		total := len(ids)
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		start := min(max(page-1, 0)*100, total)
		end := min(start+100, total)
		if filter == "all" && end < total {
			githubtest.LinkNextPage(w, r, max(page, 1)+1)
		}
		runs := []any{}
		for _, id := range ids[start:end] {
			run := accepted[id]
			runs = append(runs, map[string]any{"id": run.ID, "name": run.Name, "head_sha": head,
				"conclusion": run.Conclusion, "completed_at": run.CompletedAt, "app": map[string]any{"id": g.runApp(id)},
				"external_id": run.ExternalID, "output": map[string]any{"title": run.Title, "summary": run.Summary}})
		}
		g.encode(w, http.StatusOK, map[string]any{"total_count": total, "check_runs": runs})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/"+Repo+"/check-runs/"):
		g.runReads++
		if g.runReadStatus != 0 {
			g.encode(w, g.runReadStatus, map[string]any{"message": "read failed"})
			return
		}
		id, _ := strconv.ParseInt(path[strings.LastIndex(path, "/")+1:], 10, 64)
		head, ok := g.runs[id]
		if !ok {
			g.encode(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		g.encode(w, http.StatusOK, map[string]any{"id": id, "name": checknames.MergeWindowCheck, "head_sha": head, "app": map[string]any{"id": g.runApp(id)}})
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/installation"):
		owner, _, _ := strings.Cut(strings.TrimPrefix(path, "/repos/"), "/")
		id := g.installations[owner]
		if id == 0 {
			id = 1
		}
		g.encode(w, http.StatusOK, map[string]any{"id": id, "app_slug": "merge-window-test", "permissions": map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read", "checks": g.checks}})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/") && strings.Count(path, "/") == 3:
		repo := strings.TrimPrefix(path, "/repos/")
		index := slices.Index(g.scopedRepos, repo)
		if index < 0 {
			index = len(g.scopedRepos)
			g.scopedRepos = append(g.scopedRepos, repo)
		}
		g.encode(w, http.StatusOK, map[string]any{"id": index + 1, "full_name": repo})
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/app/installations/") && strings.HasSuffix(path, "/access_tokens"):
		var grant struct {
			RepositoryIDs []int             `json:"repository_ids"`
			Permissions   map[string]string `json:"permissions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&grant); err != nil || len(grant.Permissions) == 0 {
			g.t.Errorf("token mint must request explicit permissions: %v", err)
			g.encode(w, http.StatusUnprocessableEntity, map[string]any{"message": "permissions required"})
			return
		}
		allowed := map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read", "checks": g.checks}
		for name, access := range grant.Permissions {
			if maximum := allowed[name]; maximum != access && !(maximum == "write" && access == "read") {
				g.encode(w, http.StatusUnprocessableEntity, map[string]any{"message": "permission is not granted to this installation"})
				return
			}
		}
		token := "fake merge-window read token"
		var scope []map[string]any
		if len(grant.RepositoryIDs) > 0 {
			id := grant.RepositoryIDs[0]
			if len(grant.RepositoryIDs) != 1 || id <= 0 || id > len(g.scopedRepos) || len(grant.Permissions) != 1 {
				g.t.Errorf("invalid scoped mint: %+v", grant)
				g.encode(w, http.StatusUnprocessableEntity, map[string]any{"message": "token must be scoped"})
				return
			}
			scope = []map[string]any{{"id": id, "full_name": g.scopedRepos[id-1]}}
		}
		switch {
		case grant.Permissions["checks"] == "write":
			if len(scope) != 1 {
				g.t.Error("writer was not scoped to a repository")
				g.encode(w, http.StatusUnprocessableEntity, map[string]any{"message": "writer must be scoped"})
				return
			}
			if g.checkMints == nil {
				g.checkMints = map[string]int{}
			}
			g.checkMints[scope[0]["full_name"].(string)]++
			if g.checkMintFailures > 0 && scope[0]["full_name"] == g.checkMintRepo {
				g.checkMintFailures--
				if g.checkMintRetryAfter > 0 {
					w.Header().Set("Retry-After", strconv.Itoa(int(g.checkMintRetryAfter/time.Second)))
				}
				g.encode(w, g.checkMintStatus, map[string]any{"message": "injected check token mint refusal"})
				return
			}
			if g.writers == nil {
				g.writers = make(map[string]bool)
			}
			token = fmt.Sprintf("fake merge-window checks token %d", len(g.writers)+1)
			g.writers[token] = true
		case len(scope) == 1 && grant.Permissions["contents"] == "read":
			token = "fake merge-window contents token"
		}
		if g.minted == nil {
			g.minted = map[string]bool{}
		}
		g.minted[token] = true
		g.encode(w, http.StatusCreated, map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "permissions": grant.Permissions, "repositories": scope})
	case r.Method == http.MethodPost && path == "/graphql":
		g.graphQL(w, r)
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/rules/branches/main"):
		checks := make([]map[string]string, 0, len(g.requiredChecks))
		for _, name := range g.requiredChecks {
			checks = append(checks, map[string]string{"context": name})
		}
		rules := []any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": checks}}}
		if g.codeOwners != "" {
			rules = append(rules, map[string]any{"type": "pull_request", "parameters": map[string]any{
				"required_approving_review_count": 1, "require_code_owner_review": true, "require_last_push_approval": false,
				"dismiss_stale_reviews_on_push": false, "required_review_thread_resolution": false}})
		}
		g.encode(w, http.StatusOK, rules)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/check-runs"):
		var run struct {
			Name, Status, Conclusion string
			HeadSHA                  string `json:"head_sha"`
			ExternalID               string `json:"external_id"`
			Output                   struct{ Title, Summary string }
			CompletedAt              time.Time `json:"completed_at"`
		}
		if err := json.NewDecoder(r.Body).Decode(&run); err != nil || (run.Name != checknames.MergeWindowCheck && run.Name != checknames.DispatchVerificationCheck) || run.Status != "completed" || !commitid.Valid(run.HeadSHA) {
			g.t.Errorf("a check run create the window should not make: %+v, %v", run, err)
		}
		var fault *CheckCreateFault
		if f := g.checkCreateFault; f != nil && f.Head == run.HeadSHA && f.Conclusion == run.Conclusion {
			fault, g.checkCreateFault = f, nil
			if f.Before != nil {
				g.mu.Unlock()
				f.Before()
				g.mu.Lock()
			}
		}
		g.nextRun++
		id := g.nextRun
		g.runs[id] = run.HeadSHA
		g.posted = append(g.posted, PostedCheckRun{Method: http.MethodPost, ID: id, Name: run.Name, Status: run.Status, Head: run.HeadSHA, Conclusion: run.Conclusion, Title: run.Output.Title, Summary: run.Output.Summary,
			Token: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ExternalID: run.ExternalID, CompletedAt: run.CompletedAt})
		if fault != nil {
			if fault.After != nil {
				g.mu.Unlock()
				fault.After()
				g.mu.Lock()
			}
			if fault.LoseResponse {
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":`))
				return
			}
			if fault.Status != 0 {
				g.encode(w, fault.Status, map[string]any{"message": "injected answer to a create GitHub took"})
				return
			}
		}
		g.encode(w, http.StatusCreated, map[string]any{"id": id})
	case r.Method == http.MethodPatch && strings.Contains(path, "/check-runs/"):
		id, _ := strconv.ParseInt(path[strings.LastIndex(path, "/")+1:], 10, 64)
		var patch struct {
			Conclusion, Status string
			Output             struct{ Title, Summary string }
		}
		head, ok := g.runs[id]
		if err := json.NewDecoder(r.Body).Decode(&patch); err != nil || !ok {
			g.t.Errorf("a patch of run %d: %v (known run %v)", id, err, ok)
		}
		g.posted = append(g.posted, PostedCheckRun{Method: http.MethodPatch, ID: id, Name: g.latestCheckName(id), Status: patch.Status, Conclusion: patch.Conclusion, Head: head, Title: patch.Output.Title, Summary: patch.Output.Summary,
			Token: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")})
		g.encode(w, http.StatusOK, map[string]any{"id": id})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/"+Repo+"/pulls/"):
		g.pullAnswer(w, path)
	default:
		githubtest.Unexpected(g.t, w, r)
	}
}

func (g *GitHub) latestCheckName(id int64) string {
	for _, run := range g.posted {
		if run.Method == http.MethodPost && run.ID == id {
			return run.Name
		}
	}
	return ""
}

func (g *GitHub) encode(w http.ResponseWriter, status int, v any) {
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		g.t.Errorf("encode the fake GitHub's answer: %v", err)
	}
}

func (g *GitHub) node(p Pull, query string) map[string]any {
	project := func(list []Review, writersOnly bool) []any {
		reviews := []any{}
		for i, a := range list {
			if writersOnly && !a.WriteAccess {
				continue
			}
			id, at, state := a.ID, a.SubmittedAt, a.State
			if state == "" {
				state = "APPROVED"
			}
			if id == 0 {
				id = int64(100*p.Number + i + 1)
			}
			if at.IsZero() {
				at = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			}
			if a.Dismissed {
				state = "DISMISSED"
			}
			node := map[string]any{"databaseId": id, "state": state, "submittedAt": at.Format(time.RFC3339Nano),
				"author": map[string]any{"login": a.Reviewer}, "commit": map[string]any{"oid": a.Commit}}
			reviews = append(reviews, node)
		}
		return reviews
	}
	var stack any
	if p.Stack != nil {
		stack = map[string]any{"number": p.Stack.Number, "baseRefName": p.Stack.Trunk}
	}
	node := map[string]any{"number": p.Number, "state": "OPEN", "headRefOid": p.Head, "headRefName": p.HeadRef, "baseRefName": p.BaseRef,
		"isCrossRepository": p.Cross, "isDraft": false, "isInMergeQueue": p.Queued, "stack": stack,
		"title": p.Title, "labels": map[string]any{"nodes": labelNodes(p.Labels)}}
	if p.Mergeable != "" {
		node["mergeable"] = p.Mergeable
	}
	if strings.Contains(query, "latestOpinionatedReviews(") {
		node["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": p.MoreReviewPages, "endCursor": "page-1"},
			"nodes": project(p.Approvals, strings.Contains(query, "writersOnly:true"))}
	}
	return node
}

func (p Pull) approved() bool {
	return slices.ContainsFunc(p.Approvals, func(a Review) bool { return a.WriteAccess && !a.Dismissed && (a.State == "" || a.State == "APPROVED") })
}

func queueGroupHead(head string) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte("merge group of "+head)))
}

func labelNodes(names []string) []any {
	nodes := make([]any, len(names))
	for i, name := range names {
		nodes[i] = map[string]any{"name": name}
	}
	return nodes
}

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
		if g.queueFailures > 0 {
			g.queueFailures--
			g.encode(w, http.StatusOK, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "INTERNAL", "message": "Something went wrong while executing your query."}}})
			return
		}
		var entries []any
		for _, p := range g.sorted() {
			if p.Queued {
				var pull any = map[string]any{"number": p.Number, "headRefOid": p.Head}
				if g.queuePullsHidden {
					pull = nil
				}
				entries = append(entries, map[string]any{"headCommit": map[string]any{"oid": queueGroupHead(p.Head)}, "pullRequest": pull,
					"position": len(entries) + 1, "state": "AWAITING_CHECKS"})
			}
		}
		data["repository"] = map[string]any{"nameWithOwner": Repo, "isPrivate": g.private, "defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": g.base}},
			"mergeQueue": map[string]any{"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": entries}}}
	case strings.Contains(body.Query, "pullRequests(states:OPEN"):
		pulls := g.sorted()
		cursor, _ := body.Variables["cursor"].(string)
		start, _ := strconv.Atoi(cursor)
		end := min(start+100, len(pulls))
		nodes := make([]any, end-start)
		for i, p := range pulls[start:end] {
			nodes[i] = g.node(p, body.Query)
		}
		data["repository"] = map[string]any{"nameWithOwner": Repo,
			"pullRequests": map[string]any{"pageInfo": map[string]any{"hasNextPage": end < len(pulls), "endCursor": strconv.Itoa(end)}, "nodes": nodes}}
	case strings.Contains(body.Query, "search("):
		var nodes []any
		for _, p := range g.sorted() {
			if p.approved() && !g.staleSearch {
				nodes = append(nodes, g.node(p, body.Query))
			}
		}
		data["search"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}
	case strings.Contains(body.Query, "root:object("):
		repository := map[string]any{"root": map[string]any{"oid": body.Variables["root"]}}
		for _, alias := range []string{"a", "b", "c"} {
			repository[alias] = nil
			if expression, _ := body.Variables[alias].(string); g.codeOwners != "" && strings.HasSuffix(expression, ":.github/CODEOWNERS") {
				repository[alias] = map[string]any{"__typename": "Blob", "text": g.codeOwners, "isTruncated": false, "isBinary": false}
			}
		}
		data["repository"] = repository
	default:
		repository := map[string]any{"nameWithOwner": Repo}
		for i := 0; ; i++ {
			n, ok := body.Variables[fmt.Sprintf("n%d", i)].(float64)
			if !ok {
				break
			}
			alias := fmt.Sprintf("p%d", i)
			if p, found := g.pulls[int(n)]; found {
				repository[alias] = g.node(p, body.Query)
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

func (g *GitHub) sorted() []Pull {
	var pulls []Pull
	for n := 0; len(pulls) < len(g.pulls); n++ {
		if p, ok := g.pulls[n]; ok {
			pulls = append(pulls, p)
		}
	}
	return pulls
}
