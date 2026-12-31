package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslayout"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestGitHubHandler(t *testing.T) {
	issueCommentNoMention := `{
		"action": "created",
		"issue": {"number": 42, "title": "test issue"},
		"comment": {"body": "just a comment", "user": {"login": "octocat"}},
		"sender": {"login": "octocat", "type": "User"},
		"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}
	}`

	issueCommentWithMention := `{
		"action": "created",
		"issue": {"number": 42, "title": "test issue"},
		"comment": {"body": "hey @legion please fix this", "user": {"login": "octocat"}},
		"sender": {"login": "octocat", "type": "User"},
		"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}
	}`

	botComment := `{
		"action": "created",
		"issue": {"number": 42, "title": "test issue"},
		"comment": {"body": "automated response", "user": {"login": "github-actions[bot]"}},
		"sender": {"login": "github-actions[bot]", "type": "Bot"},
		"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}
	}`

	subIssuesUser := `{
		"action": "sub_issue_added",
		"parent_issue": {"number": 42, "title": "parent issue"},
		"sub_issue": {"number": 99, "title": "child issue"},
		"sender": {"login": "octocat", "type": "User"},
		"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}
	}`

	subIssuesBot := `{
		"action": "sub_issue_added",
		"parent_issue": {"number": 42, "title": "parent issue"},
		"sub_issue": {"number": 99, "title": "child issue"},
		"sender": {"login": "linear[bot]", "type": "Bot"},
		"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}
	}`

	pushEvent := `{
		"ref": "refs/heads/main",
		"sender": {"login": "octocat", "type": "User"},
		"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}
	}`

	issueCommentCustomMention := `{
		"action": "created",
		"issue": {"number": 7, "title": "custom"},
		"comment": {"body": "hey @mybot do this", "user": {"login": "dev"}},
		"sender": {"login": "dev", "type": "User"},
		"repository": {"name": "widgets", "owner": {"login": "acme"}, "full_name": "acme/widgets"}
	}`

	checkRun := `{
		"action": "completed",
		"check_run": {
			"id": 987654321,
			"name": "unit-tests",
			"status": "completed",
			"conclusion": "failure",
			"head_sha": "deadbeef",
			"pull_requests": [{"number": 42}]
		},
		"sender": {"login": "github-actions[bot]", "type": "Bot"},
		"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}
	}`

	actionsJob := `{
		"action": "completed",
		"check_run": {
			"id": 114758907253,
			"name": "release",
			"status": "completed",
			"conclusion": "success",
			"started_at": "2026-10-12T10:01:21Z",
			"completed_at": "2026-10-12T10:02:02Z",
			"head_sha": "f15b4562bb3b9ba82cf4c25a82ff0a312fc3e80b",
			"html_url": "https://github.com/sjawhar/legion/actions/runs/38230245571/job/114758907253",
			"details_url": "https://github.com/sjawhar/legion/actions/runs/38230245571/job/114758907253",
			"app": {"id": 15368, "slug": "github-actions"},
			"check_suite": {"id": 103576905558, "head_branch": "main", "head_sha": "f15b4562bb3b9ba82cf4c25a82ff0a312fc3e80b"},
			"pull_requests": []
		},
		"sender": {"login": "github-actions[bot]", "type": "Bot"},
		"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion", "default_branch": "main"}
	}`

	commitStatus := `{
		"id": 42147483647,
		"sha": "6dcb09b5b57875f334f61aebed695e2e4193db5e",
		"name": "sjawhar/legion",
		"target_url": "https://example.invalid/ci/logs/6dcb09b5/library.log",
		"context": "local/library",
		"description": "The build succeeded",
		"state": "success",
		"commit": {"sha": "6dcb09b5b57875f334f61aebed695e2e4193db5e", "commit": {"message": "Fix all the bugs"}},
		"branches": [{"name": "main", "commit": {"sha": "6dcb09b5b57875f334f61aebed695e2e4193db5e"}, "protected": true}],
		"created_at": "2026-11-17T10:49:20Z",
		"updated_at": "2026-11-17T10:49:20Z",
		"sender": {"login": "octocat", "type": "User"},
		"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}
	}`

	ping := `{
		"zen": "Keep it logically awesome.",
		"hook_id": 1,
		"hook": {"type": "Repository", "id": 1, "events": ["*"], "active": true},
		"sender": {"login": "octocat", "type": "User"},
		"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}
	}`

	cases := []struct {
		name           string
		method         string
		body           string
		delivery       string
		event          string
		secret         string
		signature      string
		mentionTrigger string
		publishErr     error
		recordErr      error
		wantStatus     int
		wantPublished  int
		wantRecorded   int
		wantTopics     []string
	}{
		{
			name:       "non-POST returns 200",
			method:     "GET",
			secret:     "s",
			wantStatus: 200,
		},
		{
			name:       "missing delivery header",
			method:     "POST",
			body:       issueCommentNoMention,
			event:      "issue_comment",
			secret:     "s",
			wantStatus: 400,
		},
		{
			name:       "missing event header",
			method:     "POST",
			body:       issueCommentNoMention,
			delivery:   "d-1",
			secret:     "s",
			wantStatus: 400,
		},
		{
			name:       "invalid signature",
			method:     "POST",
			body:       issueCommentNoMention,
			delivery:   "d-1",
			event:      "issue_comment",
			secret:     "s",
			signature:  "sha256=invalid",
			wantStatus: 401,
		},
		{
			name:          "valid issue_comment no mention",
			method:        "POST",
			body:          issueCommentNoMention,
			delivery:      "d-1",
			event:         "issue_comment",
			secret:        "s",
			wantStatus:    200,
			wantPublished: 1,
		},
		{
			name:          "valid issue_comment with @legion mention — 3 envelopes",
			method:        "POST",
			body:          issueCommentWithMention,
			delivery:      "d-2",
			event:         "issue_comment",
			secret:        "s",
			wantStatus:    200,
			wantPublished: 3,
		},
		{
			name:          "bot sender on comment event — publishes 1 envelope",
			method:        "POST",
			body:          botComment,
			delivery:      "d-3",
			event:         "issue_comment",
			secret:        "s",
			wantStatus:    200,
			wantPublished: 1,
		},
		{
			name:          "sub_issues user sender — publishes 1 envelope",
			method:        "POST",
			body:          subIssuesUser,
			delivery:      "d-sub-1",
			event:         "sub_issues",
			secret:        "s",
			wantStatus:    200,
			wantPublished: 1,
			wantTopics:    []string{"notifications.github.sjawhar.legion.issue.42.sub_issue"},
		},
		{
			name:          "sub_issues bot sender — publishes 1 envelope",
			method:        "POST",
			body:          subIssuesBot,
			delivery:      "d-sub-2",
			event:         "sub_issues",
			secret:        "s",
			wantStatus:    200,
			wantPublished: 1,
			wantTopics:    []string{"notifications.github.sjawhar.legion.issue.42.sub_issue"},
		},
		{
			name:          "push event — publishes 1 envelope",
			method:        "POST",
			body:          pushEvent,
			delivery:      "d-4",
			event:         "push",
			secret:        "s",
			wantStatus:    200,
			wantPublished: 1,
			wantTopics:    []string{"notifications.github.sjawhar.legion.push.branch.main"},
		},
		{
			name:          "check_run records without publishing a raw observation",
			method:        "POST",
			body:          checkRun,
			delivery:      "d-ci-table",
			event:         "check_run",
			secret:        "s",
			wantStatus:    200,
			wantPublished: 0,
			wantRecorded:  1,
		},
		{
			name:          "a finished Actions job on the default branch, of a run with no pull request, publishes its job topic and records no attributed observation",
			method:        "POST",
			body:          actionsJob,
			delivery:      "d-job",
			event:         "check_run",
			secret:        "s",
			wantStatus:    200,
			wantPublished: 1,
			wantTopics:    []string{"notifications.github.sjawhar.legion.job.38230245571.completed"},
		},
		{
			name:          "a commit status is answered 200 and published nowhere",
			method:        "POST",
			body:          commitStatus,
			delivery:      "d-status",
			event:         "status",
			secret:        "s",
			wantStatus:    200,
			wantPublished: 0,
		},
		{
			name:          "a webhook's ping is answered 200 and published nowhere",
			method:        "POST",
			body:          ping,
			delivery:      "d-ping",
			event:         "ping",
			secret:        "s",
			wantStatus:    200,
			wantPublished: 0,
		},
		{
			name:          "publish failure returns 503",
			method:        "POST",
			body:          pushEvent,
			delivery:      "d-5",
			event:         "push",
			secret:        "s",
			publishErr:    fmt.Errorf("nats down"),
			wantStatus:    503,
			wantPublished: 1,
		},
		{
			name:          "a publish refused as too large returns 422",
			method:        "POST",
			body:          pushEvent,
			delivery:      "d-too-large",
			event:         "push",
			secret:        "s",
			publishErr:    fmt.Errorf("publish: %w", bus.ErrTooLarge),
			wantStatus:    422,
			wantPublished: 1,
		},
		{
			name:          "a publish NATS refuses for its subject returns 422",
			method:        "POST",
			body:          pushEvent,
			delivery:      "d-bad-subject",
			event:         "push",
			secret:        "s",
			publishErr:    fmt.Errorf("publish: %w", bus.ErrInvalidSubject),
			wantStatus:    422,
			wantPublished: 1,
		},
		{
			name:         "a check the CI store refuses as too large is answered 200, as no redelivery can fit",
			method:       "POST",
			body:         checkRun,
			delivery:     "d-ci-too-large",
			event:        "check_run",
			secret:       "s",
			recordErr:    fmt.Errorf("record: %w: %w", contracts.ErrCIRecordBound, bus.ErrTooLarge),
			wantStatus:   200,
			wantRecorded: 1,
		},
		{
			name:         "check_run whose write is refused for size but not by the record's bound",
			method:       "POST",
			body:         checkRun,
			delivery:     "d-ci-storage-refusal",
			event:        "check_run",
			secret:       "s",
			recordErr:    fmt.Errorf("key-value write: %w", bus.ErrTooLarge),
			wantStatus:   http.StatusUnprocessableEntity,
			wantRecorded: 1,
		},
		{
			name:         "a check the CI store refuses for another reason returns 422",
			method:       "POST",
			body:         checkRun,
			delivery:     "d-ci-bad-subject",
			event:        "check_run",
			secret:       "s",
			recordErr:    fmt.Errorf("record: %w", bus.ErrInvalidSubject),
			wantStatus:   422,
			wantRecorded: 1,
		},
		{
			name:           "custom mention trigger fan-out",
			method:         "POST",
			body:           issueCommentCustomMention,
			delivery:       "d-6",
			event:          "issue_comment",
			secret:         "s",
			mentionTrigger: "@mybot",
			wantStatus:     200,
			wantPublished:  3,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pub := &mockPublisher{err: tc.publishErr}
			recorder := &mockRecorder{err: tc.recordErr}
			trigger := tc.mentionTrigger
			if trigger == "" {
				trigger = "@legion"
			}
			handler := GitHubHandler(tc.secret, trigger, "", pub, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))

			body := []byte(tc.body)
			req := httptest.NewRequest(tc.method, "/webhook/github", strings.NewReader(tc.body))
			if tc.delivery != "" {
				req.Header.Set("X-GitHub-Delivery", tc.delivery)
			}
			if tc.event != "" {
				req.Header.Set("X-GitHub-Event", tc.event)
			}
			sig := tc.signature
			if sig == "" && tc.secret != "" && len(body) > 0 {
				sig = githubSign(tc.secret, body)
			}
			if sig != "" {
				req.Header.Set("X-Hub-Signature-256", sig)
			}

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d; body = %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if len(pub.published) != tc.wantPublished {
				t.Errorf("published = %d, want %d", len(pub.published), tc.wantPublished)
			}
			if len(recorder.calls) != tc.wantRecorded {
				t.Errorf("recorder calls = %d, want %d", len(recorder.calls), tc.wantRecorded)
			}
			if len(tc.wantTopics) > 0 {
				if len(pub.published) != len(tc.wantTopics) {
					t.Fatalf("published topics = %d, want %d", len(pub.published), len(tc.wantTopics))
				}
				for i, wantTopic := range tc.wantTopics {
					if pub.published[i].Topic != wantTopic {
						t.Errorf("published[%d].Topic = %q, want %q", i, pub.published[i].Topic, wantTopic)
					}
				}
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAPublishRefusedAsTooLargeIsNotLoggedAsAFailure(t *testing.T) {
	var logged capturedLog
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	push := []byte(`{"ref":"refs/heads/main","repository":{"name":"legion","owner":{"login":"sjawhar"},"full_name":"sjawhar/legion"}}`)
	const named = ` delivery="d-log" event="push" topic=notifications.github.sjawhar.legion.push.branch.main`
	for _, tc := range []struct {
		name      string
		err       error
		want, not string
	}{
		{"a refusal", fmt.Errorf("publish: %w", bus.ErrTooLarge), "github publish refused: publish: " + bus.ErrTooLarge.Error() + named, "github publish failed"},
		{"a failure", errors.New("nats: no response from stream"), "github publish failed: nats: no response from stream" + named, "github publish refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged.Reset()
			handler := GitHubHandler("s", "@legion", "", &mockPublisher{err: tc.err}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(push))
			req.Header.Set("X-GitHub-Delivery", "d-log")
			req.Header.Set("X-GitHub-Event", "push")
			req.Header.Set("X-Hub-Signature-256", githubSign("s", push))
			handler.ServeHTTP(httptest.NewRecorder(), req)
			if got := logged.String(); !slices.Contains(strings.Split(strings.TrimSpace(got), "\n"), tc.want) || strings.Contains(got, tc.not) {
				t.Fatalf("log = %q, want the line %q and no %q line", got, tc.want, tc.not)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestARedeliveredGitHubFailureLogsTheCountedLineOnce(t *testing.T) {
	var logged capturedLog
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(log.LstdFlags)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	push := `{"ref":"refs/heads/main","repository":{"name":"legion","owner":{"login":"sjawhar"},"full_name":"sjawhar/legion"}}`
	checkRun := `{"action":"completed","check_run":{"id":600,"name":"build","status":"completed","conclusion":"failure",` +
		`"head_sha":"abcdef1234567890abcdef1234567890abcdef12","pull_requests":[{"number":42}]},` +
		`"repository":{"name":"example-repo","owner":{"login":"example-org"}}}`
	checkSuite := `{"action":"completed","check_suite":{"id":900,"status":"completed","conclusion":"success",` +
		`"updated_at":"2026-09-07T03:01:00Z","head_sha":"abcdef1234567890abcdef1234567890abcdef12","app":{"id":15368},` +
		`"pull_requests":[{"number":42}]},"repository":{"name":"example-repo","owner":{"login":"example-org"}}}`
	workflowRun := `{"action":"completed","workflow_run":{"id":3001,"check_suite_id":900,"event":"pull_request",` +
		`"head_sha":"abcdef1234567890abcdef1234567890abcdef12","pull_requests":[{"number":42}]},` +
		`"repository":{"name":"example-repo","owner":{"login":"example-org"}}}`
	tooLarge := fmt.Errorf("publish: %w", bus.ErrTooLarge)
	recordBound := fmt.Errorf("record: %w: %w", contracts.ErrCIRecordBound, bus.ErrTooLarge)
	unavailable := errors.New("nats: no response from stream")
	for _, tc := range []struct {
		name, event, body string
		publisher         *mockPublisher
		recorder          *mockRecorder
		line              string
		err               error
		topic             string
		status            int
	}{
		{"a refused publish", "push", push, &mockPublisher{err: tooLarge}, &mockRecorder{}, "github publish refused", tooLarge, "notifications.github.sjawhar.legion.push.branch.main", http.StatusUnprocessableEntity},
		{"a failed publish", "push", push, &mockPublisher{err: unavailable}, &mockRecorder{}, "github publish failed", unavailable, "notifications.github.sjawhar.legion.push.branch.main", http.StatusServiceUnavailable},
		{"a refused CI record", "check_run", checkRun, &mockPublisher{}, &mockRecorder{err: recordBound}, "github ci record refused", recordBound, "", http.StatusOK},
		{"a refused CI suite record", "check_suite", checkSuite, &mockPublisher{}, &mockRecorder{suiteErr: recordBound}, "github ci suite record refused", recordBound, "", http.StatusOK},
		{"a refused workflow run fold", "workflow_run", workflowRun, &mockPublisher{}, &mockRecorder{eventErr: recordBound}, "github ci suite event record refused", recordBound, "", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged.Reset()
			handler := GitHubHandler("s", "@legion", "", tc.publisher, tc.recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			for _, delivery := range []string{"d-again", "d-again", "d-other"} {
				req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(tc.body))
				req.Header.Set("X-GitHub-Delivery", delivery)
				req.Header.Set("X-GitHub-Event", tc.event)
				req.Header.Set("X-Hub-Signature-256", githubSign("s", []byte(tc.body)))
				rr := httptest.NewRecorder()
				handler.ServeHTTP(rr, req)
				if rr.Code != tc.status {
					t.Fatalf("delivery %s answered %d, want %d; body = %s", delivery, rr.Code, tc.status, rr.Body.String())
				}
			}
			var counted, repeated, outcomes []string
			identities := map[string]int{}
			for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
				words := strings.SplitN(line, " ", 3)
				if len(words) < 3 {
					t.Fatalf("log line %q has no date and time", line)
				}
				switch rest := words[2]; {
				case strings.HasPrefix(rest, tc.line+": "):
					counted = append(counted, rest)
				case strings.HasPrefix(rest, "redelivery d-again: "+tc.line+": "):
					repeated = append(repeated, rest)
				case strings.HasPrefix(rest, `github delivery identity delivery="d-again" `):
					identities["d-again"]++
				case strings.HasPrefix(rest, `github delivery identity delivery="d-other" `):
					identities["d-other"]++
				case strings.HasPrefix(rest, "github delivery outcome "):
					outcomes = append(outcomes, rest)
				default:
					t.Fatalf("unexpected log line %q", line)
				}
			}
			want := func(delivery string) string {
				line := fmt.Sprintf("%s: %v delivery=%q event=%q", tc.line, tc.err, delivery, tc.event)
				if tc.topic != "" {
					line += " topic=" + tc.topic
				}
				return line
			}
			if !slices.Equal(counted, []string{want("d-again"), want("d-other")}) || !slices.Equal(repeated, []string{"redelivery d-again: " + want("d-again")}) {
				t.Fatalf("counted %q and repeated %q, want %q for d-again's first failure and d-other's, and %q once for d-again's redelivery",
					counted, repeated, []string{want("d-again"), want("d-other")}, "redelivery d-again: "+want("d-again"))
			}
			if identities["d-again"] != 2 || identities["d-other"] != 1 {
				t.Fatalf("identity lines = %v, want one per delivery", identities)
			}
			var answered []string
			if tc.status == http.StatusOK {
				records := " records=0"
				if tc.event == "workflow_run" {
					records = ""
				}
				for _, delivery := range []string{"d-again", "d-again", "d-other"} {
					answered = append(answered, fmt.Sprintf(`github delivery outcome delivery=%q target_id="" effect="ignored"%s`, delivery, records))
				}
			}
			if !slices.Equal(outcomes, answered) {
				t.Fatalf("outcome lines = %q, want %q: a CI record refused for its size answers its delivery, and any other failure answers none", outcomes, answered)
			}
		})
	}
}

func TestFailedDeliveriesForgetTheOldestAndTheExpired(t *testing.T) {
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	f := newFailedDeliveries(2, githubFailureAge)
	f.now = func() time.Time { return now }
	first := func(delivery string) bool { return f.first(failedDelivery{delivery, "github publish refused"}) }
	for _, step := range []struct {
		delivery string
		advance  time.Duration
		want     bool
	}{
		{"d-1", 0, true},
		{"d-1", 0, false},
		{"d-2", time.Hour, true},
		{"d-3", time.Hour, true},
		{"d-2", 0, false},
		{"d-1", time.Hour, true},
		{"d-3", githubFailureAge - time.Hour, true},
		{"d-1", 0, false},
	} {
		now = now.Add(step.advance)
		if got := first(step.delivery); got != step.want {
			t.Fatalf("at %s, first(%s) = %t, want %t", now.Format(time.RFC3339), step.delivery, got, step.want)
		}
	}
}

func TestAnOverLongGitHubDeliveryIsNeverRememberedAsAFailure(t *testing.T) {
	t.Parallel()
	t.Run("the memory keeps no key for it", func(t *testing.T) {
		f := newFailedDeliveries(githubFailuresKept, githubFailureAge)
		for _, delivery := range []string{strings.Repeat("d", githubDeliveryKeyMax+1), ""} {
			for attempt := 1; attempt <= 2; attempt++ {
				if !f.first(failedDelivery{delivery, "github publish refused"}) {
					t.Fatalf("failure %d of a %d-byte delivery was taken for a redelivery, want every failure of it counted", attempt, len(delivery))
				}
			}
		}
		if len(f.logged) != 0 || len(f.order) != 0 {
			t.Fatalf("the memory holds %d keys and %d entries, want none: an over-long or empty delivery must never become a key", len(f.logged), len(f.order))
		}
		kept := failedDelivery{strings.Repeat("d", githubDeliveryKeyMax), "github publish refused"}
		if !f.first(kept) || f.first(kept) {
			t.Fatalf("a delivery of exactly %d bytes is not remembered, want its first failure counted and its next not", githubDeliveryKeyMax)
		}
	})
}

func TestADeliveryToAFullStreamIsAnswered503(t *testing.T) {
	t.Parallel()
	const limit = 16 << 10
	client, err := connectOwningStream(t, []string{testnats.URL(t)}, bus.WithStreamMaxBytes(limit))
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	bustest.FillStream(t, client)
	before, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the full stream: %v", err)
	}
	push := []byte(`{"ref":"refs/heads/main","repository":{"name":"legion","owner":{"login":"sjawhar"},"full_name":"sjawhar/legion"}}`)
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(push))
	req.Header.Set("X-GitHub-Delivery", "d-full")
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-Hub-Signature-256", githubSign("s", push))
	rec := httptest.NewRecorder()
	GitHubHandler("s", "@legion", "", client, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)).ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body = %s", rec.Code, rec.Body.String())
	}
	after, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream after the delivery: %v", err)
	}
	if after.State.Msgs != before.State.Msgs || after.State.FirstSeq != before.State.FirstSeq || after.State.LastSeq != before.State.LastSeq {
		t.Fatalf("stream state after the delivery = %+v, want the state before it, %+v", after.State, before.State)
	}
}

