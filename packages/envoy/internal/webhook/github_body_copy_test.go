package webhook

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/logging"
)

const (
	openedPullRequestSubject = "notifications.github.scrubbed-login-1.Hello-World.pr.2"
	openedPullRequestBody    = "notifications.github.scrubbed-login-1.Hello-World.body"
)

// refusingBodyCopy refuses the first body copy it is asked to publish and passes every other
// publish to the publisher it wraps.
type refusingBodyCopy struct {
	Publisher
	refused int
}

func (p *refusingBodyCopy) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	if contracts.IsGithubBodySubject(item.Topic) && p.refused == 0 {
		p.refused++
		return errors.New("the body copy's publish is refused once")
	}
	return p.Publisher.PublishEachWithin(ctx, item, published)
}

// storedOn is the envelopes of delivery the rig's stream holds on subject; the rigs of one test
// share a server, so a delivery's own records are told by its key.
func storedOn(t *testing.T, rig *ciLaneRig, subject, delivery string) []contracts.Envelope {
	t.Helper()
	var held []contracts.Envelope
	for _, msg := range rig.notificationMessages(t) {
		if item := envelopeOf(t, msg); msg.Subject == subject && item.DedupeKey == "github."+delivery {
			held = append(held, item)
		}
	}
	return held
}

// A delivery whose body copy failed is answered 503, and GitHub sends it again. The stream then
// already holds the delivery's own envelope under its key, so the retry's own envelope, with the
// ids the retry minted, is not stored; the body copy the retry stores carries the event id, trace
// id and issue time of the envelope the stream holds, so the two stay one envelope but for their
// subject. The control is a delivery with no failure.
func TestARetriedDeliverysBodyCopyCarriesTheIdentityOfTheEnvelopeTheStreamHolds(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	budget := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	production := func() Publisher {
		return ghrename.Publishing(rig.client, ghrename.Renames{}, logging.New("test"))
	}
	body := githubFixtureBody(t, "recorded/pull_request-opened.json")

	refusing := &refusingBodyCopy{Publisher: production()}
	delivery := uuid.NewString()
	if rec := serveSigned(GitHubHandler("s", "@legion", "", refusing, &mockRecorder{}, budget, WithBodies(true)), "pull_request", delivery, body, "", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("the attempt whose body copy is refused: HTTP %d %q, want 503", rec.Code, rec.Body.String())
	}
	if refusing.refused != 1 {
		t.Fatalf("the first attempt refused %d body copies, want 1", refusing.refused)
	}
	if own, copies := storedOn(t, rig, openedPullRequestSubject, delivery), storedOn(t, rig, openedPullRequestBody, delivery); len(own) != 1 || len(copies) != 0 {
		t.Fatalf("after the failed attempt the stream holds %d envelopes on %s and %d on %s, want 1 and 0", len(own), openedPullRequestSubject, len(copies), openedPullRequestBody)
	}
	if rec := serveSigned(GitHubHandler("s", "@legion", "", production(), &mockRecorder{}, budget, WithBodies(true)), "pull_request", delivery, body, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("GitHub's retry: HTTP %d %q, want 200", rec.Code, rec.Body.String())
	}
	own, copies := storedOn(t, rig, openedPullRequestSubject, delivery), storedOn(t, rig, openedPullRequestBody, delivery)
	if len(own) != 1 || len(copies) != 1 {
		t.Fatalf("after the retry the stream holds %d envelopes on %s and %d on %s, want 1 and 1", len(own), openedPullRequestSubject, len(copies), openedPullRequestBody)
	}
	if original, copy := own[0], copies[0]; copy.EventID != original.EventID || copy.TraceID != original.TraceID || copy.IssuedAt != original.IssuedAt || copy.DedupeKey != original.DedupeKey {
		t.Errorf("the retry's body copy carries event_id %q, trace_id %q, issued_at %d and key %q; the envelope the stream holds %q, %q, %d and %q",
			copy.EventID, copy.TraceID, copy.IssuedAt, copy.DedupeKey, original.EventID, original.TraceID, original.IssuedAt, original.DedupeKey)
	}

	control := newCILaneRig(t, nil)
	handler := GitHubHandler("s", "@legion", "", ghrename.Publishing(control.client, ghrename.Renames{}, logging.New("test")), &mockRecorder{}, budget, WithBodies(true))
	controlDelivery := uuid.NewString()
	if rec := serveSigned(handler, "pull_request", controlDelivery, body, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("control: HTTP %d %q, want 200", rec.Code, rec.Body.String())
	}
	own, copies = storedOn(t, control, openedPullRequestSubject, controlDelivery), storedOn(t, control, openedPullRequestBody, controlDelivery)
	if len(own) != 1 || len(copies) != 1 || copies[0].EventID != own[0].EventID || copies[0].TraceID != own[0].TraceID {
		t.Fatalf("control: the stream holds %d envelopes on %s and %d on %s, want one each with one event id and trace id", len(own), openedPullRequestSubject, len(copies), openedPullRequestBody)
	}
}

