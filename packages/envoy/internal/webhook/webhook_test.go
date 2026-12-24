package webhook

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
)

// mockPublisher records published envelopes for test assertions. Requests the handler serves at
// once can publish at once, as they may with the real publisher.
type mockPublisher struct {
	mu        sync.Mutex
	published []contracts.Envelope
	err       error
}

func (m *mockPublisher) PublishEachWithin(_ context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.published = append(m.published, item)
	if m.err == nil && published != nil {
		published(item.Topic, false, false)
	}
	return m.err
}

// MaxPayload answers no limit known, so the route weighs no envelope before its publish.
func (m *mockPublisher) MaxPayload(context.Context) (int64, bool) {
	return 0, false
}

func (m *mockPublisher) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, _ time.Duration, published func(string, bool, bool)) (uint64, error) {
	if err := m.PublishEachWithin(ctx, item, published); err != nil {
		return 0, err
	}
	if contracts.IsGitHubCIReceiptSubject(item.Topic) {
		return 2, nil
	}
	return 1, nil
}

// mockRecorder records CIRecorder calls for test assertions. heldRecords is what RecordHeld
// answers for a delivery that names no pull request, each record a store held of its commit with
// what it decided, and heldErr its error, which a store answers beside the records it wrote before
// the failed write.
type mockRecorder struct {
	calls       []contracts.CIObservation
	suiteCalls  []contracts.CIObservation
	heldCalls   []contracts.CIObservation
	heldRecords []cistore.HeldRecord
	err         error
	suiteErr    error
	heldErr     error
}

func (m *mockRecorder) Record(_ context.Context, observation contracts.CIObservation) (cistore.Decision, error) {
	m.calls = append(m.calls, observation)
	if m.err != nil {
		return "", m.err
	}
	return cistore.DecisionNew, nil
}

func (m *mockRecorder) RecordSuite(_ context.Context, observation contracts.CIObservation) (cistore.Decision, error) {
	m.suiteCalls = append(m.suiteCalls, observation)
	if m.suiteErr != nil {
		return "", m.suiteErr
	}
	return cistore.DecisionNew, nil
}

func (m *mockRecorder) RecordHeld(_ context.Context, observation contracts.CIObservation) ([]cistore.HeldRecord, error) {
	m.heldCalls = append(m.heldCalls, observation)
	return m.heldRecords, m.heldErr
}

// filterDate and filterTime are the date and time fields the listener's webhook alarm filters
// anchor a line on (infra/aws/rendering/metricfilters.go).
var filterDate, filterTime = regexp.MustCompile(`^\d{4}/\d{2}/\d{2}$`), regexp.MustCompile(`^\d{2}:\d{2}:\d{2}$`)

// countedAsAFailedPublish reports whether line is one the listener's webhook-publish-failure-filter
// counts: `[date=%^\d{4}/\d{2}/\d{2}$%, time=%^\d{2}:\d{2}:\d{2}$%, source=github||source=slack,
// verb=publish, result=failed*, ...]`, a space-delimited pattern over the line's words.
func countedAsAFailedPublish(line string) bool {
	words := strings.Fields(line)
	if len(words) < 5 || !filterDate.MatchString(words[0]) || !filterTime.MatchString(words[1]) {
		return false
	}
	switch words[2] {
	case "github", "slack":
	default:
		return false
	}
	return words[3] == "publish" && strings.HasPrefix(words[4], "failed")
}

