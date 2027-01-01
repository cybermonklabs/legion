//go:build testhooks

package rest_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestIssueWorkflowKeepsTheOpeningPullRequest(t *testing.T) {
	t.Parallel()
	const (
		openingURL = "https://github.com/acme/parts/pull/17"
		laterURL   = "https://github.com/acme/widgets/pull/29"
		linkedURL  = "https://github.com/acme/widgets/pull/31"
	)
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.WantStatus(t, "create the project", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "ORIG", "name": "Opening sources"}, "alice"), http.StatusCreated)

	create := func(t *testing.T, external, title, key string, status int) model.Issue {
		t.Helper()
		response := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/issues",
			map[string]any{"project": "ORIG", "title": title, "external": external, "force": true}, "alice", key)
		return apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create or resolve issue from "+external, response, status))
	}
	link := func(t *testing.T, key string, urls ...string) {
		t.Helper()
		links := make([]model.ExternalLink, 0, len(urls))
		for _, url := range urls {
			links = append(links, model.ExternalLink{URL: url, Kind: "github_pr"})
		}
		apitest.WantStatus(t, "link pull requests to "+key, apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"external_links": links}, "alice"), http.StatusOK)
	}
	snapshot := func(t *testing.T, key string) map[string]json.RawMessage {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"/workflow", nil, "alice")
		answer := apitest.DecodeBody[map[string]json.RawMessage](t, apitest.WantStatus(t, "read current workflow for "+key, response, http.StatusOK))
		var served string
		if err := json.Unmarshal(answer["issue"], &served); err != nil || served != key {
			t.Fatalf("workflow snapshot issue = %q, error = %v, want %q", served, err, key)
		}
		return answer
	}

	t.Run("created_from_a_pull_request", func(t *testing.T) {
		const key = "create-from-opening-pull"
		const title = "Turn the opening pull request into work"
		issue := create(t, openingURL, title, key, http.StatusCreated)
		repeat := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/issues",
			map[string]any{"project": "ORIG", "title": title, "external": openingURL, "force": true}, "alice", key)
		repeated := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "replay the issue creation key", repeat, http.StatusCreated))
		if !apitest.Replayed(repeat) || repeated.Key != issue.Key {
			t.Fatalf("repeating the creation key returned %q, replayed=%t, want %q replayed", repeated.Key, apitest.Replayed(repeat), issue.Key)
		}

		var eventCount int
		var eventURL, eventKind string
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*), coalesce(min(payload->'external_links'->0->>'url'), ''),
			       coalesce(min(payload->'external_links'->0->>'kind'), '')
			from events where issue_key = $1 and type = 'issue.created'
		`, issue.Key).Scan(&eventCount, &eventURL, &eventKind); err != nil {
			t.Fatalf("read issue.created opening source: %v", err)
		}
		if eventCount != 1 || eventURL != openingURL || eventKind != "github_pr" {
			t.Fatalf("issue.created opening source = %d event(s), %q, %q, want one %s github_pr", eventCount, eventURL, eventKind, openingURL)
		}

		assertOpening := func(t *testing.T) {
			t.Helper()
			origin := snapshot(t, issue.Key)["opening_pull_request"]
			var pull struct {
				Repository string `json:"repository"`
				Number     int    `json:"number"`
			}
			if err := json.Unmarshal(origin, &pull); err != nil || pull.Repository != "acme/parts" || pull.Number != 17 {
				t.Fatalf("workflow opening_pull_request = %s, error = %v, want acme/parts #17", origin, err)
			}
		}
		assertOpening(t)
		link(t, issue.Key, openingURL, laterURL)
		apitest.WriteHead(t, database, "acme/widgets", 43, "41fe887af251181b151c5ed4f615ff270fdf366e", "merged", issue.Key)
		assertOpening(t)

		stripped, err := database.Pool.Exec(t.Context(), `
			update events set payload = payload - 'external_links'
			where issue_key = $1 and type = 'issue.created' and payload ? 'external_links'
		`, issue.Key)
		if err != nil || stripped.RowsAffected() != 1 {
			t.Fatalf("strip exactly one issue.created opening source: rows=%d error=%v", stripped.RowsAffected(), err)
		}
		var links, attributedMerges int
		if err := database.Pool.QueryRow(t.Context(), `
			select (select count(*) from issue_external_links where issue_key = $1 and url in ($2, $3)),
			       (select count(*) from pull_request_heads where issue_key = $1 and repo = 'acme/widgets' and number = 43 and state = 'merged')
		`, issue.Key, openingURL, laterURL).Scan(&links, &attributedMerges); err != nil || links != 2 || attributedMerges != 1 {
			t.Fatalf("retained evidence after stripping the opening source = %d links, %d attributed merges, error=%v, want two links and one attributed merge", links, attributedMerges, err)
		}
		if os.Getenv("LEGION_TEST_STRIP_OPENING_PULL_RECORD") == "1" {
			assertOpening(t)
		}
		if got := string(snapshot(t, issue.Key)["opening_pull_request"]); got != "null" {
			t.Fatalf("workflow opening_pull_request after stripping the source = %q, want null with both links and the attributed merge retained", got)
		}
	})

	t.Run("linked_pull_request_does_not_become_the_origin", func(t *testing.T) {
		issue := create(t, "", "Ordinary issue with a later link", "", http.StatusCreated)
		link(t, issue.Key, linkedURL)
		resolved := create(t, linkedURL, "This pull request was already linked", "", http.StatusOK)
		if resolved.Key != issue.Key {
			t.Fatalf("create from an already linked pull request resolved to %q, want %q", resolved.Key, issue.Key)
		}
		if got := string(snapshot(t, issue.Key)["opening_pull_request"]); got != "null" {
			t.Fatalf("workflow opening_pull_request for an issue only linked later = %q, want null", got)
		}
	})

	t.Run("legacy_shorthand_leaves_the_source_kind_unresolved", func(t *testing.T) {
		issue := create(t, "acme/widgets#37", "Issue imported from a GitHub reference", "", http.StatusCreated)
		if len(issue.ExternalLinks) != 1 || issue.ExternalLinks[0].URL != "https://github.com/acme/widgets/issues/37" {
			t.Fatalf("links from shorthand = %+v, want the existing GitHub issue URL spelling", issue.ExternalLinks)
		}
		fields := snapshot(t, issue.Key)
		if got := string(fields["opening_pull_request"]); got != "null" {
			t.Fatalf("workflow opening_pull_request from shorthand = %q, want null without a known kind", got)
		}
		var reference struct {
			Repository string `json:"repository"`
			Number     int    `json:"number"`
			Kind       string `json:"kind"`
		}
		origin := fields["opening_github_reference"]
		if err := json.Unmarshal(origin, &reference); err != nil || reference.Repository != "acme/widgets" || reference.Number != 37 || reference.Kind != "" {
			t.Fatalf("workflow opening_github_reference = %s, error=%v, want acme/widgets #37 with unresolved kind", origin, err)
		}
	})

	t.Run("invalid_pull_request_url", func(t *testing.T) {
		const title = "Refuse a nonpositive pull request number"
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues",
			map[string]string{"project": "ORIG", "title": title, "external": "https://github.com/acme/parts/pull/0"}, "alice")
		apitest.WantStatus(t, "refuse an invalid opening source", response, http.StatusBadRequest)
		if code, _ := testserver.RefusalOf(t, response); code != "INVALID_ISSUE_REF" {
			t.Fatalf("invalid opening source error code = %q, want INVALID_ISSUE_REF", code)
		}
		var issueCount int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from issues where project_key = 'ORIG' and title = $1`, title).Scan(&issueCount); err != nil || issueCount != 0 {
			t.Fatalf("issues created for an invalid source = %d, error = %v, want zero", issueCount, err)
		}
	})
}

