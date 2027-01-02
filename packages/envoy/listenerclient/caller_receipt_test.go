package listenerclient_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

func writeMessage(ctx context.Context, c *listenerclient.Caller, route, key string) (string, error) {
	message := listenerwire.MessageBody{Message: "one", IdempotencyKey: key}
	if route == "/v1/messages/publish" {
		result, err := c.Publish(ctx, listenerwire.PublishRequest{Topic: "notifications.team.test", MessageBody: message})
		return result.Value.EventID, err
	}
	result, err := c.Send(ctx, listenerwire.SendRequest{TargetSession: "target", MessageBody: message})
	return result.Value.EventID, err
}

func TestAMessageAnswerWithoutAReceiptIsAnInvalidAnswerWhoseAnswerWasLost(t *testing.T) {
	t.Parallel()
	for _, tc := range listenerclienttest.ReceiptsWithoutFields() {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			f := listenerclienttest.New(t)
			f.Script(http.MethodPost, tc.Route, listenerclienttest.Answer{Status: tc.Status, Header: http.Header{"X-Request-Id": {"req-9"}}, Body: tc.Body})
			_, err := writeMessage(t.Context(), newCaller(t, listenerclient.Options{BaseURL: f.URL()}), tc.Route, "key-9")
			if tc.Status == http.StatusAccepted {
				if e := wantError(t, err, "KEPT", listenerclient.AppliedYes); e.IdempotencyKey != "key-9" || e.Status != tc.Status || e.Retryable || e.Kept != nil {
					t.Errorf("error %+v; want a 202 with no receipt kept, with the key key-9, status 202, no second try and no kept receipt", e)
				}
			} else if e := wantError(t, err, "INVALID_ANSWER", listenerclient.AppliedAnswerLost); e.IdempotencyKey != "key-9" || e.Status != tc.Status || e.RequestID != "req-9" || e.Retryable || e.Kept != nil {
				t.Errorf("error %+v; want the key key-9, status %d, request id req-9, no second try and no kept receipt", e, tc.Status)
			}
			if got := len(f.Requests()); got != 1 {
				t.Errorf("%d requests; want the one write", got)
			}
		})
	}
}

func TestAMessageAnswerThatIsAReceiptIsDeliveredOrKept(t *testing.T) {
	t.Parallel()
	for _, tc := range listenerclienttest.Receipts() {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			f := listenerclienttest.New(t)
			f.Script(http.MethodPost, tc.Route, listenerclienttest.Answer{Status: tc.Status, Body: tc.Body})
			event, err := writeMessage(t.Context(), newCaller(t, listenerclient.Options{BaseURL: f.URL()}), tc.Route, "key-9")
			if tc.Status == http.StatusAccepted {
				if e := wantError(t, err, "KEPT", listenerclient.AppliedYes); e.IdempotencyKey != "key-9" || tc.Route == "/v1/messages/send" && (e.Kept == nil || e.Kept.EventID != "e-1") {
					t.Errorf("kept error %+v; want the key and, for a send, the kept receipt of e-1", e)
				}
				return
			}
			if err != nil || event == "" {
				t.Errorf("a delivered receipt gave event %q, %v; want its event and no error", event, err)
			}
		})
	}
}
