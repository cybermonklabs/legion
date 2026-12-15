package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	mu        sync.Mutex
	commits   []map[string]any
	runs      map[int64]map[string]any
	jobs      map[int64][]map[string]any
	artifacts map[int64][]map[string]any
	archives  map[int64][]byte
	remaining int
	requests  []string
}

func newFakeGitHub() *fakeGitHub {
	return &fakeGitHub{runs: map[int64]map[string]any{}, jobs: map[int64][]map[string]any{}, artifacts: map[int64][]map[string]any{}, archives: map[int64][]byte{}, remaining: 14000}
}

func (f *fakeGitHub) serve(t *testing.T) *gh.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests = append(f.requests, r.URL.Path)
		w.Header().Set("X-RateLimit-Limit", "15000")
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(f.remaining))
		path := strings.TrimPrefix(r.URL.Path, "/repos/o/r")
		parts := strings.Split(strings.Trim(path, "/"), "/")
		page := r.URL.Query().Get("page")
		answer := func(v any) {
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Error(err)
			}
		}
		switch {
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
					list = append(list, f.runs[id])
				}
			}
			answer(map[string]any{"total_count": len(f.runs), "workflow_runs": list})
		case len(parts) == 3 && parts[0] == "actions" && parts[1] == "runs":
			id, _ := strconv.ParseInt(parts[2], 10, 64)
			if run, ok := f.runs[id]; ok {
				answer(run)
				return
			}
			http.NotFound(w, r)
		case len(parts) == 6 && parts[1] == "runs" && parts[5] == "jobs":
			id, _ := strconv.ParseInt(parts[2], 10, 64)
			answer(map[string]any{"total_count": len(f.jobs[id]), "jobs": f.jobs[id]})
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

// artifact adds an artifact to run whose archive holds the shape's two native files and an
// invocation.json naming the run, at dir inside it.
func (f *fakeGitHub) artifact(t *testing.T, id, run int64, name, dir, shapeName string) {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	head := f.runs[run]["head_sha"].(string)
	add := func(member string, content []byte) {
		if dir != "" {
			member = dir + "/" + member
		}
		w, err := z.Create(member)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"bep.json", "execution-log.binpb.zst"} {
		content, err := os.ReadFile(filepath.Join("..", "..", "testdata", "bazel", shapeName, file))
		if err != nil {
			t.Fatal(err)
		}
		add(file, content)
	}
	add("invocation.json", fmt.Appendf(nil, `{"head":%q,"run_id":"%d","plan_run_attempt":"1","run_attempt":"1"}`, head, run))
	add("targets.txt", []byte("//:x\n"))
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	f.archives[id] = buf.Bytes()
	f.artifacts[run] = append(f.artifacts[run], map[string]any{"id": id, "name": name, "size_in_bytes": buf.Len(), "expired": false,
		"created_at": time.Now().UTC().Format(time.RFC3339), "workflow_run": map[string]any{"id": run, "head_sha": head, "head_branch": f.runs[run]["head_branch"], "repository_id": 1, "head_repository_id": 1}})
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
	// A failed pull-request run: only its failed jobs' artifacts.
	f.run(103, "pull_request", "feature", strings.Repeat("d", 40), strings.Repeat("e", 40), "completed", "failure", at, false)
	f.jobs[103] = []map[string]any{{"id": 1, "name": "envoy-go / envoy-go-alone (1)", "conclusion": "failure"}, {"id": 2, "name": "lint / lint", "conclusion": "success"}}
	f.artifact(t, 1031, 103, "bazel-bep-envoy-go-alone-1", "", "failure")
	f.artifact(t, 1032, 103, "bazel-bep-lint-lint-1", "", "cold")
	// A fork's run, a run still going and a successful pull-request run: none read.
	f.run(104, "pull_request", "fork-branch", strings.Repeat("f", 40), "", "completed", "failure", at, true)
	f.run(105, "pull_request", "slow", strings.Repeat("1", 40), "", "in_progress", "", at, false)
	f.run(106, "pull_request", "green", strings.Repeat("2", 40), "", "completed", "success", at, false)
	client := f.serve(t)
	file := collect(context.Background(), client, collectOptions{repository: "o/r", from: windowEnd.Add(-24 * time.Hour), through: windowEnd, workers: 2, scratch: t.TempDir()}, time.Now)

	read := map[int64]string{}
	for _, r := range file.Runs {
		read[r.ID] = r.Read + "/" + r.MainBy
	}
	want := map[int64]string{101: "whole/head", 102: "whole/tree", 103: "failed-jobs/", 105: "none/", 106: "none/"}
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
	if len(file.Unread) != 1 || file.Unread[0].Run != 105 || file.Complete {
		t.Errorf("unread %+v, complete %v; want run 105 named and the file incomplete", file.Unread, file.Complete)
	}
	if file.Invocations[0].RunAttempt != 1 || file.Invocations[0].ArtifactSHA256 == "" || file.Invocations[0].UUID == "" {
		t.Errorf("invocation identity %+v", file.Invocations[0])
	}
}

func TestCollectStopsUnderTheBudgetsFloorAndNamesEachSourceUnread(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub()
	at := windowEnd.Add(-5 * time.Hour)
	main1, tree1 := strings.Repeat("a", 40), strings.Repeat("b", 40)
	f.commits = []map[string]any{{"sha": main1, "commit": map[string]any{"tree": map[string]any{"sha": tree1}}}}
	f.run(101, "schedule", "main", main1, tree1, "completed", "success", at, false)
	f.artifact(t, 1011, 101, "bazel-bep-envoy-go-alone-1", "", "flaky")
	// The answers say 4,999 calls are left of 15,000: under the floor of 5,000 after the first.
	f.remaining = 4999
	client := f.serve(t)
	client.KeepBudget(gh.SharedFloor)
	file := collect(context.Background(), client, collectOptions{repository: "o/r", from: windowEnd.Add(-24 * time.Hour), through: windowEnd, workers: 1, scratch: t.TempDir()}, time.Now)
	if file.Complete || len(file.Invocations) != 0 || len(file.Unread) != 1 || !strings.Contains(file.Unread[0].Reason, "under the floor") {
		t.Errorf("complete %v, %d invocations, unread %+v; want nothing read and the budget named", file.Complete, len(file.Invocations), file.Unread)
	}
	if len(f.requests) != 1 {
		t.Errorf("requests %v, want the first alone", f.requests)
	}
}

func TestAnInvocationJSONOfAnotherRunIsUnread(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub()
	at := windowEnd.Add(-5 * time.Hour)
	f.commits = []map[string]any{}
	f.run(103, "pull_request", "feature", strings.Repeat("d", 40), "", "completed", "failure", at, false)
	f.jobs[103] = []map[string]any{{"id": 1, "name": "envoy-go / envoy-go-alone (1)", "conclusion": "failure"}}
	f.artifact(t, 1031, 103, "bazel-bep-envoy-go-alone-1", "", "failure")
	f.runs[103]["head_sha"] = strings.Repeat("9", 40)
	client := f.serve(t)
	file := collect(context.Background(), client, collectOptions{repository: "o/r", from: windowEnd.Add(-24 * time.Hour), through: windowEnd, workers: 1, scratch: t.TempDir()}, time.Now)
	if len(file.Invocations) != 0 || len(file.Unread) != 1 || !strings.Contains(file.Unread[0].Reason, "invocation.json names run") {
		t.Errorf("invocations %d, unread %+v; want the artifact unread for naming another head", len(file.Invocations), file.Unread)
	}
}
