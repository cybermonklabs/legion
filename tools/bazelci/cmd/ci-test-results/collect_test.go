package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/sjawhar/legion/tools/bazelci/github"
)

// fakeGitHub answers the REST routes collect, analyze --previous and main-record read, from the
// maps a test fills. Every answer carries the rate headers of budget.
type fakeGitHub struct {
	mu      sync.Mutex
	commits []map[string]any
	runs    map[int64]map[string]any
	jobs    map[int64][]map[string]any
	// attemptJobs answers one attempt's jobs, keyed "run/attempt", where a test gives them; jobs
	// answers every other attempt.
	attemptJobs map[string][]map[string]any
	artifacts   map[int64][]map[string]any
	archives    map[int64][]byte
	// gitCommits answers /git/commits/{sha}; tested, the commit a run's invocations name where it
	// is not the run's head.
	gitCommits map[string]map[string]any
	tested     map[int64]string
	// bad counts the 502 answers a path gets before its real answers.
	bad       map[string]int
	remaining int
	requests  []string
}

func newFakeGitHub() *fakeGitHub {
	return &fakeGitHub{runs: map[int64]map[string]any{}, jobs: map[int64][]map[string]any{}, attemptJobs: map[string][]map[string]any{}, artifacts: map[int64][]map[string]any{}, archives: map[int64][]byte{},
		gitCommits: map[string]map[string]any{}, tested: map[int64]string{}, bad: map[string]int{}, remaining: 14000}
}

func (f *fakeGitHub) serve(t *testing.T) *gh.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests = append(f.requests, r.URL.Path)
		w.Header().Set("X-RateLimit-Limit", "15000")
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(f.remaining))
		// Each answer spends one call of the budget.
		f.remaining--
		path := strings.TrimPrefix(r.URL.Path, "/repos/o/r")
		parts := strings.Split(strings.Trim(path, "/"), "/")
		page := r.URL.Query().Get("page")
		if f.bad[path] > 0 {
			f.bad[path]--
			http.Error(w, `{"message": "Server Error"}`, http.StatusBadGateway)
			return
		}
		answer := func(v any) {
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Error(err)
			}
		}
		switch {
		case len(parts) == 3 && parts[0] == "actions" && parts[1] == "artifacts":
			id, _ := strconv.ParseInt(parts[2], 10, 64)
			for _, list := range f.artifacts {
				for _, a := range list {
					if a["id"] == id {
						answer(a)
						return
					}
				}
			}
			http.NotFound(w, r)
		case path == "/commits":
			if page != "1" {
				answer([]any{})
				return
			}
			answer(f.commits)
		case path == "/actions/workflows/ci.yaml/runs":
			var list []map[string]any
			if page == "1" {
				for _, id := range slices.Sorted(func(yield func(int64) bool) {
					for id := range f.runs {
						if !yield(id) {
							return
						}
					}
				}) {
					list = append(list, f.answerRun(id))
				}
			}
			answer(map[string]any{"total_count": len(f.runs), "workflow_runs": list})
		case len(parts) == 3 && parts[0] == "actions" && parts[1] == "runs":
			id, _ := strconv.ParseInt(parts[2], 10, 64)
			if _, ok := f.runs[id]; ok {
				answer(f.answerRun(id))
				return
			}
			http.NotFound(w, r)
		case len(parts) == 6 && parts[1] == "runs" && parts[5] == "jobs":
			id, _ := strconv.ParseInt(parts[2], 10, 64)
			jobs, ok := f.attemptJobs[parts[2]+"/"+parts[4]]
			if !ok {
				jobs = f.jobs[id]
			}
			answer(map[string]any{"total_count": len(jobs), "jobs": jobs})
		case len(parts) == 4 && parts[1] == "runs" && parts[3] == "artifacts":
			id, _ := strconv.ParseInt(parts[2], 10, 64)
			answer(map[string]any{"total_count": len(f.artifacts[id]), "artifacts": f.artifacts[id]})
		case path == "/actions/artifacts":
			var all []map[string]any
			for _, list := range f.artifacts {
				for _, a := range list {
					if a["name"] == r.URL.Query().Get("name") {
						all = append(all, a)
					}
				}
			}
			answer(map[string]any{"total_count": len(all), "artifacts": all})
		case len(parts) == 3 && parts[0] == "git" && parts[1] == "commits":
			commit, ok := f.gitCommits[parts[2]]
			if !ok {
				http.NotFound(w, r)
				return
			}
			answer(commit)
		case len(parts) == 4 && parts[1] == "artifacts" && parts[3] == "zip":
			id, _ := strconv.ParseInt(parts[2], 10, 64)
			archive, ok := f.archives[id]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return gh.NewClient(server.URL, "o/r", "token")
}

// run adds a run of ci.yaml.
func (f *fakeGitHub) run(id int64, event, branch, head, tree, status, conclusion string, created time.Time, fork bool) {
	headRepo := map[string]any{"id": 1, "full_name": "o/r"}
	if fork {
		headRepo = map[string]any{"id": 2, "full_name": "fork/r"}
	}
	f.runs[id] = map[string]any{"id": id, "run_attempt": 1, "path": ".github/workflows/ci.yaml", "event": event, "head_branch": branch,
		"head_sha": head, "status": status, "conclusion": conclusion, "created_at": created.Format(time.RFC3339),
		"repository": map[string]any{"id": 1, "full_name": "o/r"}, "head_repository": headRepo, "head_commit": map[string]any{"id": head, "tree_id": tree}}
}

