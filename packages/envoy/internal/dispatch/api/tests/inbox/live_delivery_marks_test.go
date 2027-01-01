//go:build testhooks

package inbox_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/inbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func TestInboxMarksAreTimedBeforeTheirPostCommitObserver(t *testing.T) {
	t.Parallel()
	for _, form := range []string{"dismiss", "items", "mixed items", "item", "filter dismiss", "filter restore"} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			for _, delay := range []time.Duration{0, 7 * time.Second} {
				t.Run(delay.String(), func(t *testing.T) {
					t.Parallel()
					handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: testserver.CommitObservationTrace{}})
					key := testserver.CreatePlainIssue(t, handler, "MARK")
					thread := apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+key+"/comments", "Ready?")
					method, pattern, path := http.MethodPatch, "/api/v2/me/marks", "/api/v2/me/marks"
					version := apitest.ThreadRowWrites(t, database, "alice", thread).Version
					item := map[string]any{"kind": "thread", "id": thread, "dismissed": true, "version": version}
					body := map[string]any{"items": []map[string]any{item}}
					eventTypes := []string{"user_thread_state.updated"}
					switch form {
					case "dismiss":
						method, pattern, path = http.MethodPost, "/api/v1/me/inbox/dismiss", "/api/v1/me/inbox/dismiss"
						body = testserver.DismissBody(t, database, "alice", []string{inbox.InboxDismissReplyPrefixForTest + thread})
					case "mixed items":
						body = map[string]any{"items": []map[string]any{item, {"kind": "issue", "id": key, "pinned": true}}}
						eventTypes = append(eventTypes, "user_state.updated")
					case "item":
						pattern, path = "/api/v2/me/marks/{kind}/{id}", "/api/v2/me/marks/thread/"+thread
						body = map[string]any{"dismissed": true, "version": version}
					case "filter dismiss":
						body = map[string]any{"filter": map[string]any{"project": []string{"MARK"}}, "set": map[string]any{
							"dismissed_through": testserver.DatabaseNow(t, database.Pool).Format(time.RFC3339Nano),
						}}
					case "filter restore":
						testserver.DismissRows(t, handler, database, "alice", inbox.InboxDismissReplyPrefixForTest+thread)
						body = map[string]any{"filter": map[string]any{"project": []string{"MARK"}}, "set": map[string]any{"dismissed": false}}
					}
					committed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
					fake := clocktest.New(committed)
					delivery := events.NewLiveDelivery(metrics.New(), fake)
					api.ServerDepsForTest(served).Events.TimeDeliveries(delivery)
					marks, observed := testserver.ObserveCommittedRequest(t, served, fake, delay, method, pattern)
					response := apitest.DispatchRequest(t, marks, method, path, body, "alice")
					if response.Code != http.StatusOK {
						t.Fatalf("write %s: %d %s", form, response.Code, response.Body.String())
					}
					dismissed := apitest.ThreadDismissal(t, database, "alice", thread) != nil
					if dismissed != (form != "filter restore") {
						t.Fatalf("the %s write left dismissed=%t", form, dismissed)
					}
					testserver.RequireCommitBeforeObservation(t, database, delivery, observed, committed, eventTypes...)
				})
			}
		})
	}
}
