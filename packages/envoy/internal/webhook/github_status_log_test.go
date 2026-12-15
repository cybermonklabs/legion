package webhook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// A signed `status` delivery through the App's webhook whose CI store fails is answered 503 and
// logs, beside its identity, the counted failure line alone. Its redelivery, stored, logs what
// each successful CI store logs: one `github recorded` line, whose status is the commit status's
// state, and a `ci-recorded` outcome of one record. Neither delivery publishes anything.
func TestAStatusRedeliveredAfterAFailedStoreLogsItsRecordAndOutcome(t *testing.T) {
	logged := captureLog(t)
	recorder, publisher := &failNthCIRecorder{failAt: 1}, &mockPublisher{}
	handler := GitHubHandler("s", "@legion", "", "101", publisher, recorder, NewBodyBudget(DefaultBodyBudget, nil))
	body, err := json.Marshal(githubFixture(t, "status-example"))
	if err != nil {
		t.Fatal(err)
	}
	// deliver posts the status as GitHub sends it, requires the answer want, and returns the lines
	// it logged after its one identity line.
	deliver := func(want int) []string {
		t.Helper()
		logged.Reset()
		req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
		req.Header.Set("X-GitHub-Delivery", "status-delivery")
		req.Header.Set("X-GitHub-Event", "status")
		req.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
		req.Header.Set("X-GitHub-Hook-Installation-Target-ID", "101")
		req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("the delivery answered %d, want %d; body = %s", response.Code, want, response.Body.String())
		}
		lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
		if !strings.HasPrefix(lines[0], `github delivery identity delivery="status-delivery" event="status" `) {
			t.Fatalf("the delivery logged %q, want its identity line first", lines)
		}
		return lines[1:]
	}
	if lines := deliver(http.StatusServiceUnavailable); !slices.Equal(lines, []string{"github ci status record failed: store unavailable"}) {
		t.Fatalf("the failed store logged %q, want its counted failure line alone", lines)
	}
	want := []string{
		fmt.Sprintf("github recorded delivery=%q target_id=%q kind=%q repository=%q object_id=%q head_sha=%q status=%q conclusion=%q",
			"status-delivery", "101", "status", "example-org/Hello-World", "1000001", "6113728f27ae82c7b1a177c8d03f9e96e0adf246", "success", ""),
		fmt.Sprintf("github delivery outcome delivery=%q target_id=%q effect=%q records=%d", "status-delivery", "101", "ci-recorded", 1),
	}
	if lines := deliver(http.StatusOK); !slices.Equal(lines, want) {
		t.Fatalf("the stored redelivery logged %q, want %q", lines, want)
	}
	if recorder.calls != 2 || len(publisher.published) != 0 {
		t.Fatalf("%d stores and %d publishes, want both deliveries stored and nothing published", recorder.calls, len(publisher.published))
	}
}
