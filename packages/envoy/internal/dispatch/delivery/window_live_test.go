package delivery

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestWindowReconcileLive runs the production Pass, with its waits, against GitHub through gh
// and gh's configured credential, and writes each read's first answer, every call and the pass's
// log lines to DISPATCH_WINDOW_LIVE_DIR: the answers delivery/testdata/window_*.json hold, and the
// measurement docs/site/src/content/docs/dispatch/server/merge-window.md gives. The reconcile's client holds the
// local fixture's installation token, which reaches only the local proxy: each read the proxy
// passes on, and each read of the closed-pull control and the stack schema, is a gh subprocess,
// which sends GitHub whatever credential gh is configured with, never the fixture's token. No App
// private key is read by the test. Set DISPATCH_WINDOW_LIVE=1 to run it, and
// DISPATCH_WINDOW_LIVE_REPOS to read other repositories than cybermonklabs/legion.
// A targeted read also records GitHub's current review, checks and rules for the sampled heads.
func TestWindowReconcileLive(t *testing.T) {
	// Not parallel: its 4-minute verdict reads a complete pass's wall-clock time against real
	// GitHub (testwait.Now), which the package's other tests running beside it would slow.
	if os.Getenv("DISPATCH_WINDOW_LIVE") != "1" {
		t.Skip("set DISPATCH_WINDOW_LIVE=1 to measure complete reads against GitHub")
	}
	out := os.Getenv("DISPATCH_WINDOW_LIVE_DIR")
	if out == "" {
		t.Fatal("DISPATCH_WINDOW_LIVE_DIR must name a private capture directory")
	}
	repos := []string{"cybermonklabs/legion"}
	if value := os.Getenv("DISPATCH_WINDOW_LIVE_REPOS"); value != "" {
		repos = strings.Split(value, ",")
	}
	pool, ctx := deliveryTestPool(t)
	fake := newFakeGitHub(t)
	var mu sync.Mutex
	var calls []map[string]any
	captures := map[string]any{}
	var metrics bytes.Buffer
	t.Cleanup(func() {
		for kind, capture := range captures {
			data, err := json.MarshalIndent(capture, "", "  ")
			if err != nil {
				t.Error(err)
				continue
			}
			if err := os.WriteFile(filepath.Join(out, "window_"+kind+".json"), append(data, '\n'), 0600); err != nil {
				t.Error(err)
			}
		}
		if err := os.WriteFile(filepath.Join(out, "window_metrics.jsonl"), metrics.Bytes(), 0600); err != nil {
			t.Error(err)
		}
		data, err := json.MarshalIndent(calls, "", "  ")
		if err != nil {
			t.Error(err)
			return
		}
		if err := os.WriteFile(filepath.Join(out, "window_calls.json"), append(data, '\n'), 0600); err != nil {
			t.Error(err)
		}
	})
	proxy := func(w http.ResponseWriter, r *http.Request) {
		args := []string{"api", strings.TrimPrefix(r.URL.RequestURI(), "/"), "--include"}
		var input []byte
		kind := "rules"
		if r.Method == http.MethodPost {
			args = []string{"api", "graphql", "--include", "--input", "-"}
			var err error
			input, err = io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				http.Error(w, "cannot read query", 500)
				return
			}
			var request struct {
				Query     string
				Variables map[string]any
			}
			if err := json.Unmarshal(input, &request); err != nil {
				t.Error(err)
				http.Error(w, "invalid query", 500)
				return
			}
			switch {
			case strings.Contains(request.Query, "mergeQueue"):
				kind = "queue"
			case strings.Contains(request.Query, "pullRequests(states:OPEN"):
				kind = "open"
			case strings.Contains(request.Query, "statusCheckRollup"):
				kind = "readiness"
			default:
				kind = "direct"
			}
		}
		command := exec.CommandContext(r.Context(), "gh", args...)
		command.Stdin = bytes.NewReader(input)
		var stderr bytes.Buffer
		command.Stderr = &stderr
		started := testwait.Now()
		output, callErr := command.Output()
		elapsed := testwait.Now().Sub(started)
		response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(output)), r)
		if err != nil {
			t.Errorf("gh %v: %v (%v); %s", args, err, callErr, stderr.String())
			http.Error(w, "live GitHub read failed", 502)
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Error(err)
			http.Error(w, "cannot read GitHub response", 502)
			return
		}
		var data any
		if err := json.Unmarshal(body, &data); err != nil {
			t.Error(err)
			http.Error(w, "invalid GitHub JSON", 502)
			return
		}
		mu.Lock()
		gh := append([]string{"gh"}, args...)
		calls = append(calls, map[string]any{"kind": kind, "command": gh, "request": json.RawMessage(input), "elapsed_seconds": elapsed.Seconds(), "status": response.StatusCode})
		if _, exists := captures[kind]; !exists {
			about := fmt.Sprintf("GitHub's answer to the merge window reconcile's %s read, captured on %s by TestWindowReconcileLive (DISPATCH_WINDOW_LIVE=1) through gh's configured credential, not the fixture's installation token: `%s`", kind, time.Now().UTC().Format(time.DateOnly), strings.Join(gh, " "))
			if len(input) > 0 {
				about += ", with request on its standard input"
			}
			captures[kind] = map[string]any{"about": about + ".", "command": gh, "request": json.RawMessage(input), "response": data}
		}
		mu.Unlock()
		for key, values := range response.Header {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(body)
	}
	fake.handle("POST /graphql", proxy)
	fake.handle("GET /repos/{owner}/{repo}/rules/branches/{branch}", proxy)
	logger := slog.New(slog.NewJSONHandler(&metrics, nil))
	run := func(repo string) *WindowReconcile {
		t.Helper()
		r := NewWindowReconcile(pool, fake.newTestClient(), &windowTestCI{present: false}, []string{repo}, logger)
		// The pass runs on the production clock, with its waits, against real GitHub: its own
		// deadline (windowPassTimeout) ends a pass still reading past its 4 minutes with that
		// deadline's error, which fails the row. The time read here is the row's own verdict on
		// those 4 minutes, which holds whatever windowPassTimeout is, and the log line's
		// measurement (docs/site/src/content/docs/dispatch/server/merge-window.md, complete passes).
		start := testwait.Now()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("%s complete Pass: %v", repo, err)
		}
		elapsed := testwait.Now().Sub(start)
		if elapsed > 4*time.Minute {
			t.Fatalf("%s complete Pass took %s", repo, elapsed)
		}
		t.Logf("%s complete Pass: %s", repo, elapsed)
		return r
	}
	// The fixture does not forward REST head repair. Seed the open head rows for the sample.
	for _, repo := range repos {
		numbers := seedLiveHeads(t, ctx, pool, repo)
		liveObservedReadiness(t, ctx, run(repo), repo, numbers)
	}
	// A closed pull request with a retained positive observation is absent from the open list.
	// It must receive a direct read that marks the retained head closed.
	for _, repo := range repos {
		body, err := exec.CommandContext(ctx, "gh", "api", "repos/"+repo+"/pulls?state=closed&per_page=1").Output()
		if err != nil {
			t.Fatal(err)
		}
		var closed []struct {
			Number int `json:"number"`
			Head   struct {
				SHA string `json:"sha"`
			} `json:"head"`
		}
		if err := json.Unmarshal(body, &closed); err != nil || len(closed) != 1 || closed[0].Head.SHA == "" {
			t.Fatalf("closed-pull direct-read control: %s, %v", body, err)
		}
		if _, err := pool.Exec(ctx, `
			insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
			values ($1, $2, $3, '{"review":"APPROVED"}')`, repo, closed[0].Number, closed[0].Head.SHA); err != nil {
			t.Fatal(err)
		}
		run(repo)
		var left bool
		if err := pool.QueryRow(ctx, `
			select closed_head is distinct from head_sha from pull_request_window_facts
			where repo = $1 and number = $2`, repo, closed[0].Number).Scan(&left); err != nil || left {
			t.Fatalf("the direct read left #%d eligible for retained reads: %t (%v)", closed[0].Number, left, err)
		}
	}
	if _, ok := captures["direct"]; !ok {
		t.Fatal("direct-read control did not issue a query")
	}
	captures["stack_schema"] = liveStackSchema(t, ctx, repos)
	t.Logf("captured %d real GitHub calls in %s", len(calls), out)
}

