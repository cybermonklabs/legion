package webhook

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/topology"
)

// requirePublishCounts requires the webhook's counts, every logical publish of them under
// jetstream: GitHub and Slack select the stream, so every other transport holds none.
func requirePublishCounts(t *testing.T, met *metrics.Registry, logical, records, retries int) {
	t.Helper()
	rr := httptest.NewRecorder()
	met.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for cell, want := range map[string]int{
		`envoy_logical_publishes_total{producer="webhook",transport="jetstream"}`:  logical,
		`envoy_logical_publishes_total{producer="webhook",transport="core"}`:       0,
		`envoy_logical_publishes_total{producer="webhook",transport="other"}`:      0,
		`envoy_logical_publishes_total{producer="webhook",transport="unobserved"}`: 0,
		`envoy_logical_publish_records_total{producer="webhook"}`:                  records,
		`envoy_logical_publish_retries_total{producer="webhook"}`:                  retries,
	} {
		if !strings.Contains(rr.Body.String(), fmt.Sprintf("%s %d\n", cell, want)) {
			t.Errorf("%s must equal %d; scrape:\n%s", cell, want, rr.Body.String())
		}
	}
}

func TestEachProducerCountsItsLogicalPublishOnceWithItsRecordsAndRetries(t *testing.T) {
	t.Parallel()
	t.Run("ordinary mention rename repeated CI and ignored", func(t *testing.T) {
		client := githubStream(t)
		met := metrics.New()
		renames, err := ghrename.Parse("example-org/former-repo=example-org/example-repo")
		if err != nil {
			t.Fatal(err)
		}
		handler := GitHubHandler("s", "@legion", "", ghrename.Publishing(client, renames, logging.New("test")), &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithPublishes(bus.NewPublishes(met)))
		body := githubFixture(t, "issue-comment-pr-created")
		comment := body["comment"].(map[string]any)
		comment["body"] = "@legion please review"
		encoded := withInstallation(t, body, 1001)
		postDelivery(t, handler, "issue_comment", "logical-many", encoded, nil)
		held := githubStreamEnvelopes(t, client)
		if len(held) != 6 {
			t.Fatalf("stream has %d ordinary/mention/rename copies, want 6", len(held))
		}
		requirePublishCounts(t, met, 1, 6, 0)
		postDelivery(t, handler, "issue_comment", "logical-many", encoded, nil)
		requirePublishCounts(t, met, 2, 6, 6)
		postDelivery(t, handler, "check_run", "logical-ci", []byte(checkRunCompleted), nil)
		postDelivery(t, handler, "ping", "logical-ignored", []byte(pingBody), nil)
		requirePublishCounts(t, met, 2, 6, 6)
	})
	t.Run("refused before its first publish", func(t *testing.T) {
		client := githubStream(t)
		met := metrics.New()
		handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithPublishes(bus.NewPublishes(met)))
		// The signature covers the body and not X-GitHub-Delivery, so a blank delivery id verifies,
		// and the envelope it makes fails validation before anything is published.
		body := []byte(issuesOpened)
		req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
		req.Header.Set("X-GitHub-Delivery", " ")
		req.Header.Set("X-GitHub-Event", "issues")
		req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "source_event_id is required") {
			t.Fatalf("delivery answered %d %q, want 400 naming the invalid envelope", rr.Code, rr.Body.String())
		}
		if held := githubStreamEnvelopes(t, client); len(held) != 0 {
			t.Fatalf("stream holds %d envelopes of the refused delivery, want none", len(held))
		}
		requirePublishCounts(t, met, 0, 0, 0)
	})
	t.Run("refused by the CI lane before its publish", func(t *testing.T) {
		rig := newCILaneRig(t, smallStream)
		met := metrics.New()
		rig.handler = GitHubHandler("s", "@legion", "", rig.client, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
			WithCILane(rig.client, met.NewCounter(ciLaneCounter, "test")), WithPublishes(bus.NewPublishes(met)))
		// workflow_job has no GitHub-lane envelope, and the lane refuses each of these before it
		// builds one, so neither delivery publishes anything.
		for _, refused := range []struct {
			name, delivery string
			body           []byte
		}{
			{"a delivery id that is no GUID", "not-a-guid", recordedJob(t, "completed")},
			{"a run's body sent as a job", uuid.NewString(), recordedRun(t, "completed")},
		} {
			if rec := rig.post(t, contracts.GithubWorkflowJob, refused.delivery, refused.body); rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("%s: status = %d %q, want 422", refused.name, rec.Code, rec.Body.String())
			}
		}
		if held := rig.messages(t); len(held) != 0 {
			t.Fatalf("%s holds %d messages of the refused deliveries, want none", topology.CIEventsStream, len(held))
		}
		requirePublishCounts(t, met, 0, 0, 0)
		if rec := rig.post(t, contracts.GithubWorkflowJob, uuid.NewString(), recordedJob(t, "completed")); rec.Code != http.StatusOK {
			t.Fatalf("the job under its GUID: status = %d %q, want 200", rec.Code, rec.Body.String())
		}
		requirePublishCounts(t, met, 1, 1, 0)
	})
	t.Run("one envelope and Slack callback", func(t *testing.T) {
		client := githubStream(t)
		met := metrics.New()
		counts := bus.NewPublishes(met)
		handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithPublishes(counts))
		postDelivery(t, handler, "issues", "logical-one", []byte(issuesOpened), nil)
		requirePublishCounts(t, met, 1, 1, 0)
		slack := SlackHandler("s", client, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithPublishes(counts))
		body := strings.Replace(slackMention, `"text":`, `"thread_ts":"123.456","text":`, 1)
		timestamp := strconv.FormatInt(time.Now().Unix(), 10)
		req := httptest.NewRequest(http.MethodPost, "/webhook/slack", strings.NewReader(body))
		req.Header.Set("X-Slack-Request-Timestamp", timestamp)
		req.Header.Set("X-Slack-Signature", slackSign("s", timestamp, []byte(body)))
		rr := httptest.NewRecorder()
		slack.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("Slack: %d %s", rr.Code, rr.Body.String())
		}
		requirePublishCounts(t, met, 2, 3, 0)
	})
}