func TestAGitHubDeliveryTheFullStreamRefusedIsStoredOnARedeliveryOnceTheStreamHasRoom(t *testing.T) {
	t.Parallel()
	const (
		limit    = 16 << 10
		delivery = "d-full"
		topic    = "notifications.github.sjawhar.legion.push.branch.main"
		key      = "github." + delivery
	)
	cluster := testnats.StartCluster(t, 3)
	client, err := connectOwningStream(t, cluster.URLs(), bus.WithReplicas(3), bus.WithStreamMaxBytes(limit))
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	js := cluster.JetStream(t)
	testnats.AwaitSettledStream(t, js, bus.Stream)
	bustest.FillStream(t, client)

	push := []byte(`{"ref":"refs/heads/main","repository":{"name":"legion","owner":{"login":"sjawhar"},"full_name":"sjawhar/legion"}}`)
	handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithRepositoryCache(true))
	for attempt := range 2 {
		if rec := serveSigned(handler, "push", delivery, push, "", ""); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("attempt %d with a full stream answered %d %q, want 503", attempt+1, rec.Code, rec.Body.String())
		}
	}
	if err := js.PurgeStream(bus.Stream); err != nil {
		t.Fatalf("purge the stream: %v", err)
	}
	for attempt := range 2 {
		if rec := serveSigned(handler, "push", delivery, push, "", ""); rec.Code != http.StatusOK {
			t.Fatalf("attempt %d after purge answered %d %q, want 200", attempt+1, rec.Code, rec.Body.String())
		}
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if info.State.Msgs != 2 {
		t.Fatalf("the stream holds %d messages, want the original and the cache notification once each", info.State.Msgs)
	}
	msg, err := js.GetLastMsg(bus.Stream, topic)
	if err != nil {
		t.Fatalf("read %s: %v", topic, err)
	}
	var held contracts.Envelope
	if err := json.Unmarshal(msg.Data, &held); err != nil {
		t.Fatalf("decode the stored message: %v", err)
	}
	if want := key + ":" + topic; held.DedupeKey != key || msg.Header.Get(nats.MsgIdHdr) != want {
		t.Fatalf("stored %s = dedupe key %q, id %q; want %q and the id %q",
			topic, held.DedupeKey, msg.Header.Get(nats.MsgIdHdr), key, want)
	}
}

