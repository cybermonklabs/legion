package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

const heldSHA = "abcdef1234567890abcdef1234567890abcdef12"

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

func heldRepository() map[string]any {
	return map[string]any{
		"name":           "example-repo",
		"full_name":      "example-org/example-repo",
		"owner":          map[string]any{"login": "example-org"},
		"default_branch": "main",
	}
}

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

func TestACIDeliveryNamingNoPullRequestGoesOntoTheHeldRecords(t *testing.T) {
	const verdictApp = "77"
	held := []cistore.HeldRecord{{CIHead: contracts.CIHead{Owner: "example-org", Repo: "example-repo", Number: "7", SHA: heldSHA}, Decision: cistore.DecisionTransition, Changed: true}}
	t.Run("a run that names no pull request", func(t *testing.T) {
		logged := captureLog(t)
		recorder := &mockRecorder{heldRecords: held}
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
		recorder := &mockRecorder{heldRecords: held}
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
		recorder := &mockRecorder{heldRecords: held, heldErr: fmt.Errorf("store unavailable")}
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
		refused := fmt.Errorf("%w: %w: head example-org.example-repo.pr9.%s's record would be 395334 bytes, past its 393216-byte bound", contracts.ErrCIRecordBound, bus.ErrTooLarge, heldSHA)
		recorder := &mockRecorder{heldRecords: held, heldErr: refused}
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
		recorder := &mockRecorder{heldRecords: held}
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
		recorder := &mockRecorder{heldEvents: held}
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
		recorder := &mockRecorder{heldRecords: held}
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
		recorder := &mockRecorder{heldRecords: held}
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
		recorder := &mockRecorder{heldRecords: held}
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
		recorder := &mockRecorder{heldRecords: held}
		handler := GitHubHandler("s", "@legion", verdictApp, &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		listed := []any{map[string]any{"number": float64(7)}}
		response, _ := postHeld(t, handler, logged, "check_run", heldRunBody("unit", "15368", "feature/x", listed))
		if response.Code != http.StatusOK || len(recorder.calls) != 1 || len(recorder.heldCalls) != 0 {
			t.Fatalf("status=%d attributed calls=%+v held calls=%+v, want 200, one attributed call and no held call",
				response.Code, recorder.calls, recorder.heldCalls)
		}
	})
}

func TestAHeldCIWriteFollowsTheCopyWhateverEitherAnswers(t *testing.T) {
	held := []cistore.HeldRecord{{CIHead: contracts.CIHead{Owner: "example-org", Repo: "example-repo", Number: "7", SHA: heldSHA}, Decision: cistore.DecisionTransition, Changed: true}}
	const topic = "envoy.ci.copies.example-org.example-repo.check_run.completed"
	const receiptTopic = "envoy.ci.receipts.example-org.example-repo.check_run.completed"
	for _, row := range []struct {
		name      string
		heldErr   error
		intentErr error
		copyErr   error
		wantCode  int
	}{
		{name: "written", wantCode: http.StatusOK},
		{name: "one record over bounds", heldErr: fmt.Errorf("%w: %w", contracts.ErrCIRecordBound, bus.ErrTooLarge), wantCode: http.StatusOK},
		{name: "intent unavailable", intentErr: fmt.Errorf("intent unavailable"), wantCode: http.StatusServiceUnavailable},
		{name: "copy unavailable", copyErr: fmt.Errorf("copy unavailable"), wantCode: http.StatusServiceUnavailable},
		{name: "store unavailable", heldErr: fmt.Errorf("store unavailable"), wantCode: http.StatusServiceUnavailable},
		{name: "one record unread", heldErr: &bus.UnreadableSubjectError{Stream: "KV_" + bus.CIStateBucket, Subject: "unread-record"}, wantCode: http.StatusServiceUnavailable},
		{name: "a size refusal not of the record's bound", heldErr: fmt.Errorf("key-value write: %w", bus.ErrTooLarge), wantCode: http.StatusUnprocessableEntity},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := captureLog(t)
			recorder := &mockRecorder{heldRecords: held, heldErr: row.heldErr}
			publisher := &receiptOrderPublisher{mockPublisher: mockPublisher{err: row.intentErr}, copyErr: row.copyErr}
			handler := GitHubHandler("s", "@legion", "", publisher, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), withFixtureCICopies())
			response, lines := postHeld(t, handler, logged, "check_run", heldRunBody("unit", "15368", "feature/x", []any{}))
			if response.Code != row.wantCode || len(recorder.heldCalls) != 1 {
				t.Fatalf("status = %d, held calls = %d; want %d and one held call", response.Code, len(recorder.heldCalls), row.wantCode)
			}
			outcomes := linesStarting(lines, "github delivery outcome ")
			want := contracts.GitHubCIReceipt{
				Repository:   contracts.GitHubCIReceiptRepository{FullName: "example-org/example-repo"},
				HeadSHA:      heldSHA,
				Kind:         "check_run",
				ObjectID:     500,
				DeliveryGUID: "d-held",
			}
			copyLine := "github published "
			var failedTopic string
			switch {
			case row.intentErr != nil:
				failedTopic = receiptTopic
				requireWebhookTopics(t, publisher.published, []string{receiptTopic})
				requireFixtureCopyReceipt(t, publisher.published[0], want, false)
			case row.copyErr != nil:
				failedTopic = topic
				requireWebhookTopics(t, publisher.published, []string{receiptTopic, topic})
				requireFixtureCopyReceipt(t, publisher.published[0], want, false)
			default:
				requireWebhookTopics(t, publisher.published, []string{receiptTopic, topic, receiptTopic})
				requireFixtureCopyReceipts(t, publisher.published, want)
			}
			if failedTopic != "" {
				copyLine = "github publish failed: "
			}
			copied, recorded := strings.Index(lines, copyLine), strings.Index(lines, "github recorded ")
			if copied < 0 || recorded <= copied {
				t.Fatalf("the copy must be logged before the held write: %s", lines)
			}
			switch {
			case failedTopic != "":
				if len(outcomes) != 0 || !strings.Contains(lines, `delivery="d-held" event="check_run" topic=`+failedTopic) {
					t.Fatalf("publish failure must name its delivery and topic without an outcome: %s", lines)
				}
			case row.wantCode != http.StatusOK:
				if len(outcomes) != 0 || !strings.Contains(lines, row.heldErr.Error()) {
					t.Fatalf("a refused held write logged no outcome %q, want none and its error %q: %s", outcomes, row.heldErr, lines)
				}
			case len(outcomes) != 1 || !strings.Contains(outcomes[0], `effect="ci-recorded" records=1`):
				t.Fatalf("outcomes = %q, want one ci-recorded outcome with one held record", outcomes)
			}
		})
	}
}