// answerRun is the run as GitHub answers it: its reusable workflows were called at the commit it
// checked out, f.tested[id] for a run whose invocations name one, else its head.
func (f *fakeGitHub) answerRun(id int64) map[string]any {
	run := maps.Clone(f.runs[id])
	checkedOut := f.tested[id]
	if checkedOut == "" {
		checkedOut, _ = run["head_sha"].(string)
	}
	run["referenced_workflows"] = []map[string]any{{"path": "o/r/.github/workflows/ci-job-test.yaml@" + checkedOut, "sha": checkedOut}}
	return run
}

// gitCommit adds a commit to the git database the fake answers from.
func (f *fakeGitHub) gitCommit(sha, tree string, parents ...string) {
	var list []map[string]any
	for _, p := range parents {
		list = append(list, map[string]any{"sha": p})
	}
	f.gitCommits[sha] = map[string]any{"sha": sha, "tree": map[string]any{"sha": tree}, "parents": list}
}

// artifact adds an artifact to run whose archive holds, at dir inside it, the shape's two native
// files, a targets.txt and an invocation.json naming the run and the commit it tested (f.tested,
// or the run's head). With no shape it holds no native file: the upload of a test process that
// ended before Bazel wrote its build events.
func (f *fakeGitHub) artifact(t *testing.T, id, run int64, name, dir, shapeName string) {
	t.Helper()
	commit := f.tested[run]
	if commit == "" {
		commit = f.runs[run]["head_sha"].(string)
	}
	members := map[string][]byte{
		"invocation.json": fmt.Appendf(nil, `{"head":%q,"run_id":"%d","plan_run_attempt":"1","run_attempt":"1"}`, commit, run),
		"targets.txt":     []byte("//:x\n"),
	}
	for _, file := range []string{"bep.json", "execution-log.binpb.zst"} {
		if shapeName == "" {
			break
		}
		content, err := os.ReadFile(filepath.Join("..", "..", "testdata", "bazel", shapeName, file))
		if err != nil {
			t.Fatal(err)
		}
		members[file] = content
	}
	if dir != "" {
		for member, content := range maps.Clone(members) {
			delete(members, member)
			members[dir+"/"+member] = content
		}
	}
	f.store(t, id, run, name, members)
}

