package webhook

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// A CI delivery that names no pull request writes the webhook line its held write makes it: stored
// where the write changed a record, a check run's with the observation change; ignored where it
// changed none or the one record of its commit was past its bounds, since the delivery goes on
// past that refusal; and refused where the write failed, even beside a record it changed. The Log
// is the process's and the package's other tests write lines beside this one, so each delivery
// carries a hook id of its own and the test reads only those lines.
func TestAHeldCIDeliveryWritesTheLineItsRecordsMakeIt(t *testing.T) {
	t.Parallel()
	lines := eventlinetest.Install(t, eventline.Listener, "held-line", time.Hour)
	held := []contracts.CIHead{{Owner: "example-org", Repo: "example-repo", Number: "7", SHA: heldSHA}}
	tooLarge := fmt.Errorf("record example-org/example-repo#7: %w", bus.ErrTooLarge)
	run := heldRunBody("unit", "15368", "feature/x", []any{})
	suite := map[string]any{
		"action": "completed",
		"check_suite": map[string]any{
			"id": float64(900), "status": "completed", "conclusion": "success", "head_sha": heldSHA, "head_branch": "feature/x",
			"app": map[string]any{"id": float64(15368)}, "updated_at": "2026-12-17T03:01:00Z", "pull_requests": []any{},
		},
		"repository": heldRepository(),
	}
	for i, row := range []struct {
		name        string
		event       string
		body        map[string]any
		heads       []contracts.CIHead
		err         error
		status      int
		result      string
		observation string
	}{
		{"a run that changed a record", "check_run", run, held, nil, http.StatusOK, "stored", "change"},
		{"a suite that changed a record", "check_suite", suite, held, nil, http.StatusOK, "stored", ""},
		{"a run that changed no record", "check_run", run, nil, nil, http.StatusOK, "ignored", ""},
		{"a run its one record refused past its bounds", "check_run", run, nil, tooLarge, http.StatusOK, "ignored", ""},
		{"a run that changed a record beside one past its bounds", "check_run", run, held, tooLarge, http.StatusOK, "stored", "change"},
		{"a run whose held write failed after a record it changed", "check_run", run, held, errors.New("store unavailable"), http.StatusServiceUnavailable, "refused", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			hook := fmt.Sprintf("held-line-%d", i)
			recorder := &mockRecorder{heldHeads: row.heads, heldErr: row.err}
			handler := GitHubHandler("s", "@legion", "77", &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			raw, err := json.Marshal(row.body)
			if err != nil {
				t.Fatalf("encode the delivery: %v", err)
			}
			req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(string(raw)))
			req.Header.Set("X-GitHub-Delivery", "d-"+hook)
			req.Header.Set("X-GitHub-Event", row.event)
			req.Header.Set("X-GitHub-Hook-ID", hook)
			req.Header.Set("X-Hub-Signature-256", githubSign("s", raw))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != row.status || len(recorder.heldCalls) != 1 {
				t.Fatalf("status=%d held calls=%d, want %d and one held call", response.Code, len(recorder.heldCalls), row.status)
			}
			var got []map[string]any
			for _, entry := range lines.Entries(t) {
				if entry["event"] == "envoy.webhook" && entry["hook"] == hook {
					got = append(got, entry)
				}
			}
			if len(got) != 1 {
				t.Fatalf("the delivery wrote %d webhook lines, want one: %v", len(got), got)
			}
			observation, _ := got[0]["observation"].(string)
			if got[0]["webhook_event"] != row.event || got[0]["result"] != row.result || observation != row.observation {
				t.Fatalf("the webhook line is %v, want event %s, result %s and observation %q", got[0], row.event, row.result, row.observation)
			}
		})
	}
}