func requireStoredAndTold(t *testing.T, publisher *mockPublisher, told bool) {
	t.Helper()
	var topics []string
	for _, item := range publisher.published {
		topics = append(topics, item.Topic)
	}
	stored := len(topics) >= 3 && strings.HasPrefix(topics[0], "envoy.ci.receipts.") && strings.HasPrefix(topics[1], "envoy.ci.copies.") && strings.HasPrefix(topics[2], "envoy.ci.receipts.")
	if !stored || told != (len(topics) > 3) {
		t.Errorf("the delivery published on %q, want its CI receipt, copy and receipt first, and agents told %t", topics, told)
	}
}

//nolint:paralleltest // captureLog replaces the process's log output.
func TestAHeldCINoteIsAnsweredByItsErrorBeforeAnAgentIsTold(t *testing.T) {
	for _, note := range []struct {
		event, action string
		body          map[string]any
	}{
		{"workflow_job", "github CI job attempt", map[string]any{
			"action": "completed", "repository": heldRepository(),
			"workflow_job": map[string]any{
				"id": 500, "run_id": 70, "run_attempt": 2, "head_sha": heldSHA, "status": "completed", "conclusion": "success",
			},
		}},
		{"check_run", "github dropped CI run note", heldRunBody("tester", contracts.GithubActionsAppID, "feature/x", []any{})},
	} {
		unread, bound := &bus.UnreadableSubjectError{Stream: "KV_" + bus.CIStateBucket, Subject: "unread-record"}, fmt.Errorf("%w: %w", contracts.ErrCIRecordBound, bus.ErrTooLarge)
		for _, row := range []struct {
			name, result string
			err, beside  error
			status       int
			told         bool
		}{
			{"one record unread", "failed", unread, nil, http.StatusServiceUnavailable, false},
			{"one record unread beside one over bounds", "failed", &cistore.UnreadBesideRefusal{Unread: unread, Refused: bound}, bound, http.StatusServiceUnavailable, false},
			{"a size refusal not of the record's bound", "refused", fmt.Errorf("key-value write: %w", bus.ErrTooLarge), nil, http.StatusUnprocessableEntity, false},
			{"one record over bounds", "refused", bound, nil, http.StatusOK, true},
		} {
			t.Run(note.event+"/"+row.name, func(t *testing.T) {
				logged := captureLog(t)
				recorder, publisher := &notingCIRecorder{perPRCIRecorder{errs: map[string]error{"": row.err}}}, &mockPublisher{}
				handler := GitHubHandler("s", "@legion", "77", publisher, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), withFixtureCICopies(), WithCISessionFollowers(alwaysFollowCI))
				response, lines := postHeld(t, handler, logged, note.event, note.body)
				if response.Code != row.status || len(recorder.calls) != 1 {
					t.Errorf("the delivery = %d %s after %d notes, want %d after one", response.Code, response.Body.String(), len(recorder.calls), row.status)
				}
				if failures := linesStarting(lines, note.action+" "+row.result+": "); len(failures) != 1 || !strings.Contains(failures[0], row.err.Error()) {
					t.Errorf("failure lines = %q, want one %q line naming %q", failures, note.action+" "+row.result, row.err)
				}
				if refusals := linesStarting(lines, note.action+" refused: "); row.beside != nil && (len(refusals) != 1 || !strings.Contains(refusals[0], row.beside.Error())) {
					t.Errorf("refusal lines = %q, want one %q line naming %q", refusals, note.action+" refused", row.beside)
				}
				requireStoredAndTold(t, publisher, row.told)
			})
		}
	}
}

