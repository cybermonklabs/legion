//go:build testhooks

package delivery_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	readersPull   = 7
	readersBranch = "work"
)

type readersWindow struct {
	h       *mergewindowtest.Harness
	handler http.Handler
	issue   string
}

func TestEachReaderGetsTheSameFactsOfAPullRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, branchOf string
		linked         bool
	}{
		{"a branch of the repository", mergewindowtest.Repo, true},
		{"a branch of a fork", "fork/r", true},
		{"a branch of a fork that no issue links", "fork/r", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newReadersWindow(t, row.linked)
			fork := row.branchOf != mergewindowtest.Repo
			first := w.h.Commit(w.h.Origin.SHA("main"), "the work", map[string]string{"s.txt": "first\n"})
			second := w.h.Commit(first, "more work", map[string]string{"s.txt": "second\n"})
			w.h.OpenOnGitHub(readersPull, "", first, readersBranch, "main", row.branchOf)
			for minute, event := range []struct{ name, action, state, title, commit string }{
				{"opened", "opened", "open", "feat: the work", first},
				{"pushed", "synchronize", "open", "feat: the work", second},
				{"retitled", "edited", "open", "feat: the whole work", second},
				{"closed", "closed", "closed", "feat: the whole work", second},
				{"opened again", "reopened", "open", "feat: the whole work", second},
				{"merged", "closed", "merged", "feat: the whole work", second},
			} {
				w.send(t, row.branchOf, event.action, event.state, event.title, event.commit, minute)
				want := map[string]string{
					"the issue's page": "", "the issue's pull requests": "", "the results of its checks": "", "the merge window": "", "the merge bot": "",
				}
				if !fork {
					want["the issue's page"] = fmt.Sprintf("%q is %s", event.title, event.state)
					want["the issue's pull requests"] = event.state
					if event.state != "closed" {
						want["the results of its checks"] = fmt.Sprintf("%s at %s, in a fork: false", event.state, event.commit)
					}
				}
				if event.state == "open" {
					want["the merge window"] = fmt.Sprintf("%q at %s for %q, in a fork: %t", event.title, event.commit, w.issue, fork)
					want["the merge bot"] = fmt.Sprintf("%s for %q, in a fork: %t", event.commit, w.issue, fork)
				}
				for reader, got := range w.read(t) {
					if got != want[reader] {
						t.Errorf("once the pull request is %s, %s says %q; want %q", event.name, reader, got, want[reader])
					}
				}
			}
		})
	}
}