func liveObservedReadiness(t *testing.T, ctx context.Context, r *WindowReconcile, repo string, numbers []int) {
	t.Helper()
	if len(numbers) == 0 {
		t.Fatalf("%s: no open pull requests with approval to sample", repo)
	}
	scope, err := settingRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	before, err := ReadWindow(ctx, r.pool, repo)
	if err != nil || before.Repository == nil || before.Repository.DefaultBranch == "" {
		t.Fatalf("%s ordinary read did not supply a default branch: %v, %v", repo, before.Repository, err)
	}
	target := windowReadinessRepo{windowRepo: scope, trunk: before.Repository.DefaultBranch}
	if err := r.readReadinessBatch(ctx, target, numbers, &windowPassCost{}); err != nil {
		t.Fatalf("%s targeted readiness read: %v", repo, err)
	}
	after, err := ReadWindow(ctx, r.pool, repo)
	if err != nil {
		t.Fatal(err)
	}
	withRules := 0
	for _, p := range after.PullRequests {
		if !slices.Contains(numbers, p.Head.Number) {
			continue
		}
		if p.Facts == nil || p.Facts.GitHubReadiness == nil {
			t.Fatalf("%s#%d has no current GitHub observation", repo, p.Head.Number)
		}
		o := p.Facts.GitHubReadiness
		if o.Head != p.Head.HeadSHA || o.BaseRef != p.Head.BaseRef || o.ReadAt.IsZero() || o.Review == "" || o.Conflict == "" {
			t.Fatalf("%s#%d has incomplete GitHub readiness: %+v", repo, p.Head.Number, o)
		}
		if o.Rules != nil {
			if o.Rules.Ref != target.trunk || o.HeadChecks == nil || o.HeadChecks.Commit != o.Head {
				t.Fatalf("%s#%d has rules or checks for the wrong branch or head: %+v", repo, p.Head.Number, o)
			}
			withRules++
		}
		t.Logf("%s#%d at %s: review %s, conflict %s, rules %+v", repo, p.Head.Number, o.Head, o.Review, o.Conflict, o.Rules)
	}
	if withRules == 0 {
		t.Fatalf("%s: no sampled pull request supplied effective rules and checks at its head", repo)
	}
}

