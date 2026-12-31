package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
)

type capturedLog struct {
	logtest.Buffer
	from int
}

func (l *capturedLog) Reset() {
	l.from = l.Len()
}

func (l *capturedLog) String() string {
	return l.Buffer.String()[l.from:]
}

func captureLog(t *testing.T) *capturedLog {
	t.Helper()
	var logged capturedLog
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	return &logged
}

func linesStarting(logged string, prefix string) []string {
	var lines []string
	for line := range strings.SplitSeq(logged, "\n") {
		if strings.HasPrefix(line, prefix) {
			lines = append(lines, line)
		}
	}
	return lines
}

func logFields(line string) []string {
	var fields []string
	var field strings.Builder
	quoted, escaped := false, false
	for _, r := range line {
		switch {
		case escaped:
			escaped = false
		case quoted && r == '\\':
			escaped = true
		case r == '"':
			quoted = !quoted
		case r == ' ' && !quoted:
			fields = append(fields, field.String())
			field.Reset()
			continue
		}
		field.WriteRune(r)
	}
	return append(fields, field.String())
}

func fieldCount(fields []string, key string) int {
	n := 0
	for _, field := range fields {
		if strings.HasPrefix(field, key+"=") {
			n++
		}
	}
	return n
}

func TestAForgedHookTargetHeaderAddsNoFieldToTheGitHubLines(t *testing.T) {
	logged := captureLog(t)
	handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	const (
		forgedDelivery = "d-1 result=stored target_id=5341305"
		forgedType     = "integration result=stored"
		forgedTarget   = "1 result=stored"
	)
	body := withInstallation(t, withComment(githubFixture(t, "issue-comment-pr-created"), "@legion please review"), 1001)
	postDelivery(t, handler, "issue_comment", forgedDelivery, body, map[string]string{
		"X-GitHub-Hook-Installation-Target-Type": forgedType,
		"X-GitHub-Hook-Installation-Target-ID":   forgedTarget,
	})
	published := linesStarting(logged.String(), "github published ")
	senders := linesStarting(logged.String(), "github sender ")
	mentions := linesStarting(logged.String(), "github mention detected ")
	if len(published) == 0 || len(senders) != 1 || len(mentions) != 1 {
		t.Fatalf("logged %d github published, %d github sender and %d github mention detected lines, want some, one and one:\n%s",
			len(published), len(senders), len(mentions), logged.String())
	}
	for _, line := range append(append(slices.Clone(published), senders...), mentions...) {
		fields := logFields(line)
		if n := fieldCount(fields, "delivery"); n != 1 || !slices.Contains(fields, "delivery="+strconv.Quote(forgedDelivery)) {
			t.Errorf("a reader of %q finds %d delivery= fields, want one holding %q whole", line, n, forgedDelivery)
		}
		if strings.HasPrefix(line, "github mention detected ") {
			continue
		}
		if n := fieldCount(fields, "target_id"); n != 1 || !slices.Contains(fields, "target_id="+strconv.Quote(forgedTarget)) {
			t.Errorf("a reader of %q finds %d target_id= fields, want one holding %q whole", line, n, forgedTarget)
		}
		want := 0
		if strings.HasPrefix(line, "github published ") {
			want = 1
			if n := fieldCount(fields, "key"); n != 1 || !slices.Contains(fields, "key="+strconv.Quote("github."+forgedDelivery)) {
				t.Errorf("a reader of %q finds %d key= fields, want one holding the key whole", line, n)
			}
		}
		if n := fieldCount(fields, "result"); n != want {
			t.Errorf("a reader of %q finds %d result= fields, want %d", line, n, want)
		}
	}
	if fields := logFields(senders[0]); fieldCount(fields, "target_type") != 1 || !slices.Contains(fields, "target_type="+strconv.Quote(forgedType)) {
		t.Errorf("a reader of %q does not find one target_type= holding %q whole", senders[0], forgedType)
	}
}

func TestGitHubPublishedLinesKeepAMergeGroupRefInOneField(t *testing.T) {
	logged := captureLog(t)
	handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	const base = `refs/heads/x"reason="y`
	body := mergeGroupBody()
	body["action"] = "destroyed"
	body["reason"] = "dequeued"
	body["merge_group"].(map[string]any)["base_ref"] = base
	postDelivery(t, handler, "merge_group", sharedDelivery, withInstallation(t, body, 1001), appDelivery("5341240"))
	lines := linesStarting(logged.String(), "github published ")
	if len(lines) == 0 {
		t.Fatal("no published merge group logs to check")
	}
	for _, line := range lines {
		fields := logFields(line)
		if fieldCount(fields, "base_ref") != 1 || !slices.Contains(fields, "base_ref="+strconv.Quote(base)) ||
			fieldCount(fields, "reason") != 1 || !slices.Contains(fields, `reason="dequeued"`) {
			t.Errorf("merge group ref %q escaped its field in %q", base, line)
		}
	}
}

