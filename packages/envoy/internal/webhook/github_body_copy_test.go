package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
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

// refusingStoredRead is the listener's bus whose read of what the stream holds fails, as
// bus.Client's stored-message get does when it times out or is refused: a publish the stream
// already held (a duplicate) answers an error, after its publish line.
type refusingStoredRead struct {
	*bus.Client
	reads int
}

func (b *refusingStoredRead) PublishHeldWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) (contracts.Envelope, error) {
	duplicate := false
	if err := b.Client.PublishEachWithin(ctx, item, func(topic string, held, resent bool) {
		duplicate = duplicate || held
		if published != nil {
			published(topic, held, resent)
		}
	}); err != nil || !duplicate {
		return item, err
	}
	b.reads++
	return contracts.Envelope{}, errors.New("the stream's stored message cannot be read")
}

// A retry of a delivery that owes no body copy completes on the stream's duplicate verdict, as it
// did before the body copy: the webhook reads what the stream holds only for the delivery's own
// envelope, and only where a body copy must carry that envelope's identity, so a read that fails
// cannot refuse any other delivery. The rows are a pull request with bodies off and a comment that
// mentions @legion with bodies on (a comment carries no body, so it has no copy). The control is a
// pull request whose body copy failed: its retry needs the read, and the failed read answers 503.
func TestARetryThatOwesNoBodyCopyReadsNothingTheStreamHolds(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	budget := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	refusing := &refusingStoredRead{Client: rig.client}
	handler := func(publisher Publisher, bodies bool) http.Handler {
		return GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, budget, WithBodies(bodies))
	}
	production := func() *ghrename.Publisher {
		return ghrename.Publishing(rig.client, ghrename.Renames{}, logging.New("test"))
	}
	retrying := func() *ghrename.Publisher {
		return ghrename.Publishing(refusing, ghrename.Renames{}, logging.New("test"))
	}
	pullRequest := githubFixtureBody(t, "recorded/pull_request-opened.json")
	comment := bodyVariant(t, githubFixtureBody(t, "recorded/issue_comment-created.json"), func(body map[string]any) {
		body["comment"].(map[string]any)["body"] = "@legion please look"
	})
	for _, row := range []struct {
		name, event string
		body        []byte
		bodies      bool
	}{
		{"a pull request with bodies off", "pull_request", pullRequest, false},
		{"a comment that mentions @legion, with bodies on", "issue_comment", comment, true},
	} {
		delivery := uuid.NewString()
		if rec := serveSigned(handler(production(), row.bodies), row.event, delivery, row.body, "", ""); rec.Code != http.StatusOK {
			t.Fatalf("%s: the first attempt: HTTP %d %q, want 200", row.name, rec.Code, rec.Body.String())
		}
		reads := refusing.reads
		if rec := serveSigned(handler(retrying(), row.bodies), row.event, delivery, row.body, "", ""); rec.Code != http.StatusOK {
			t.Errorf("%s: GitHub's retry, with the stream's read refused: HTTP %d %q, want 200", row.name, rec.Code, rec.Body.String())
		}
		if n := refusing.reads - reads; n != 0 {
			t.Errorf("%s: GitHub's retry read what the stream holds %d times, want none", row.name, n)
		}
	}

	delivery := uuid.NewString()
	if rec := serveSigned(handler(&refusingBodyCopy{Publisher: production()}, true), "pull_request", delivery, pullRequest, "", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("control: the attempt whose body copy is refused: HTTP %d %q, want 503", rec.Code, rec.Body.String())
	}
	reads := refusing.reads
	if rec := serveSigned(handler(retrying(), true), "pull_request", delivery, pullRequest, "", ""); rec.Code != http.StatusServiceUnavailable || refusing.reads-reads != 1 {
		t.Errorf("control: the retry that owes the body copy, with the stream's read refused: HTTP %d %q after %d reads, want 503 after 1",
			rec.Code, rec.Body.String(), refusing.reads-reads)
	}
}

// loweredPayload is the listener's publisher with a lower max payload than its hub's: an envelope
// within 8 KiB of it goes as the omitted marker, and the hub still stores the envelope whole.
type loweredPayload struct {
	*ghrename.Publisher
	max int64
}

