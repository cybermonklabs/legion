//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnIssueLinkChangeLeavesThePullRequestsHeadUnread(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, "WIDG")
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "WIDG", "title": "Link the pull request", "force": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	key := apitest.DecodeBody[model.Issue](t, created).Key

	read := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	if err := delivery.UpsertPullRequestHead(ctx, database.Pool, nil, delivery.PullRequestHead{
		Repo: "acme/widgets", Number: 7, HeadSHA: "7777777777777777777777777777777777777777", HeadRef: "topic",
		BaseRef: "main", State: "open", AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: "https://github.com/acme/widgets/pull/7", CheckedAt: &read,
	}); err != nil {
		t.Fatalf("store the pull request's head: %v", err)
	}
	unread := func() bool {
		t.Helper()
		var checked *time.Time
		if err := database.Pool.QueryRow(ctx, `
			select checked_at from pull_request_heads where repo = 'acme/widgets' and number = 7
		`).Scan(&checked); err != nil {
			t.Fatalf("read the head's checked_at: %v", err)
		}
		return checked == nil
	}
	stamp := func() {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `
			update pull_request_heads set checked_at = $1 where repo = 'acme/widgets' and number = 7
		`, read); err != nil {
			t.Fatalf("stamp the head read: %v", err)
		}
	}
	patch := func(what string, body map[string]any) {
		t.Helper()
		if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
	}

	patch("link the pull request", map[string]any{
		"external_links": []map[string]string{{"url": "https://github.com/acme/widgets/pull/7"}},
	})
	if !unread() {
		t.Fatalf("the head is read after %s linked the pull request, want unread", key)
	}
	stamp()
	patch("retitle the issue", map[string]any{"title": "Link the pull request, retitled"})
	patch("keep the link beside a new one", map[string]any{
		"external_links": []map[string]string{
			{"url": "https://github.com/acme/widgets/pull/7"}, {"url": "https://example.com/notes"},
		},
	})
	if unread() {
		t.Fatalf("the head is unread after writes that kept the link, want it left read")
	}
	patch("remove the links", map[string]any{"external_links": []map[string]string{}})
	if !unread() {
		t.Fatalf("the head is read after %s dropped the link, want unread", key)
	}
}

func TestALinkReachesAPullRequestItsWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	const repo = "acme/hidden-delivery"
	for _, state := range []string{"open", "merged"} {
		for _, hidden := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, hidden %t", state, hidden), func(t *testing.T) {
				t.Parallel()
				rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{MergeWindowRepos: []string{repo}})
				testserver.SeedMember(t, rig.Database, rig.Deps, fullOutsider, "full", "")
				counted := rig.Issue(t, apitest.PrivateTestProject, "The pull request counts for this", nil)
				linking := rig.Issue(t, apitest.BrokerTestProject, "Links the pull request", nil)
				apitest.SeedExec(t, rig.Database, "map the repository", `insert into repo_projects (repo, project, created_by)
					values ($1, $2, '{"kind":"user","id":"alice"}')`, repo, apitest.PrivateTestProject)
				apitest.SeedExec(t, rig.Database, "store the head", `insert into pull_request_heads
					(repo, number, head_sha, head_ref, base_ref, state, issue_key, checked_at)
					values ($1, 7, $2, 'work', 'main', $3, $4, now())`, repo, strings.Repeat("7", 40), state, counted)
				if hidden {
					rig.MakePrivate(t)
				}
				apitest.SeedExec(t, rig.Database, "hide every pull request from the request role", `
					alter table public.pull_request_heads enable row level security;
					create policy no_request_role on public.pull_request_heads to dispatch_app using (false);
					create policy the_open_role on public.pull_request_heads to dispatch_open using (true);
					alter table public.pull_request_link_reads enable row level security;
					create policy no_request_role on public.pull_request_link_reads to dispatch_app using (false);
					create policy the_open_role on public.pull_request_link_reads to dispatch_open using (true)`)
				for _, change := range []struct {
					path  string
					links []map[string]string
				}{
					{"/api/v1/issues/", []map[string]string{{"url": "https://github.com/" + repo + "/pull/7"}}},
					{"/api/v2/issues/", []map[string]string{}},
				} {
					response := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, change.path+linking, map[string]any{"external_links": change.links}, fullOutsider)
					apitest.RequireTaken(t, "change the links at "+change.path, response, http.StatusOK)
					var unread, owed bool
					if err := rig.Database.Pool.QueryRow(t.Context(), `
						select checked_at is null, exists (select from pull_request_link_reads where repo = $1 and number = 7)
						from pull_request_heads where repo = $1 and number = 7`, repo).Scan(&unread, &owed); err != nil {
						t.Fatalf("read the head: %v", err)
					}
					if !unread || owed != (state == "open") {
						t.Errorf("after %d links at %s the head is unread: %t, and its window read is owed: %t; want unread and owed: %t",
							len(change.links), change.path, unread, owed, state == "open")
					}
					apitest.SeedExec(t, rig.Database, "stamp the head read again", `update pull_request_heads set checked_at = now() where repo = $1 and number = 7`, repo)
					apitest.SeedExec(t, rig.Database, "read what the window was owed", `delete from pull_request_link_reads where repo = $1`, repo)
				}
			})
		}
	}
}