// seedLiveHeads seeds the open approvals sampled by the targeted read.
func seedLiveHeads(t *testing.T, ctx context.Context, pool *store.Pool, repo string) []int {
	t.Helper()
	body, err := exec.CommandContext(ctx, "gh", "pr", "list", "-R", repo, "--search", "review:approved", "--limit", "5",
		"--json", "number,headRefOid,headRefName,baseRefName").Output()
	if err != nil {
		t.Fatalf("list %s's approved pull requests: %v", repo, err)
	}
	var pulls []struct {
		Number  int    `json:"number"`
		Head    string `json:"headRefOid"`
		HeadRef string `json:"headRefName"`
		BaseRef string `json:"baseRefName"`
	}
	if err := json.Unmarshal(body, &pulls); err != nil {
		t.Fatalf("%s's approved pull requests: %s, %v", repo, body, err)
	}
	numbers := make([]int, 0, len(pulls))
	for _, p := range pulls {
		head := PullRequestHead{Repo: repo, Number: p.Number, HeadSHA: p.Head, HeadRef: p.HeadRef, BaseRef: p.BaseRef, State: "open"}
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("seed the head row of %s#%d: %v", repo, p.Number, err)
		}
		numbers = append(numbers, p.Number)
	}
	return numbers
}

// liveStackSchema captures GitHub's GraphQL schema of a pull request's stack, which the list and
// the direct read ask for (windowPullSelection) in place of a REST read of each pull request, and
// every stacked pull request among the newest 1,000 of each repository, the most a search pages to.
// Introspection allows two uses of __Type.fields in one query, so the schema is two queries.
func liveStackSchema(t *testing.T, ctx context.Context, repos []string) map[string]any {
	t.Helper()
	gh := func(command ...string) []byte {
		t.Helper()
		body, err := exec.CommandContext(ctx, "gh", command...).Output()
		if err != nil {
			t.Fatalf("gh %v: %v", command, err)
		}
		return body
	}
	var commands [][]string
	var responses []any
	for _, query := range []string{
		`{stack:__type(name:"PullRequestStack"){fields{name type{kind name ofType{kind name}}}} entry:__type(name:"PullRequestStackEntry"){fields{name type{kind name ofType{kind name}}}}}`,
		`{pull:__type(name:"PullRequest"){fields{name type{kind name ofType{kind name}}}}}`,
	} {
		command := []string{"api", "graphql", "-f", "query=" + query}
		var response struct {
			Data map[string]struct {
				Fields []map[string]any `json:"fields"`
			} `json:"data"`
		}
		if err := json.Unmarshal(gh(command...), &response); err != nil {
			t.Fatalf("gh %v: %v", command, err)
		}
		// PullRequest has over a hundred fields: keep the two the window reads.
		if pull, ok := response.Data["pull"]; ok {
			pull.Fields = slices.DeleteFunc(pull.Fields, func(f map[string]any) bool { return f["name"] != "stack" && f["name"] != "stackEntry" })
			response.Data["pull"] = pull
		}
		commands, responses = append(commands, append([]string{"gh"}, command...)), append(responses, response)
	}
	stacked := map[string][]any{}
	for _, repo := range repos {
		command := []string{"api", "graphql", "--paginate", "-f", `query=query($endCursor:String){search(type:ISSUE,query:"repo:` + repo + ` is:pr",first:100,after:$endCursor){pageInfo{hasNextPage endCursor} nodes{... on PullRequest{number stack{number baseRefName size} stackEntry{position}}}}}`,
			"--jq", `.data.search.nodes[] | select(.stack != null)`}
		commands = append(commands, append([]string{"gh"}, command...))
		stacked[repo] = []any{}
		for line := range strings.Lines(string(gh(command...))) {
			var pull any
			if err := json.Unmarshal([]byte(line), &pull); err != nil {
				t.Fatalf("a stacked pull request of %s: %v", repo, err)
			}
			stacked[repo] = append(stacked[repo], pull)
		}
	}
	return map[string]any{
		"about": fmt.Sprintf("GitHub's GraphQL schema of pull request stacks and the stacked pull requests among the newest 1,000 of each repository read, captured on %s by TestWindowReconcileLive through gh's configured credential with the commands below; "+
			"the PullRequest type is cut to its stack and stackEntry fields. The window reads stack{number baseRefName} in its list and direct reads. "+
			"Where stacked lists no pull request for a repository, no stack object was there to capture, and its shape is this schema's.", time.Now().UTC().Format(time.DateOnly)),
		"commands":  commands,
		"responses": responses,
		"stacked":   stacked,
	}
}
