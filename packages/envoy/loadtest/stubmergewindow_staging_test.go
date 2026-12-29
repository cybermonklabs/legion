package main

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const testStaging = "01a28aa3-3def-7501-b8e6-299d5c0be01a"

func stagingOf(members int) conflicts.StageRequest {
	req := conflicts.StageRequest{Repo: "acme/widgets", Token: "agent-secrets-placeholder-test", Base: stubMergeWindowSHA(15)}
	for i := range members {
		req.Members = append(req.Members, conflicts.StageMember{Number: i + 1, Head: stubMergeWindowSHA(i)})
	}
	return req
}

func serveStubMergeWindow(t *testing.T, stub *stubMergeWindow) *conflicts.Client {
	t.Helper()
	stub.lg = log.New(io.Discard, "", 0)
	server := httptest.NewServer(stub)
	t.Cleanup(server.Close)
	return conflicts.NewClient(server.URL, server.Client())
}

func stagedBranches(t *testing.T, github *httptest.Server, sha string) []string {
	t.Helper()
	response, err := github.Client().Get(github.URL + "/repos/acme/widgets/actions/workflows/ci.yaml/runs?event=push&head_sha=" + sha)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var listed struct {
		Runs []struct {
			Branch string `json:"head_branch"`
		} `json:"workflow_runs"`
	}
	if err := json.NewDecoder(response.Body).Decode(&listed); err != nil {
		t.Fatal(err)
	}
	branches := []string{}
	for _, run := range listed.Runs {
		branches = append(branches, run.Branch)
	}
	return branches
}

