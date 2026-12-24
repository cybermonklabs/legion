package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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

func TestSlackHandlerDeliversAPersonsDirectMessageToTheSessionThatClaimsIt(t *testing.T) {
	const (
		claimSubject = "notifications.slack.T01234567.D01234567.message"
		unclaimed    = "notifications.slack.T01234567.D01234567.unclaimed"
	)
	direct := `{"type":"event_callback","event_id":"EvDM1","team_id":"T01234567","event":{"type":"message","channel":"D01234567","channel_type":"im","user":"U01234567","text":"yes, ship it","ts":"1700000100.000200"}}`
	own := `{"type":"event_callback","event_id":"EvDM2","team_id":"T01234567","event":{"type":"message","channel":"D01234567","channel_type":"im","user":"UAPPBOT01","bot_id":"B01234567","text":"Should I ship it?","ts":"1700000000.000100"}}`
	channel := `{"type":"event_callback","event_id":"EvC1","team_id":"T01234567","event":{"type":"message","channel":"C01234567","channel_type":"channel","user":"U01234567","text":"hi","ts":"1700000000.000300"}}`
	asker := []contracts.SlackClaimRow{{SessionID: "ses_asked", Topics: []string{
		"notifications.slack.*.D01234567.message", "notifications.slack.*.D01234567.claim.1700000000_000100.1700000000_000100",
	}}}
	for _, tc := range []struct {
		name       string
		body       string
		rows       []contracts.SlackClaimRow
		err        error
		wantTopics []string
		wantAsked  []string
	}{
		{"a direct message goes to the session that claims it alone", direct, asker, nil,
			[]string{"notifications.agent.ses_asked"}, []string{claimSubject}},
		{"a direct message no session claims goes out unclaimed", direct, nil, nil,
			[]string{unclaimed}, []string{claimSubject}},
		{"a direct message whose claim is unknown goes out unclaimed", direct, asker, errors.New("the interest registry is not open yet"),
			[]string{unclaimed}, []string{claimSubject}},
		{"the app's own direct message goes nowhere and asks after no claim", own, asker, nil, nil, nil},
		{"a channel message asks after no claim", channel, asker, nil,
			[]string{"notifications.slack.T01234567.C01234567.message"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := captureLog(t)
			var asked []string
			pub := &mockPublisher{}
			handler := SlackHandler("s", pub, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
				WithSlackDirectClaims(func(_ context.Context, subject string) ([]contracts.SlackClaimRow, error) {
					asked = append(asked, subject)
					return tc.rows, tc.err
				}))
			ts := strconv.FormatInt(time.Now().Unix(), 10)
			req := httptest.NewRequest("POST", "/webhook/slack", strings.NewReader(tc.body))
			req.Header.Set("X-Slack-Request-Timestamp", ts)
			req.Header.Set("X-Slack-Signature", slackSign("s", ts, []byte(tc.body)))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != 200 {
				t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
			}
			var topics []string
			for _, item := range pub.published {
				topics = append(topics, item.Topic)
				if strings.HasPrefix(item.Topic, "notifications.slack.") && strings.Contains(item.Payload+item.PayloadSummary, "ship it") {
					t.Errorf("a direct message's text went out on the Slack subject %s", item.Topic)
				}
			}
			if !slices.Equal(topics, tc.wantTopics) {
				t.Errorf("published on %q, want %q", topics, tc.wantTopics)
			}
			if !slices.Equal(asked, tc.wantAsked) {
				t.Errorf("asked after claims of %q, want %q", asked, tc.wantAsked)
			}
			unknown := linesStarting(logged.String(), "slack direct message EvDM1: which session claims it is unknown")
			if (tc.err != nil) != (len(unknown) == 1) {
				t.Errorf("unknown-claim lines %q for a lookup that answered %v", unknown, tc.err)
			}
		})
	}
}
