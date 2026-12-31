package delivery_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

func TestInvalidatedFileListRecoversAndPublishesWithoutREST(t *testing.T) {
	t.Parallel()
	t.Run("same merge base", func(t *testing.T) { testInvalidatedFileListRecovery(t, true) })
	t.Run("changed merge base", func(t *testing.T) { testInvalidatedFileListRecovery(t, false) })
}

func testInvalidatedFileListRecovery(t *testing.T, sameMergeBase bool) {
	const repo = mergewindowtest.Repo
	const ownersFile = "recovery/ @alice\n"
	ctx := t.Context()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.FactWait = -1
	h.RequireCodeOwnerReview(ownersFile)
	h.Issue("ACME-1", "ACME", 1, "A")

	origin := h.Origin.Repository()
	base := h.Origin.SHA("main")
	h.Origin.Git(t, origin, "update-ref", "refs/heads/main", base, "")
	integrated := h.Commit(base, "change later integrated into main", map[string]string{
		"recovery/already-landed.txt": "already landed\n",
	})
	head := h.Commit(integrated, "pull request finishes the change", map[string]string{
		"recovery/owner.txt": "requires alice\n",
	})
	liveBase := h.Commit(integrated, "main after integrating the first change", map[string]string{
		".github/CODEOWNERS":     ownersFile,
		"main-only-recovery.txt": "main only\n",
	})
	h.Open(1, "ACME-1", head, "recovery", "main")
	h.GitHub.Edit(1, func(p *mergewindowtest.Pull) {
		p.Mergeable = "MERGEABLE"
		p.Approvals = []mergewindowtest.Review{{Reviewer: "alice", Commit: head, WriteAccess: true}}
	})
	h.Settle(1, head)

	if got := h.Origin.Git(t, origin, "merge-base", "--all", liveBase, head); got != integrated {
		t.Fatalf("fixture's live merge base = %q, want %s", got, integrated)
	}
	returnedBase, wantProof := integrated, "same_merge_base"
	if !sameMergeBase {
		returnedBase, wantProof = base, "merge_base_changed"
	}
	if got := h.Origin.Git(t, origin, "merge-base", "--all", returnedBase, head); got != returnedBase {
		t.Fatalf("fixture's reported merge base = %q, want %s", got, returnedBase)
	}
	gitFiles := strings.Fields(h.Origin.Git(t, origin, "diff", "--name-only", "--diff-filter=A", returnedBase+"..."+head))
	github := &fileRecoveryGitHub{liveBase: liveBase, returnedBase: returnedBase, head: head, files: gitFiles}
	client := h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: github}))
	reconcile := delivery.NewWindowReconcile(h.Store.Pool, client, h.CI, []string{repo}, nil)

	cacheRoot := t.TempDir()
	cache := filepath.Join(cacheRoot, repo)
	worker := httptest.NewServer(conflicts.NewHandler(cacheRoot, "file://"+filepath.Join(cacheRoot, "no-origin"), 1))
	t.Cleanup(worker.Close)
	var coldProofs, warmProofs atomic.Int32
	wantPull := conflicts.FileListBasePair{Base: returnedBase, Head: head}
	workerHTTP := &http.Client{Transport: fileRecoveryTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/file-list-bases" || req.GetBody == nil {
			return nil, fmt.Errorf("unexpected file-list proof request: %s %s", req.Method, req.URL.Path)
		}
		body, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		defer body.Close()
		var question conflicts.FileListBaseRequest
		if err := json.NewDecoder(body).Decode(&question); err != nil {
			return nil, err
		}
		if question.Repo != repo || question.LiveBase != liveBase || !slices.Equal(question.Pulls, []conflicts.FileListBasePair{wantPull}) {
			return nil, fmt.Errorf("unexpected file-list proof question: %+v", question)
		}
		res, err := worker.Client().Transport.RoundTrip(req)
		if err != nil {
			return nil, err
		}
		switch res.StatusCode {
		case http.StatusServiceUnavailable:
			coldProofs.Add(1)
		case http.StatusOK:
			data, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil {
				return nil, err
			}
			var proof struct {
				Repo     string `json:"repo"`
				LiveBase string `json:"live_base"`
				Answers  []struct {
					Pull   conflicts.FileListBasePair `json:"pull"`
					Status string                     `json:"status"`
				} `json:"answers"`
			}
			if err := json.Unmarshal(data, &proof); err != nil {
				return nil, err
			}
			if proof.Repo != repo || proof.LiveBase != liveBase || len(proof.Answers) != 1 ||
				proof.Answers[0].Pull != wantPull || proof.Answers[0].Status != wantProof {
				return nil, fmt.Errorf("unexpected warm-cache base proof: %s", data)
			}
			res.Body = io.NopCloser(bytes.NewReader(data))
			warmProofs.Add(1)
		}
		return res, nil
	})}
	reconcile.WithFileListBaseWorker(conflicts.NewClient(worker.URL, workerHTTP))
	checkProofs := func(step string, wantCold, wantWarm int32) {
		t.Helper()
		cold, warm := coldProofs.Load(), warmProofs.Load()
		if cold != wantCold || warm != wantWarm {
			t.Fatalf("%s: worker returned %d cold HTTP 503 responses and %d expected warm HTTP 200 responses, want %d and %d",
				step, cold, warm, wantCold, wantWarm)
		}
	}

	fullRead := func(step, expectedBase string) time.Time {
		t.Helper()
		if err := reconcile.Pass(ctx); err != nil {
			t.Fatalf("%s: full repository reconcile: %v", step, err)
		}
		var readAt time.Time
		var gotBase string
		if err := h.Store.Pool.QueryRow(ctx, `select base_sha, complete_read_at
			from merge_window_repositories where repo = $1`, repo).Scan(&gotBase, &readAt); err != nil {
			t.Fatalf("%s: UNKNOWN: read the repository's full-read record: %v", step, err)
		}
		if gotBase != expectedBase {
			t.Fatalf("%s: full read named base %s, want %s", step, gotBase, expectedBase)
		}
		return readAt
	}
	fileList := func(step string, wantCount int, wantFiles []string) (time.Time, bool) {
		t.Helper()
		var gotHead, gotBase, unread string
		var files []string
		var readAt time.Time
		var count int
		err := h.Store.Pool.QueryRow(ctx, `select c.head_sha, c.base_ref, c.files, c.unread, f.read_at, f.changed_files
			from merge_window_current_file_lists c join pull_request_window_files f using (repo, number)
			where c.repo = $1 and c.number = 1`, repo).Scan(&gotHead, &gotBase, &files, &unread, &readAt, &count)
		if err != nil {
			t.Errorf("%s: no readable current file row for #%d at %s: %v", step, 1, head, err)
			return time.Time{}, false
		}
		if gotHead != head || gotBase != "main" || unread != "" || count != wantCount || !slices.Equal(files, wantFiles) {
			t.Errorf("%s: current list at %s on %s is %v (count %d, unread %q), want %v (count %d, complete) at %s on main",
				step, gotHead, gotBase, files, count, unread, wantFiles, wantCount, head)
			return readAt, false
		}
		return readAt, true
	}
	requireFenced := func(step string) {
		t.Helper()
		var current bool
		err := h.Store.Pool.QueryRow(ctx, `select exists (
			select from merge_window_current_file_lists where repo = $1 and number = 1)`, repo).Scan(&current)
		if err != nil || current {
			t.Fatalf("%s: current file list = %t, want it still invalidated: %v", step, current, err)
		}
	}
	openListReads := func() int {
		count := 0
		for _, query := range h.GitHub.GraphQLQueries() {
			if strings.Contains(query, "pullRequests(states:OPEN") {
				count++
			}
		}
		return count
	}
	restFileReads := func() int {
		count := 0
		for _, request := range h.GitHub.PullReads() {
			if strings.HasSuffix(request.Path, "/files") {
				count++
			}
		}
		return count
	}

	beforeInitialLists := openListReads()
	initialRead := fullRead("seed the complete list from REST", base)
	checkProofs("after the initial reconcile", 0, 0)
	if got := openListReads() - beforeInitialLists; got != 1 {
		t.Fatalf("the initial reconcile sent %d GraphQL open-pull-list requests, want 1", got)
	}
	oldAt, ok := fileList("before invalidation", 2, []string{"recovery/already-landed.txt", "recovery/owner.txt"})
	if !ok {
		t.FailNow()
	}
	initialREST := restFileReads()
	if initialREST != 1 {
		t.Fatalf("REST observer saw %d file-list requests in the positive control, want 1", initialREST)
	}

	var budgetAt time.Time
	if err := h.Store.Pool.QueryRow(ctx, `insert into merge_window_file_bootstrap_budget as budget (singleton, used, last_admitted_at)
		values (true, 360, clock_timestamp()) on conflict (singleton) do update
		set used = excluded.used, last_admitted_at = excluded.last_admitted_at returning budget.last_admitted_at`).Scan(&budgetAt); err != nil {
		t.Fatal(err)
	}
	checkBudget := func(step string) {
		t.Helper()
		var used int
		var last time.Time
		var inHour bool
		err := h.Store.Pool.QueryRow(ctx, `select used, last_admitted_at, last_admitted_at > clock_timestamp() - interval '1 hour'
			from merge_window_file_bootstrap_budget where singleton`).Scan(&used, &last, &inHour)
		if err != nil {
			t.Fatalf("%s: UNKNOWN: catch-up budget row: %v", step, err)
		}
		if used != 360 || !last.Equal(budgetAt) || !inHour {
			t.Fatalf("%s: catch-up budget has used=%d at %s, inside the hold hour=%t, want all 360 still spent at %s", step, used, last, inHour, budgetAt)
		}
		if got := restFileReads(); got != initialREST {
			t.Fatalf("%s: GitHub received %d new REST file-list calls with the catch-up budget spent", step, got-initialREST)
		}
	}
	checkBudget("before the base move")
	h.Origin.Git(t, origin, "update-ref", "refs/heads/main", liveBase, base)
	h.PushMain(base, liveBase)

	var invalidatedAt time.Time
	var current, uncertain, keptSameHead bool
	if err := h.Store.Pool.QueryRow(ctx, `select p.invalidated_at, p.uncertain, f.head_sha = $2 and f.read_at = $3,
		exists (select from merge_window_current_file_lists c where c.repo = p.repo and c.number = 1)
		from merge_window_base_force_pushes p join pull_request_window_files f using (repo, base_ref)
		where p.repo = $1 and p.base_ref = 'main' and f.number = 1`, repo, head, oldAt).
		Scan(&invalidatedAt, &uncertain, &keptSameHead, &current); err != nil {
		t.Fatalf("UNKNOWN: read the invalidation and old saved file row: %v", err)
	}
	if !uncertain || !keptSameHead || current || !invalidatedAt.After(oldAt) {
		t.Fatalf("flagless push invalidation = %s, uncertain=%t, same saved head and read=%t, current=%t, want the older list fenced",
			invalidatedAt, uncertain, keptSameHead, current)
	}

	coldRead := fullRead("cold Git cache", liveBase)
	checkProofs("after the cold-cache reconcile", 1, 0)
	if !coldRead.After(initialRead) || !coldRead.After(invalidatedAt) {
		t.Fatalf("the cold-cache pass did not record a fresh complete read: %s (old read %s, invalidation %s)", coldRead, initialRead, invalidatedAt)
	}
	checkBudget("after the cold-cache read")
	requireFenced("after the cold-cache read")
	var ownersCurrent bool
	if err := h.Store.Pool.QueryRow(ctx, `select base_sha = $2 and path = '.github/CODEOWNERS' and content = $3 and unread = ''
		from merge_window_code_owners where repo = $1`, repo, liveBase, ownersFile).Scan(&ownersCurrent); err != nil || !ownersCurrent {
		t.Fatalf("cold Git cache: base CODEOWNERS is current and readable = %t, want true: %v", ownersCurrent, err)
	}
	h.Clock.Set(coldRead.Add(time.Second))
	h.Pass()
	const coldTitle = "Not judged: #1 waits for changed files or CODEOWNERS data for it"
	unread, posted := h.GitHub.LatestCheckRun(head)
	if !posted || unread.Head != head || unread.Name != "merge-window" || unread.Status != "completed" ||
		unread.Conclusion != "action_required" || unread.Title != coldTitle {
		t.Fatalf("cold cache publication = %+v (posted %t), want completed action_required titled %q", unread, posted, coldTitle)
	}
	requireFenced("after the cold-cache publication")
	t.Logf("cold cache published action_required as check run %d at unchanged head %s", unread.ID, head)

	if err := os.MkdirAll(filepath.Dir(cache), 0o700); err != nil {
		t.Fatal(err)
	}
	h.Origin.Git(t, origin, "init", "--bare", cache)
	h.Origin.Git(t, cache, "fetch", "--no-tags", h.Origin.URL()+"/"+repo+".git", liveBase+":refs/heads/main", head+":refs/heads/recovery")
	beforeWarmLists := openListReads()
	warmRead := fullRead("warm Git cache", liveBase)
	checkProofs("after the warm-cache reconcile", 1, 1)
	if !warmRead.After(coldRead) {
		t.Fatalf("the warm-cache pass did not record a later complete read: %s <= %s", warmRead, coldRead)
	}
	checkBudget("after the warm-cache read")
	if sameMergeBase {
		freshAt, restored := fileList("after the warm reconcile and before publication", 1, []string{"recovery/owner.txt"})
		if !restored {
			t.FailNow()
		}
		if !freshAt.After(coldRead) {
			t.Fatalf("recovered list was written at %s, want a read after the cold reconcile at %s", freshAt, coldRead)
		}
	} else {
		requireFenced("after the warm reconcile with a changed merge base")
	}
	h.Clock.Set(warmRead.Add(time.Second))
	h.Pass()
	checkBudget("after the warm-cache publication")
	if got := openListReads() - beforeWarmLists; got != 1 {
		t.Fatalf("the warm reconcile and evaluation sent %d GraphQL open-pull-list requests, want 1", got)
	}
	if !sameMergeBase {
		requireFenced("after evaluating the pull with a changed merge base")
		run, posted := h.GitHub.LatestCheckRun(head)
		if !posted || run.Head != head || run.Name != "merge-window" || run.Status != "completed" ||
			run.Conclusion != "action_required" || run.Title != coldTitle {
			t.Fatalf("changed merge base publication = %+v (posted %t), want the unread action_required at the same head", run, posted)
		}
		t.Logf("warm HTTP 200 proof found a changed merge base and left %s unread", head)
		return
	}
	clear, posted := h.GitHub.LatestCheckRun(head)
	if !posted || clear.Head != head || clear.Name != "merge-window" || clear.Status != "completed" || clear.Conclusion != "success" ||
		clear.Title != "No ready pull request of higher delivery rank conflicts with #1" || clear.ID <= unread.ID || clear.CompletedAt.Before(unread.CompletedAt) {
		t.Fatalf("recovery publication = %+v (posted %t), want a newer completed clearance after action_required run %d at the same head", clear, posted, unread.ID)
	}
	if _, ok := fileList("after publishing the recovered judgment", 1, []string{"recovery/owner.txt"}); !ok {
		t.FailNow()
	}
	t.Logf("warm cache restored recovery/owner.txt and posted success as check run %d at unchanged head %s: one GraphQL open list, zero REST file reads, all 360 requests still spent", clear.ID, head)
}

