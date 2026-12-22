package webhook

// GitHub's body on each non-CI envelope the route publishes, behind ENVOY_GITHUB_BODIES
// (WithBodies), and the marker that stands for a body the hub cannot take whole.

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

// A signed pull_request delivery with bodies on is published once, carrying GitHub's event and
// the bytes it posted, and its line says so with the body's size.
func TestTheRoutePublishesTheBody(t *testing.T) {
	logged := captureLog(t)
	publisher := &bodyPublisher{maxPayload: 1 << 20}
	handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true))
	body := githubFixtureBody(t, "recorded/pull_request-opened.json")
	if rec := serveSigned(handler, "pull_request", uuid.NewString(), body, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	if len(publisher.published) != 1 {
		t.Fatalf("published %d envelopes, want 1", len(publisher.published))
	}
	item := publisher.published[0]
	if item.GithubEvent != "pull_request" || item.GithubBody != string(body) || item.GithubBodyOmitted != nil {
		t.Fatalf("published event %q with %d bytes of body and marker %v, want pull_request with the %d bytes posted", item.GithubEvent, len(item.GithubBody), item.GithubBodyOmitted, len(body))
	}
	lines := bodyLines(logged.String())
	if len(lines) != 1 || !slices.Contains(lines[0], "body=whole") || !slices.Contains(lines[0], "body_bytes="+strconv.Itoa(len(body))) {
		t.Fatalf("github published lines = %q, want one with body=whole body_bytes=%d", lines, len(body))
	}
}

// An envelope whose body would take it within GithubBodyHeadroom of the hub's max payload goes as
// the marker on the same topic under the same key, answered 200: whole, the session relay, which
// adds headers of its own, could not take it on. One 12 KiB under the limit goes whole.
func TestABodyWithinTheHeadroomGoesAsAMarker(t *testing.T) {
	logged := captureLog(t)
	body := githubFixtureBody(t, "recorded/pull_request-opened.json")
	probe := &bodyPublisher{maxPayload: 1 << 30}
	if rec := serveSigned(GitHubHandler("s", "@legion", "", probe, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true)), "pull_request", uuid.NewString(), body, "", ""); rec.Code != http.StatusOK || len(probe.published) != 1 {
		t.Fatalf("the probe's status = %d, %d envelopes, want 200 and 1", rec.Code, len(probe.published))
	}
	whole := marshalledSize(t, probe.published[0])
	for _, row := range []struct {
		name   string
		max    int64
		marker bool
	}{
		{"4 KiB under the limit", whole + 4<<10, true},
		{"12 KiB under the limit", whole + 12<<10, false},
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
			state := "whole"
			if row.marker {
				state = "omitted"
				if item.GithubBody != "" || item.GithubBodyOmitted == nil || item.GithubBodyOmitted.BodyBytes != int64(len(body)) || item.Payload != probe.published[0].Payload {
					t.Fatalf("published %d bytes of body and marker %+v, want the marker of %d bytes with the capped payload", len(item.GithubBody), item.GithubBodyOmitted, len(body))
				}
			} else if item.GithubBody != string(body) || item.GithubBodyOmitted != nil {
				t.Fatalf("published %d bytes of body and marker %+v, want the body whole", len(item.GithubBody), item.GithubBodyOmitted)
			}
			lines := bodyLines(logged.String())
			if len(lines) != 1 || !slices.Contains(lines[0], "body="+state) {
				t.Fatalf("github published lines = %q, want one with body=%s", lines, state)
			}
		})
	}
}

// A body the hub refuses as too large goes as the marker, answered 200, since the same body would
// fail again on every redelivery; a mention's three copies go as markers after that one refusal.
func TestTheRoutePublishesTheMarkerForABodyTooLarge(t *testing.T) {
	logged := captureLog(t)
	for _, row := range []struct {
		name, event string
		body        []byte
		topics      int
	}{
		{"a pull request", "pull_request", githubFixtureBody(t, "recorded/pull_request-opened.json"), 1},
		{"a comment that mentions @legion", "issue_comment", bodyVariant(t, githubFixtureBody(t, "issue-comment-pr-created.json"), func(body map[string]any) {
			body["comment"].(map[string]any)["body"] = "@legion please look"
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

// A route built with no WithBodies option publishes the envelope it published before bodies, and
// its line names the body's size all the same, so the stream's growth with bodies on can be
// reckoned while they are off.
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
