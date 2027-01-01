package envoy

// Scratch test for dispatch://INFRA-9487 Task G, row 4 of the G1 runs. Not for merge.
//
// It replays, byte for byte, the answer Task A's listener (legion 14ae1f75) gives a Dispatch send
// and a Dispatch role publish that carry no controller_delivery class: status 503, Retry-After: 1,
// Content-Type: application/json, and the JSON body that refuseClasslessDispatch
// (cmd/listener/api.go:571-579) writes through requestRecord.refuse (request_record.go:199-202),
// writeJSONError (api.go:190-191) and encodeJSON (api.go:163-168). The two bodies below were
// captured from a run of Task A's own listener test at 14ae1f75 (requireDispatchClassRetry in
// cmd/listener/deployed_dispatch_compatibility_test.go, with one capture line added for that run):
// the send is "old Dispatch direct send" (line 301), the publish is "current Dispatch role publish
// without a class" (line 650), both made on the Dispatch principal.
//
// The test flag -taskg.replay_status replaces the status, and nothing else, for the control run: a 400 with the
// same headers and body must fail this test.

import (
	"flag"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	taskGSendRefusal    = "{\"code\":\"controller_delivery_class_required\",\"error\":\"controller delivery classification \\\"\\\" refused from source \\\"dispatch\\\" session \\\"\\\" event \\\"5b1bcf7d3ef8980be8cb01bfeeb9bfc4\\\" to \\\"notifications.agent.ses_dispatch_compatibility\\\"\",\"expected\":[\"controller_delivery\"]}\n"
	taskGPublishRefusal = "{\"code\":\"controller_delivery_class_required\",\"error\":\"controller delivery classification \\\"\\\" refused from source \\\"dispatch\\\" session \\\"\\\" event \\\"fbf32a7a1a246bb03d8fca4d56d41a71\\\" to \\\"notifications.role.current-writer-no-class\\\"\",\"expected\":[\"controller_delivery\"]}\n"
)

var taskGReplayStatusFlag = flag.Int("taskg.replay_status", http.StatusServiceUnavailable, "the status the replay answers with; the control run gives 400")

func taskGReplayStatus(t *testing.T) int {
	t.Helper()
	status := *taskGReplayStatusFlag
	t.Logf("TASKG replay status %d", status)
	return status
}

func TestTaskGTheClasslessRefusalOfTaskAsListenerIsAnOutageThisClientRetries(t *testing.T) {
	status := taskGReplayStatus(t)
	for _, tc := range []struct {
		name, route, body string
		// code, where set, is added to the captured body: not Task A's bytes, but the shape main's
		// rule that every listener 503 names a listenerwire code (#16847) would give the refusal.
		code string
		call func(t *testing.T, c *Client) error
	}{
		{name: "Send", route: sendRoute, body: taskGSendRefusal, call: func(t *testing.T, c *Client) error {
			_, err := c.Send(t.Context(), SendInput{
				TargetSession: "ses_taskg_classless", Message: "a classless send", Payload: json.RawMessage(`{}`), IdempotencyKey: "taskg-send",
			})
			return err
		}},
		{name: "PublishToRole", route: publishRoute, body: taskGPublishRefusal, call: func(t *testing.T, c *Client) error {
			_, err := c.PublishToRole(t.Context(), RolePublishInput{
				Role: "legion-planner", Post: testPublishedPost, Message: "a classless role publish", IdempotencyKey: "taskg-publish",
			})
			return err
		}},
		{name: "Send, the refusal with a code this client does not know", route: sendRoute, body: taskGSendRefusal,
			code: "controller_delivery_unclassified", call: func(t *testing.T, c *Client) error {
				_, err := c.Send(t.Context(), SendInput{
					TargetSession: "ses_taskg_classless", Message: "a classless send", Payload: json.RawMessage(`{}`), IdempotencyKey: "taskg-send-coded",
				})
				return err
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refusal listenerwire.APIError
			if err := json.Unmarshal([]byte(tc.body), &refusal); err != nil || refusal.Error == "" || (refusal.Code != "" && refusal.Code != "controller_delivery_class_required") {
				t.Fatalf("the captured body %q decodes to %+v (%v), want an error text and no code or Task A's code controller_delivery_class_required", tc.body, refusal, err)
			}
			body := tc.body
			if tc.code != "" {
				var fields map[string]any
				if err := json.Unmarshal([]byte(tc.body), &fields); err != nil {
					t.Fatalf("decode the captured body: %v", err)
				}
				fields["code"] = tc.code
				coded, err := json.Marshal(fields)
				if err != nil {
					t.Fatalf("encode the coded body: %v", err)
				}
				body = string(coded) + "\n"
			}
			var calls atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != tc.route {
					t.Errorf("the replay took %s %s, want POST %s", r.Method, r.URL.Path, tc.route)
					http.NotFound(w, r)
					return
				}
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			}))
			t.Cleanup(listener.Close)
			tokenFile, _ := identityTokenFile(t)
			err := tc.call(t, New(listener.URL, WithClock(clocktest.Held()), WithAccountTokenFile(tokenFile)))
			t.Logf("TASKG %s replayed %d: error %v; ErrUnreachable %t, ErrUnavailable %t, ErrStoreUnconfirmed %t, ErrReceiptTimeout %t, ErrNotFound %t, ErrNoRoleHolder %t; listener calls %d",
				tc.name, status, err, errors.Is(err, ErrUnreachable), errors.Is(err, ErrUnavailable), errors.Is(err, ErrStoreUnconfirmed),
				errors.Is(err, ErrReceiptTimeout), errors.Is(err, ErrNotFound), errors.Is(err, ErrNoRoleHolder), calls.Load())
			if err == nil || !errors.Is(err, ErrUnreachable) || !errors.Is(err, ErrUnavailable) {
				t.Fatalf("%s read Task A's classless refusal (status %d) as %v, want ErrUnreachable and ErrUnavailable: an outage the delivery retries", tc.name, status, err)
			}
			if errors.Is(err, ErrStoreUnconfirmed) || errors.Is(err, ErrReceiptTimeout) || errors.Is(err, ErrNotFound) || errors.Is(err, ErrNoRoleHolder) {
				t.Fatalf("%s read Task A's classless refusal as %v, want none of the special cases", tc.name, err)
			}
			if want := fmt.Sprintf("listener returned 503: %s", refusal.Error); !strings.Contains(err.Error(), want) {
				t.Fatalf("%s gave %q, want it to hold %q", tc.name, err.Error(), want)
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("the client asked the listener %d times, want once: the outbox, not the client, tries again", got)
			}
		})
	}
}
