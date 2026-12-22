package webhook

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// heldSHA is the commit of the deliveries below, and heldRepository the repository that sent them.
const heldSHA = "abcdef1234567890abcdef1234567890abcdef12"

// heldRunBody is a completed check_run delivery of name from the App appID, listing pulls (none
// where it is empty), whose check suite's head branch is branch.
func heldRunBody(name, appID, branch string, pulls []any) map[string]any {
	return map[string]any{
		"action": "completed",
		"check_run": map[string]any{
			"id":            float64(500),
			"name":          name,
			"status":        "completed",
			"conclusion":    "success",
			"head_sha":      heldSHA,
			"completed_at":  "2026-12-17T03:01:00Z",
			"html_url":      "https://example.invalid/runs/500",
			"details_url":   "https://github.com/example-org/example-repo/actions/runs/70/job/500",
			"app":           map[string]any{"id": appID, "slug": "github-actions"},
			"check_suite":   map[string]any{"id": float64(900), "head_branch": branch},
			"pull_requests": pulls,
		},
		"sender":     map[string]any{"login": "ci", "type": "Bot"},
		"repository": heldRepository(),
	}
}

// heldRepository is the repository of these deliveries, whose default branch a finished Actions
// job of no pull request is published for.
func heldRepository() map[string]any {
	return map[string]any{
		"name":           "example-repo",
		"full_name":      "example-org/example-repo",
		"owner":          map[string]any{"login": "example-org"},
		"default_branch": "main",
	}
}

// postHeld posts body as a signed delivery of event and answers the handler's response and its
// log.
func postHeld(t *testing.T, handler http.HandlerFunc, logged *capturedLog, event string, body map[string]any) (*httptest.ResponseRecorder, string) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the delivery: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(string(raw)))
	req.Header.Set("X-GitHub-Delivery", "d-held")
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Hook-Installation-Target-ID", "202")
	req.Header.Set("X-Hub-Signature-256", githubSign("s", raw))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	return response, logged.String()
}