func TestANamedCIWebhookWritesHealthyRecordsBeforeReturningAnUnreadError(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"check suite", "check run", "workflow run", "dropped run"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			const unreadNumber = "7"
			ctx := testnats.Context(t)
			url := testnats.URL(t)
			conn := bustest.Connect(t, url)
			open := func(conn *natsgo.Conn) *cistore.Store {
				t.Helper()
				store, err := cistore.Open(ctx, conn, logging.New("named-records"), cistore.WithReplicas(1), cistore.WithTTL(time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(store.StopWatch)
				if err := store.WaitForCacheReady(ctx); err != nil {
					t.Fatal(err)
				}
				return store
			}
			seed := open(conn)
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			for _, number := range []string{"7", "8"} {
				if _, err := seed.Record(ctx, contracts.CIObservation{
					Owner: "example-org", Repo: "example-repo", Number: number, SHA: heldSHA,
					CheckName: "original", CheckRunID: 400, Status: "completed", Conclusion: "failure",
					ObservedAt: "2026-12-17T02:00:00Z",
				}); err != nil {
					t.Fatal(err)
				}
			}
			info, err := js.StreamInfo("KV_" + bus.CIStateBucket)
			if err != nil {
				t.Fatal(err)
			}
			info.Config.AllowDirect = false
			testnats.UpdateStream(t, js, info.Config)
			unread := bustest.StartUnreadableKeys(t, url, bus.CIStateBucket)
			store := open(testnats.Connect(t, unread.URL()))
			read := func(number string) (cistore.State, uint64) {
				t.Helper()
				key := cistore.Key("example-org", "example-repo", number, heldSHA)
				message, err := js.GetLastMsg("KV_"+bus.CIStateBucket, testnats.KVSubject(bus.CIStateBucket, key))
				if err != nil {
					t.Fatal(err)
				}
				var state cistore.State
				if err := json.Unmarshal(message.Data, &state); err != nil {
					t.Fatal(err)
				}
				return state, message.Sequence
			}
			const healthyNumber = "8"
			_, unreadBefore := read(unreadNumber)
			_, healthyBefore := read(healthyNumber)
			pulls := []any{map[string]any{"number": 7}, map[string]any{"number": 8}}
			event, body := "check_run", heldRunBody("lint", contracts.GithubActionsAppID, "feature/x", pulls)
			switch kind {
			case "check suite":
				event, body = "check_suite", map[string]any{
					"action": "completed", "repository": heldRepository(),
					"check_suite": map[string]any{
						"id": 900, "status": "completed", "conclusion": "success", "head_sha": heldSHA,
						"app": map[string]any{"id": 15368}, "updated_at": "2026-12-17T03:01:00Z", "pull_requests": pulls,
					},
				}
			case "workflow run":
				event, body = "workflow_run", map[string]any{
					"action": "completed", "repository": heldRepository(),
					"workflow_run": map[string]any{
						"id": 70, "check_suite_id": 900, "event": "pull_request", "path": ".github/workflows/ci.yaml",
						"run_attempt": 2, "run_started_at": "2026-12-17T03:00:00Z", "head_sha": heldSHA,
						"status": "completed", "conclusion": "success", "pull_requests": pulls,
					},
				}
			case "dropped run":
				body = heldRunBody("tester", contracts.GithubActionsAppID, "feature/x", pulls)
			}
			applied := func(state cistore.State) bool {
				switch kind {
				case "check suite":
					return state.Suites["900"].Conclusion == "success"
				case "workflow run":
					facts := state.SuiteFacts["900"]
					return facts.Event == "pull_request" && len(facts.Attempts) == 1 && facts.Attempts[0].Number == 2
				case "dropped run":
					return len(state.DroppedRuns["900"]) == 1 && state.DroppedRuns["900"][0] == 500
				default:
					return state.Checks["lint"].CheckRunID == 500
				}
			}
			publisher := &mockPublisher{}
			handler := GitHubHandler("s", "@legion", "77", publisher, store,
				bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), withFixtureCICopies(), WithCILane(nil, nil), WithCISessionFollowers(alwaysFollowCI))
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, cistore.Key("example-org", "example-repo", unreadNumber, heldSHA)), -1)
			if response := serveSigned(handler, event, "named-unread", raw, "", ""); response.Code != http.StatusServiceUnavailable {
				t.Errorf("the unread delivery = %d %s, want 503", response.Code, response.Body.String())
			}
			healthy, healthyRevision := read(healthyNumber)
			if !applied(healthy) || healthyRevision <= healthyBefore {
				t.Errorf("the healthy head did not take the event: %+v", healthy)
			}
			if state, revision := read(unreadNumber); revision != unreadBefore || state.Checks["original"].Conclusion != "failure" {
				t.Error("the unread record was replaced or changed")
			}
			requireStoredAndTold(t, publisher, false)
			publisher.published = nil
			unread.Heal()
			if response := serveSigned(handler, event, "named-unread", raw, "", ""); response.Code != http.StatusOK {
				t.Fatalf("the healed delivery = %d %s, want 200", response.Code, response.Body.String())
			}
			requireStoredAndTold(t, publisher, true)
			for _, number := range []string{"7", "8"} {
				state, revision := read(number)
				if !applied(state) || state.Checks["original"].Conclusion != "failure" {
					t.Errorf("the healed head %s lost its event or original check: %+v", number, state)
				}
				if number == healthyNumber && revision != healthyRevision {
					t.Error("redelivery changed the healthy record again")
				}
			}
		})
	}
}

