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

	"github.com/sjawhar/envoy/internal/bodybudget"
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

func (r *failNthCIRecorder) Record(ctx context.Context, o contracts.CIObservation) error {
	r.attempts++
	if r.attempts == r.failAt {
		return errors.New("store unavailable")
	}
	return r.mockRecorder.Record(ctx, o)
}

func (r *failNthCIRecorder) RecordSuite(ctx context.Context, o contracts.CIObservation) error {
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

func TestAPushThatDeletesABranchOfASHA256RepositoryIsADeletion(t *testing.T) {
	for _, c := range []struct{ name, after, head string }{
		{"40 zeros", strings.Repeat("0", 40), ""},
		{"64 zeros", strings.Repeat("0", 64), ""},
		{"a SHA-256 commit", strings.Repeat("c7", 32), strings.Repeat("c7", 32)},
	} {
		t.Run(c.name, func(t *testing.T) {
			logged := captureLog(t)
			handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			body := githubFixture(t, "recorded/push")
			body["before"] = strings.Repeat("6", len(c.after))
			body["after"] = c.after
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			postDelivery(t, handler, "push", "deletion", raw, appDelivery("101"))
			lines := linesStarting(logged.String(), "github delivery identity ")
			if want := fmt.Sprintf(" head_sha=%q parent=%q", c.head, ""); len(lines) != 1 || !strings.Contains(lines[0], want) {
				t.Fatalf("the identity lines of a push whose after is %s = %q; want fields%s", c.name, lines, want)
			}
		})
	}
}