func TestConcurrentIssueCreatesResolveBothGitHubReferenceSpellings(t *testing.T) {
	t.Parallel()
	const (
		shortRef = "acme/widgets#47"
		pullURL  = "https://github.com/acme/widgets/pull/47"
	)
	firstRead := apitest.NewHeldStatement(t, "select distinct issue_key from issue_external_links")
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: firstRead})
	apitest.WantStatus(t, "create the project", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "RACE", "name": "Concurrent imports"}, "alice"), http.StatusCreated)

	firstRead.Armed.Store(true)
	defer firstRead.Let()
	shorthand := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		shorthand <- apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]string{"project": "RACE", "external": shortRef}, "alice")
	}()
	testwait.Receive(t, "the shorthand create's lookup of the unlinked reference", firstRead.Reached)

	created := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create from the explicit pull request URL",
		apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues",
			map[string]string{"project": "RACE", "external": pullURL}, "alice"), http.StatusCreated))
	firstRead.Let()
	resolved := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "resolve the short reference after the explicit create commits",
		apitest.AwaitResponse(t, shorthand), http.StatusOK))
	if resolved.Key != created.Key {
		t.Fatalf("shorthand resolved to %s after explicit creation of %s, want the same issue", resolved.Key, created.Key)
	}
	var issueCount int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from issues where project_key = 'RACE'`).Scan(&issueCount); err != nil || issueCount != 1 {
		t.Fatalf("concurrent create issue count = %d, error = %v, want one", issueCount, err)
	}
}