func (p loweredPayload) MaxPayload(context.Context) (int64, bool) {
	return p.max, true
}

// bodyState is how an envelope carries GitHub's body: whole, as the omitted marker, or not at all.
func bodyState(item contracts.Envelope) string {
	switch {
	case item.GithubBody != "" && item.GithubBodyOmitted == nil:
		return "whole"
	case item.GithubBody == "" && item.GithubBodyOmitted != nil:
		return "marker"
	case item.GithubBody == "" && item.GithubBodyOmitted == nil:
		return "none"
	}
	return "whole and marker"
}

// On a retry the body copy repeats the envelope the stream holds for the delivery, its body or its
// omitted marker included, and not the retry's own: under a lower max payload than the attempt
// that stored the delivery, the retry would take the marker for the copy of a body stored whole,
// and under a higher one the body for the copy of a stored marker. An original stored with no body
// (bodies were off) has no copy. A copy the stream already holds is no omission again, so the
// retry logs no "github body copy omitted" for it; a copy that goes as the marker now logs one.
// The controls are each row's stored original, whose body state the first attempt sets.
//
//nolint:paralleltest // captureLog changes the process-wide logger.
func TestARetrysBodyCopyRepeatsTheBodyTheStreamHolds(t *testing.T) {
	logged := captureLog(t)
	rig := newCILaneRig(t, nil)
	budget := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	body := githubFixtureBody(t, "recorded/pull_request-opened.json")
	production := func() *ghrename.Publisher {
		return ghrename.Publishing(rig.client, ghrename.Renames{}, logging.New("test"))
	}
	serve := func(publisher Publisher, bodies bool, delivery string) int {
		t.Helper()
		rec := serveSigned(GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, budget, WithBodies(bodies)), "pull_request", delivery, body, "", "")
		return rec.Code
	}
	probe := uuid.NewString()
	if code := serve(production(), true, probe); code != http.StatusOK {
		t.Fatalf("the probe: HTTP %d, want 200", code)
	}
	stored := storedOn(t, rig, openedPullRequestSubject, probe)
	if len(stored) != 1 || bodyState(stored[0]) != "whole" {
		t.Fatalf("the probe: the stream holds %d envelopes on %s, want 1 with the body whole", len(stored), openedPullRequestSubject)
	}
	encoded, err := json.Marshal(stored[0])
	if err != nil {
		t.Fatal(err)
	}
	lower := int64(len(encoded)) + contracts.GithubBodyHeadroom/2
	if limit, known := rig.client.MaxPayload(t.Context()); !known || limit < lower+contracts.GithubBodyHeadroom {
		t.Fatalf("the hub's max payload is %d (known %t), want at least %d", limit, known, lower+contracts.GithubBodyHeadroom)
	}
	publisherUnder := func(max int64) Publisher {
		if max == 0 {
			return production()
		}
		return loweredPayload{Publisher: production(), max: max}
	}
	for _, row := range []struct {
		name                string
		firstMax, retryMax  int64
		firstBodies, refuse bool
		original            string
		copies, omissions   int
	}{
		{"a body stored whole, the retry under a lower max payload", 0, lower, true, true, "whole", 1, 0},
		{"a marker stored, the retry under the hub's max payload", lower, 0, true, true, "marker", 1, 1},
		{"the copy stored whole, the retry under a lower max payload", 0, lower, true, false, "whole", 1, 0},
		{"bodies off when stored, on for the retry", 0, 0, false, false, "none", 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			delivery := uuid.NewString()
			first, want := publisherUnder(row.firstMax), http.StatusOK
			if row.refuse {
				first, want = &refusingBodyCopy{Publisher: first}, http.StatusServiceUnavailable
			}
			if code := serve(first, row.firstBodies, delivery); code != want {
				t.Fatalf("the first attempt: HTTP %d, want %d", code, want)
			}
			logged.Reset()
			if code := serve(publisherUnder(row.retryMax), true, delivery); code != http.StatusOK {
				t.Fatalf("GitHub's retry: HTTP %d, want 200", code)
			}
			own, copies := storedOn(t, rig, openedPullRequestSubject, delivery), storedOn(t, rig, openedPullRequestBody, delivery)
			if len(own) != 1 || bodyState(own[0]) != row.original {
				t.Fatalf("control: the stream holds %d envelopes on %s, want 1 with the body %s", len(own), openedPullRequestSubject, row.original)
			}
			if len(copies) != row.copies {
				t.Fatalf("the stream holds %d body copies, want %d", len(copies), row.copies)
			}
			if row.copies == 1 {
				copied := copies[0]
				copied.Topic = own[0].Topic
				if !reflect.DeepEqual(copied, own[0]) {
					t.Errorf("the body copy (body %s) is not the envelope the stream holds for the delivery (body %s) but for its subject:\ncopy     %+v\noriginal %+v",
						bodyState(copies[0]), bodyState(own[0]), copied, own[0])
				}
			}
			if lines := linesStarting(logged.String(), "github body copy omitted "); len(lines) != row.omissions {
				t.Errorf("the retry logged %d github body copy omitted lines, want %d:\n%s", len(lines), row.omissions, logged.String())
			}
		})
	}
}