func TestGitHubDeliveryIdentityRequiresVerifiedJSON(t *testing.T) {
	logged := captureLog(t)
	handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	tests := []struct {
		name, body, signature string
		status                int
	}{
		{name: "bad signature", body: `{"action":"opened"}`, signature: "sha256=wrong", status: http.StatusUnauthorized},
		{name: "invalid JSON", body: `{`, signature: githubSign("s", []byte(`{`)), status: http.StatusBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logged.Reset()
			req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(tc.body))
			req.Header.Set("X-GitHub-Delivery", "rejected")
			req.Header.Set("X-GitHub-Event", "pull_request")
			req.Header.Set("X-Hub-Signature-256", tc.signature)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Errorf("status = %d, want %d", rec.Code, tc.status)
			}
			if lines := linesStarting(logged.String(), "github delivery identity "); len(lines) != 0 {
				t.Errorf("rejected delivery logged identity: %q", lines)
			}
		})
	}
}

type failNthCIRecorder struct {
	mockRecorder
	attempts, failAt int
}

func (r *failNthCIRecorder) Record(ctx context.Context, o contracts.CIObservation) (cistore.Decision, error) {
	r.attempts++
	if r.attempts == r.failAt {
		return "", errors.New("store unavailable")
	}
	return r.mockRecorder.Record(ctx, o)
}

func (r *failNthCIRecorder) RecordSuite(ctx context.Context, o contracts.CIObservation) (cistore.Decision, error) {
	return r.Record(ctx, o)
}

func TestGitHubCIMultipleRecordsMustAllSucceedToAnswer200(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"check_run", "check_suite"} {
		body := githubFixture(t, "recorded/"+event+"-completed")
		object := body[event].(map[string]any)
		object["pull_requests"] = []any{
			map[string]any{"number": 1}, map[string]any{"number": 2}, map[string]any{"number": 3},
		}
		if event == "check_suite" {
			object["app"].(map[string]any)["id"] = 15368
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range []struct {
			name                            string
			failAt, status, attempts, saved int
		}{
			{"all writes succeed", 0, http.StatusOK, 3, 3},
			{"first write fails", 1, http.StatusServiceUnavailable, 1, 0},
			{"failure after one write", 2, http.StatusServiceUnavailable, 2, 1},
		} {
			t.Run(event+"/"+row.name, func(t *testing.T) {
				recorder := &failNthCIRecorder{failAt: row.failAt}
				handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
				if rec := serveSigned(handler, event, "recorded", raw, "integration", "202"); rec.Code != row.status {
					t.Fatalf("status = %d %q, want %d", rec.Code, rec.Body.String(), row.status)
				}
				if saved := len(recorder.calls); recorder.attempts != row.attempts || saved != row.saved {
					t.Errorf("made %d record attempts with %d successful, want %d and %d", recorder.attempts, saved, row.attempts, row.saved)
				}
			})
		}
	}
}

type perPRCIRecorder struct {
	mockRecorder
	decisions map[string]cistore.Decision
	errs      map[string]error
}

func (r *perPRCIRecorder) Record(_ context.Context, o contracts.CIObservation) (cistore.Decision, error) {
	r.calls = append(r.calls, o)
	if err := r.errs[o.Number]; err != nil {
		return "", err
	}
	decision, ok := r.decisions[o.Number]
	if !ok {
		return "", fmt.Errorf("no decision for pull request %q", o.Number)
	}
	return decision, nil
}

func (r *perPRCIRecorder) RecordSuite(ctx context.Context, o contracts.CIObservation) (cistore.Decision, error) {
	return r.Record(ctx, o)
}

type notingCIRecorder struct{ perPRCIRecorder }

func (r *notingCIRecorder) RecordSuiteEvent(ctx context.Context, o contracts.SuiteEventObservation) (cistore.Decision, error) {
	return r.Record(ctx, contracts.CIObservation{Number: o.Number})
}

func (r *notingCIRecorder) NoteDroppedRun(ctx context.Context, o contracts.CIObservation) (cistore.Decision, error) {
	return r.Record(ctx, o)
}