// store adds an artifact to run whose archive holds members.
func (f *fakeGitHub) store(t *testing.T, id, run int64, name string, members map[string][]byte) {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, member := range slices.Sorted(maps.Keys(members)) {
		w, err := z.Create(member)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(members[member]); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	f.archives[id] = buf.Bytes()
	f.artifacts[run] = append(f.artifacts[run], map[string]any{"id": id, "name": name, "size_in_bytes": buf.Len(), "expired": false,
		"created_at": time.Now().UTC().Format(time.RFC3339), "workflow_run": map[string]any{"id": run, "head_sha": f.runs[run]["head_sha"], "head_branch": f.runs[run]["head_branch"], "repository_id": 1, "head_repository_id": 1}})
}

func TestCollectReadsThePopulationAndNamesWhatItCouldNotRead(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub()
	at := windowEnd.Add(-5 * time.Hour)
	main1, tree1 := strings.Repeat("a", 40), strings.Repeat("b", 40)
	f.commits = []map[string]any{{"sha": main1, "commit": map[string]any{"tree": map[string]any{"sha": tree1}, "committer": map[string]any{"date": at.Format(time.RFC3339)}}}}
	// On main by its head: read whole.
	f.run(101, "schedule", "main", main1, tree1, "completed", "success", at, false)
	f.artifact(t, 1011, 101, "bazel-bep-envoy-go-alone-1", "", "flaky")
	f.artifact(t, 1012, 101, "configured-plan", "", "cold")
	// A train run whose tree landed on main: read whole.
	f.run(102, "workflow_dispatch", "force-march/g1", strings.Repeat("c", 40), tree1, "completed", "success", at, false)
	f.artifact(t, 1021, 102, "bazel-bep-daemon-go-race-1", "daemon-go-race", "cold")
	// A failed pull-request run, which tested the merge of its head into main: only its failed
	// jobs' artifacts.
	f.run(103, "pull_request", "feature", strings.Repeat("d", 40), strings.Repeat("e", 40), "completed", "failure", at, false)
	f.tested[103] = strings.Repeat("9", 40)
	f.gitCommit(f.tested[103], strings.Repeat("8", 40), main1, strings.Repeat("d", 40))
	f.jobs[103] = []map[string]any{{"id": 1, "name": "envoy-go / envoy-go-alone (1)", "conclusion": "failure"}, {"id": 2, "name": "lint / lint", "conclusion": "success"}}
	f.artifact(t, 1031, 103, "bazel-bep-envoy-go-alone-1", "", "failure")
	f.artifact(t, 1032, 103, "bazel-bep-lint-lint-1", "", "cold")
	// A fork's run, a run still going and a successful pull-request run: none read.
	f.run(104, "pull_request", "fork-branch", strings.Repeat("f", 40), "", "completed", "failure", at, true)
	f.run(105, "pull_request", "slow", strings.Repeat("1", 40), "", "in_progress", "", at, false)
	f.run(106, "pull_request", "green", strings.Repeat("2", 40), "", "completed", "success", at, false)
	client := f.serve(t)
	file := collected(t, client, collectOptions{from: windowEnd.Add(-24 * time.Hour), through: windowEnd, workers: 2})

	read := map[int64]string{}
	for _, r := range file.Runs {
		read[r.ID] = r.Read + "/" + r.MainBy
	}
	want := map[int64]string{101: "whole/head", 102: "whole/tree", 103: "failed-jobs/", 106: "none/"}
	if fmt.Sprint(read) != fmt.Sprint(want) {
		t.Errorf("runs read %v, want %v", read, want)
	}
	var artifacts []string
	for _, inv := range file.Invocations {
		artifacts = append(artifacts, fmt.Sprintf("%d:%s:%d", inv.Artifact, inv.Directory, len(inv.Rows)))
	}
	if want := []string{"1011::2", "1021:daemon-go-race:3", "1031::1"}; !slices.Equal(artifacts, want) {
		t.Errorf("invocations %v, want %v", artifacts, want)
	}
	// The run still going is the next reading's: pending, and not unread.
	if len(file.Unread) != 0 || !file.Complete || len(file.Pending) != 1 || file.Pending[0].ID != 105 || !strings.Contains(file.Pending[0].Reason, "had not completed") {
		t.Errorf("unread %+v, complete %v, pending %+v; want run 105 pending and the file complete", file.Unread, file.Complete, file.Pending)
	}
	if file.Invocations[0].RunAttempt != 1 || file.Invocations[0].ArtifactSHA256 == "" || file.Invocations[0].UUID == "" {
		t.Errorf("invocation identity %+v", file.Invocations[0])
	}
}

// collected is collect's file, failing the test on its error.
func collected(t *testing.T, client *gh.Client, o collectOptions) *rowsFile {
	t.Helper()
	if o.repository == "" {
		o.repository = "o/r"
	}
	if o.scratch == "" {
		o.scratch = t.TempDir()
	}
	file, err := collect(context.Background(), client, o, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func TestUnderTheBudgetsFloorCollectLeavesTheRestToTheNextReadingWithoutWaiting(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub()
	at := windowEnd.Add(-5 * time.Hour)
	main1, tree1 := strings.Repeat("a", 40), strings.Repeat("b", 40)
	f.commits = []map[string]any{{"sha": main1, "commit": map[string]any{"tree": map[string]any{"sha": tree1}}}}
	f.run(101, "schedule", "main", main1, tree1, "completed", "success", at, false)
	f.artifact(t, 1011, 101, "bazel-bep-envoy-go-alone-1", "", "flaky")
	f.run(102, "schedule", "main", main1, tree1, "completed", "success", at, false)
	f.artifact(t, 1021, 102, "bazel-bep-envoy-go-alone-1", "", "failure")
	// The answers say 5,002 calls are left, one fewer each time, so the floor of 5,000 refuses
	// the call after main's commits, the run list, run 101's artifact list and its download.
	f.remaining = 5002
	client := f.serve(t)
	client.KeepBudget(gh.SharedFloor)
	from := windowEnd.Add(-24 * time.Hour)
	first := collected(t, client, collectOptions{from: from, through: windowEnd, workers: 1})
	if len(first.Runs) != 1 || first.Runs[0].ID != 101 || len(first.Pending) != 1 || first.Pending[0].ID != 102 || !strings.Contains(first.Pending[0].Reason, "under the floor") {
		t.Errorf("runs %+v, pending %+v; want run 101 read and run 102 left by the budget", first.Runs, first.Pending)
	}
	if first.Complete || len(first.Unread) != 1 || first.Unread[0].Run != 102 || !strings.Contains(first.Unread[0].Reason, "the next reading reads it") {
		t.Errorf("complete %v, unread %+v; want run 102 named unread", first.Complete, first.Unread)
	}
	if first.Cost.Runs != 2 || !strings.Contains(first.Cost.Left, "under the floor") || len(f.requests) != 4 {
		t.Errorf("cost %+v after requests %v; want 2 runs to read, the budget's refusal, and no request after it", first.Cost, f.requests)
	}

	// The next reading, a process of its own, starts where the first ended and reads the run it
	// left.
	f.remaining = 14000
	next := f.serve(t)
	next.KeepBudget(gh.SharedFloor)
	second := collected(t, next, collectOptions{from: first.Through, through: windowEnd.Add(time.Hour), carried: first.Pending, workers: 1})
	if len(second.Runs) != 1 || second.Runs[0].ID != 102 || len(second.Pending) != 0 || !second.Complete || len(second.Invocations) != 1 {
		t.Errorf("second reading: runs %+v, pending %+v, complete %v, %d invocations; want run 102 read whole", second.Runs, second.Pending, second.Complete, len(second.Invocations))
	}

	// A reading past its time limit starts no run, fetches no carried run, and leaves each to the
	// next one.
	before := len(f.requests)
	late := collected(t, next, collectOptions{from: from, through: windowEnd, workers: 1, stopAt: time.Now().Add(-time.Minute),
		carried: []pendingRun{{ID: 99, CreatedAt: at, Reason: "it had not completed by the cutoff"}}})
	if len(late.Runs) != 0 || len(late.Pending) != 3 || !strings.Contains(late.Cost.Left, "time limit") {
		t.Errorf("past the time limit: runs %+v, pending %+v, left %q; want all three runs left to the next reading", late.Runs, late.Pending, late.Cost.Left)
	}
	if slices.Contains(f.requests[before:], "/repos/o/r/actions/runs/99") {
		t.Errorf("requests %v: want no fetch of carried run 99 past the time limit", f.requests[before:])
	}
}

func TestAReadGitHubAnswersWithA5xxIsTriedAgainAndThenLeftToTheNextReading(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub()
	at := windowEnd.Add(-5 * time.Hour)
	f.commits = []map[string]any{}
	failed := []map[string]any{{"id": 1, "name": "envoy-go / envoy-go-alone (1)", "conclusion": "failure"}}
	for _, id := range []int64{101, 102} {
		f.run(id, "workflow_dispatch", "scratch", strings.Repeat("d", 40), "", "completed", "failure", at, false)
		f.jobs[id] = failed
		f.artifact(t, id*10+1, id, "bazel-bep-envoy-go-alone-1", "", "failure")
	}
	// Run 101's jobs answer 502 twice and then answer; run 102's answer 502 on each try, in pages
	// of 100 and of 30 alike.
	f.bad["/actions/runs/101/attempts/1/jobs"] = 2
	f.bad["/actions/runs/102/attempts/1/jobs"] = 6
	file := collected(t, f.serve(t), collectOptions{from: windowEnd.Add(-24 * time.Hour), through: windowEnd, workers: 2})
	if len(file.Runs) != 1 || file.Runs[0].ID != 101 || len(file.Invocations) != 1 {
		t.Errorf("runs %+v, %d invocations; want run 101 read after its retries", file.Runs, len(file.Invocations))
	}
	if len(file.Pending) != 1 || file.Pending[0].ID != 102 || !strings.Contains(file.Pending[0].Reason, "502") {
		t.Errorf("pending %+v, want run 102 left to the next reading after three 502 answers", file.Pending)
	}
	if len(file.Unread) != 1 || file.Unread[0].Run != 102 || !strings.Contains(file.Unread[0].Reason, "the next reading reads it") {
		t.Errorf("unread %+v, want run 102 named until a later reading reads it", file.Unread)
	}
}

func TestTheDailyReadingOnMainOnlyContinuesTheChain(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "token")
	t.Setenv("GITHUB_REF", "refs/heads/main")
	t.Setenv("GITHUB_WORKFLOW_REF", "o/r/"+dailyWorkflow+"@refs/heads/main")
	out := filepath.Join(t.TempDir(), "rows.json")
	status, err := collectCommand(context.Background(), []string{"--repository", "o/r", "--hours", "48", "--out", out})
	if status != 2 || err == nil || !strings.Contains(err.Error(), "--continue") {
		t.Errorf("a reading of days of its own on main: status %d, error %v; want a refusal naming --continue", status, err)
	}
	// The control: the same reading on another branch passes the check, and fails later only for
	// want of a GitHub to read.
	t.Setenv("GITHUB_REF", "refs/heads/scratch")
	t.Setenv("GITHUB_WORKFLOW_REF", "o/r/"+dailyWorkflow+"@refs/heads/scratch")
	t.Setenv("GITHUB_API_URL", "http://127.0.0.1:1")
	if status, err := collectCommand(context.Background(), []string{"--repository", "o/r", "--hours", "48", "--out", out}); status == 2 || err == nil || strings.Contains(err.Error(), "--continue") {
		t.Errorf("a diagnosis on a branch: status %d, error %v; want it past the check", status, err)
	}
}

func TestAPullRequestRunIsHeldToTheMergeCommitItTested(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub()
	at := windowEnd.Add(-5 * time.Hour)
	main1, tree1 := strings.Repeat("a", 40), strings.Repeat("b", 40)
	main2, tree2 := strings.Repeat("c", 40), strings.Repeat("e", 40)
	f.commits = []map[string]any{
		{"sha": main2, "commit": map[string]any{"tree": map[string]any{"sha": tree2}}},
		{"sha": main1, "commit": map[string]any{"tree": map[string]any{"sha": tree1}}},
	}
	failed := []map[string]any{{"id": 1, "name": "envoy-go / envoy-go-alone (1)", "conclusion": "failure"}}
	pr := func(run int64, head, tested string, artifact int64) {
		f.run(run, "pull_request", "feature", head, strings.Repeat("f", 40), "completed", "failure", at, false)
		f.jobs[run] = failed
		f.tested[run] = tested
		f.artifact(t, artifact, run, "bazel-bep-envoy-go-alone-1", "", "failure")
	}
	// Read: the merge of the run's head into main1, as GitHub checks it out, whose tree landed as
	// main2's.
	head1, merge1 := strings.Repeat("1", 40), strings.Repeat("2", 40)
	f.gitCommit(merge1, tree2, main1, head1)
	pr(101, head1, merge1, 1011)
	// Unread: a commit whose second parent is another head.
	head2, merge2 := strings.Repeat("3", 40), strings.Repeat("4", 40)
	f.gitCommit(merge2, strings.Repeat("5", 40), main1, strings.Repeat("6", 40))
	pr(102, head2, merge2, 1021)
	// Read too: a merge of the head into a base off main, as a pull request on another branch is
	// tested.
	head3, merge3 := strings.Repeat("7", 40), strings.Repeat("8", 40)
	f.gitCommit(merge3, strings.Repeat("5", 40), strings.Repeat("9", 40), head3)
	pr(103, head3, merge3, 1031)
	// Unread: a commit the git database does not hold.
	pr(104, strings.Repeat("0", 40), strings.Repeat("d", 40), 1041)
	// Read, and not on main: a head that is itself a listed commit of main, merged into main1 as a
	// tree main never held.
	merge6 := strings.Repeat("e", 40)
	f.gitCommit(merge6, strings.Repeat("c", 40), main1, main1)
	pr(106, main1, merge6, 1061)
	// Unread: a run of another event names a commit that is not its head.
	f.run(105, "workflow_dispatch", "force-march/g1", strings.Repeat("6", 40), "", "completed", "failure", at, false)
	f.jobs[105] = failed
	f.tested[105] = merge1
	f.artifact(t, 1051, 105, "bazel-bep-envoy-go-alone-1", "", "failure")
	client := f.serve(t)
	file := collected(t, client, collectOptions{from: windowEnd.Add(-24 * time.Hour), through: windowEnd, workers: 2})

	var read []string
	for _, inv := range file.Invocations {
		read = append(read, fmt.Sprintf("%d:%.1s", inv.Artifact, inv.Commit))
	}
	if want := []string{"1011:2", "1031:8", "1061:e"}; !slices.Equal(read, want) {
		t.Errorf("invocations %v, want %v: each bound to the merge commit it tested", read, want)
	}
	runs := map[int64]runFacts{}
	for _, r := range file.Runs {
		runs[r.ID] = r
	}
	// The tested tree chooses what is read and whether the run tested a tree of main.
	if r := runs[101]; r.TestedCommit != merge1 || r.TestedTree != tree2 || r.MainCommit != main2 || r.MainBy != "tree" || r.Read != "whole" {
		t.Errorf("run 101 %+v: want it bound to %s, whose tree is main %s's, and read whole", r, merge1, main2)
	}
	if r := runs[106]; r.TestedCommit != merge6 || r.MainCommit != "" || r.MainBy != "" || r.Read != "failed-jobs" {
		t.Errorf("run 106 %+v: want its head on main to count for nothing, and only its failed jobs read", r)
	}
	reasons := map[int64]string{}
	for _, u := range file.Unread {
		reasons[u.Artifact] = u.Reason
	}
	for artifact, want := range map[int64]string{1021: "are no merge of run 102's head",
		1041: "could not be read", 1051: "GitHub gives run 105 of event workflow_dispatch"} {
		if !strings.Contains(reasons[artifact], want) {
			t.Errorf("artifact %d: unread for %q, want %q", artifact, reasons[artifact], want)
		}
	}
	if len(file.Unread) != 3 || file.Complete {
		t.Errorf("unread %+v, complete %v; want three unread and the reading incomplete", file.Unread, file.Complete)
	}
}

func TestEachInvocationOfAnArtifactIsReadSkippedUnreadOrForeign(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub()
	at := windowEnd.Add(-5 * time.Hour)
	main1, tree1 := strings.Repeat("a", 40), strings.Repeat("b", 40)
	f.commits = []map[string]any{{"sha": main1, "commit": map[string]any{"tree": map[string]any{"sha": tree1}}}}
	native := func(shape, file string) []byte {
		content, err := os.ReadFile(filepath.Join("..", "..", "testdata", "bazel", shape, file))
		if err != nil {
			t.Fatal(err)
		}
		return content
	}
	f.run(101, "schedule", "main", main1, tree1, "completed", "success", at, false)
	// The control: an artifact with its native invocation is read.
	f.artifact(t, 1011, 101, "bazel-bep-envoy-go-alone-1", "", "flaky")
	// Its identity and requested targets, but no build events: the test process ended first.
	f.artifact(t, 1012, 101, "bazel-bep-envoy-go-race-1", "envoy-go-race", "")
	// The leg's requested targets alone, the job having failed before bazel-shards started.
	f.store(t, 1013, 101, "bazel-bep-daemon-go-1", map[string][]byte{"targets.txt": []byte("//:d_test\n")})
	// Diagnostics alone, and a subdirectory's empty request: no invocation, and nothing unread.
	f.store(t, 1014, 101, "bazel-bep-pi-envoy-1", map[string][]byte{"setup.log": []byte("bazelisk download failed\n"), "x/targets.txt": []byte("\n")})
	// Build events another tool wrote, with no invocation.json above them, or with no compact log
	// beside them: foreign. With both, they are read under the leg's identity.
	f.store(t, 1015, 101, "bazel-bep-envoy-go-race-packages-2", map[string][]byte{"uncached/bep.json": native("cold", "bep.json")})
	f.store(t, 1016, 101, "bazel-bep-envoy-go-race-store-2", map[string][]byte{
		"invocation.json":                  fmt.Appendf(nil, `{"head":%q,"run_id":"101","run_attempt":"1"}`, main1),
		"bep.json":                         native("flaky", "bep.json"),
		"execution-log.binpb.zst":          native("flaky", "execution-log.binpb.zst"),
		"targets.txt":                      []byte("//:flaky_test\n"),
		"uncached/bep.json":                native("cold", "bep.json"),
		"uncached/execution-log.binpb.zst": native("cold", "execution-log.binpb.zst"),
		"uncached/targets.txt":             []byte("//:pass_test\n"),
		"uncached-old/bep.json":            native("cold", "bep.json"),
		"uncached-old/targets.txt":         []byte("//:pass_test\n"),
	})
	// A compact log cut short, as a killed Bazel leaves it, beside whole build events.
	cutPair := func(run int64) map[string][]byte {
		return map[string][]byte{
			"invocation.json":         fmt.Appendf(nil, `{"head":%q,"run_id":"%d","run_attempt":"1"}`, main1, run),
			"bep.json":                native("cold", "bep.json"),
			"execution-log.binpb.zst": native("cut", "execution-log.binpb.zst"),
		}
	}
	f.store(t, 1017, 101, "bazel-bep-envoy-go-race-store-3", cutPair(101))
	// Build events and a request at the root with no identity and no compact log, as a branch's own
	// changed CI wrote them (run 49466429193's text-checks leg): foreign. The control, beside a
	// compact log, is this repository's producer with its identity lost: unread.
	f.store(t, 1018, 101, "bazel-bep-text-checks-text-checks-1", map[string][]byte{
		"bep.json":           native("cold", "bep.json"),
		"targets.txt":        []byte("//:pass_test\n"),
		"test-results.jsonl": []byte("{}\n"),
	})
	f.store(t, 1019, 101, "bazel-bep-text-checks-text-checks-2", map[string][]byte{
		"bep.json":                native("cold", "bep.json"),
		"execution-log.binpb.zst": native("cold", "execution-log.binpb.zst"),
		"targets.txt":             []byte("//:pass_test\n"),
	})
	// A cancelled run's invocation that Bazel did not finish is skipped, not unread; one whose
	// build events and log are of two invocations is no unfinished file, and stays unread.
	f.run(102, "schedule", "main", main1, tree1, "completed", "cancelled", at, false)
	f.artifact(t, 1021, 102, "bazel-bep-envoy-go-alone-1", "", "")
	f.store(t, 1022, 102, "bazel-bep-envoy-go-alone-2", map[string][]byte{
		"invocation.json":         fmt.Appendf(nil, `{"head":%q,"run_id":"102","run_attempt":"1"}`, main1),
		"bep.json":                native("flaky", "bep.json"),
		"execution-log.binpb.zst": native("cold", "execution-log.binpb.zst"),
	})
	f.store(t, 1023, 102, "bazel-bep-envoy-go-alone-3", cutPair(102))
	client := f.serve(t)
	file := collected(t, client, collectOptions{from: windowEnd.Add(-24 * time.Hour), through: windowEnd, workers: 2})

	var read []string
	for _, inv := range file.Invocations {
		read = append(read, fmt.Sprintf("%d:%s:%.1s", inv.Artifact, inv.Directory, inv.Commit))
	}
	// uncached/ is read under the leg's invocation.json, which bazel-shards wrote above it.
	if want := []string{"1011::a", "1016::a", "1016:uncached:a"}; !slices.Equal(read, want) {
		t.Errorf("invocations %v, want %v", read, want)
	}
	var unreadArtifacts []int64
	for _, u := range file.Unread {
		switch {
		case u.Run == 102 && strings.Contains(u.Reason, "two invocations"):
		case u.Run == 101 && u.Artifact == 1019 && strings.Contains(u.Reason, "no invocation.json"):
		default:
			t.Errorf("unread %+v: want run 102's mismatched pair, or 1019's lost identity", u)
		}
		unreadArtifacts = append(unreadArtifacts, u.Artifact)
	}
	slices.Sort(unreadArtifacts)
	if !slices.Equal(unreadArtifacts, []int64{1019, 1022}) || file.Complete {
		t.Errorf("unread artifacts %v, complete %v; want 1019 and 1022 unread and the reading incomplete", unreadArtifacts, file.Complete)
	}
	// Run 101 concluded: its leg with no build events, its leg that failed before Bazel started and
	// its cut compact log can never be read.
	var unreadable []int64
	for _, u := range file.Unreadable {
		if u.Run != 101 || !strings.Contains(u.Reason, "no later read can finish it") {
			t.Errorf("unreadable %+v: want run 101's unfinished invocations", u)
		}
		unreadable = append(unreadable, u.Artifact)
	}
	if !slices.Equal(unreadable, []int64{1012, 1013, 1017}) {
		t.Errorf("unreadable artifacts %v, want 1012, 1013 and 1017", unreadable)
	}
	var foreign []string
	for _, u := range file.Foreign {
		foreign = append(foreign, fmt.Sprintf("%d %s", u.Artifact, u.Reason))
	}
	if len(foreign) != 3 || !strings.HasPrefix(foreign[0], `1015 its directory "uncached"`) || !strings.HasPrefix(foreign[1], `1016 its directory "uncached-old"`) || !strings.HasPrefix(foreign[2], `1018 its directory ""`) {
		t.Errorf("foreign %q, want 1015's uncached, 1016's uncached-old and 1018's root", foreign)
	}
	var skipped []int64
	for _, u := range file.Skipped {
		if u.Run != 102 || !strings.Contains(u.Reason, "run 102 was cancelled") {
			t.Errorf("skipped %+v, want run 102's unfinished invocations", u)
		}
		skipped = append(skipped, u.Artifact)
	}
	if !slices.Equal(skipped, []int64{1021, 1023}) {
		t.Errorf("skipped artifacts %v, want 1021 and 1023", skipped)
	}
}

func TestALeftOverAnswerIsNotKeptAndACarriedRunGitHubDoesNotAnswerStaysPending(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub()
	head, merge, tree := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40)
	main1 := strings.Repeat("a", 40)
	f.gitCommit(merge, tree, main1, head)
	f.commits = []map[string]any{}
	at := windowEnd.Add(-5 * time.Hour)
	f.run(77, "pull_request", "feature", head, "", "completed", "failure", at, false)
	client := f.serve(t)
	// The commit read answers 502 on every try of the first check, and then answers.
	f.bad["/git/commits/"+merge] = 3
	tested := &testedCommits{client: client, done: map[string]testedAnswer{}}
	run := runFacts{ID: 77, Event: "pull_request", HeadSHA: head}
	if _, err := tested.check(context.Background(), run, merge); !leftOver(err) {
		t.Fatalf("the first check: %v, want an answer left to the next read", err)
	}
	if got, err := tested.check(context.Background(), run, merge); err != nil || got != tree {
		t.Errorf("the second check: %q, %v; want %s, read again rather than the kept refusal", got, err, tree)
	}
	// A carried run whose read GitHub does not answer stays pending, and named unread.
	f.bad["/actions/runs/88"] = 3
	file := collected(t, client, collectOptions{from: windowEnd.Add(-24 * time.Hour), through: windowEnd, workers: 1, carried: []pendingRun{{ID: 88, CreatedAt: at}}})
	if len(file.Pending) != 1 || file.Pending[0].ID != 88 || len(file.Unread) != 1 || file.Unread[0].Run != 88 {
		t.Errorf("pending %+v, unread %+v; want carried run 88 pending again", file.Pending, file.Unread)
	}
	// The control: once GitHub answers it, the carried run is read.
	f.run(88, "pull_request", "feature", head, "", "completed", "success", at, false)
	again := collected(t, client, collectOptions{from: windowEnd.Add(-24 * time.Hour), through: windowEnd, workers: 1, carried: []pendingRun{{ID: 88, CreatedAt: at}}})
	if len(again.Pending) != 0 || !slices.ContainsFunc(again.Runs, func(r runFacts) bool { return r.ID == 88 }) {
		t.Errorf("pending %+v, runs %+v; want carried run 88 read", again.Pending, again.Runs)
	}
}

func TestAReadingContinuesTheNewestReadingOnMainAndReadsNoOther(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub()
	at := func(hours int) time.Time { return windowEnd.Add(time.Duration(hours) * time.Hour) }
	rows := func(from, through int) rowsFile {
		return rowsFile{Version: rowsVersion, Repository: "o/r", From: at(from), Through: at(through), Complete: true}
	}
	f.publish(t, 1, 11, dailyWorkflow, "main", "success", rowsArtifact, rowsMember, at(-23), rows(-48, -24))
	f.publish(t, 2, 12, dailyWorkflow, "main", "success", rowsArtifact, rowsMember, at(1), rows(-24, 0))
	// A branch's reading, uploaded later, is no link of the chain.
	f.publish(t, 3, 13, dailyWorkflow, "scratch", "success", rowsArtifact, rowsMember, at(2), rows(-24, 1))
	client := f.serve(t)
	got, artifact, err := previousReading(context.Background(), client, t.TempDir())
	if err != nil || artifact != 12 || !got.Through.Equal(windowEnd) {
		t.Fatalf("artifact %d, %v; want artifact 12, the newest reading on main", artifact, err)
	}
	// It read the newest reading alone: no download of artifact 11.
	if slices.Contains(f.requests, "/repos/o/r/actions/artifacts/11/zip") {
		t.Errorf("requests %v: want no read of the older reading", f.requests)
	}
}

func TestAFailedJobReadsOnlyTheArtifactsItCanHaveUploaded(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub()
	at := windowEnd.Add(-5 * time.Hour)
	f.commits = []map[string]any{}
	stamp := func(minutes int) string {
		return at.Add(time.Duration(minutes) * time.Minute).UTC().Format(time.RFC3339)
	}
	created := func(run int64, minutes int) {
		f.artifacts[run][len(f.artifacts[run])-1]["created_at"] = stamp(minutes)
	}
	// Run 120: dispatch-browser's chromium job failed from minute 0 to 10; the other jobs of its
	// caller, and of the longer caller dispatch-browser-pr, ran at other times.
	f.run(120, "workflow_dispatch", "scratch", strings.Repeat("d", 40), "", "completed", "failure", at, false)
	f.jobs[120] = []map[string]any{
		{"id": 1, "name": "dispatch-browser / alone (chromium-alone)", "conclusion": "failure", "started_at": stamp(0), "completed_at": stamp(10)},
		{"id": 2, "name": "dispatch-browser-pr / pr-shard (3)", "conclusion": "success", "started_at": stamp(20), "completed_at": stamp(30)},
		{"id": 3, "name": "dispatch-browser / alone (firefox-alone)", "conclusion": "success", "started_at": stamp(40), "completed_at": stamp(50)},
	}
	f.artifact(t, 1201, 120, "bazel-bep-dispatch-browser-alone-1", "", "failure")
	created(120, 9)
	f.artifact(t, 1202, 120, "bazel-bep-dispatch-browser-pr-shard-3", "", "cold")
	created(120, 25)
	f.artifact(t, 1203, 120, "bazel-bep-dispatch-browser-alone-3", "", "cold")
	created(120, 45)
	// Uploaded while the failed job ran, by a job of the longer caller: read, since the name
	// cannot say whose it is.
	f.artifact(t, 1204, 120, "bazel-bep-dispatch-browser-pr-shard-1", "", "cold")
	created(120, 5)
	// Run 121's failed job has no recorded time: its prefix alone picks its artifacts.
	f.run(121, "workflow_dispatch", "scratch", strings.Repeat("d", 40), "", "completed", "failure", at, false)
	f.jobs[121] = []map[string]any{{"id": 1, "name": "envoy-go / envoy-go-alone (1)", "conclusion": "failure"}}
	f.artifact(t, 1211, 121, "bazel-bep-envoy-go-alone-1", "", "failure")
	created(121, 300)
	client := f.serve(t)
	file := collected(t, client, collectOptions{from: windowEnd.Add(-24 * time.Hour), through: windowEnd, workers: 1})
	var read []int64
	for _, inv := range file.Invocations {
		read = append(read, inv.Artifact)
	}
	slices.Sort(read)
	if want := []int64{1201, 1204, 1211}; !slices.Equal(slices.Compact(read), want) {
		t.Errorf("artifacts read %v, want %v: the failed job's own, the longer caller's from its time, and the untimed job's", read, want)
	}
	if slices.Contains(f.requests, "/repos/o/r/actions/artifacts/1202/zip") || slices.Contains(f.requests, "/repos/o/r/actions/artifacts/1203/zip") {
		t.Errorf("requests %v: want no download of an artifact created outside the failed job", f.requests)
	}
}

func TestAFailedLegJobReadsOnlyItsLegsArtifacts(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub()
	at := windowEnd.Add(-5 * time.Hour)
	f.commits = []map[string]any{}
	stamp := func(minutes int) string {
		return at.Add(time.Duration(minutes) * time.Minute).UTC().Format(time.RFC3339)
	}
	// envoy-go's legs 2 and 4 ran at the same time; leg 4 failed.
	f.run(130, "workflow_dispatch", "scratch", strings.Repeat("d", 40), "", "completed", "failure", at, false)
	f.jobs[130] = []map[string]any{
		{"id": 1, "name": "envoy-go / envoy-go (leg 4)", "conclusion": "failure", "started_at": stamp(0), "completed_at": stamp(10)},
		{"id": 2, "name": "envoy-go / envoy-go (leg 2)", "conclusion": "success", "started_at": stamp(0), "completed_at": stamp(10)},
	}
	for id, name := range map[int64]string{1301: "bazel-bep-envoy-go-alone-4", 1302: "bazel-bep-envoy-go-alone-2", 1303: "bazel-bep-envoy-go-race-store-4"} {
		f.artifact(t, id, 130, name, "", "failure")
		f.artifacts[130][len(f.artifacts[130])-1]["created_at"] = stamp(5)
	}
	client := f.serve(t)
	file := collected(t, client, collectOptions{from: windowEnd.Add(-24 * time.Hour), through: windowEnd, workers: 1})
	var read []int64
	for _, inv := range file.Invocations {
		read = append(read, inv.Artifact)
	}
	slices.Sort(read)
	// 1303 is leg 4 of a longer caller's name: read, since the name cannot say whose it is.
	if want := []int64{1301, 1303}; !slices.Equal(slices.Compact(read), want) {
		t.Errorf("artifacts read %v, want %v: leg 4's, not leg 2's", read, want)
	}
}

func TestAnEarlierAttemptsFailureIsReadWhereTheReRunFailedBeforeBazel(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub()
	at := windowEnd.Add(-5 * time.Hour)
	f.commits = []map[string]any{}
	stamp := func(minutes int) string {
		return at.Add(time.Duration(minutes) * time.Minute).UTC().Format(time.RFC3339)
	}
	// Attempt 1's job failed its tests and uploaded its artifact; attempt 2 re-ran the job, which
	// failed in setup, before Bazel, and uploaded nothing.
	f.run(140, "workflow_dispatch", "scratch", strings.Repeat("d", 40), "", "completed", "failure", at, false)
	f.runs[140]["run_attempt"] = 2
	f.attemptJobs["140/1"] = []map[string]any{{"id": 1, "name": "envoy-go / envoy-go-alone (1)", "conclusion": "failure", "started_at": stamp(0), "completed_at": stamp(10)}}
	f.attemptJobs["140/2"] = []map[string]any{{"id": 2, "name": "envoy-go / envoy-go-alone (1)", "conclusion": "failure", "started_at": stamp(60), "completed_at": stamp(62)}}
	f.artifact(t, 1401, 140, "bazel-bep-envoy-go-alone-1", "", "failure")
	f.artifacts[140][0]["created_at"] = stamp(5)
	client := f.serve(t)
	file := collected(t, client, collectOptions{from: windowEnd.Add(-24 * time.Hour), through: windowEnd, workers: 1})
	if len(file.Invocations) != 1 || file.Invocations[0].Artifact != 1401 || file.Invocations[0].RunAttempt != 1 {
		t.Fatalf("invocations %+v, want attempt 1's artifact 1401 read", file.Invocations)
	}
	if !slices.Contains(f.requests, "/repos/o/r/actions/runs/140/attempts/1/jobs") || !slices.Equal(file.Runs[0].FailedJobs, []string{"envoy-go / envoy-go-alone (1)"}) {
		t.Errorf("requests %v, failed jobs %v: want attempt 1's jobs read and the job named once", f.requests, file.Runs[0].FailedJobs)
	}
}