func newReadersWindow(t *testing.T, linked bool) readersWindow {
	t.Helper()
	h := mergewindowtest.NewHarness(t, storetest.Open(t), mergewindowtest.ReadsHeads(true))
	h.GitHub.ServePullReads()
	options, _ := testserver.ResultsGitHubBranchesOptions(t, map[string]string{mergewindowtest.Repo: "main"},
		func(name string) (string, int64) { return name, mergewindowtest.RepositoryID }, nil,
		func(_, _ string) (int, string) { return http.StatusOK, "ahead" })
	options.Store, options.MergeWindowRepos = h.Store, []string{mergewindowtest.Repo}
	handler, _, _ := testserver.NewTestServer(t, options)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": "WIN", "name": "Window"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project WIN: status=%d body=%s", response.Code, response.Body.String())
	}
	testserver.SetDefaultRepository(t, handler, "WIN", mergewindowtest.Repo)
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "WIN", "title": "The work", "force": true}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", response.Code, response.Body.String())
	}
	w := readersWindow{h: h, handler: handler, issue: apitest.DecodeBody[model.Issue](t, response).Key}
	h.Exec(`insert into project_repository_ids (project, repo, repository_id) values ('WIN', $1, $2)
		on conflict (project, repo) do update set repository_id = excluded.repository_id`, mergewindowtest.Repo, mergewindowtest.RepositoryID)
	if linked {
		h.Exec(`insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			w.issue, fmt.Sprintf("https://github.com/%s/pull/%d", mergewindowtest.Repo, readersPull))
	}
	if uploaded := apitest.UploadVerification(t, handler, w.issue,
		apitest.CheckStatesBlock("own", apitest.CiCheckOrdinary+` branches="`+readersBranch+`"`, "The work passes on its branch.")+"\n"+
			apitest.CheckStatesBlock("other", apitest.CiCheckOrdinary, "The work passes elsewhere.")); uploaded.Code >= http.StatusBadRequest {
		t.Fatalf("write the checks: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	return w
}

func (w readersWindow) send(t *testing.T, branchOf, action, state, title, commit string, minute int) {
	t.Helper()
	at := time.Date(2026, 1, 1, 0, minute, 0, 0, time.UTC)
	body := "Dispatch: " + w.issue
	w.h.GitHub.Edit(readersPull, func(pull *mergewindowtest.Pull) {
		pull.Title, pull.Body, pull.Head, pull.UpdatedAt = title, body, commit, at
	})
	pull := map[string]any{
		"id": mergewindowtest.PullRequestID(readersPull), "number": readersPull, "title": title, "body": body,
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", mergewindowtest.Repo, readersPull),
		"user":     map[string]any{"login": "alice"},
		"head":     map[string]any{"sha": commit, "ref": readersBranch, "repo": map[string]any{"full_name": branchOf}},
		"base": map[string]any{"ref": "main", "sha": w.h.Origin.SHA("main"),
			"repo": map[string]any{"id": mergewindowtest.RepositoryID, "full_name": mergewindowtest.Repo}},
		"state": "open", "draft": false, "merged": state == "merged", "updated_at": at.Format(time.RFC3339),
	}
	if state != "open" {
		pull["state"], pull["closed_at"] = "closed", at.Format(time.RFC3339)
	}
	if state == "merged" {
		pull["merged_at"], pull["merge_commit_sha"] = at.Format(time.RFC3339), commit
	}
	id := fmt.Sprintf("readers-%d", minute)
	envelope := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{Event: "pull_request", Delivery: id, EventID: id, TraceID: id, Body: map[string]any{
		"action": action, "number": readersPull, "repository": map[string]any{"full_name": mergewindowtest.Repo},
		"sender": map[string]any{"login": "alice"}, "pull_request": pull,
	}})
	if err := delivery.RouteEnvelope(t.Context(), w.h.Store.Pool, w.h.GitHubClient(), w.h.Attributor, []string{mergewindowtest.Repo}, &envelope); err != nil {
		t.Fatalf("send the %s event: %v", action, err)
	}
}

func (w readersWindow) read(t *testing.T) map[string]string {
	t.Helper()
	says := map[string]string{"the issue's page": "", "the issue's pull requests": "", "the results of its checks": "", "the merge window": "", "the merge bot": ""}
	page := readersAnswer[struct {
		Timeline struct {
			Outputs []struct{ Kind, Title, State string } `json:"outputs"`
		} `json:"timeline"`
	}](t, w.handler, "/api/v2/issues/"+w.issue+"?exclude=artifacts&include=timeline")
	for _, output := range page.Timeline.Outputs {
		if output.Kind == "pull_request" {
			says["the issue's page"] += fmt.Sprintf("%q is %s", output.Title, output.State)
		}
	}
	for _, pull := range readersAnswer[struct {
		Items []struct {
			State string `json:"state"`
		} `json:"items"`
	}](t, w.handler, "/api/v2/issues/"+w.issue+"/pull-requests").Items {
		says["the issue's pull requests"] += pull.State
	}
	for _, check := range readersAnswer[struct {
		Checks []struct {
			BlockID      string `json:"block_id"`
			ComparedWith []struct {
				Commit string `json:"commit"`
				Merged bool   `json:"merged"`
			} `json:"compared_with"`
		} `json:"checks"`
	}](t, w.handler, "/api/v1/issues/"+w.issue+"/results").Checks {
		for _, basis := range check.ComparedWith {
			state := "open"
			if basis.Merged {
				state = "merged"
			}
			says["the results of its checks"] += fmt.Sprintf("%s at %s, in a fork: %t", state, basis.Commit, check.BlockID == "other")
		}
	}
	window, err := delivery.ReadWindow(t.Context(), w.h.Store.Pool, mergewindowtest.Repo)
	if err != nil {
		t.Fatalf("read the window: %v", err)
	}
	titles := map[int]string{}
	for _, pull := range window.PullRequests {
		titles[pull.Head.Number] = pull.Head.Title
	}
	snapshot, err := w.h.Attributor.LoadEveryWindowSnapshot(t.Context(), w.h.Store.Pool, mergewindowtest.Repo, time.Now())
	if err != nil {
		t.Fatalf("read the window's snapshot: %v", err)
	}
	pass := mergebot.Input{Repo: mergewindowtest.Repo, ID: uuid.Must(uuid.NewV7()), Now: time.Now(), Mode: mergebot.ModePrint, Snapshot: snapshot, Size: 4}
	for _, pull := range snapshot.PullRequests {
		says["the merge window"] += fmt.Sprintf("%q at %s for %q, in a fork: %t", titles[pull.Number], pull.Head, pull.Rank.IssueKey, pull.CrossRepository)
		pass.Evaluation.Admissions = append(pass.Evaluation.Admissions, mergewindow.Admission{Number: pull.Number, Head: pull.Head, Kind: mergewindow.Free})
	}
	group := mergebot.Build(pass)
	for _, member := range group.Members {
		says["the merge bot"] += fmt.Sprintf("%s for %q, in a fork: false", member.Head, member.Rank.IssueKey)
	}
	for _, left := range group.LeftOut {
		if left.Fact == mergebot.LeftOutFactHeadRepository {
			t.Errorf("the merge bot does not know the repository of the branch: %+v", left)
		}
		says["the merge bot"] += fmt.Sprintf("%s for %q, in a fork: %t", left.Head, left.Rank.IssueKey, left.Reason == mergebot.LeftOutFromFork)
	}
	return says
}

func readersAnswer[T any](t *testing.T, handler http.Handler, path string) T {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[T](t, response)
}