// A webhook delivery whose publish a clustered stream refuses because an earlier publish under the
// same message id - an earlier delivery of the same event - is still in process (nats-server's
// 10158, which the bus names bus.ErrDuplicateInProcess beside the server's own error) is no failed
// publish: that publish stores the one copy. So no route logs the line the listener's
// webhook-publish-failure-filter counts for it, while a publish that failed still logs that line,
// and both are answered 503 as before. The publisher answers each route's publish with the error
// the bus returns for each case.
func TestAWebhookDeliveryStillInProcessIsNotLoggedAsAFailedPublish(t *testing.T) {
	var logged capturedLog
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(log.LstdFlags)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	const secret = "s"
	push := []byte(`{"ref":"refs/heads/main","repository":{"name":"legion","owner":{"login":"sjawhar"},"full_name":"sjawhar/legion"}}`)
	slackEvent := []byte(`{"type":"event_callback","event_id":"ev-in-process","team_id":"T01234567",` +
		`"event":{"type":"message","channel":"C01234567","user":"U01234567","text":"hello world"}}`)
	routes := []struct {
		source  string
		handler func(Publisher) http.Handler
		request func() *http.Request
	}{
		{"github", func(p Publisher) http.Handler {
			return GitHubHandler(secret, "@legion", "", p, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		}, func() *http.Request {
			req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(push))
			req.Header.Set("X-GitHub-Delivery", "d-in-process")
			req.Header.Set("X-GitHub-Event", "push")
			req.Header.Set("X-Hub-Signature-256", githubSign(secret, push))
			return req
		}},
		{"slack", func(p Publisher) http.Handler {
			return SlackHandler(secret, p, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		}, func() *http.Request {
			req := httptest.NewRequest(http.MethodPost, "/webhook/slack", bytes.NewReader(slackEvent))
			ts := strconv.FormatInt(time.Now().Unix(), 10)
			req.Header.Set("X-Slack-Request-Timestamp", ts)
			req.Header.Set("X-Slack-Signature", slackSign(secret, ts, slackEvent))
			return req
		}},
	}
	inProcess := fmt.Errorf("%w: %w", bus.ErrDuplicateInProcess,
		&nats.APIError{Code: 409, ErrorCode: 10158, Description: "duplicate message id is in process"})
	failed := errors.New("nats: no response from stream")
	for _, route := range routes {
		for _, row := range []struct {
			name    string
			err     error
			counted int
		}{
			{"still in process under an earlier publish", inProcess, 0},
			{"control: a publish that failed", failed, 1},
		} {
			t.Run(route.source+"/"+row.name, func(t *testing.T) {
				logged.Reset()
				rec := httptest.NewRecorder()
				route.handler(&mockPublisher{err: row.err}).ServeHTTP(rec, route.request())
				if rec.Code != http.StatusServiceUnavailable {
					t.Fatalf("answered %d %q, want 503", rec.Code, rec.Body.String())
				}
				var counted, naming []string
				for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
					if countedAsAFailedPublish(line) {
						counted = append(counted, line)
					}
					if strings.Contains(line, row.err.Error()) {
						naming = append(naming, line)
					}
				}
				if len(naming) != 1 {
					t.Fatalf("logged %d lines naming %q, want 1:\n%s", len(naming), row.err, logged.String())
				}
				if len(counted) != row.counted {
					t.Fatalf("logged %d lines the webhook-publish-failure-filter counts, want %d:\n%s", len(counted), row.counted, logged.String())
				}
			})
		}
	}
}

// A delivery's line is refused exactly where the first status its route commits after the
// signature checked is 400 or more, whatever code wrote that answer: a later status changes
// nothing, an informational status is no answer, and a body written with no status is a 200.
func TestAWebhookLineIsRefusedWhereTheRoutesFirstAnswerFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer func(w http.ResponseWriter)
		want   eventline.WebhookResult
	}{
		{"an error answer", func(w http.ResponseWriter) { http.Error(w, "invalid json", http.StatusBadRequest) }, eventline.WebhookRefused},
		{"a failed publish's answer", func(w http.ResponseWriter) {
			deliveryFailed(w, githubPublishAction, errors.New("nats: timeout"), failedOn{delivery: "d", event: "push"})
		}, eventline.WebhookRefused},
		{"an informational status, then a refusal", func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusEarlyHints)
			w.WriteHeader(http.StatusUnprocessableEntity)
		}, eventline.WebhookRefused},
		{"a 200, then a 503", func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusOK)
			w.WriteHeader(http.StatusServiceUnavailable)
		}, eventline.WebhookIgnored},
		{"a body written with no status", func(w http.ResponseWriter) { _, _ = w.Write([]byte("ok")) }, eventline.WebhookIgnored},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			line := &webhookLine{ResponseWriter: httptest.NewRecorder(), route: eventline.RouteGitHub}
			row.answer(line)
			if got := line.result(); got != row.want {
				t.Fatalf("the line's result is %q, want %q", got, row.want)
			}
		})
	}
}
