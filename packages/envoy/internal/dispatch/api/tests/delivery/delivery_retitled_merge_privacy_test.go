//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAReplayedMergeWithANewTitleStaysReadableToAnOutsider(t *testing.T) {
	const number, renamed = 7101, "Visible work, renamed"
	const pullPath = "/repos/" + itemConsumerRepo + "/pulls/7101"
	pullURL := fmt.Sprintf("https://github.com/%s/pull/%d", itemConsumerRepo, number)
	head := fmt.Sprintf("%040d", number)
	var merged, updated time.Time
	var branch string
	answer := func(w http.ResponseWriter, body any) {
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("answer as GitHub: %v", err)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"id": 77, "app_slug": "dispatch-test",
			"permissions": map[string]string{"contents": "read", "actions": "read", "pull_requests": "read"}})
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		answer(w, map[string]string{"token": "ghs_fake_77", "expires_at": time.Now().Add(apitest.PastTheRun).Format(time.RFC3339)})
	})
	mux.HandleFunc("GET "+pullPath, func(w http.ResponseWriter, _ *http.Request) {
		repository := map[string]string{"full_name": itemConsumerRepo}
		answer(w, map[string]any{
			"number": number, "title": renamed, "body": "", "html_url": pullURL, "state": "closed", "merged": true,
			"user": map[string]string{"login": "octocat"}, "labels": []map[string]string{{"name": "non-task"}},
			"created_at": merged.Add(-time.Hour), "merged_at": merged, "updated_at": updated, "merge_commit_sha": fmt.Sprintf("%040d", 17101),
			"head": map[string]any{"ref": branch, "sha": head, "repo": repository},
			"base": map[string]any{"ref": "main", "repo": repository},
		})
	})
	mux.HandleFunc("GET "+pullPath+"/commits", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, []map[string]any{{"sha": head, "commit": map[string]any{
			"message": "Do the work", "author": map[string]any{"date": merged.Add(-time.Hour)},
		}}})
	})
	f := newItemConsumerFixtureOn(t, testserver.TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: apitest.FixtureAppPEM(t)},
		GithubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP}),
	})
	merged, updated, branch = f.at.Add(30*time.Minute), f.at.Add(time.Hour), f.branch(number)
	f.MakePrivate(t, "ITEMHIDE")
	if _, err := delivery.PutSettings(t.Context(), f.Database.Pool, apitest.PipelineSettings(), model.BrowserActor(apitest.AccessOwner)); err != nil {
		t.Fatal(err)
	}
	f.checkIssueReaders(t, apitest.AccessFull, []int{number}, []int{number})

	event, err := json.Marshal(map[string]string{
		"kind": "pr", "action": "closed", "state": "closed", "merged": "true", "repo": itemConsumerRepo, "number": fmt.Sprint(number),
		"author": "octocat", "title": renamed, "url": pullURL, "head_sha": head, "head_ref": branch, "head_repo": itemConsumerRepo, "base_ref": "main",
		"merge_commit_sha": fmt.Sprintf("%040d", 17101), "merged_at": merged.Format(time.RFC3339), "updated_at": updated.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	// A pass stores an owed merge after it reads the words that it found unread, so it does not read again what the merge forgets.
	apitest.SeedExec(t, f.Database, "owe the merged event of a pull request whose row is stored", `insert into delivery_owed_envelopes
		(delivery_guid, subject, payload, kind, action, next_attempt_at) values ('retitled-merge', 'notifications.github.acme.widgets.pr.7101', $1, 'pr', 'closed', now() - interval '1 minute')`,
		string(event))
	callers, err := f.Database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For("retitled merge reconcile")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	delivery.NewReconcile(f.Database.Pool, f.Deps.GitHub, f.Deps.Events, f.Deps.Attributor).
		RecordGitHubReads(func(context.Context, githubreads.Read, bool, string) error {
			cancel()
			return nil
		}).FirstPassAtStart().Run(ctx, leases)

	var title string
	var read bool
	if err := f.Database.Pool.QueryRow(t.Context(), `select title, attribution_title_only_keys is not null from delivery_pull_requests where repo = $1 and number = $2`,
		itemConsumerRepo, number).Scan(&title, &read); err != nil || title != renamed {
		t.Fatalf("after the pass #%d is stored under the title %q (%v), want %q", number, title, err, renamed)
	}
	if !read {
		t.Errorf("the pass stored the words of #%d and left them unread", number)
	}
	for _, login := range []string{apitest.AccessFull, apitest.AccessRestricted} {
		f.checkIssueReaders(t, login, []int{number}, []int{number})
	}

	apitest.SeedExec(t, f.Database, "give a new title beside equal keys in one statement", `update delivery_pull_requests
		set title = title || ' again', attribution_title_only_keys = attribution_title_only_keys where repo = $1 and number = $2`, itemConsumerRepo, number)
	for _, login := range []string{apitest.AccessFull, apitest.AccessRestricted} {
		f.checkIssueReaders(t, login, nil, nil)
	}
}
