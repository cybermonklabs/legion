package webhook

// Body projections and omission markers on the route's published envelopes.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// bodyPublisher records each envelope the route publishes, as mockPublisher does, answers
// MaxPayload with maxPayload (no limit known where it is 0), and, where tooLarge, refuses each
// envelope that carries a body with bus.ErrTooLarge, counting each refusal.
type bodyPublisher struct {
	mockPublisher
	maxPayload int64
	tooLarge   bool
	refused    int
}

func (p *bodyPublisher) MaxPayload(context.Context) (int64, bool) {
	return p.maxPayload, p.maxPayload > 0
}

func (p *bodyPublisher) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	if p.tooLarge && item.GithubBody != "" {
		p.mu.Lock()
		p.refused++
		p.mu.Unlock()
		return fmt.Errorf("%w: the test's hub takes no body", bus.ErrTooLarge)
	}
	return p.mockPublisher.PublishEachWithin(ctx, item, published)
}

// bodyLines are the github published lines of logged, each split into its fields.
func bodyLines(logged string) [][]string {
	var lines [][]string
	for _, line := range linesStarting(logged, "github published ") {
		lines = append(lines, logFields(line))
	}
	return lines
}

// marshalledSize is the size of item as the route weighs it against the hub's max payload: its
// JSON encoding.
func marshalledSize(t *testing.T, item contracts.Envelope) int64 {
	t.Helper()
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	return int64(len(encoded))
}

// The listener leaves headroom for the session relay's headers. It publishes a marker when the
// projected envelope would be 4 KiB under the limit, and the projection at 12 KiB under.
func TestABodyWithinTheHeadroomGoesAsAMarker(t *testing.T) {
	logged := captureLog(t)
	body := githubFixtureBody(t, "recorded/pull_request-opened.json")
	probe := &bodyPublisher{maxPayload: 1 << 30}
	if rec := serveSigned(GitHubHandler("s", "@legion", "", probe, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true)), "pull_request", uuid.NewString(), body, "", ""); rec.Code != http.StatusOK || len(probe.published) != 1 {
		t.Fatalf("the probe's status = %d, %d envelopes, want 200 and 1", rec.Code, len(probe.published))
	}
	projected := marshalledSize(t, probe.published[0])
	for _, row := range []struct {
		name   string
		max    int64
		marker bool
	}{
		{"4 KiB under the limit", projected + 4<<10, true},
		{"12 KiB under the limit", projected + 12<<10, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged.Reset()
			publisher := &bodyPublisher{maxPayload: row.max}
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true))
			if rec := serveSigned(handler, "pull_request", uuid.NewString(), body, "", ""); rec.Code != http.StatusOK {
				t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
			}
			if len(publisher.published) != 1 {
				t.Fatalf("published %d envelopes, want 1", len(publisher.published))
			}
			item := publisher.published[0]
			if item.Topic != probe.published[0].Topic || item.DedupeKey == "" {
				t.Errorf("published on %s under %q, want %s", item.Topic, item.DedupeKey, probe.published[0].Topic)
			}
			state := "projected"
			if row.marker {
				state = "omitted"
				if item.GithubBody != "" || item.GithubBodyOmitted == nil || item.GithubBodyOmitted.BodyBytes != int64(len(body)) || item.Payload != probe.published[0].Payload {
					t.Fatalf("published %d bytes of body and marker %+v, want the marker of %d bytes with the capped payload", len(item.GithubBody), item.GithubBodyOmitted, len(body))
				}
			} else if item.GithubBody == "" || item.GithubBody != probe.published[0].GithubBody || item.GithubBodyOmitted != nil {
				t.Fatalf("published %d bytes of body and marker %+v, want the projection", len(item.GithubBody), item.GithubBodyOmitted)
			}
			lines := bodyLines(logged.String())
			if len(lines) != 1 || !slices.Contains(lines[0], "body="+state) {
				t.Fatalf("github published lines = %q, want one with body=%s", lines, state)
			}
		})
	}
}

// If the hub refuses the projection, the route publishes a marker and answers 200. A review
// that mentions the bot still publishes three copies, but the hub refuses the projection once.
func TestTheRoutePublishesTheMarkerForABodyTooLarge(t *testing.T) {
	logged := captureLog(t)
	for _, row := range []struct {
		name, event string
		body        []byte
		topics      int
	}{
		{"a pull request", "pull_request", githubFixtureBody(t, "recorded/pull_request-opened.json"), 1},
		{"a review that mentions @legion", "pull_request_review", bodyVariant(t, githubFixtureBody(t, "recorded/pull_request_review-submitted.json"), func(body map[string]any) {
			body["review"].(map[string]any)["body"] = "@legion please look"
		}), 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged.Reset()
			publisher := &bodyPublisher{tooLarge: true}
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true))
			if rec := serveSigned(handler, row.event, uuid.NewString(), row.body, "", ""); rec.Code != http.StatusOK {
				t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
			}
			if publisher.refused != 1 {
				t.Errorf("the hub refused %d envelopes, want the first alone", publisher.refused)
			}
			if len(publisher.published) != row.topics {
				t.Fatalf("published %d envelopes, want the marker on each of the %d topics", len(publisher.published), row.topics)
			}
			for _, item := range publisher.published {
				if item.GithubBody != "" || item.GithubBodyOmitted == nil || item.GithubEvent != row.event || item.Payload == "" {
					t.Errorf("%s carries %d bytes of body, marker %+v, event %q, want the marker with the payload", item.Topic, len(item.GithubBody), item.GithubBodyOmitted, item.GithubEvent)
				}
			}
			for _, line := range bodyLines(logged.String()) {
				if !slices.Contains(line, "body=omitted") {
					t.Errorf("github published line %q, want body=omitted", line)
				}
			}
		})
	}
}

// With bodies off, the route publishes no projection but still logs the original webhook size.
func TestBodiesOffPublishesTodaysEnvelope(t *testing.T) {
	logged := captureLog(t)
	publisher := &bodyPublisher{maxPayload: 1 << 20}
	handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	body := githubFixtureBody(t, "recorded/pull_request-opened.json")
	if rec := serveSigned(handler, "pull_request", uuid.NewString(), body, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	if len(publisher.published) != 1 {
		t.Fatalf("published %d envelopes, want 1", len(publisher.published))
	}
	if item := publisher.published[0]; item.GithubEvent != "" || item.GithubBody != "" || item.GithubBodyOmitted != nil {
		t.Fatalf("published event %q with %d bytes of body and marker %v, want none of them", item.GithubEvent, len(item.GithubBody), item.GithubBodyOmitted)
	}
	lines := bodyLines(logged.String())
	if len(lines) != 1 || !slices.Contains(lines[0], "body=none") || !slices.Contains(lines[0], "body_bytes="+strconv.Itoa(len(body))) {
		t.Fatalf("github published lines = %q, want one with body=none body_bytes=%d", lines, len(body))
	}
}
