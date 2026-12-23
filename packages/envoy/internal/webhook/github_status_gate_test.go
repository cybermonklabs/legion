package webhook

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
)

// webhookApp is the id of the App whose webhook a test's handler serves (WithStatusApp).
const webhookApp = "901"

// postStatus posts the signed `status` delivery body with the hook target headers to handler, and
// answers the response and the lines the handler logged.
func postStatus(t *testing.T, handler http.Handler, logged *capturedLog, body []byte, headers map[string]string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", "status-gate")
	req.Header.Set("X-GitHub-Event", "status")
	req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	return response, logged.String()
}

// A signed `status` delivery is recorded only where the webhook of the App the listener serves
// delivered it: the hook target type integration, with that App's id as the target id. Through a
// repository's webhook whose id is the App's, through another App's webhook, or to a listener that
// names no App, it is answered 200 `ok`, its outcome is logged ignored, and nothing records it. No
// delivery publishes anything. Each row that records nothing fails a gate that leaves out one of
// its terms: the target type, the target id, or an App named at all.
func TestAStatusIsRecordedOnlyFromTheWebhookOfTheListenersApp(t *testing.T) {
	body, err := json.Marshal(githubFixture(t, "status-example"))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name    string
		app     string            // the handler's WithStatusApp
		headers map[string]string // the delivery's hook target headers
		records int
	}{
		// A gate that passes nothing records nothing.
		{"through the App's webhook", webhookApp, appDelivery(webhookApp), 1},
		// A gate that reads no target type records it.
		{"through a repository's webhook whose id is the App's", webhookApp, map[string]string{
			"X-GitHub-Hook-Installation-Target-Type": "repository", "X-GitHub-Hook-Installation-Target-ID": webhookApp,
		}, 0},
		// A gate that reads no target id records it.
		{"through another App's webhook", webhookApp, appDelivery("902"), 0},
		{"through the App's webhook to a listener that names no App", "", appDelivery(webhookApp), 0},
		// A gate that takes an App id that names no App records it.
		{"through an App's webhook that names no id, to a listener that names no App", "", map[string]string{
			"X-GitHub-Hook-Installation-Target-Type": "integration",
		}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := captureLog(t)
			recorder, publisher := &mockRecorder{statusRecords: 1}, &mockPublisher{}
			handler := GitHubHandler("s", "@legion", "", publisher, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithStatusApp(row.app))
			response, lines := postStatus(t, handler, logged, body, row.headers)
			if response.Code != http.StatusOK || response.Body.String() != "ok" {
				t.Fatalf("the delivery answered %d %q, want 200 ok", response.Code, response.Body.String())
			}
			target := row.headers["X-GitHub-Hook-Installation-Target-ID"]
			want := fmt.Sprintf("github delivery outcome delivery=%q target_id=%q effect=%q", "status-gate", target, "ignored")
			if row.records > 0 {
				want = fmt.Sprintf("github delivery outcome delivery=%q target_id=%q effect=%q records=%d", "status-gate", target, "ci-recorded", row.records)
			}
			if outcomes := linesStarting(lines, "github delivery outcome "); !slices.Equal(outcomes, []string{want}) {
				t.Errorf("the delivery logged the outcomes %q, want %q", outcomes, want)
			}
			if recorded := linesStarting(lines, "github recorded "); len(recorded) != row.records {
				t.Errorf("the delivery logged the recorded lines %q, want %d", recorded, row.records)
			}
			if others := len(recorder.calls) + len(recorder.suiteCalls) + len(recorder.heldCalls); len(recorder.statusCalls) != row.records || others != 0 {
				t.Errorf("%d status records and %d other records, want %d status records and no other", len(recorder.statusCalls), others, row.records)
			}
			if row.records > 0 {
				if got := recorder.statusCalls[0]; got.SHA != "6113728f27ae82c7b1a177c8d03f9e96e0adf246" || got.Context != "default" || got.State != "success" || !got.Webhook {
					t.Errorf("the store took %+v, want the delivery's status of context default, success, from a webhook", got)
				}
			}
			if len(publisher.published) != 0 {
				t.Errorf("the delivery published %d envelopes, want none", len(publisher.published))
			}
		})
	}
}

// A status of the App's webhook that the store fails to write is answered 503 with a `github ci
// status record` failure line and no outcome, so GitHub's redelivery sweep asks for it again. One
// that a record past its bounds refuses (bus.ErrTooLarge) would meet the same refusal again: the
// refusal is logged on the line the webhook-refused alarm counts, and the delivery is answered 200
// with the records the store wrote before it.
func TestAStatusTheStoreCannotWriteIsAnsweredByItsError(t *testing.T) {
	body, err := json.Marshal(githubFixture(t, "status-example"))
	if err != nil {
		t.Fatal(err)
	}
	t.Run("a failed write", func(t *testing.T) {
		logged := captureLog(t)
		recorder := &mockRecorder{statusErr: errors.New("store unavailable")}
		handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithStatusApp(webhookApp))
		response, lines := postStatus(t, handler, logged, body, appDelivery(webhookApp))
		if failures := linesStarting(lines, "github ci status record "); response.Code != http.StatusServiceUnavailable || len(failures) != 1 {
			t.Fatalf("status=%d failure lines=%q, want 503 and one `github ci status record` failure line", response.Code, failures)
		}
		if outcomes := linesStarting(lines, "github delivery outcome "); len(outcomes) != 0 {
			t.Fatalf("a failed status write logged the outcomes %q, want none", outcomes)
		}
	})
	t.Run("a record past its bounds", func(t *testing.T) {
		logged := captureLog(t)
		refused := fmt.Errorf("publish: %w: a record would be past its bound", bus.ErrTooLarge)
		recorder := &mockRecorder{statusRecords: 1, statusErr: refused}
		handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithStatusApp(webhookApp))
		response, lines := postStatus(t, handler, logged, body, appDelivery(webhookApp))
		if failures := linesStarting(lines, "github ci status record "); response.Code != http.StatusOK || len(failures) != 1 {
			t.Fatalf("status=%d failure lines=%q, want 200 and one `github ci status record` refusal line", response.Code, failures)
		}
		want := fmt.Sprintf("github delivery outcome delivery=%q target_id=%q effect=%q records=%d", "status-gate", webhookApp, "ci-recorded", 1)
		if outcomes := linesStarting(lines, "github delivery outcome "); !slices.Equal(outcomes, []string{want}) {
			t.Fatalf("the delivery logged the outcomes %q, want %q", outcomes, want)
		}
	})
}
