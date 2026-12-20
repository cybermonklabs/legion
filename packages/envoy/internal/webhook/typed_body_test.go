package webhook

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bodybudget"
)

// These requests use the authoritative bodies without rewriting them and real HMAC signatures.
func TestTypedRecordedBodiesThroughSignedHandlers(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		event, name             string
		envelopes, observations int
	}{
		{"pull_request", "pull_request-opened", 1, 0}, {"check_run", "check_run-created", 0, 1}, {"workflow_run", "workflow_run-requested", 2, 0},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", "recorded", fixture.name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			pub, recorder := &mockPublisher{}, &mockRecorder{}
			handler := GitHubHandler("signed-smoke", "@legion", "", pub, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			request := httptest.NewRequest("POST", "/webhook/github", bytes.NewReader(raw))
			request.Header.Set("X-GitHub-Event", fixture.event)
			request.Header.Set("X-GitHub-Delivery", "smoke-"+fixture.name)
			request.Header.Set("X-Hub-Signature-256", githubSign("signed-smoke", raw))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != 200 || response.Body.String() != "ok" {
				t.Fatalf("response %d %q", response.Code, response.Body.String())
			}
			if len(pub.published) != fixture.envelopes || len(recorder.calls) != fixture.observations {
				t.Fatalf("published %d, observed %d; want %d, %d", len(pub.published), len(recorder.calls), fixture.envelopes, fixture.observations)
			}
			for _, item := range pub.published {
				if err := item.Validate(); err != nil {
					t.Fatal(err)
				}
				if fixture.event == "pull_request" {
					var payload struct {
						Author      string `json:"author"`
						Association string `json:"author_association"`
					}
					if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
						t.Fatal(err)
					}
					if payload.Author != "scrubbed-login-1" || payload.Association != "OWNER" {
						t.Fatalf("author metadata %+v", payload)
					}
				}
				t.Logf("GitHub signed replay: topic=%s payload=%s", item.Topic, item.Payload)
			}
			for _, observation := range recorder.calls {
				t.Logf("GitHub signed CI replay: %+v", observation)
			}
		})
	}
	for _, name := range []string{"event_callback", "url_verification"} {
		t.Run("slack/"+name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "slack", name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			pub := &mockPublisher{}
			handler := SlackHandler("slack-smoke", pub, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			request := httptest.NewRequest("POST", "/webhook/slack", bytes.NewReader(raw))
			timestamp := strconv.FormatInt(time.Now().Unix(), 10)
			request.Header.Set("X-Slack-Request-Timestamp", timestamp)
			request.Header.Set("X-Slack-Signature", slackSign("slack-smoke", timestamp, raw))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != 200 {
				t.Fatalf("response %d %s", response.Code, response.Body.String())
			}
			if name == "event_callback" {
				if len(pub.published) != 1 {
					t.Fatalf("published %d Slack envelopes", len(pub.published))
				}
				t.Logf("Slack signed replay: topic=%s payload=%s", pub.published[0].Topic, pub.published[0].Payload)
			} else {
				var answer struct {
					Challenge string `json:"challenge"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
					t.Fatal(err)
				}
				if answer.Challenge != "3eZbrw1aBm2rZgRNFdxV2595E9CY3gmdALWMmHkvFXO7tYXAYM8P" {
					t.Fatalf("challenge %q", answer.Challenge)
				}
				if len(pub.published) != 0 {
					t.Fatal("challenge was published")
				}
				t.Logf("Slack signed challenge: %s", response.Body.String())
			}
		})
	}
}