type fileRecoveryTransport func(*http.Request) (*http.Response, error)

func (f fileRecoveryTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type fileRecoveryGitHub struct {
	liveBase, returnedBase, head string
	files                        []string
}

func (g *fileRecoveryGitHub) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost || githubtest.Path(req.URL.Path) != "/graphql" {
		return http.DefaultTransport.RoundTrip(req)
	}
	if req.GetBody == nil {
		return nil, fmt.Errorf("cannot inspect the GraphQL fixture request without consuming it")
	}
	body, err := req.GetBody()
	if err != nil {
		return nil, err
	}
	defer body.Close()
	var query struct{ Query string }
	if err := json.NewDecoder(body).Decode(&query); err != nil {
		return nil, err
	}
	res, err := http.DefaultTransport.RoundTrip(req)
	if !strings.Contains(query.Query, "pullRequests(states:OPEN") {
		return res, err
	}
	if err != nil || res.StatusCode != http.StatusOK || !strings.Contains(query.Query, "files(first:") {
		return res, err
	}
	defer res.Body.Close()
	var response struct {
		Data struct {
			Repository struct {
				DefaultBranch any    `json:"defaultBranchRef,omitempty"`
				Name          string `json:"nameWithOwner"`
				Pulls         struct {
					PageInfo json.RawMessage  `json:"pageInfo"`
					Nodes    []map[string]any `json:"nodes"`
				} `json:"pullRequests"`
			} `json:"repository"`
			RateLimit json.RawMessage `json:"rateLimit"`
		} `json:"data"`
		Errors json.RawMessage `json:"errors,omitempty"`
	}
	if err := json.NewDecoder(res.Body).Decode(&response); err != nil {
		return nil, err
	}
	repo := &response.Data.Repository
	if len(repo.Pulls.Nodes) != 1 || repo.Pulls.Nodes[0]["number"] != float64(1) || repo.Pulls.Nodes[0]["headRefOid"] != g.head {
		return nil, fmt.Errorf("expected exactly one open pull request, #1 at %s, in the file recovery query, got %v", g.head, repo.Pulls.Nodes)
	}
	pull := repo.Pulls.Nodes[0]
	repo.DefaultBranch = map[string]any{"name": "main", "target": map[string]any{"oid": g.liveBase}}
	pull["baseRefOid"], pull["changedFiles"], pull["additions"], pull["deletions"] = g.returnedBase, len(g.files), len(g.files), 0
	nodes := make([]map[string]string, 0, len(g.files))
	for _, path := range g.files {
		nodes = append(nodes, map[string]string{"path": path, "changeType": "ADDED"})
	}
	pull["files"] = map[string]any{"totalCount": len(nodes), "pageInfo": map[string]bool{"hasNextPage": false}, "nodes": nodes}
	encoded, err := json.Marshal(response)
	if err != nil {
		return nil, err
	}
	res.Body = io.NopCloser(bytes.NewReader(encoded))
	res.Header.Del("Content-Length")
	res.ContentLength = int64(len(encoded))
	return res, nil
}
