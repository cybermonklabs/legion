package webhook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

// webhookApp is the id of the App whose webhook a test's handler serves (GitHubHandler's
// webhookAppID).
const webhookApp = "901"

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
		app     string            // the handler's webhookAppID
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
			recorder, publisher := &mockRecorder{}, &mockPublisher{}
			handler := GitHubHandler("s", "@legion", "", row.app, publisher, recorder, NewBodyBudget(DefaultBodyBudget, nil))
			req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
			req.Header.Set("X-GitHub-Delivery", "status-gate")
			req.Header.Set("X-GitHub-Event", "status")
			req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
			for name, value := range row.headers {
				req.Header.Set(name, value)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != http.StatusOK || response.Body.String() != "ok" {
				t.Fatalf("the delivery answered %d %q, want 200 ok", response.Code, response.Body.String())
			}
			target := row.headers["X-GitHub-Hook-Installation-Target-ID"]
			want := fmt.Sprintf("github delivery outcome delivery=%q target_id=%q effect=%q", "status-gate", target, "ignored")
			if row.records > 0 {
				want = fmt.Sprintf("github delivery outcome delivery=%q target_id=%q effect=%q records=%d", "status-gate", target, "ci-recorded", row.records)
			}
			if lines := linesStarting(logged.String(), "github delivery outcome "); !slices.Equal(lines, []string{want}) {
				t.Errorf("the delivery logged the outcomes %q, want %q", lines, want)
			}
			if others := len(recorder.calls) + len(recorder.suiteCalls); len(recorder.statusCalls) != row.records || others != 0 {
				t.Errorf("%d status records and %d other records, want %d status records and no other", len(recorder.statusCalls), others, row.records)
			}
			if len(publisher.published) != 0 {
				t.Errorf("the delivery published %d envelopes, want none", len(publisher.published))
			}
		})
	}
}
