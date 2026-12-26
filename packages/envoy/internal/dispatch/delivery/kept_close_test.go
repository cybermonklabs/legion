package delivery

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnUnmergedCloseWaitsForAnUncommittedLinkMark(t *testing.T) {
	t.Parallel()
	const number = 61
	for _, order := range []struct {
		name, relinked, want string
		source               attributionSource
	}{
		{"the link is removed", "", "GDGT-2", sourceCommitMessage},
		{"the link is removed and another is added", "GDGT-3", "GDGT-3", sourceExternalLink},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			for issue := 1; issue <= 3; issue++ {
				seedGadgetsIssue(t, ctx, pool, issue)
			}
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/gadgets/pulls/61", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, headReadPullJSON(number, false))
			})
			fake.handle("GET /repos/acme/gadgets/pulls/61/commits", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{headReadCommit(headReadX, "feat: the work\n\nDispatch: GDGT-2")})
			})
			client := fake.newTestClient()
			linkPullRequest(t, ctx, pool, "GDGT-1", gadgetsRepo, number)
			if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, gadgetsRepo, number, time.Now()); err != nil {
				t.Fatalf("read #%d: %v", number, err)
			}
			if got := headIssue(readHead(t, ctx, pool, gadgetsRepo, number)); got != "GDGT-1, read" {
				t.Fatalf("#%d with its link = %s, want GDGT-1, read", number, got)
			}
			if keys := storedCommitKeysAt(t, ctx, pool, number, headReadX); keys != nil {
				t.Fatalf("#%d stores the commit keys %v, want none: a close attributed from them reads no kept head", number, keys)
			}
			if _, err := pool.Exec(ctx, `delete from issue_external_links where issue_key = 'GDGT-1'`); err != nil {
				t.Fatalf("remove the link: %v", err)
			}
			mark, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = mark.Rollback(context.Background()) }()
			if tag, err := mark.Exec(ctx, leaveHeadsUnread, []string{gadgetsRepo}, []int64{number}); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("mark #%d unread for its removed link: %v (%v)", number, err, tag)
			}

			pull := headReadPullJSON(number, false)
			pull["state"], pull["updated_at"] = "closed", "2026-12-01T00:05:00Z"
			payload := envelopePayload(t, map[string]any{
				"action": "closed", "repository": map[string]any{"full_name": gadgetsRepo}, "pull_request": pull,
			})
			closePool, closePID := oneConnectionPool(t, pool)
			intake := newIntake(tuningFor(t), nil, closePool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, NewAttributor())
			closed := make(chan error, 1)
			go func() {
				_, err := intake.handlePullRequestEnvelope(ctx, nil, payload)
				closed <- err
			}()
			if err, answered := storetest.WaitForQueuedBehind(t, mark, closePID, closed); answered {
				t.Fatalf("the close answered %v before the link's mark committed, want it to wait for the row", err)
			}
			if order.relinked != "" {
				linkPullRequest(t, ctx, pool, order.relinked, gadgetsRepo, number)
			}
			if err := mark.Commit(ctx); err != nil {
				t.Fatalf("commit the link's mark: %v", err)
			}
			if err := testwait.Receive(t, "the close", closed); err != nil {
				t.Fatalf("the close: %v", err)
			}

			got := readHead(t, ctx, pool, gadgetsRepo, number)
			if issue := creditedTo(got.IssueKey); issue != order.want {
				t.Fatalf("the closed #%d is credited to %q, want %s: GDGT-1's link was removed before the close", number, issue, order.want)
			}
			if got.State != "closed" || got.AttributionSource != string(order.source) || got.CheckedAt == nil {
				t.Errorf("#%d is stored %s from %s, read at %v; want closed from %s and read: no pass reads a closed row again",
					number, got.State, got.AttributionSource, got.CheckedAt, order.source)
			}
		})
	}
}