// A CI delivery that names no pull request goes onto the records the listener already holds of its
// commit, under the attributed path's own rules: the verdict rule for a run, the suite rules for a
// suite, a workflow run's facts of its suite, and no commit status. A delivery that names a pull
// request takes the attributed path alone, and a finished Actions job of the default branch is
// published as before.
func TestACIDeliveryNamingNoPullRequestGoesOntoTheHeldRecords(t *testing.T) {
	const verdictApp = "77"
	held := []contracts.CIHead{{Owner: "example-org", Repo: "example-repo", Number: "7", SHA: heldSHA}}
	t.Run("a run that names no pull request", func(t *testing.T) {
		logged := captureLog(t)
		recorder := &mockRecorder{heldHeads: held}
		publisher := &mockPublisher{}
		handler := GitHubHandler("s", "@legion", verdictApp, publisher, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		response, lines := postHeld(t, handler, logged, "check_run", heldRunBody("unit", "15368", "feature/x", []any{}))
		if response.Code != http.StatusOK || len(recorder.heldCalls) != 1 || len(recorder.calls) != 0 {
			t.Fatalf("status=%d held calls=%+v attributed calls=%+v, want 200 and one held call", response.Code, recorder.heldCalls, recorder.calls)
		}
		if o := recorder.heldCalls[0]; o.CheckName != "unit" || o.CheckRunID != 500 || o.SHA != heldSHA || o.Number != "" {
			t.Fatalf("the held call carried %+v, want the run of %s with no number", o, heldSHA)
		}
		recordedLines := linesStarting(lines, "github recorded ")
		want := fmt.Sprintf("github recorded delivery=%q target_id=%q kind=%q repository=%q object_id=%q head_sha=%q status=%q conclusion=%q number=%q held=%q",
			"d-held", "202", "check_run", "example-org/example-repo", "500", heldSHA, "completed", "success", "7", "true")
		if len(recordedLines) != 1 || recordedLines[0] != want {
			t.Fatalf("recorded lines = %q, want one %q", recordedLines, want)
		}
		outcomes := linesStarting(lines, "github delivery outcome ")
		wantOutcome := fmt.Sprintf("github delivery outcome delivery=%q target_id=%q effect=%q records=%d", "d-held", "202", "ci-recorded", 1)
		if len(outcomes) != 1 || outcomes[0] != wantOutcome {
			t.Fatalf("outcomes = %q, want one %q", outcomes, wantOutcome)
		}
		if len(publisher.published) != 0 {
			t.Fatalf("the delivery published %+v, want nothing", publisher.published)
		}
	})
	t.Run("a finished Actions job of the default branch", func(t *testing.T) {
		logged := captureLog(t)
		recorder := &mockRecorder{heldHeads: held}
		publisher := &mockPublisher{}
		handler := GitHubHandler("s", "@legion", verdictApp, publisher, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		response, lines := postHeld(t, handler, logged, "check_run", heldRunBody("unit", "15368", "main", []any{}))
		if response.Code != http.StatusOK || len(recorder.heldCalls) != 1 {
			t.Fatalf("status=%d held calls=%+v, want 200 and one held call", response.Code, recorder.heldCalls)
		}
		if len(publisher.published) == 0 {
			t.Fatal("the finished Actions job of the default branch published nothing")
		}
		outcomes := linesStarting(lines, "github delivery outcome ")
		want := fmt.Sprintf("github delivery outcome delivery=%q target_id=%q effect=%q", "d-held", "202", "published")
		if len(outcomes) != 1 || outcomes[0] != want {
			t.Fatalf("outcomes = %q, want one %q", outcomes, want)
		}
	})
	t.Run("a held write that fails", func(t *testing.T) {
		logged := captureLog(t)
		recorder := &mockRecorder{heldErr: fmt.Errorf("store unavailable")}
		publisher := &mockPublisher{}
		handler := GitHubHandler("s", "@legion", verdictApp, publisher, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		// A finished Actions job of the default branch, which the envelope path would publish:
		// nothing published shows the held write comes first and its failure ends the delivery.
		response, lines := postHeld(t, handler, logged, "check_run", heldRunBody("unit", "15368", "main", []any{}))
		failures := linesStarting(lines, "github ci record ")
		if response.Code != http.StatusServiceUnavailable || len(failures) != 1 {
			t.Fatalf("status=%d failure lines=%q, want 503 and one `github ci record failed` line", response.Code, failures)
		}
		if len(publisher.published) != 0 || len(linesStarting(lines, "github delivery outcome ")) != 0 {
			t.Fatalf("a failed held write published %+v and logged %q, want neither", publisher.published, linesStarting(lines, "github delivery outcome "))
		}
	})
	t.Run("a held write that fails after a record it changed", func(t *testing.T) {
		logged := captureLog(t)
		recorder := &mockRecorder{heldHeads: held, heldErr: fmt.Errorf("store unavailable")}
		handler := GitHubHandler("s", "@legion", verdictApp, &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		response, lines := postHeld(t, handler, logged, "check_run", heldRunBody("unit", "15368", "feature/x", []any{}))
		recordedLines := linesStarting(lines, "github recorded ")
		if response.Code != http.StatusServiceUnavailable || len(recordedLines) != 1 || !strings.Contains(recordedLines[0], `number="7" held="true"`) {
			t.Fatalf("status=%d recorded lines=%q, want 503 and the line of #7, which the write changed before it failed", response.Code, recordedLines)
		}
		if outcomes := linesStarting(lines, "github delivery outcome "); len(outcomes) != 0 {
			t.Fatalf("a failed held write logged the outcomes %q, want none", outcomes)
		}
	})
	t.Run("a held write that a record past its bounds refuses", func(t *testing.T) {
		logged := captureLog(t)
		// The store wrote #7 and a record past its bounds refused the run (bus.ErrTooLarge), as it
		// refuses every run of that record: the refusal logs the line the webhook-refused alarm
		// counts, and the delivery goes on, so a finished job of the default branch is published.
		refused := fmt.Errorf("publish: %w: head example-org.example-repo.pr9.%s's record would be 395334 bytes, past its 393216-byte bound", bus.ErrTooLarge, heldSHA)
		recorder := &mockRecorder{heldHeads: held, heldErr: refused}
		publisher := &mockPublisher{}
		handler := GitHubHandler("s", "@legion", verdictApp, publisher, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		response, lines := postHeld(t, handler, logged, "check_run", heldRunBody("unit", "15368", "main", []any{}))
		if response.Code != http.StatusOK || len(publisher.published) == 0 {
			t.Fatalf("status=%d published=%d, want 200 and the default-branch job's envelope past the refusing record", response.Code, len(publisher.published))
		}
		counted := linesStarting(lines, "github ci record refused: ")
		if len(counted) != 1 || !strings.Contains(counted[0], "past its 393216-byte bound") {
			t.Fatalf("refusal lines = %q, want one counted `github ci record refused:` line naming the bound", counted)
		}
		if recordedLines := linesStarting(lines, "github recorded "); len(recordedLines) != 1 || !strings.Contains(recordedLines[0], `number="7" held="true"`) {
			t.Fatalf("recorded lines = %q, want the line of #7, which the write changed", recordedLines)
		}
	})
	t.Run("a completed check suite that names no pull request", func(t *testing.T) {
		logged := captureLog(t)
		recorder := &mockRecorder{heldHeads: held}
		handler := GitHubHandler("s", "@legion", verdictApp, &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		suite := map[string]any{
			"action": "completed",
			"check_suite": map[string]any{
				"id": float64(900), "status": "completed", "conclusion": "success", "head_sha": heldSHA, "head_branch": "feature/x",
				"app": map[string]any{"id": float64(15368)}, "updated_at": "2026-12-17T03:01:00Z", "pull_requests": []any{},
			},
			"repository": heldRepository(),
		}
		response, lines := postHeld(t, handler, logged, "check_suite", suite)
		if response.Code != http.StatusOK || len(recorder.heldCalls) != 1 || len(recorder.suiteCalls) != 0 {
			t.Fatalf("status=%d held calls=%+v suite calls=%+v, want 200 and one held call", response.Code, recorder.heldCalls, recorder.suiteCalls)
		}
		if o := recorder.heldCalls[0]; o.CheckName != "" || o.SuiteID != "900" || !o.SuiteListsNoPullRequest {
			t.Fatalf("the held call carried %+v, want suite 900 that lists no pull request", o)
		}
		want := fmt.Sprintf("github delivery outcome delivery=%q target_id=%q effect=%q records=%d", "d-held", "202", "ci-recorded", 1)
		if outcomes := linesStarting(lines, "github delivery outcome "); len(outcomes) != 1 || outcomes[0] != want {
			t.Fatalf("outcomes = %q, want one %q", outcomes, want)
		}
		recorder.heldErr = fmt.Errorf("store unavailable")
		response, lines = postHeld(t, handler, logged, "check_suite", suite)
		if response.Code != http.StatusServiceUnavailable || len(linesStarting(lines, "github ci suite record ")) == 0 {
			t.Fatalf("status=%d after a failed held suite write, want 503 and the `github ci suite record failed` line", response.Code)
		}
	})
	t.Run("a workflow_run that names no pull request", func(t *testing.T) {
		logged := captureLog(t)
		recorder := &mockRecorder{heldHeads: held}
		handler := GitHubHandler("s", "@legion", verdictApp, &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		rerun := func(pulls []any) map[string]any {
			return map[string]any{
				"action": "completed",
				"workflow_run": map[string]any{
					"id": float64(70), "check_suite_id": float64(900), "event": "pull_request", "path": ".github/workflows/ci.yaml",
					"run_attempt": float64(2), "run_started_at": "2026-12-17T03:00:00Z", "head_sha": heldSHA, "head_branch": "feature/x",
					"status": "completed", "conclusion": "success", "pull_requests": pulls,
				},
				"repository": heldRepository(),
			}
		}
		response, lines := postHeld(t, handler, logged, "workflow_run", rerun([]any{}))
		if response.Code != http.StatusOK || len(recorder.heldEventCalls) != 1 || len(recorder.eventCalls) != 0 {
			t.Fatalf("status=%d held suite event calls=%+v attributed ones=%+v, want 200 and one held call", response.Code, recorder.heldEventCalls, recorder.eventCalls)
		}
		if o := recorder.heldEventCalls[0]; o.SuiteID != "900" || o.Event != "pull_request" || o.Attempt != 2 || o.SHA != heldSHA || o.Number != "" {
			t.Fatalf("the held call carried %+v, want attempt 2 of suite 900's pull_request run at %s with no number", o, heldSHA)
		}
		want := fmt.Sprintf("github recorded delivery=%q target_id=%q kind=%q repository=%q object_id=%q head_sha=%q pr=%q suite_id=%q workflow_event=%q attempt=%d held=%q",
			"d-held", "202", "workflow_run", "example-org/example-repo", "70", heldSHA, "7", "900", "pull_request", 2, "true")
		if recordedLines := linesStarting(lines, "github recorded "); len(recordedLines) != 1 || recordedLines[0] != want {
			t.Fatalf("recorded lines = %q, want one %q", recordedLines, want)
		}
		response, _ = postHeld(t, handler, logged, "workflow_run", rerun([]any{map[string]any{"number": float64(7)}}))
		if response.Code != http.StatusOK || len(recorder.eventCalls) != 1 || len(recorder.heldEventCalls) != 1 {
			t.Fatalf("status=%d attributed calls=%+v held calls=%+v, want 200 and one attributed call beside the first held one",
				response.Code, recorder.eventCalls, recorder.heldEventCalls)
		}
		recorder.heldErr = fmt.Errorf("store unavailable")
		response, lines = postHeld(t, handler, logged, "workflow_run", rerun([]any{}))
		if response.Code != http.StatusServiceUnavailable || len(linesStarting(lines, "github ci suite event record ")) == 0 {
			t.Fatalf("status=%d after a failed held suite event write, want 503 and the `github ci suite event record failed` line", response.Code)
		}
	})
	t.Run("a tester run from an untrusted App", func(t *testing.T) {
		logged := captureLog(t)
		recorder := &mockRecorder{heldHeads: held}
		handler := GitHubHandler("s", "@legion", verdictApp, &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		response, lines := postHeld(t, handler, logged, "check_run", heldRunBody("tester", "99", "feature/x", []any{}))
		warnings := linesStarting(lines, "WARN github ci verdict ignored: untrusted publisher ")
		if response.Code != http.StatusOK || len(recorder.heldCalls) != 0 || len(warnings) != 1 {
			t.Fatalf("status=%d held calls=%+v warnings=%q, want 200, no call and the untrusted-publisher line",
				response.Code, recorder.heldCalls, warnings)
		}
	})
	t.Run("a requested check suite", func(t *testing.T) {
		logged := captureLog(t)
		recorder := &mockRecorder{heldHeads: held}
		handler := GitHubHandler("s", "@legion", verdictApp, &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		suite := map[string]any{
			"action": "requested",
			"check_suite": map[string]any{
				"id": float64(900), "status": "queued", "head_sha": heldSHA, "head_branch": "feature/x",
				"app": map[string]any{"id": "15368"}, "updated_at": "2026-12-17T03:01:00Z", "pull_requests": []any{},
			},
			"repository": heldRepository(),
		}
		response, _ := postHeld(t, handler, logged, "check_suite", suite)
		if response.Code != http.StatusOK || len(recorder.heldCalls) != 0 {
			t.Fatalf("status=%d held calls=%+v, want 200 and no call for a requested suite", response.Code, recorder.heldCalls)
		}
	})
	t.Run("a commit status", func(t *testing.T) {
		logged := captureLog(t)
		recorder := &mockRecorder{heldHeads: held}
		handler := GitHubHandler("s", "@legion", verdictApp, &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		status := map[string]any{
			"sha": heldSHA, "state": "success", "context": "ci/x", "created_at": "2026-12-17T03:01:00Z",
			"repository": heldRepository(),
		}
		response, _ := postHeld(t, handler, logged, "status", status)
		if response.Code != http.StatusOK || len(recorder.heldCalls) != 0 {
			t.Fatalf("status=%d held calls=%+v, want 200 and no call for a commit status", response.Code, recorder.heldCalls)
		}
	})
	t.Run("a run that lists a pull request", func(t *testing.T) {
		logged := captureLog(t)
		recorder := &mockRecorder{heldHeads: held}
		handler := GitHubHandler("s", "@legion", verdictApp, &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		listed := []any{map[string]any{"number": float64(7)}}
		response, _ := postHeld(t, handler, logged, "check_run", heldRunBody("unit", "15368", "feature/x", listed))
		if response.Code != http.StatusOK || len(recorder.calls) != 1 || len(recorder.heldCalls) != 0 {
			t.Fatalf("status=%d attributed calls=%+v held calls=%+v, want 200, one attributed call and no held call",
				response.Code, recorder.calls, recorder.heldCalls)
		}
	})
}

func TestHeldCIWritePrecedesOptionalCopy(t *testing.T) {
	held := []contracts.CIHead{{Owner: "example-org", Repo: "example-repo", Number: "7", SHA: heldSHA}}
	const topic = "notifications.github.example-org.example-repo.ci.check_run.completed"
	for _, row := range []struct {
		name            string
		heldErr         error
		copyErr         error
		wantCode        int
		wantCopyAttempt bool
	}{
		{"written", nil, nil, http.StatusOK, true},
		{"one record over bounds", bus.ErrTooLarge, nil, http.StatusOK, true},
		{"copy unavailable", nil, fmt.Errorf("copy unavailable"), http.StatusServiceUnavailable, true},
		{"store unavailable", fmt.Errorf("store unavailable"), nil, http.StatusServiceUnavailable, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := captureLog(t)
			recorder := &mockRecorder{heldHeads: held, heldErr: row.heldErr}
			publisher := &mockPublisher{err: row.copyErr}
			handler := GitHubHandler("s", "@legion", "", publisher, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithCICopies(true))
			response, lines := postHeld(t, handler, logged, "check_run", heldRunBody("unit", "15368", "feature/x", []any{}))
			if response.Code != row.wantCode || len(recorder.heldCalls) != 1 {
				t.Fatalf("status = %d, held calls = %d; want %d and one held call", response.Code, len(recorder.heldCalls), row.wantCode)
			}
			outcomes := linesStarting(lines, "github delivery outcome ")
			if !row.wantCopyAttempt {
				if len(publisher.published) != 0 || len(outcomes) != 0 {
					t.Fatalf("store failure attempted %d publishes and logged %q", len(publisher.published), outcomes)
				}
				return
			}
			if len(publisher.published) != 1 || publisher.published[0].Topic != topic {
				t.Fatalf("publishes = %+v, want one attempt on %s", publisher.published, topic)
			}
			copyLine := "github published "
			if row.copyErr != nil {
				copyLine = "github publish failed: "
			}
			recorded, copied := strings.Index(lines, "github recorded "), strings.Index(lines, copyLine)
			if recorded < 0 || copied <= recorded {
				t.Fatalf("held write must be logged before copy: %s", lines)
			}
			switch {
			case row.copyErr != nil:
				if len(outcomes) != 0 || !strings.Contains(lines, `delivery="d-held" event="check_run" topic=`+topic) {
					t.Fatalf("copy failure must name its delivery and topic without an outcome: %s", lines)
				}
			case len(outcomes) != 1 || !strings.Contains(outcomes[0], `effect="ci-recorded" records=1`):
				t.Fatalf("outcomes = %q, want one ci-recorded outcome with one held record", outcomes)
			}
		})
	}
}
