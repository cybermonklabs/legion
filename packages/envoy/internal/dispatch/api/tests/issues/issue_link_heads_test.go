//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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