func githubSign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestGitHubHandlerMergeGroup(t *testing.T) {
	checksRequested, err := os.ReadFile(filepath.Join("testdata", "merge_group_checks_requested.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	destroyed := []byte(`{
		"action": "destroyed",
		"reason": "merged",
		"merge_group": {
			"head_sha": "9e1c7d2a4b6f8e0c1d3a5b7c9e1f2a4b6c8d0e2f",
			"head_ref": "refs/heads/gh-readonly-queue/main/pr-1050-7f60bbfb57cb2a1d0e9f8a7b6c5d4e3f2a1b0c9d",
			"base_sha": "7f60bbfb57cb2a1d0e9f8a7b6c5d4e3f2a1b0c9d",
			"base_ref": "refs/heads/main"
		},
		"sender": {"login": "github-merge-queue[bot]", "type": "Bot"},
		"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}
	}`)
	for i, tc := range []struct {
		name       string
		body       []byte
		signature  string
		wantStatus int
		wantReason string
	}{
		{name: "checks_requested publishes one envelope", body: checksRequested, wantStatus: 200},
		{name: "destroyed publishes one envelope", body: destroyed, wantStatus: 200, wantReason: "merged"},
		{name: "an unsigned merge_group is still refused", body: checksRequested, signature: "sha256=invalid", wantStatus: 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pub := &mockPublisher{}
			recorder := &mockRecorder{}
			handler := GitHubHandler("s", "@legion", "", pub, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			req := httptest.NewRequest("POST", "/webhook/github", strings.NewReader(string(tc.body)))
			req.Header.Set("X-GitHub-Delivery", fmt.Sprintf("d-merge-group-%d", i))
			req.Header.Set("X-GitHub-Event", "merge_group")
			sig := tc.signature
			if sig == "" {
				sig = githubSign("s", tc.body)
			}
			req.Header.Set("X-Hub-Signature-256", sig)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			wantPublished := 1
			if tc.wantStatus == 401 {
				wantPublished = 0
			}
			if len(pub.published) != wantPublished {
				t.Fatalf("published = %d, want %d", len(pub.published), wantPublished)
			}
			if wantPublished == 1 {
				if pub.published[0].Topic != "notifications.github.sjawhar.legion.merge_group" {
					t.Fatalf("topic = %q", pub.published[0].Topic)
				}
				var payload map[string]string
				if err := json.Unmarshal([]byte(pub.published[0].Payload), &payload); err != nil {
					t.Fatalf("decode the merge_group payload: %v", err)
				}
				if reason, ok := payload["reason"]; reason != tc.wantReason || tc.wantReason == "" && ok {
					t.Errorf("payload reason = %q (present %t), want %q", reason, ok, tc.wantReason)
				}
			}
			if n := len(recorder.calls) + len(recorder.suiteCalls); n != 0 {
				t.Errorf("recorder calls = %d, want 0", n)
			}
		})
	}
}

func TestGitHubHandlerCIRecordsObservations(t *testing.T) {
	checkRun := `{
		"action": "completed",
		"check_run": {
			"id": 987654321,
			"name": "unit-tests",
			"status": "completed",
			"conclusion": "failure",
			"completed_at": "2026-09-07T03:00:00Z",
			"head_sha": "deadbeef",
			"check_suite": {"id": 900},
			"pull_requests": [{"number": 42}, {"number": 43}]
		},
		"sender": {"login": "github-actions[bot]", "type": "Bot"},
		"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}
	}`

	t.Run("check_run records without publishing raw observations", func(t *testing.T) {
		pub := &mockPublisher{}
		rec := &mockRecorder{}
		handler := GitHubHandler("s", "@legion", "", pub, rec, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		body := []byte(checkRun)
		req := httptest.NewRequest("POST", "/webhook/github", strings.NewReader(checkRun))
		req.Header.Set("X-GitHub-Delivery", "d-ci-1")
		req.Header.Set("X-GitHub-Event", "check_run")
		req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)

		if rr.Code != 200 {
			t.Fatalf("status = %d, want 200; body = %s", rr.Code, rr.Body.String())
		}
		if len(pub.published) != 0 {
			t.Fatalf("raw CI envelope published: %+v", pub.published)
		}
		if len(rec.calls) != 2 {
			t.Fatalf("recorder calls = %d, want 2 (one per PR)", len(rec.calls))
		}
		if rec.calls[0].Number != "42" || rec.calls[1].Number != "43" {
			t.Fatalf("recorded PR numbers = %q, %q", rec.calls[0].Number, rec.calls[1].Number)
		}
		if rec.calls[0].ObservedAt != "2026-09-07T03:00:00Z" || rec.calls[1].ObservedAt != "2026-09-07T03:00:00Z" {
			t.Fatalf("check observation timestamps = %q, %q", rec.calls[0].ObservedAt, rec.calls[1].ObservedAt)
		}
	})

	t.Run("check_suite records without publishing raw observations", func(t *testing.T) {
		checkSuite := `{
			"action": "completed",
			"check_suite": {
				"id": 900,
				"status": "completed",
				"conclusion": "success",
				"updated_at": "2026-09-07T03:01:00Z",
				"head_sha": "abcdef1234567890abcdef1234567890abcdef12",
				"app": {"id": 15368},
				"pull_requests": [{"number": 42}]
			},
			"repository": {"name": "example-repo", "owner": {"login": "example-org"}}
		}`
		pub := &mockPublisher{}
		rec := &mockRecorder{}
		handler := GitHubHandler("s", "@legion", "", pub, rec, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		req := httptest.NewRequest("POST", "/webhook/github", strings.NewReader(checkSuite))
		req.Header.Set("X-GitHub-Delivery", "d-ci-suite")
		req.Header.Set("X-GitHub-Event", "check_suite")
		req.Header.Set("X-Hub-Signature-256", githubSign("s", []byte(checkSuite)))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)

		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rr.Code, rr.Body.String())
		}
		if len(pub.published) != 0 {
			t.Fatalf("raw CI envelope published: %+v", pub.published)
		}
		if len(rec.suiteCalls) != 1 {
			t.Fatalf("suite recorder calls = %d, want 1", len(rec.suiteCalls))
		}
		if got := rec.suiteCalls[0]; got != (contracts.CIObservation{
			Owner:      "example-org",
			Repo:       "example-repo",
			Number:     "42",
			SHA:        "abcdef1234567890abcdef1234567890abcdef12",
			SuiteID:    "900",
			AppID:      "15368",
			Status:     "completed",
			Conclusion: "success",
			ObservedAt: "2026-09-07T03:01:00Z",
		}) {
			t.Fatalf("suite recorder call = %+v", got)
		}
	})

	t.Run("recorder error returns 503", func(t *testing.T) {
		pub := &mockPublisher{}
		rec := &mockRecorder{err: fmt.Errorf("kv down")}
		handler := GitHubHandler("s", "@legion", "", pub, rec, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		body := []byte(checkRun)
		req := httptest.NewRequest("POST", "/webhook/github", strings.NewReader(checkRun))
		req.Header.Set("X-GitHub-Delivery", "d-ci-2")
		req.Header.Set("X-GitHub-Event", "check_run")
		req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != 503 {
			t.Fatalf("status = %d, want 503", rr.Code)
		}
	})

	t.Run("non-CI event publishes and does not record", func(t *testing.T) {
		push := `{"ref": "refs/heads/main", "sender": {"login": "octocat", "type": "User"}, "repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}}`
		pub := &mockPublisher{}
		rec := &mockRecorder{}
		handler := GitHubHandler("s", "@legion", "", pub, rec, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		body := []byte(push)
		req := httptest.NewRequest("POST", "/webhook/github", strings.NewReader(push))
		req.Header.Set("X-GitHub-Delivery", "d-push-1")
		req.Header.Set("X-GitHub-Event", "push")
		req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != 200 {
			t.Fatalf("status = %d, want 200", rr.Code)
		}
		if len(pub.published) != 1 || len(rec.calls) != 0 {
			t.Fatalf("non-CI published=%d recorded=%d", len(pub.published), len(rec.calls))
		}
	})
}

func TestNonHoldingSuiteIsIgnoredForEveryWebhookTarget(t *testing.T) {
	suite := func(app string) []byte {
		field := ""
		if app != "" {
			field = `"app": {"id": ` + app + `}, `
		}
		return fmt.Appendf(nil, `{
			"action": "completed",
			"check_suite": {"id": 9300, "status": "completed", "conclusion": "success", "updated_at": "2026-11-29T03:00:00Z",
				"head_sha": "abcdef1234567890abcdef1234567890abcdef12", %s"pull_requests": [{"number": 42}]},
			"repository": {"name": "widgets", "owner": {"login": "acme"}, "full_name": "acme/widgets"}
		}`, field)
	}
	targets := []struct {
		name    string
		headers map[string]string
	}{
		{"through App 900's webhook", appDelivery("900")},
		{"through App 901's webhook", appDelivery("901")},
		{"through a repository webhook", map[string]string{"X-GitHub-Hook-Installation-Target-Type": "repository", "X-GitHub-Hook-Installation-Target-ID": "4242"}},
		{"with no target headers", nil},
	}
	for _, tc := range []struct {
		name, app string
		recorded  bool
	}{
		{"App 900's suite", "900", false},
		{"an Actions suite", "15368", true},
		{"a suite naming no App", "", true},
	} {
		body := suite(tc.app)
		for i, target := range targets {
			t.Run(tc.name+" "+target.name, func(t *testing.T) {
				rec := &mockRecorder{}
				pub := &mockPublisher{}
				handler := GitHubHandler("s", "@legion", "", pub, rec, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
				postDelivery(t, handler, "check_suite", fmt.Sprintf("d-suite-%s-%d", tc.app, i), body, target.headers)
				want := 0
				if tc.recorded {
					want = 1
				}
				if len(rec.suiteCalls) != want || len(rec.calls) != 0 || len(pub.published) != 0 {
					t.Fatalf("the delivery made %d RecordSuite calls (%+v), %d Record calls and %d publishes, want %d, none and none",
						len(rec.suiteCalls), rec.suiteCalls, len(rec.calls), len(pub.published), want)
				}
				if want == 1 && (rec.suiteCalls[0].SuiteID != "9300" || rec.suiteCalls[0].AppID != tc.app) {
					t.Fatalf("recorded %+v, want suite 9300 of App %q", rec.suiteCalls[0], tc.app)
				}
			})
		}
	}
	t.Run("App 900's merge-window check run is recorded", func(t *testing.T) {
		rec := &mockRecorder{}
		handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, rec, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		postDelivery(t, handler, "check_run", "d-merge-window", []byte(`{
			"action": "completed",
			"check_run": {"id": 555, "name": "merge-window", "status": "completed", "conclusion": "failure", "completed_at": "2026-11-29T03:00:00Z",
				"head_sha": "abcdef1234567890abcdef1234567890abcdef12", "app": {"id": 900}, "check_suite": {"id": 9300}, "pull_requests": [{"number": 42}]},
			"repository": {"name": "widgets", "owner": {"login": "acme"}, "full_name": "acme/widgets"}
		}`), appDelivery("900"))
		if len(rec.calls) != 1 || rec.calls[0].CheckName != "merge-window" || rec.calls[0].AppID != "900" || len(rec.suiteCalls) != 0 {
			t.Fatalf("recorded runs %+v and suites %+v, want App 900's merge-window run alone", rec.calls, rec.suiteCalls)
		}
	})
	t.Run("an unsigned body is refused before recording", func(t *testing.T) {
		rec := &mockRecorder{}
		handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, rec, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(suite("15368")))
		req.Header.Set("X-GitHub-Delivery", "d-unsigned")
		req.Header.Set("X-GitHub-Event", "check_suite")
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized || len(rec.suiteCalls) != 0 || len(rec.calls) != 0 {
			t.Fatalf("an unsigned Actions suite answered %d and made %d RecordSuite and %d Record calls, want 401 and none", rr.Code, len(rec.suiteCalls), len(rec.calls))
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestLegionVerdictRunsNeverReachTheListenersRecord(t *testing.T) {
	const (
		secret       = "s"
		verdictAppID = "5341240"
		otherAppID   = "98765"
	)
	runIn := func(name, appID, action, status string) string {
		conclusion := `"conclusion": null,`
		if status == "completed" {
			conclusion = `"conclusion": "success",`
		}
		return fmt.Sprintf(`{
			"action": %q,
			"check_run": {
				"id": 987654321,
				"name": %q,
				"status": %q,
				%s
				"head_sha": "deadbeef",
				"app": {"id": %s},
				"pull_requests": [{"number": 42}]
			},
			"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}
		}`, action, name, status, conclusion, appID)
	}
	checkRun := func(name, appID string) string {
		return runIn(name, appID, "completed", "completed")
	}
	post := func(t *testing.T, verdictApp, body string) *mockRecorder {
		t.Helper()
		pub := &mockPublisher{}
		rec := &mockRecorder{}
		handler := GitHubHandler(secret, "@legion", verdictApp, pub, rec, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		req := httptest.NewRequest("POST", "/webhook/github", strings.NewReader(body))
		req.Header.Set("X-GitHub-Delivery", "d-verdict")
		req.Header.Set("X-GitHub-Event", "check_run")
		req.Header.Set("X-Hub-Signature-256", githubSign(secret, []byte(body)))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != 200 {
			t.Fatalf("status = %d, want 200; body = %s", rr.Code, rr.Body.String())
		}
		if len(pub.published) != 0 {
			t.Fatalf("published = %+v, want nothing", pub.published)
		}
		return rec
	}

	for _, name := range []string{"tester", "architect"} {
		t.Run("the verdict App's "+name+" is recorded", func(t *testing.T) {
			rec := post(t, verdictAppID, checkRun(name, verdictAppID))
			if len(rec.calls) != 1 || rec.calls[0].CheckName != name || rec.calls[0].Conclusion != "success" {
				t.Fatalf("recorded %+v, want the one %s verdict", rec.calls, name)
			}
		})
	}
	for _, state := range []struct{ action, status string }{
		{action: "created", status: "queued"},
		{action: "created", status: "in_progress"},
		{action: "completed", status: "completed"},
	} {
		t.Run("the verdict App's "+state.status+" legion-verdict is left out", func(t *testing.T) {
			rec := post(t, verdictAppID, runIn("legion-verdict", verdictAppID, state.action, state.status))
			if len(rec.calls) != 0 {
				t.Fatalf("recorded %+v, want nothing", rec.calls)
			}
		})
	}
	for _, name := range []string{"legion-verdict", "tester"} {
		t.Run("another App's "+name+" is dropped", func(t *testing.T) {
			rec := post(t, verdictAppID, checkRun(name, otherAppID))
			if len(rec.calls) != 0 {
				t.Fatalf("recorded %+v, want nothing", rec.calls)
			}
		})
	}
	for _, name := range []string{"legion-verdict", "tester"} {
		t.Run("no "+name+" is recorded while the verdict App is unset", func(t *testing.T) {
			rec := post(t, "", checkRun(name, verdictAppID))
			if len(rec.calls) != 0 {
				t.Fatalf("recorded %+v, want nothing without a verdict App id", rec.calls)
			}
		})
	}
	t.Run("an ordinary check is recorded from another App", func(t *testing.T) {
		rec := post(t, verdictAppID, checkRun("unit-tests", otherAppID))
		if len(rec.calls) != 1 || rec.calls[0].CheckName != "unit-tests" {
			t.Fatalf("recorded %+v, want unit-tests", rec.calls)
		}
	})
}

func TestGitHubHandlerAttributesACheckRunByItsSuiteHeadBranch(t *testing.T) {
	const (
		secret       = "s"
		verdictAppID = "12345"
	)
	checkRun := func(t *testing.T, name, appID string, suite map[string]any) string {
		t.Helper()
		run := map[string]any{
			"id":            987654321,
			"name":          name,
			"status":        "completed",
			"conclusion":    "failure",
			"completed_at":  "2026-09-07T03:00:00Z",
			"head_sha":      "deadbeef",
			"app":           map[string]any{"id": appID},
			"pull_requests": []any{},
		}
		if suite != nil {
			run["check_suite"] = suite
		}
		body, err := json.Marshal(map[string]any{
			"action":    "completed",
			"check_run": run,
			"sender":    map[string]any{"login": "github-actions[bot]", "type": "Bot"},
			"repository": map[string]any{
				"name": "legion", "owner": map[string]any{"login": "sjawhar"},
				"full_name": "sjawhar/legion", "default_branch": "main",
			},
		})
		if err != nil {
			t.Fatalf("marshal the check_run: %v", err)
		}
		return string(body)
	}
	post := func(t *testing.T, verdictApp, body string) (*mockPublisher, *mockRecorder) {
		t.Helper()
		pub := &mockPublisher{}
		rec := &mockRecorder{}
		handler := GitHubHandler(secret, "@legion", verdictApp, pub, rec, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		req := httptest.NewRequest("POST", "/webhook/github", strings.NewReader(body))
		req.Header.Set("X-GitHub-Delivery", "d-head-branch")
		req.Header.Set("X-GitHub-Event", "check_run")
		req.Header.Set("X-Hub-Signature-256", githubSign(secret, []byte(body)))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rr.Code, rr.Body.String())
		}
		return pub, rec
	}
	pullHead := map[string]any{"id": 900, "head_branch": "refs/pull/7/head"}

	t.Run("a run on a pull head ref is recorded under its number", func(t *testing.T) {
		pub, rec := post(t, verdictAppID, checkRun(t, "unit-tests", "98765", pullHead))
		if len(rec.calls) != 1 {
			t.Fatalf("recorder calls = %d, want 1", len(rec.calls))
		}
		if got := rec.calls[0]; got.Number != "7" || got.CheckName != "unit-tests" || got.Conclusion != "failure" {
			t.Fatalf("recorded observation = %+v", got)
		}
		if len(pub.published) != 0 {
			t.Fatalf("published = %d, want 0", len(pub.published))
		}
	})

	for _, head := range []struct {
		name  string
		suite map[string]any
	}{
		{name: "the default branch", suite: map[string]any{"id": 900, "head_branch": "main"}},
		{name: "a topic branch", suite: map[string]any{"id": 900, "head_branch": "feature/x"}},
		{name: "a merge queue branch", suite: map[string]any{"id": 900, "head_branch": "gh-readonly-queue/main/pr-1-deadbeef"}},
		{name: "the merge ref", suite: map[string]any{"id": 900, "head_branch": "refs/pull/7/merge"}},
		{name: "a zero number", suite: map[string]any{"id": 900, "head_branch": "refs/pull/0/head"}},
		{name: "a number that is not one", suite: map[string]any{"id": 900, "head_branch": "refs/pull/x/head"}},
		{name: "an empty head branch", suite: map[string]any{"id": 900, "head_branch": ""}},
		{name: "no check suite at all", suite: nil},
	} {
		t.Run("a run on "+head.name+" records nothing attributed", func(t *testing.T) {
			pub, rec := post(t, verdictAppID, checkRun(t, "unit-tests", "98765", head.suite))
			if n := len(rec.calls) + len(rec.suiteCalls); n != 0 {
				t.Fatalf("attributed recorder calls = %d, want 0: %+v", n, rec.calls)
			}
			if len(pub.published) != 0 {
				t.Fatalf("published = %+v, want none", pub.published)
			}
		})
	}

	t.Run("a verdict on a pull head ref is recorded only for the verdict App", func(t *testing.T) {
		_, rec := post(t, verdictAppID, checkRun(t, "tester", verdictAppID, pullHead))
		if len(rec.calls) != 1 {
			t.Fatalf("recorder calls = %d, want 1", len(rec.calls))
		}
		if got := rec.calls[0]; got.Number != "7" || got.CheckName != "tester" {
			t.Fatalf("recorded verdict = %+v", got)
		}
		if _, other := post(t, verdictAppID, checkRun(t, "tester", "98765", pullHead)); len(other.calls) != 0 {
			t.Fatalf("another App's verdict was recorded: %+v", other.calls)
		}
		if _, unset := post(t, "", checkRun(t, "tester", verdictAppID, pullHead)); len(unset.calls) != 0 {
			t.Fatalf("a verdict was recorded without a verdict App id: %+v", unset.calls)
		}
	})
}

func largePushPayload(t *testing.T, commits int) []byte {
	t.Helper()
	list := make([]map[string]any, commits)
	for i := range list {
		sha := fmt.Sprintf("%040x", i+1)
		person := map[string]any{"name": "Example Author", "email": "author@example.com", "username": "example-author"}
		paths := make([]string, 12)
		for j := range paths {
			paths[j] = fmt.Sprintf("services/component-%03d/internal/package-%02d/source_file_%02d.go", i%50, j, j)
		}
		list[i] = map[string]any{
			"id":        sha,
			"tree_id":   fmt.Sprintf("%040x", i+1_000_000),
			"distinct":  true,
			"message":   fmt.Sprintf("Change %d\n\n%s", i, strings.Repeat("A longer commit message body line. ", 68)),
			"timestamp": "2026-09-24T01:29:00Z",
			"url":       "https://example-host/acme/widgets/commit/" + sha,
			"author":    person,
			"committer": person,
			"added":     paths[:4],
			"removed":   paths[4:6],
			"modified":  paths[6:],
		}
	}
	body, err := json.Marshal(map[string]any{
		"ref":         "refs/heads/main",
		"before":      fmt.Sprintf("%040x", 0),
		"after":       fmt.Sprintf("%040x", commits),
		"forced":      true,
		"compare":     "https://example-host/acme/widgets/compare",
		"commits":     list,
		"head_commit": list[len(list)-1],
		"pusher":      map[string]any{"name": "example-author"},
		"sender":      map[string]any{"login": "example-author", "type": "User"},
		"repository":  map[string]any{"name": "widgets", "owner": map[string]any{"login": "acme"}, "full_name": "acme/widgets"},
	})
	if err != nil {
		t.Fatalf("marshal push: %v", err)
	}
	return body
}

func TestGitHubHandlerPublishesOnlyRepositoryCacheFieldsOnTheDaemonSubjectAndOnlyWhenEnabled(t *testing.T) {
	t.Parallel()
	const subject = "notifications.github.repository_cache"
	deliver := func(t *testing.T, event, body string, options ...GitHubOption) (projected, others []contracts.Envelope, answer string) {
		t.Helper()
		pub := &mockPublisher{}
		handler := GitHubHandler("s", "@legion", "", pub, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), append(options, WithBodies(true))...)
		rec := serveSigned(handler, event, "cache-coverage", []byte(body), "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body)
		}
		for _, item := range pub.published {
			if item.Topic == subject {
				projected = append(projected, item)
				continue
			}
			item.EventID, item.TraceID, item.IssuedAt = "", "", 0
			others = append(others, item)
		}
		return projected, others, rec.Body.String()
	}
	for _, row := range []struct {
		name  string
		event string
		body  string
		want  string
	}{
		{"push", "push", `{"repository":{"full_name":"acme/widgets","id":541},"ref":"refs/heads/release/v7.1","after":"private-sha","pusher":{"name":"private-author"},"head_commit":{"message":"private-commit-message"}}`, `{"repository":"acme/widgets","branch":"release/v7.1"}`},
		{"default branch edit", "repository", `{"action":"edited","repository":{"full_name":"acme/widgets","id":541,"default_branch":"private-new-default"},"changes":{"default_branch":{"from":"private-old-default"}}}`, `{"repository":"acme/widgets","repository_id":"541"}`},
		{"rename", "repository", `{"action":"renamed","repository":{"full_name":"acme/gadgets","id":541},"changes":{"repository":{"name":{"from":"widgets"}}}}`, `{"repository":"acme/gadgets","repository_id":"541"}`},
		{"transfer", "repository", `{"action":"transferred","repository":{"full_name":"new-owner/widgets","id":541},"changes":{"owner":{"from":{"login":"private-old-owner"}}}}`, `{"repository":"new-owner/widgets","repository_id":"541"}`},
		{"tag", "push", `{"repository":{"full_name":"acme/widgets","id":541},"ref":"refs/tags/v7.1"}`, ""},
		{"description edit", "repository", `{"action":"edited","repository":{"full_name":"acme/widgets","id":541},"changes":{"description":{"from":"private-description"}}}`, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			projected, others, answer := deliver(t, row.event, row.body, WithRepositoryCache(true))
			unsetProjected, unsetOthers, unsetAnswer := deliver(t, row.event, row.body)
			if len(unsetProjected) != 0 {
				t.Errorf("unset, the handler published %d cache notifications, want none", len(unsetProjected))
			}
			if !reflect.DeepEqual(unsetOthers, others) || unsetAnswer != answer {
				t.Errorf("unset, the handler published %+v and answered %q, want what it publishes beside the notification, %+v, and %q", unsetOthers, unsetAnswer, others, answer)
			}
			if row.want == "" {
				if len(projected) != 0 {
					t.Fatalf("published %d cache notifications, want none", len(projected))
				}
				return
			}
			if len(projected) != 1 {
				t.Fatalf("published %d cache notifications on %s, want one", len(projected), subject)
			}
			item := projected[0]
			if item.Payload != row.want {
				t.Errorf("cache payload = %s, want %s", item.Payload, row.want)
			}
			encoded, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(encoded, []byte("private-")) || item.GithubBody != "" || item.GithubEvent != "" || item.Source != "github" {
				t.Errorf("cache envelope exposes webhook contents or has the wrong source: %s", encoded)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestGitHubHandlerPublishesAPushOfSeveralMegabytes(t *testing.T) {
	const secret = "s"
	body := largePushPayload(t, 1000)
	if len(body) < 3_500_000 {
		t.Fatalf("the push is %d bytes, want the ~3.6 MB of a thousand-commit push", len(body))
	}
	pub := &mockPublisher{}
	handler := GitHubHandler(secret, "@legion", "", pub, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", "delivery-large-push")
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-Hub-Signature-256", githubSign(secret, body))
	rr := httptest.NewRecorder()

	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rr.Code, rr.Body.String())
	}
	if len(pub.published) != 1 {
		t.Fatalf("published = %d, want 1", len(pub.published))
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(pub.published[0].Payload), &payload); err != nil {
		t.Fatalf("decode the push payload: %v", err)
	}
	if payload["commit_count"] != "1000" {
		t.Fatalf("push payload commit_count = %q, want 1000", payload["commit_count"])
	}
	if payload["forced"] != "true" {
		t.Errorf("push payload forced = %q, want true", payload["forced"])
	}
}

func TestGitHubHandlerStoresAPushWhoseRefIsFiveThousandBytes(t *testing.T) {
	machineID := strings.Repeat("m", 255-len(bus.ListenerDurable("")))
	if err := bus.CheckListenerMachineID(machineID); err != nil || bus.CheckListenerMachineID(machineID+"m") == nil {
		t.Fatalf("a machine id of %d bytes is not the longest that a listener takes: %v", len(machineID), err)
	}
	replies := natslayout.ListenerReplies(machineID)
	prefix, err := replies(bus.Stream)
	if err != nil {
		t.Fatalf("name the listener's reply prefix: %v", err)
	}
	for place, hub := range testnats.StorePlaces(prefix + ".>") {
		t.Run(place, func(t *testing.T) {
			_, uri := hub(t)
			client, err := connectOwningStream(t, []string{uri}, bus.WithReplicas(1), bus.WithStoreReplies(bus.Stream, replies))
			if err != nil {
				t.Fatalf("connect the bus as the listener does: %v", err)
			}

			const secret = "s"
			ref := "refs/heads/" + strings.Repeat("a", 5000)
			body, err := json.Marshal(map[string]any{
				"ref":        ref,
				"before":     strings.Repeat("0", 40),
				"after":      strings.Repeat("1", 40),
				"pusher":     map[string]any{"name": "octocat"},
				"commits":    []any{},
				"repository": map[string]any{"name": "widgets", "full_name": "acme/widgets", "owner": map[string]any{"login": "acme"}},
			})
			if err != nil {
				t.Fatalf("marshal push: %v", err)
			}
			handler := GitHubHandler(secret, "@legion", "", client, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
			req.Header.Set("X-GitHub-Delivery", "delivery-long-ref")
			req.Header.Set("X-GitHub-Event", "push")
			req.Header.Set("X-Hub-Signature-256", githubSign(secret, body))
			rr := httptest.NewRecorder()

			handler.ServeHTTP(rr, req)

			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body = %s", rr.Code, rr.Body.String())
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			stored, err := client.NextStoredMessage(ctx, "notifications.github.acme.widgets.push.branch.>", 0)
			if err != nil {
				t.Fatalf("read the stored push: %v", err)
			}
			var envelope contracts.Envelope
			if err := json.Unmarshal(stored.Data, &envelope); err != nil {
				t.Fatalf("decode the stored push: %v", err)
			}
			if envelope.SourceEventID != "delivery-long-ref" || len(stored.Subject) != contracts.SubjectMaxBytes {
				t.Fatalf("stored delivery %q on a %d-byte subject, want delivery-long-ref on the longest subject, of %d bytes",
					envelope.SourceEventID, len(stored.Subject), contracts.SubjectMaxBytes)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestGitHubHandlerPublishesTheDefaultBranchWorkflowCopyBeforeTheWorkflowEnvelope(t *testing.T) {
	t.Parallel()
	client := githubStream(t)
	body, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", "workflow-run-default-branch-schedule.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	postDelivery(t, handler, "workflow_run", "delivery-default-branch-run", body, nil)
	const repository = "notifications.github.cybermonklabs.legion.>"
	var stored []bus.StoredMessage
	var envelopes []contracts.Envelope
	for seq := uint64(0); ; {
		message, err := client.NextStoredMessage(testwait.Context(t), repository, seq)
		if errors.Is(err, nats.ErrMsgNotFound) {
			break
		}
		if err != nil {
			t.Fatalf("read the stored messages on %s: %v", repository, err)
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(message.Data, &envelope); err != nil {
			t.Fatalf("decode the message stored on %s: %v", message.Subject, err)
		}
		stored, envelopes = append(stored, message), append(envelopes, envelope)
		seq = message.Sequence + 1
	}
	want := []string{
		"notifications.github.cybermonklabs.legion.default_branch.workflow.e2e_yaml.completed.schedule",
		"notifications.github.cybermonklabs.legion.workflow.e2e_yaml.completed",
	}
	if len(stored) != len(want) {
		t.Fatalf("the stream holds %d messages of the run, want %d: the copy and the workflow envelope", len(stored), len(want))
	}
	for i, message := range stored {
		envelope := envelopes[i]
		if message.Subject != want[i] || envelope.Topic != want[i] {
			t.Errorf("stored message %d is on %s with topic %s, want %s: the copy first, then the workflow envelope", i+1, message.Subject, envelope.Topic, want[i])
		}
		if envelope.DedupeKey != "github.delivery-default-branch-run" || envelope.EventID != envelopes[0].EventID {
			t.Errorf("the message on %s carries dedupe key %q and event id %q, want github.delivery-default-branch-run and the copy's %q",
				message.Subject, envelope.DedupeKey, envelope.EventID, envelopes[0].EventID)
		}
		if id := bus.ForwardMsgID(envelope.DedupeKey, message.Subject); message.MsgID != id {
			t.Errorf("the message on %s is stored under message id %q, want %q", message.Subject, message.MsgID, id)
		}
		var payload map[string]string
		if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
			t.Fatalf("decode the payload on %s: %v", message.Subject, err)
		}
		if payload["event"] != "schedule" || payload["run_id"] != "46014564776" {
			t.Errorf("the payload on %s gives event %q of run %q, want schedule of run 46014564776", message.Subject, payload["event"], payload["run_id"])
		}
	}
}

// The listener records one workflow attempt on each listed pull request without
// adding an ordinary GitHub envelope for a non-results workflow.
func TestAWorkflowRunIsFoldedIntoTheRecordOfEachPullRequestItLists(t *testing.T) {
	body := githubFixture(t, "workflow-run-with-pr")
	run := body["workflow_run"].(map[string]any)
	sha256Head := strings.Repeat("2b", 32)
	run["head_sha"] = sha256Head
	run["check_suite_id"] = 131569172323
	run["event"] = "pull_request"
	run["run_attempt"] = 2
	run["run_started_at"] = "2026-12-10T23:21:56Z"
	run["pull_requests"] = []any{map[string]any{"number": 42}, map[string]any{"number": 43}}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}

	recorder, publisher := &mockRecorder{}, &mockPublisher{}
	postDelivery(t, GitHubHandler("s", "@legion", "", publisher, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)), "workflow_run", "delivery-fold", raw, nil)
	want := contracts.SuiteEventObservation{Owner: "example-org", Repo: "example-repo", SHA: sha256Head,
		SuiteID: "131569172323", Event: "pull_request", Path: ".github/workflows/ci.yml", RunID: "3001", Attempt: 2, RunStartedAt: "2026-12-10T23:21:56Z"}
	if len(recorder.eventCalls) != 2 || recorder.eventCalls[0].Number != "42" || recorder.eventCalls[1].Number != "43" {
		t.Fatalf("folded %+v, want the suite's facts for #42 and #43", recorder.eventCalls)
	}
	for _, got := range recorder.eventCalls {
		expected := want
		expected.Number = got.Number
		if got != expected {
			t.Errorf("folded %+v, want %+v", got, expected)
		}
	}
	if len(publisher.published) != 0 {
		t.Fatalf("published %+v with both CI copy paths off; want no envelopes", publisher.published)
	}
}

func TestAWorkflowRunIsStoredForDispatchWhateverItsFoldAnswers(t *testing.T) {
	body := githubFixture(t, "workflow-run-with-pr")
	run := body["workflow_run"].(map[string]any)
	run["check_suite_id"] = 131569172323
	run["event"] = "pull_request"
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name       string
		foldErr    error
		wantStatus int
	}{
		{"transient failure", errors.New("CI bucket unavailable"), http.StatusServiceUnavailable},
		{"unread record", &bus.UnreadableSubjectError{Stream: "KV_" + bus.CIStateBucket, Subject: "unread-record"}, http.StatusServiceUnavailable},
		{"size refusal not of the record's bound", bus.ErrTooLarge, http.StatusUnprocessableEntity},
		{"permanent refusal", fmt.Errorf("%w: %w", contracts.ErrCIRecordBound, bus.ErrTooLarge), http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			recorder, publisher, lane := &mockRecorder{eventErr: row.foldErr}, &mockPublisher{}, &recordingLane{}
			handler := GitHubHandler("s", "@legion", "", publisher, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
				withFixtureCICopies(), WithCILane(lane, metrics.New().NewCounter(ciLaneCounter, "test")))
			rec := serveSigned(handler, "workflow_run", uuid.NewString(), raw, "", "")
			if len(recorder.eventCalls) != 1 || rec.Code != row.wantStatus {
				t.Fatalf("folds = %d, status = %d %q; want one fold and status %d", len(recorder.eventCalls), rec.Code, rec.Body.String(), row.wantStatus)
			}
			var topics []string
			for _, item := range publisher.published {
				topics = append(topics, item.Topic)
			}
			want := []string{"envoy.ci.copies.example-org.example-repo.workflow_run.completed", "envoy.ci.receipts.example-org.example-repo.workflow_run.completed"}
			if !slices.Equal(topics, want) || len(lane.published) != 1 {
				t.Fatalf("CI copy-path topics = %q and %d legacy CI-lane messages; want %q and one", topics, len(lane.published), want)
			}
		})
	}
}

type recordingLane struct {
	published []contracts.Envelope
	err       error
}

func (l *recordingLane) PublishCI(_ context.Context, envelope contracts.Envelope) (bus.StoredAck, error) {
	l.published = append(l.published, envelope)
	return bus.StoredAck{Sequence: uint64(len(l.published))}, l.err
}