// A repository with a former name stores each of its envelopes under the former name as well, but
// its body copy only once, on the current name's body subject: a reader of the copies takes one per
// delivery. The control is the delivery's own envelope, which still goes under both names.
func TestARenamedRepositorysBodyCopyGoesOnlyToItsCurrentName(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	renames, err := ghrename.Parse("scrubbed-login-1/previous=scrubbed-login-1/Hello-World")
	if err != nil {
		t.Fatal(err)
	}
	handler := GitHubHandler("s", "@legion", "", ghrename.Publishing(rig.client, renames, logging.New("test")), &mockRecorder{},
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true))
	delivery := uuid.NewString()
	if rec := serveSigned(handler, "pull_request", delivery, githubFixtureBody(t, "recorded/pull_request-opened.json"), "", ""); rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d %q, want 200", rec.Code, rec.Body.String())
	}
	held := map[string]int{}
	for _, msg := range rig.notificationMessages(t) {
		if envelopeOf(t, msg).DedupeKey == "github."+delivery {
			held[msg.Subject]++
		}
	}
	want := map[string]int{
		openedPullRequestSubject:                              1,
		"notifications.github.scrubbed-login-1.previous.pr.2": 1,
		openedPullRequestBody:                                 1,
	}
	for subject, n := range want {
		if held[subject] != n {
			t.Errorf("the stream holds %d messages on %s, want %d", held[subject], subject, n)
		}
	}
	if n := held["notifications.github.scrubbed-login-1.previous.body"]; n != 0 {
		t.Errorf("the stream holds %d body copies under the former name, want none: %v", n, held)
	}
}

// The body copy is the last record of its delivery, after the CI copy's records where the delivery
// has them, so a reader that takes the copy has every other record of the delivery before it. A
// pull request the merge queue dequeued has a CI copy; with a session that follows its CI subject,
// the listener also stores the copy's reference and receipt in the notifications stream.
func TestTheBodyCopyIsItsDeliverysLastRecordWithOrWithoutTheCICopies(t *testing.T) {
	t.Parallel()
	body := githubFixtureBody(t, "pull-request-dequeued.json")
	const bodySubject = "notifications.github.example-org.example-repo.body"
	for _, row := range []struct {
		name    string
		options []GitHubOption
		records int
	}{
		{"CI copies off", nil, 2},
		{"CI copies on, with a session that follows the CI subject", []GitHubOption{withFixtureCICopies(), WithCISessionFollowers(alwaysFollowCI)}, 6},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			publisher := &mockPublisher{}
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
				append([]GitHubOption{WithBodies(true)}, row.options...)...)
			if rec := serveSigned(handler, "pull_request", uuid.NewString(), body, "", ""); rec.Code != http.StatusOK {
				t.Fatalf("HTTP %d %q, want 200", rec.Code, rec.Body.String())
			}
			var topics []string
			for _, item := range publisher.published {
				topics = append(topics, item.Topic)
			}
			if len(topics) != row.records || topics[len(topics)-1] != bodySubject || slices.Index(topics, bodySubject) != len(topics)-1 {
				t.Fatalf("the delivery's records, in order: %q; want %d, the body copy on %s last and once", topics, row.records, bodySubject)
			}
		})
	}
}

// The line "github mention detected" follows the mention routing: a review that mentions the
// trigger logs it once, and a review that does not logs none, with bodies on as with bodies off.
//
//nolint:paralleltest // captureLog changes the process-wide logger.
func TestOnlyAReviewThatMentionsTheTriggerLogsAMention(t *testing.T) {
	logged := captureLog(t)
	plain := githubFixtureBody(t, "recorded/pull_request_review-submitted.json")
	mentioning := bodyVariant(t, plain, func(body map[string]any) {
		body["review"].(map[string]any)["body"] = "@legion please look"
	})
	for _, row := range []struct {
		name     string
		body     []byte
		bodies   bool
		mentions int
	}{
		{"a review with no mention, bodies on", plain, true, 0},
		{"a review that mentions @legion, bodies on", mentioning, true, 1},
		{"a review with no mention, bodies off", plain, false, 0},
		{"a review that mentions @legion, bodies off", mentioning, false, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged.Reset()
			publisher := &mockPublisher{}
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(row.bodies))
			if rec := serveSigned(handler, "pull_request_review", uuid.NewString(), row.body, "", ""); rec.Code != http.StatusOK {
				t.Fatalf("HTTP %d %q, want 200", rec.Code, rec.Body.String())
			}
			routed := 0
			for _, item := range publisher.published {
				if item.Topic == "notifications.github.scrubbed-login-1.Hello-World.mention" {
					routed++
				}
			}
			if routed != row.mentions {
				t.Fatalf("the listener routed %d envelopes to the repository's mention subject, want %d", routed, row.mentions)
			}
			if lines := linesStarting(logged.String(), "github mention detected "); len(lines) != row.mentions {
				t.Errorf("logged %d github mention detected lines, want %d:\n%s", len(lines), row.mentions, logged.String())
			}
		})
	}
}