// shrunkHub is the listener's publisher over a hub whose limit fell below a body copy that carries
// the body whole: the hub refuses that copy as too large and takes every other publish.
type shrunkHub struct {
	*ghrename.Publisher
	refused int
}

func (p *shrunkHub) refuse(item contracts.Envelope) error {
	if !contracts.IsGithubBodySubject(item.Topic) || item.GithubBody == "" {
		return nil
	}
	p.refused++
	return fmt.Errorf("publish: %w: the hub's limit fell below the body copy", bus.ErrTooLarge)
}

func (p *shrunkHub) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	if err := p.refuse(item); err != nil {
		return err
	}
	return p.Publisher.PublishEachWithin(ctx, item, published)
}

func (p *shrunkHub) PublishHeldWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) (contracts.Envelope, error) {
	if err := p.refuse(item); err != nil {
		return contracts.Envelope{}, err
	}
	return p.Publisher.PublishHeldWithin(ctx, item, published)
}

// A retry's body copy that no longer fits the hub, where the stream holds the delivery's envelope
// with its body whole, is refused as too large (HTTP 422) and not stored as the omitted marker,
// which would make the copy unlike the envelope it repeats. The control is the same retry under the
// hub's own limit, which stores the copy.
func TestARetrysBodyCopyThatNoLongerFitsIsRefused(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	budget := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	body := githubFixtureBody(t, "recorded/pull_request-opened.json")
	production := func() *ghrename.Publisher {
		return ghrename.Publishing(rig.client, ghrename.Renames{}, logging.New("test"))
	}
	serve := func(publisher Publisher, delivery string) *httptest.ResponseRecorder {
		return serveSigned(GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, budget, WithBodies(true)), "pull_request", delivery, body, "", "")
	}
	delivery := uuid.NewString()
	if rec := serve(&refusingBodyCopy{Publisher: production()}, delivery); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("the attempt whose body copy is refused: HTTP %d %q, want 503", rec.Code, rec.Body.String())
	}
	shrunk := &shrunkHub{Publisher: production()}
	if rec := serve(shrunk, delivery); rec.Code != http.StatusUnprocessableEntity || shrunk.refused == 0 {
		t.Errorf("GitHub's retry, with the hub refusing the whole copy: HTTP %d %q after %d refusals, want 422 after the hub refused the copy",
			rec.Code, rec.Body.String(), shrunk.refused)
	}
	if copies := storedOn(t, rig, openedPullRequestBody, delivery); len(copies) != 0 {
		t.Errorf("after the refused retry the stream holds %d body copies (body %s), want none", len(copies), bodyState(copies[0]))
	}

	if rec := serve(production(), delivery); rec.Code != http.StatusOK {
		t.Fatalf("control: GitHub's retry under the hub's limit: HTTP %d %q, want 200", rec.Code, rec.Body.String())
	}
	own, copies := storedOn(t, rig, openedPullRequestSubject, delivery), storedOn(t, rig, openedPullRequestBody, delivery)
	if len(own) != 1 || len(copies) != 1 || bodyState(copies[0]) != "whole" || bodyState(own[0]) != "whole" {
		t.Fatalf("control: the stream holds %d envelopes on %s and %d on %s, want one each with the body whole", len(own), openedPullRequestSubject, len(copies), openedPullRequestBody)
	}
}
