package webhook

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestEachSignedSlackDeliveryWritesOneLineOfItsResult(t *testing.T) {
	const (
		message   = `{"type":"event_callback","event_id":"ev-line","team_id":"T1","event":{"type":"message","channel":"C1","user":"U1","text":"hello"}}`
		mention   = `{"type":"event_callback","event_id":"ev-mention","team_id":"T1","event":{"type":"app_mention","channel":"C1","user":"U1","text":"@legion help"}}`
		challenge = `{"type":"url_verification","challenge":"c"}`
		malformed = `{"type":`
	)
	client, err := connectOwningStream(t, []string{testnats.URL(t)}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	lines := eventlinetest.Install(t, eventline.Listener, "slack-line", time.Hour)
	refusing := &mockPublisher{err: fmt.Errorf("publish: %w", bus.ErrTooLarge)}
	unavailable := &mockPublisher{err: fmt.Errorf("nats down")}
	for _, row := range []struct {
		name, body, secret string
		publisher          Publisher
		status             int
		want               []string
	}{
		{"a message the stream stores", message, "s", client, http.StatusOK, []string{line("stored", "message", message)}},
		{"the same message redelivered", message, "s", client, http.StatusOK, []string{line("duplicate", "message", message)}},
		{"a mention the stream stores", mention, "s", client, http.StatusOK, []string{line("stored", "mention", mention)}},
		{"a url_verification", challenge, "s", client, http.StatusOK, []string{line("ignored", "message", challenge)}},
		{"a body that is no JSON", malformed, "s", client, http.StatusBadRequest, []string{line("refused", "message", malformed)}},
		{"a message the bus refuses", message, "s", refusing, http.StatusUnprocessableEntity, []string{line("refused", "message", message)}},
		{"a message whose publish fails", message, "s", unavailable, http.StatusServiceUnavailable, []string{line("refused", "message", message)}},
		{"a wrong signature", message, "other", client, http.StatusUnauthorized, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(lines.Entries(t))
			handler := SlackHandler("s", row.publisher, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			request := httptest.NewRequest(http.MethodPost, "/webhook/slack", strings.NewReader(row.body))
			sent := strconv.FormatInt(time.Now().Unix(), 10)
			request.Header.Set("X-Slack-Request-Timestamp", sent)
			request.Header.Set("X-Slack-Signature", slackSign(row.secret, sent, []byte(row.body)))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			var got []string
			for _, entry := range lines.Entries(t)[before:] {
				if entry["event"] == "envoy.webhook" {
					got = append(got, fmt.Sprintf("%v %v of %v, action %q hook %q, %v bytes", entry["route"], entry["result"], entry["webhook_event"], entry["action"], entry["hook"], entry["body_bytes"]))
				}
			}
			if response.Code != row.status || !slices.Equal(got, row.want) {
				t.Errorf("answered %d with lines %q, want %d with %q", response.Code, got, row.status, row.want)
			}
		})
	}
}

func line(result, kind, body string) string {
	return fmt.Sprintf("slack %s of %s, action %q hook %q, %d bytes", result, kind, "", "", len(body))
}

func TestASlackLinesEventIsTheWordItsDeliverysSubjectEndsIn(t *testing.T) {
	t.Parallel()
	for _, eventType := range []string{"message", "app_mention", "reaction_added", ""} {
		items := contracts.SlackEnvelopes(contracts.SlackEnvelopeInput{EventID: "event", TraceID: "trace", Body: map[string]any{
			"type": "event_callback", "event_id": "Ev1", "team_id": "T1",
			"event": map[string]any{"type": eventType, "channel": "C1", "user": "U1", "text": "hello", "ts": "2.0", "thread_ts": "1.0"},
		}})
		if len(items) == 0 {
			t.Fatalf("an event of type %q has no envelope", eventType)
		}
		for _, item := range items {
			if want := "." + eventline.SlackKind(eventType); !strings.HasSuffix(item.Topic, want) {
				t.Errorf("an event of type %q is stored under %s, want a subject that ends in %s, the event its line names", eventType, item.Topic, want)
			}
		}
	}
}
