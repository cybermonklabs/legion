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

func (m *mockPublisher) MaxPayload(context.Context) (int64, bool) {
	return 0, false
}

func (m *mockPublisher) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, _, _ string, published func(string, bool, bool, int)) (uint64, error) {
	if err := m.PublishEachWithin(ctx, item, nil); err != nil {
		return 0, err
	}
	if published != nil {
		published(item.Topic, false, false, 0)
	}
	if contracts.IsGitHubCIReceiptSubject(item.Topic) {
		return 2, nil
	}
	return 1, nil
}

type mockRecorder struct {
	calls          []contracts.CIObservation
	suiteCalls     []contracts.CIObservation
	eventCalls     []contracts.SuiteEventObservation
	heldCalls      []contracts.CIObservation
	heldEventCalls []contracts.SuiteEventObservation
	statusCalls    []contracts.StatusObservation
	heldRecords    []cistore.HeldRecord
	heldEvents     []cistore.HeldRecord
	statusRecords  []cistore.HeldRecord
	err            error
	suiteErr       error
	eventErr       error
	heldErr        error
	statusErr      error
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

func (m *mockRecorder) RecordSuiteEvent(_ context.Context, observation contracts.SuiteEventObservation) (cistore.Decision, error) {
	m.eventCalls = append(m.eventCalls, observation)
	if m.eventErr != nil {
		return "", m.eventErr
	}
	return cistore.DecisionNew, nil
}

func (m *mockRecorder) RecordSuiteEventHeld(_ context.Context, observation contracts.SuiteEventObservation) ([]cistore.HeldRecord, error) {
	m.heldEventCalls = append(m.heldEventCalls, observation)
	return m.heldEvents, m.heldErr
}

func (m *mockRecorder) RecordHeld(_ context.Context, observation contracts.CIObservation) ([]cistore.HeldRecord, error) {
	m.heldCalls = append(m.heldCalls, observation)
	return m.heldRecords, m.heldErr
}

func (m *mockRecorder) RecordStatusHeld(_ context.Context, observation contracts.StatusObservation) ([]cistore.HeldRecord, error) {
	m.statusCalls = append(m.statusCalls, observation)
	return m.statusRecords, m.statusErr
}

var filterDate, filterTime = regexp.MustCompile(`^\d{4}/\d{2}/\d{2}$`), regexp.MustCompile(`^\d{2}:\d{2}:\d{2}$`)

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

func TestADeliveryAFullStoreRefusesIsAnsweredFull(t *testing.T) {
	t.Parallel()
	const secret = "s"
	budget := func() *bodybudget.BodyBudget { return bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil) }
	routes := map[string]func(Publisher) *httptest.ResponseRecorder{
		"github": func(p Publisher) *httptest.ResponseRecorder {
			push := []byte(`{"ref":"refs/heads/main","repository":{"name":"legion","owner":{"login":"sjawhar"},"full_name":"sjawhar/legion"}}`)
			return serveSigned(GitHubHandler(secret, "@legion", "", p, &mockRecorder{}, budget()), "push", "d-full", push, "", "")
		},
		"slack": func(p Publisher) *httptest.ResponseRecorder {
			body := []byte(`{"type":"event_callback","event_id":"ev-full","team_id":"T01234567",` +
				`"event":{"type":"message","channel":"C01234567","user":"U01234567","text":"hello world"}}`)
			req := httptest.NewRequest(http.MethodPost, "/webhook/slack", bytes.NewReader(body))
			ts := strconv.FormatInt(time.Now().Unix(), 10)
			req.Header.Set("X-Slack-Request-Timestamp", ts)
			req.Header.Set("X-Slack-Signature", slackSign(secret, ts, body))
			rec := httptest.NewRecorder()
			SlackHandler(secret, p, budget()).ServeHTTP(rec, req)
			return rec
		},
	}
	full := fmt.Errorf("publish: %w", bus.ErrStreamFull)
	for route, post := range routes {
		for _, row := range []struct {
			name, retryAfter, answer string
			err                      error
		}{
			{"the full stream", "1", bus.StoreFullPrefix + ": " + full.Error(), full},
			{"control: a stream that does not answer", "", "service unavailable", nats.ErrNoStreamResponse},
		} {
			t.Run(route+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				rec := post(&mockPublisher{err: row.err})
				if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != row.retryAfter || strings.TrimSpace(rec.Body.String()) != row.answer {
					t.Fatalf("answered %d (Retry-After %q) %q, want 503 (Retry-After %q) %q", rec.Code, rec.Header().Get("Retry-After"), rec.Body.String(), row.retryAfter, row.answer)
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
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