type askingRecorder struct {
	perPRCIRecorder
	shared []bool
}

func (r *askingRecorder) Record(ctx context.Context, o contracts.CIObservation) (cistore.Decision, error) {
	r.shared = append(r.shared, bus.ShareLeaderAsks(ctx) == ctx)
	return r.perPRCIRecorder.Record(ctx, o)
}

// TestTheRecordsOfOneDeliveryShareTheSecondOfQuestions: GitHub gives a delivery 10 seconds. Where no question
// reaches the stream's leader, the records of its pull requests ask again for one second in all.
//
//nolint:paralleltest // captureLog replaces the process's log output.
func TestTheRecordsOfOneDeliveryShareTheSecondOfQuestions(t *testing.T) {
	captureLog(t)
	body := githubFixture(t, "recorded/check_run-completed")
	body["check_run"].(map[string]any)["pull_requests"] = []any{map[string]any{"number": 7}, map[string]any{"number": 8}}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	recorder := &askingRecorder{perPRCIRecorder: perPRCIRecorder{decisions: map[string]cistore.Decision{"7": cistore.DecisionTransition, "8": cistore.DecisionTransition}}}
	handler := GitHubHandler("s", "@legion", "77", &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), withFixtureCICopies(), WithCILane(nil, nil))
	if response := serveSigned(handler, "check_run", "shared-second", raw, "", ""); response.Code != http.StatusOK || !slices.Equal(recorder.shared, []bool{true, true}) {
		t.Errorf("the delivery = %d %s, and its two records shared a second %v, want both", response.Code, response.Body.String(), recorder.shared)
	}
}

