package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func slackSign(secret string, timestamp string, body []byte) string {
	basestring := "v0:" + timestamp + ":" + string(body)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(basestring))
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}

func TestSlackHandler(t *testing.T) {
	urlVerification := `{"type":"url_verification","challenge":"test-challenge-123"}`

	validEventCallback := `{
		"type": "event_callback",
		"event_id": "ev-1",
		"team_id": "T01234567",
		"event": {
			"type": "message",
			"channel": "C01234567",
			"user": "U01234567",
			"text": "hello world"
		}
	}`

	emptyEventID := `{
		"type": "event_callback",
		"event_id": "",
		"team_id": "T01234567",
		"event": {"type": "message", "channel": "C01234567"}
	}`

	nonEventCallback := `{
		"type": "app_rate_limited",
		"team_id": "T01234567"
	}`

	appMention := `{
		"type": "event_callback",
		"event_id": "ev-2",
		"team_id": "T01234567",
		"event": {
			"type": "app_mention",
			"channel": "C01234567",
			"user": "U01234567",
			"text": "@legion help"
		}
	}`

	cases := []struct {
		name          string
		method        string
		body          string
		secret        string
		timestamp     string
		signature     string
		publishErr    error
		wantStatus    int
		wantPublished int
		wantFailureID string
		wantBody      string
	}{
		{
			name:       "non-POST returns 200",
			method:     "GET",
			secret:     "s",
			wantStatus: 200,
		},
		{
			name:       "a signed url_verification echoes its challenge",
			method:     "POST",
			body:       urlVerification,
			secret:     "s",
			wantStatus: 200,
			wantBody:   "test-challenge-123",
		},
		{
			name:       "invalid signature",
			method:     "POST",
			body:       validEventCallback,
			secret:     "s",
			timestamp:  "1234567890",
			signature:  "v0=invalid",
			wantStatus: 401,
		},
		{
			name:          "valid event_callback with event_id publishes",
			method:        "POST",
			body:          validEventCallback,
			secret:        "s",
			wantStatus:    200,
			wantPublished: 1,
		},
		{
			name:       "event_callback with empty event_id — no publish",
			method:     "POST",
			body:       emptyEventID,
			secret:     "s",
			wantStatus: 200,
		},
		{
			name:       "non-event_callback type — no publish",
			method:     "POST",
			body:       nonEventCallback,
			secret:     "s",
			wantStatus: 200,
		},
		{
			name:          "publish failure returns 503",
			method:        "POST",
			body:          validEventCallback,
			secret:        "s",
			publishErr:    fmt.Errorf("nats down"),
			wantStatus:    503,
			wantPublished: 1,
			wantFailureID: "ev-1",
		},
		{
			name:          "a publish refused as too large returns 422",
			method:        "POST",
			body:          validEventCallback,
			secret:        "s",
			publishErr:    fmt.Errorf("publish: %w", bus.ErrTooLarge),
			wantStatus:    422,
			wantPublished: 1,
		},
		{
			name:          "app_mention event type",
			method:        "POST",
			body:          appMention,
			secret:        "s",
			wantStatus:    200,
			wantPublished: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logged := captureLog(t)
			pub := &mockPublisher{err: tc.publishErr}
			handler := SlackHandler(tc.secret, pub, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))

			body := []byte(tc.body)
			req := httptest.NewRequest(tc.method, "/webhook/slack", strings.NewReader(tc.body))

			nowTS := strconv.FormatInt(time.Now().Unix(), 10)
			ts := tc.timestamp
			if ts == "" {
				ts = nowTS
			}
			req.Header.Set("X-Slack-Request-Timestamp", ts)
			sig := tc.signature
			if sig == "" && tc.secret != "" && len(body) > 0 {
				sig = slackSign(tc.secret, ts, body)
			}
			if sig != "" {
				req.Header.Set("X-Slack-Signature", sig)
			}

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d; body = %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if len(pub.published) != tc.wantPublished {
				t.Errorf("published = %d, want %d", len(pub.published), tc.wantPublished)
			}
			if tc.wantFailureID != "" && len(pub.published) == 1 {
				failures := linesStarting(logged.String(), "slack publish failed: ")
				if len(failures) != 1 {
					t.Fatalf("Slack failure records = %q; want one", failures)
				}
				fields := strings.Fields(failures[0])
				for _, want := range []string{"delivery=" + strconv.Quote(tc.wantFailureID), `event="message"`, "topic=" + pub.published[0].Topic} {
					if !slices.Contains(fields, want) {
						t.Errorf("Slack failure record omitted %s: %q", want, failures[0])
					}
				}
			}
			if tc.wantBody != "" {
				var parsed map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err == nil {
					if challenge, ok := parsed["challenge"].(string); ok {
						if challenge != tc.wantBody {
							t.Errorf("challenge = %q, want %q", challenge, tc.wantBody)
						}
					} else {
						t.Errorf("response body missing challenge field: %s", rec.Body.String())
					}
				} else if !strings.Contains(rec.Body.String(), tc.wantBody) {
					t.Errorf("response body %q does not contain %q", rec.Body.String(), tc.wantBody)
				}
			}
		})
	}
}

func TestAGatedSlackEventIsAnswered503UntilTheGateOpens(t *testing.T) {
	const secret = "s"
	gated := errors.New("the gate is closed")
	pub := &mockPublisher{}
	handler := SlackHandler(secret, pub, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithSlackEventGate(func() error { return gated }))
	post := func(signedWith, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/webhook/slack", strings.NewReader(body))
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set("X-Slack-Request-Timestamp", ts)
		req.Header.Set("X-Slack-Signature", slackSign(signedWith, ts, []byte(body)))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	const published = `{"type":"event_callback","event_id":"ev-gated","team_id":"T01234567","event":{"type":"message","channel":"C01234567","user":"U01234567","text":"hello"}}`
	const unpublished = `{"type":"event_callback","event_id":"","team_id":"T01234567","event":{"type":"message","channel":"C01234567"}}`
	for name, event := range map[string]string{"an event the route publishes": published, "an event the route publishes nothing for": unpublished} {
		if rec := post(secret, event); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" {
			t.Errorf("%s: status %d, Retry-After %q, want 503 and 1", name, rec.Code, rec.Header().Get("Retry-After"))
		}
	}
	if len(pub.published) != 0 {
		t.Fatalf("a closed gate let %d events through, want none", len(pub.published))
	}
	if rec := post(secret, `{"type":"url_verification","challenge":"gated-challenge"}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "gated-challenge") {
		t.Errorf("the URL check answered %d %s, want its challenge whatever the gate says", rec.Code, rec.Body.String())
	}
	if rec := post("another secret", published); rec.Code != http.StatusUnauthorized {
		t.Errorf("an event signed with another secret answered %d, want 401 whatever the gate says", rec.Code)
	}
	if rec := post(secret, `{`); rec.Code != http.StatusBadRequest {
		t.Errorf("a body that is no JSON answered %d, want 400 whatever the gate says", rec.Code)
	}

	gated = nil
	for name, event := range map[string]string{"the published event": published, "the unpublished event": unpublished} {
		if rec := post(secret, event); rec.Code != http.StatusOK {
			t.Errorf("%s sent again through the open gate answered %d, want 200", name, rec.Code)
		}
	}
	if len(pub.published) != 1 {
		t.Fatalf("the open gate published %d events, want the one the route publishes", len(pub.published))
	}
}