func (r *notingCIRecorder) NoteJobAttempt(ctx context.Context, _ contracts.JobAttempt) (cistore.Decision, error) {
	return r.Record(ctx, contracts.CIObservation{})
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestGitHubCheckRunLineUsesHighestRecordDecisionInEitherPullRequestOrder(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "record-decisions", time.Hour)
	for i, row := range []struct {
		name                string
		decisions           map[string]cistore.Decision
		result, observation string
	}{
		{"repeat_and_new", map[string]cistore.Decision{"42": cistore.DecisionRepeat, "43": cistore.DecisionNew}, "stored", "new"},
		{"repeat_and_change", map[string]cistore.Decision{"42": cistore.DecisionRepeat, "43": cistore.DecisionTransition}, "stored", "change"},
		{"change_and_new", map[string]cistore.Decision{"42": cistore.DecisionTransition, "43": cistore.DecisionNew}, "stored", "new"},
		{"all_repeat", map[string]cistore.Decision{"42": cistore.DecisionRepeat, "43": cistore.DecisionRepeat}, "duplicate", "redelivery"},
		{"all_dropped", map[string]cistore.Decision{"42": cistore.DecisionDropped, "43": cistore.DecisionDropped}, "ignored", "dropped"},
		{"repeat_and_dropped", map[string]cistore.Decision{"42": cistore.DecisionRepeat, "43": cistore.DecisionDropped}, "duplicate", "redelivery"},
	} {
		for j, numbers := range [][2]int{{42, 43}, {43, 42}} {
			t.Run(fmt.Sprintf("%s/%d_then_%d", row.name, numbers[0], numbers[1]), func(t *testing.T) {
				hook := fmt.Sprintf("%d", 92000+i*2+j)
				pulls := []any{map[string]any{"number": numbers[0]}, map[string]any{"number": numbers[1]}}
				raw, err := json.Marshal(heldRunBody("unit", contracts.GithubActionsAppID, "feature/x", pulls))
				if err != nil {
					t.Fatalf("encode the delivery: %v", err)
				}
				recorder := &perPRCIRecorder{decisions: row.decisions}
				handler := GitHubHandler("s", "@legion", "77", &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
				req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(string(raw)))
				req.Header.Set("X-GitHub-Delivery", "d-"+hook)
				req.Header.Set("X-GitHub-Event", "check_run")
				req.Header.Set("X-GitHub-Hook-ID", hook)
				req.Header.Set("X-Hub-Signature-256", githubSign("s", raw))
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, req)
				if response.Code != http.StatusOK {
					t.Fatalf("the delivery answered %d (%s), want 200", response.Code, response.Body.String())
				}
				var recorded []string
				for _, call := range recorder.calls {
					recorded = append(recorded, call.Number)
				}
				wantNumbers := []string{strconv.Itoa(numbers[0]), strconv.Itoa(numbers[1])}
				if !slices.Equal(recorded, wantNumbers) || len(recorder.heldCalls) != 0 {
					t.Fatalf("Record calls = %v, held calls = %d, want %v and no held call", recorded, len(recorder.heldCalls), wantNumbers)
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
				if got[0]["webhook_event"] != "check_run" || got[0]["result"] != row.result || got[0]["observation"] != row.observation {
					t.Fatalf("the webhook line is %v, want event check_run, result %s and observation %s", got[0], row.result, row.observation)
				}
			})
		}
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestGitHubCheckRunLineKeepsRecordObservationSeparateFromPublicationsAndErrors(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "record-pub-err", time.Hour)
	head := githubFixtureBody(t, "recorded/check_run-created.json")
	for i, setting := range []struct {
		name, targetID      string
		copies              bool
		wantPublished       int
		result, observation string
	}{
		{"readiness_and_copy", ciCopyStatusApp, true, 3, "stored", "redelivery"},
		{"copy_only", "5341240", true, 2, "stored", "redelivery"},
		{"copies_off", ciCopyStatusApp, false, 0, "duplicate", "redelivery"},
	} {
		t.Run(setting.name, func(t *testing.T) {
			hook := fmt.Sprintf("%d", 93000+i)
			publisher := &mockPublisher{}
			recorder := &perPRCIRecorder{decisions: map[string]cistore.Decision{"2": cistore.DecisionRepeat}}
			handler := GitHubHandler("s", "@legion", "", publisher, recorder,
				bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
				WithCICopies(setting.copies, func() int64 { return 12345 }, copyEpochAt(12345)), WithStatusApp(ciCopyStatusApp))
			req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(string(head)))
			req.Header.Set("X-GitHub-Delivery", "d-"+hook)
			req.Header.Set("X-GitHub-Event", "check_run")
			req.Header.Set("X-GitHub-Hook-ID", hook)
			req.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
			req.Header.Set("X-GitHub-Hook-Installation-Target-ID", setting.targetID)
			req.Header.Set("X-Hub-Signature-256", githubSign("s", head))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d (%s), want 200", response.Code, response.Body.String())
			}
			if len(recorder.calls) != 1 || recorder.calls[0].Number != "2" {
				t.Fatalf("Record calls = %+v, want one call for PR #2", recorder.calls)
			}
			if len(publisher.published) != setting.wantPublished {
				t.Fatalf("published %d messages, want %d", len(publisher.published), setting.wantPublished)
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
			if got[0]["webhook_event"] != "check_run" || got[0]["result"] != setting.result || got[0]["observation"] != setting.observation {
				t.Fatalf("the webhook line is %v, want event check_run, result %s and observation %s", got[0], setting.result, setting.observation)
			}
		})
	}

	t.Run("error_after_returned_decision_keeps_only_prior_decisions_and_stops", func(t *testing.T) {
		hook := "93099"
		pulls := []any{map[string]any{"number": 42}, map[string]any{"number": 43}, map[string]any{"number": 44}}
		raw, err := json.Marshal(heldRunBody("unit", contracts.GithubActionsAppID, "feature/x", pulls))
		if err != nil {
			t.Fatalf("encode the delivery: %v", err)
		}
		publisher := &mockPublisher{}
		recorder := &perPRCIRecorder{
			decisions: map[string]cistore.Decision{"42": cistore.DecisionRepeat, "44": cistore.DecisionNew},
			errs:      map[string]error{"43": errors.New("store unavailable")},
		}
		handler := GitHubHandler("s", "@legion", "77", publisher, recorder,
			bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
			WithCICopies(true, func() int64 { return 12345 }, copyEpochAt(12345)), WithStatusApp(ciCopyStatusApp))
		req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(string(raw)))
		req.Header.Set("X-GitHub-Delivery", "d-"+hook)
		req.Header.Set("X-GitHub-Event", "check_run")
		req.Header.Set("X-GitHub-Hook-ID", hook)
		req.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
		req.Header.Set("X-GitHub-Hook-Installation-Target-ID", ciCopyStatusApp)
		req.Header.Set("X-Hub-Signature-256", githubSign("s", raw))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d (%s), want 503", response.Code, response.Body.String())
		}
		var recorded []string
		for _, call := range recorder.calls {
			recorded = append(recorded, call.Number)
		}
		if !slices.Equal(recorded, []string{"42", "43"}) {
			t.Fatalf("Record calls = %v, want [42 43]", recorded)
		}
		var topics []string
		for _, item := range publisher.published {
			topics = append(topics, item.Topic)
		}
		if want := []string{"envoy.ci.copies.example-org.example-repo.check_run.completed", "envoy.ci.receipts.example-org.example-repo.check_run.completed"}; !slices.Equal(topics, want) {
			t.Fatalf("published on %q, want the delivery's copy and receipt alone, %q", topics, want)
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
		if got[0]["webhook_event"] != "check_run" || got[0]["result"] != "refused" || got[0]["observation"] != "redelivery" {
			t.Fatalf("the webhook line is %v, want event check_run, result refused and observation redelivery", got[0])
		}
	})
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestASignedGitHubDeliveryWithAHeaderMissingWritesARefusedLine(t *testing.T) {
	const created, malformed = `{"action":"created"}`, `{"action":`
	for _, row := range []struct {
		name, delivery, event, body, secret string
		status                              int
		answer                              string
		want                                []string
	}{
		{"no event", "d-1", "", created, "s", http.StatusBadRequest, "missing github headers", []string{`refused of "" "created", 20 bytes`}},
		{"no delivery", "", "issue_comment", created, "s", http.StatusBadRequest, "missing github headers", []string{`refused of "issue_comment" "created", 20 bytes`}},
		{"no delivery, a body that is no JSON", "", "issue_comment", malformed, "s", http.StatusBadRequest, "missing github headers", []string{`refused of "issue_comment" "", 10 bytes`}},
		{"both headers, a body that is no JSON", "d-1", "issue_comment", malformed, "s", http.StatusBadRequest, "invalid json", []string{`refused of "issue_comment" "", 10 bytes`}},
		{"no event, wrong signature", "d-1", "", created, "other", http.StatusBadRequest, "missing github headers", nil},
		{"no delivery, wrong signature", "", "issue_comment", created, "other", http.StatusBadRequest, "missing github headers", nil},
		{"both headers, wrong signature", "d-1", "issue_comment", created, "other", http.StatusUnauthorized, "invalid signature", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Listener, "missing-header", time.Hour)
			handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(row.body))
			for name, value := range map[string]string{"X-GitHub-Delivery": row.delivery, "X-GitHub-Event": row.event} {
				if value != "" {
					req.Header.Set(name, value)
				}
			}
			req.Header.Set("X-Hub-Signature-256", githubSign(row.secret, []byte(row.body)))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			var got []string
			for _, entry := range lines.Entries(t) {
				if entry["event"] == "envoy.webhook" {
					got = append(got, fmt.Sprintf("%v of %q %q, %v bytes", entry["result"], entry["webhook_event"], entry["action"], entry["body_bytes"]))
				}
			}
			if answer := strings.TrimSpace(response.Body.String()); response.Code != row.status || answer != row.answer || !slices.Equal(got, row.want) {
				t.Errorf("answered %d %q with lines %q, want %d %q with %q", response.Code, answer, got, row.status, row.answer, row.want)
			}
		})
	}
}