// TestStubMergeWindowStagesAGroupForTheServersOwnClient: the merge bot's own worker client
// (conflicts.Client) stages a group at the stand-in as it does at production's worker: a build
// answers one commit for each member, the last of them the staged commit, with its tree, no
// conflict and the worker's method; the same request answers the same ids and a longer group the
// same commits for the members it shares; a push that expects that commit is pushed, after the
// answer time, and starts the commit's run at the GitHub fake; one that expects another commit is
// answered as changed and starts none; a push the fake cannot be told of is an error, never an
// answer that says it was pushed; and staging refs are deleted.
func TestStubMergeWindowStagesAGroupForTheServersOwnClient(t *testing.T) {
	t.Parallel()
	const latency = 50 * time.Millisecond
	fake, err := githubfake.New(githubfake.Options{Repositories: []string{"acme/widgets"}, Latency: githubfake.LatencyNone, StagingRunTime: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	github := httptest.NewServer(fake)
	t.Cleanup(github.Close)
	client := serveStubMergeWindow(t, &stubMergeWindow{latency: latency, github: github.URL, client: github.Client()})
	built, err := client.Stage(t.Context(), stagingOf(3))
	if err != nil {
		t.Fatalf("the client's Stage of the stand-in: %v", err)
	}
	if len(built.Commits) != 3 || built.SHA != built.Commits[2] || !stubMergeWindowSHARule.MatchString(built.SHA) || !stubMergeWindowSHARule.MatchString(built.Tree) ||
		built.Conflict != nil || built.Changed || built.Pushed || built.Method != conflicts.MethodVersion {
		t.Errorf("a build of 3 members was answered %+v; want a clean merge of each, unpushed, at method %d", built, conflicts.MethodVersion)
	}
	if again, err := client.Stage(t.Context(), stagingOf(3)); err != nil || !slices.Equal(again.Commits, built.Commits) || again.Tree != built.Tree {
		t.Errorf("the same build was answered %+v, %v; want the ids of the first, %+v", again, err, built)
	}
	if longer, err := client.Stage(t.Context(), stagingOf(4)); err != nil || !slices.Equal(longer.Commits[:3], built.Commits) || longer.SHA == built.SHA {
		t.Errorf("a build of one member more was answered %+v, %v; want the first three commits %v and another", longer, err, built.Commits)
	}
	stacked := stagingOf(3)
	stacked.Members[2].Below = stacked.Members[1].Head
	if onTop, err := client.Stage(t.Context(), stacked); err != nil || onTop.SHA == built.SHA {
		t.Errorf("a build whose third member stands on the second was answered %+v, %v; want a commit of its own", onTop, err)
	}

	push := stagingOf(3)
	push.Push, push.ExpectSHA, push.Ref = true, built.SHA, conflicts.StagingRef(conflicts.GitHubStagingRefs, testStaging, 1)
	started := time.Now()
	pushed, err := client.Stage(t.Context(), push)
	if err != nil || !pushed.Pushed || pushed.Changed || pushed.SHA != built.SHA || pushed.Tree != built.Tree {
		t.Errorf("a push of the built commit was answered %+v, %v; want it pushed at %s", pushed, err, built.SHA)
	}
	if elapsed := time.Since(started); elapsed < latency {
		t.Errorf("the push was answered after %s, before the answer time %s", elapsed, latency)
	}
	if runs := stagedBranches(t, github, built.SHA); !slices.Equal(runs, []string{push.Ref}) {
		t.Errorf("after the push the fake lists the runs of %v at its commit; want the pushed ref's one", runs)
	}

	changed := push
	changed.ExpectSHA = stubMergeWindowSHA(9)
	changed.Ref = conflicts.StagingRef(conflicts.GitHubStagingRefs, testStaging, 2)
	if answer, err := client.Stage(t.Context(), changed); err != nil || !answer.Changed || answer.Pushed || answer.SHA != built.SHA {
		t.Errorf("a push that expects another commit was answered %+v, %v; want it changed and unpushed", answer, err)
	}
	if runs := stagedBranches(t, github, built.SHA); len(runs) != 1 {
		t.Errorf("a push that was not made started a run: the fake lists %v", runs)
	}
	if err := client.DeleteStagingRefs(t.Context(), conflicts.DeleteRefsRequest{Repo: "acme/widgets", Refs: []string{push.Ref}}); err != nil {
		t.Errorf("the client's DeleteStagingRefs of the stand-in: %v", err)
	}
	if answer, err := serveStubMergeWindow(t, &stubMergeWindow{}).Stage(t.Context(), push); err == nil || answer.Pushed || !strings.Contains(err.Error(), "-github-fake") {
		t.Errorf("a push with no GitHub fake to tell was answered %+v, %v; want an error naming -github-fake", answer, err)
	}
}

// TestStubMergeWindowRefusesAStagingAsTheWorkerDoes: each staging and each deletion of refs the
// worker's own handler refuses before it reads a repository is refused by the stand-in with the
// same status and words.
func TestStubMergeWindowRefusesAStagingAsTheWorkerDoes(t *testing.T) {
	t.Parallel()
	worker := httptest.NewServer(conflicts.NewHandler(t.TempDir(), "file://"+t.TempDir(), 1))
	t.Cleanup(worker.Close)
	stub := httptest.NewServer(&stubMergeWindow{lg: log.New(io.Discard, "", 0)})
	t.Cleanup(stub.Close)
	ask := func(base, route, body string) (int, string) {
		t.Helper()
		response, err := worker.Client().Post(base+route, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		answer, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, string(answer)
	}
	proxied := func(at string) *conflicts.Proxy { return &conflicts.Proxy{URL: at, CA: "no certificate"} }
	withPassword := (&url.URL{Scheme: "http", Host: "proxy:8781", User: url.UserPassword("airlock", "placeholder")}).String()
	stagings := map[string]func(*conflicts.StageRequest){
		"no member":           func(r *conflicts.StageRequest) { r.Members = nil },
		"65 members":          func(r *conflicts.StageRequest) { *r = stagingOf(65) },
		"no owner/name":       func(r *conflicts.StageRequest) { r.Repo = "acme" },
		"an abbreviated base": func(r *conflicts.StageRequest) { r.Base = "abc1234" },
		"a base of 41 digits": func(r *conflicts.StageRequest) { r.Base += "a" },
		"a relative proxy":    func(r *conflicts.StageRequest) { r.Proxy = proxied("proxy") },
		"a proxy with no password": func(r *conflicts.StageRequest) {
			r.Proxy = proxied("http://airlock@proxy:8781")
		},
		"a proxy with no certificate": func(r *conflicts.StageRequest) { r.Proxy = proxied(withPassword) },
		"no number":                   func(r *conflicts.StageRequest) { r.Members[1].Number = 0 },
		"an abbreviated head":         func(r *conflicts.StageRequest) { r.Members[1].Head = "abc1234" },
		"an abbreviated lower layer":  func(r *conflicts.StageRequest) { r.Members[1].Below = "abc1234" },
		"a push of no ref":            func(r *conflicts.StageRequest) { r.Push, r.ExpectSHA = true, r.Base },
		"a push of another branch":    func(r *conflicts.StageRequest) { r.Push, r.ExpectSHA, r.Ref = true, r.Base, "main" },
		"a push that expects nothing": func(r *conflicts.StageRequest) {
			r.Push, r.Ref = true, conflicts.StagingRef(conflicts.GitHubStagingRefs, testStaging, 1)
		},
	}
	deletions := map[string]conflicts.DeleteRefsRequest{
		"no owner/name":               {Repo: "acme"},
		"65 refs":                     {Repo: "acme/widgets", Refs: make([]string, 65)},
		"a proxy with no certificate": {Repo: "acme/widgets", Proxy: proxied(withPassword)},
		"another branch":              {Repo: "acme/widgets", Refs: []string{"main"}},
	}
	bodies := map[string][2]string{
		"a staging that is no JSON":  {stubMergeWindowStagingRoute, "{"},
		"two stagings":               {stubMergeWindowStagingRoute, "{} {}"},
		"a deletion that is no JSON": {stubMergeWindowDeleteRefsRoute, "{"},
	}
	encode := func(value any) string {
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	for name, edit := range stagings {
		req := stagingOf(2)
		edit(&req)
		bodies["a staging with "+name] = [2]string{stubMergeWindowStagingRoute, encode(req)}
	}
	for name, req := range deletions {
		bodies["a deletion with "+name] = [2]string{stubMergeWindowDeleteRefsRoute, encode(req)}
	}
	for name, request := range bodies {
		wantStatus, want := ask(worker.URL, request[0], request[1])
		if wantStatus != http.StatusBadRequest {
			t.Errorf("the worker answered %s %d %s; want a refusal to hold the stand-in to", name, wantStatus, want)
			continue
		}
		if status, got := ask(stub.URL, request[0], request[1]); status != wantStatus || got != want {
			t.Errorf("the stand-in answered %s %d %q; want the worker's %d %q", name, status, got, wantStatus, want)
		}
	}
	if status, body := ask(stub.URL, stubMergeWindowDeleteRefsRoute, encode(conflicts.DeleteRefsRequest{Repo: "acme/widgets"})); status != http.StatusOK || strings.TrimSpace(body) != "{}" {
		t.Errorf("a deletion of no ref was answered %d %s; want the worker's 200 {}", status, body)
	}
}