//nolint:paralleltest // captureLog replaces the process's log output.
func TestANamedUnreadRecordTakesPrecedenceOverASizeRefusal(t *testing.T) {
	logged := captureLog(t)
	refused := fmt.Errorf("key-value write: %w", bus.ErrTooLarge)
	bound := fmt.Errorf("%w: %w: one record is past its bound", contracts.ErrCIRecordBound, bus.ErrTooLarge)
	unread := &bus.UnreadableSubjectError{Stream: "KV_" + bus.CIStateBucket, Subject: "unread-record"}
	for _, kind := range []string{"check_run", "check_suite", "workflow_run", "dropped run"} {
		event := kind
		if kind == "dropped run" {
			event = "check_run"
		}
		body := githubFixture(t, "recorded/"+event+"-completed")
		object := body[event].(map[string]any)
		object["pull_requests"] = []any{map[string]any{"number": 7}, map[string]any{"number": 8}, map[string]any{"number": 9}}
		switch kind {
		case "check_suite":
			object["app"].(map[string]any)["id"] = 15368
		case "workflow_run":
			object["event"] = "pull_request"
		case "dropped run":
			object["name"] = "tester"
			object["app"].(map[string]any)["id"] = 15368
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range []struct {
			name     string
			errs     map[string]error
			status   int
			attempts int
			recorded int
			copyErr  error
		}{
			{"unread then refusal", map[string]error{"7": unread, "8": refused}, http.StatusServiceUnavailable, 3, 1, nil},
			{"refusal then unread", map[string]error{"7": refused, "8": unread}, http.StatusServiceUnavailable, 3, 1, nil},
			{"refusal without unread", map[string]error{"7": refused}, http.StatusUnprocessableEntity, 3, 2, nil},
			{"refusal beside a copy that is not stored", map[string]error{"7": refused}, http.StatusServiceUnavailable, 3, 2, fmt.Errorf("copy unavailable")},
			{"refusal then ordinary failure", map[string]error{"7": refused, "8": fmt.Errorf("store unavailable")}, http.StatusServiceUnavailable, 2, 0, nil},
			{"unread then record bound", map[string]error{"7": unread, "8": bound}, http.StatusServiceUnavailable, 3, 1, nil},
			{"record bound then unread", map[string]error{"7": bound, "8": unread}, http.StatusServiceUnavailable, 3, 1, nil},
			{"record bound without unread", map[string]error{"7": bound}, http.StatusOK, 3, 2, nil},
			{"all records readable", nil, http.StatusOK, 3, 3, nil},
		} {
			t.Run(kind+"/"+row.name, func(t *testing.T) {
				logged.Reset()
				recorder := &notingCIRecorder{perPRCIRecorder{errs: row.errs, decisions: map[string]cistore.Decision{"7": cistore.DecisionTransition, "8": cistore.DecisionTransition, "9": cistore.DecisionTransition}}}
				publisher := &receiptOrderPublisher{copyErr: row.copyErr}
				handler := GitHubHandler("s", "@legion", "77", publisher, recorder,
					bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), withFixtureCICopies(), WithCILane(nil, nil), WithCISessionFollowers(alwaysFollowCI))
				response := serveSigned(handler, event, "named-errors", raw, "", "")
				if response.Code != row.status {
					t.Errorf("the delivery = %d %s, want %d", response.Code, response.Body.String(), row.status)
				}
				if len(recorder.calls) != row.attempts {
					t.Errorf("the delivery attempted %d records, want %d", len(recorder.calls), row.attempts)
				}
				for number, err := range row.errs {
					if !strings.Contains(logged.String(), err.Error()) {
						t.Errorf("the delivery did not log the error of record %s: %v", number, err)
					}
				}
				wantRecorded := row.recorded
				if kind == "dropped run" {
					wantRecorded = 0
				}
				if recorded := linesStarting(logged.String(), "github recorded "); len(recorded) != wantRecorded {
					t.Errorf("the delivery logged %q as recorded, want %d records", recorded, wantRecorded)
				}
				if row.copyErr == nil {
					requireStoredAndTold(t, &publisher.mockPublisher, row.status == http.StatusOK)
				} else if published := publisher.published; len(published) != 2 || !strings.HasPrefix(published[0].Topic, "envoy.ci.receipts.") || !strings.HasPrefix(published[1].Topic, "envoy.ci.copies.") {
					t.Errorf("the delivery whose copy is not stored asked for %d publishes, want its first receipt and the copy alone", len(published))
				}
				if row.status == http.StatusUnprocessableEntity && !strings.Contains(response.Body.String(), refused.Error()) {
					t.Error("the refusal lost its existing answer")
				}
			})
		}
	}
}
