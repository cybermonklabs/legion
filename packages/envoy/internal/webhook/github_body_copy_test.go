package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	rig := newCILaneRigOn(t, reads.URL(), nil)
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
	reads.RequireNoSearch(t)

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

func TestARetriedDeliveryWhoseStoredMessageIsOnAnotherSubjectIsAnswered503AndStoresNoBodyCopy(t *testing.T) {
	t.Parallel()
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	rig := newCILaneRigOn(t, reads.URL(), nil)
	delivery := uuid.NewString()
	first := contracts.Envelope{
		EventID: uuid.NewString(), TraceID: uuid.NewString(), Source: "github", SourceEventID: delivery,
		Topic: openedPullRequestSubject, DedupeKey: "github." + delivery, IssuedAt: time.Now().UnixMilli(),
	}
	data, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.js.PublishMsg(&nats.Msg{Subject: "notifications.github.scrubbed-login-1.Hello-World.pr.3", Data: data,
		Header: nats.Header{nats.MsgIdHdr: []string{bus.StoredMsgID(first)}}}, nats.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store the first attempt: %v", err)
	}
	handler := GitHubHandler("s", "@legion", "", ghrename.Publishing(rig.client, ghrename.Renames{}, logging.New("test")), &mockRecorder{},
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true))
	rec := serveSigned(handler, "pull_request", delivery, githubFixtureBody(t, "recorded/pull_request-opened.json"), "", "")
	reads.RequireNoSearch(t)
	if own, copies := storedOn(t, rig, openedPullRequestSubject, delivery), storedOn(t, rig, openedPullRequestBody, delivery); rec.Code != http.StatusServiceUnavailable || len(own) != 0 || len(copies) != 0 {
		t.Errorf("GitHub's retry: HTTP %d %q, with %d envelopes on %s and %d on %s; want 503 with none on either",
			rec.Code, rec.Body.String(), len(own), openedPullRequestSubject, len(copies), openedPullRequestBody)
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
// the listener also stores the copy's receipt and then its reference in the notifications stream.
func TestTheBodyCopyIsItsDeliverysLastRecordWithOrWithoutTheCICopies(t *testing.T) {
	t.Parallel()
	body := githubFixtureBody(t, "pull-request-dequeued.json")
	const prSubject = "notifications.github.example-org.example-repo.pr.42"
	const bodySubject = "notifications.github.example-org.example-repo.body"
	const receiptSubject = "envoy.ci.receipts.example-org.example-repo.pull_request.dequeued"
	const copySubject = "envoy.ci.copies.example-org.example-repo.pull_request.dequeued"
	const referenceSubject = "notifications.github.example-org.example-repo.ci.pull_request.dequeued"
	const sessionReceiptSubject = "notifications.github.example-org.example-repo.ci.receipt"
	for _, row := range []struct {
		name    string
		options []GitHubOption
		topics  []string
	}{
		{"CI copies off", nil, []string{prSubject, bodySubject}},
		{"CI copies on, with a session that follows the CI subject",
			[]GitHubOption{withFixtureCICopies(), WithCISessionFollowers(alwaysFollowCI)},
			[]string{receiptSubject, copySubject, receiptSubject, prSubject, sessionReceiptSubject, referenceSubject, bodySubject}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			publisher := &receiptOrderPublisher{}
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
				append([]GitHubOption{WithBodies(true)}, row.options...)...)
			delivery := uuid.NewString()
			if rec := serveSigned(handler, "pull_request", delivery, body, "", ""); rec.Code != http.StatusOK {
				t.Fatalf("HTTP %d %q, want 200", rec.Code, rec.Body.String())
			}
			requireWebhookTopics(t, publisher.published, row.topics)
			if len(row.options) != 0 {
				requireFixtureCopyReceipts(t, publisher.published[:3], contracts.GitHubCIReceipt{
					Repository:   contracts.GitHubCIReceiptRepository{FullName: "example-org/example-repo"},
					HeadSHA:      "2222222222222222222222222222222222222222",
					Kind:         "pull_request",
					ObjectID:     42,
					DeliveryGUID: delivery,
				})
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
// mentions @legion, with bodies off and with bodies on (a comment carries its body on its own
// envelopes and has no copy). The control is a pull request whose body copy failed: its retry needs
// the read, and the failed read answers 503.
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
		{"a comment that mentions @legion, with bodies off", "issue_comment", comment, false},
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

// bodyState is how an envelope carries GitHub's body: a body (the cut on a delivery's own envelope,
// the whole projection on its body copy), the omitted marker, or none at all.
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

// On a retry the body copy is the envelope the stream holds for the delivery, under its identity,
// and not the retry's own. Where the stream holds it with its cut body, the copy carries the whole
// body, or the marker where that is past the retry's max payload; where the stream holds the
// marker, the copy repeats it, even under a higher max payload. An original stored with no body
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
	whole, err := githubbody.Project("pull_request", body)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name                string
		firstMax, retryMax  int64
		firstBodies, refuse bool
		original, copied    string
		copies, omissions   int
	}{
		{"a body stored, the retry under a lower max payload", 0, lower, true, true, "whole", "marker", 1, 1},
		{"a marker stored, the retry under the hub's max payload", lower, 0, true, true, "marker", "marker", 1, 1},
		{"the copy stored whole, the retry under a lower max payload", 0, lower, true, false, "whole", "whole", 1, 0},
		{"bodies off when stored, on for the retry", 0, 0, false, false, "none", "", 0, 0},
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
				if state := bodyState(copied); state != row.copied || state == "whole" && copied.GithubBody != whole {
					t.Errorf("the body copy carries %d bytes of body and marker %+v, want the body %s (the whole projection where whole)", len(copied.GithubBody), copied.GithubBodyOmitted, row.copied)
				}
				if row.original == "marker" && !reflect.DeepEqual(copied.GithubBodyOmitted, own[0].GithubBodyOmitted) {
					t.Errorf("the body copy carries marker %+v, want the marker the stream holds, %+v", copied.GithubBodyOmitted, own[0].GithubBodyOmitted)
				}
				copied.Topic, copied.GithubBody, copied.GithubBodyOmitted = own[0].Topic, own[0].GithubBody, own[0].GithubBodyOmitted
				if !reflect.DeepEqual(copied, own[0]) {
					t.Errorf("the body copy is not the envelope the stream holds for the delivery but for its subject and body:\ncopy     %+v\noriginal %+v", copied, own[0])
				}
			}
			if lines := linesStarting(logged.String(), "github body copy omitted "); len(lines) != row.omissions {
				t.Errorf("the retry logged %d github body copy omitted lines, want %d:\n%s", len(lines), row.omissions, logged.String())
			}
		})
	}
}

// A retry with bodies off reads nothing the stream holds and stores no body copy, whatever the
// attempt that stored the delivery did: with ENVOY_GITHUB_BODIES off the listener publishes no body
// and no copy for any delivery, so a copy that an attempt with bodies on owed and failed on is not
// stored by a retry with bodies off. The retry's read of the stream is refused, so a read would
// answer 503. The controls are each row's stored original, whose body state the first attempt
// sets, and its first attempt's answer.
//
//nolint:paralleltest // captureLog changes the process-wide logger.
func TestARetryWithBodiesOffReadsNothingAndStoresNoBodyCopy(t *testing.T) {
	logged := captureLog(t)
	rig := newCILaneRig(t, nil)
	budget := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	body := githubFixtureBody(t, "recorded/pull_request-opened.json")
	production := func() *ghrename.Publisher {
		return ghrename.Publishing(rig.client, ghrename.Renames{}, logging.New("test"))
	}
	refusing := &refusingStoredRead{Client: rig.client}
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
		t.Fatalf("the probe: the stream holds %d envelopes on %s, want 1 with a body", len(stored), openedPullRequestSubject)
	}
	encoded, err := json.Marshal(stored[0])
	if err != nil {
		t.Fatal(err)
	}
	lower := int64(len(encoded)) + contracts.GithubBodyHeadroom/2
	for _, row := range []struct {
		name        string
		firstBodies bool
		firstMax    int64
		original    string
	}{
		{"a cut body stored, its copy refused", true, 0, "whole"},
		{"a marker stored, its copy refused", true, lower, "marker"},
		{"bodies off when stored", false, 0, "none"},
	} {
		t.Run(row.name, func(t *testing.T) {
			delivery := uuid.NewString()
			var first Publisher = production()
			if row.firstMax != 0 {
				first = loweredPayload{Publisher: production(), max: row.firstMax}
			}
			want := http.StatusOK
			if row.firstBodies {
				first, want = &refusingBodyCopy{Publisher: first}, http.StatusServiceUnavailable
			}
			if code := serve(first, row.firstBodies, delivery); code != want {
				t.Fatalf("control: the first attempt: HTTP %d, want %d", code, want)
			}
			if copies := storedOn(t, rig, openedPullRequestBody, delivery); len(copies) != 0 {
				t.Fatalf("control: after the first attempt the stream holds %d body copies, want none", len(copies))
			}
			logged.Reset()
			reads := refusing.reads
			if code := serve(ghrename.Publishing(refusing, ghrename.Renames{}, logging.New("test")), false, delivery); code != http.StatusOK {
				t.Errorf("GitHub's retry with bodies off, with the stream's read refused: HTTP %d, want 200", code)
			}
			if n := refusing.reads - reads; n != 0 {
				t.Errorf("GitHub's retry with bodies off read what the stream holds %d times, want none", n)
			}
			own, copies := storedOn(t, rig, openedPullRequestSubject, delivery), storedOn(t, rig, openedPullRequestBody, delivery)
			if len(own) != 1 || bodyState(own[0]) != row.original {
				t.Fatalf("control: the stream holds %d envelopes on %s, want 1 with the body %s", len(own), openedPullRequestSubject, row.original)
			}
			if len(copies) != 0 {
				t.Errorf("after the retry with bodies off the stream holds %d body copies, want none", len(copies))
			}
			if lines := linesStarting(logged.String(), "github body copy omitted "); len(lines) != 0 {
				t.Errorf("the retry with bodies off logged %d github body copy omitted lines, want none:\n%s", len(lines), logged.String())
			}
		})
	}
}

// refusedCopyHub is the listener's publisher over a hub that refuses each body copy as too large,
// with its body whole and as the omitted marker, as a hub whose limit fell below the copy since the
// attempt that stored the delivery does; it publishes every other envelope. Where stall is set, its
// read of whether the stream holds a body copy answers only when its context ends, as a stream
// read past its deadline does. It counts the copies it refused and the reads it was asked for.
type refusedCopyHub struct {
	*ghrename.Publisher
	stall            bool
	refused, lookups int
}

func (p *refusedCopyHub) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	if contracts.IsGithubBodySubject(item.Topic) {
		p.refused++
		return fmt.Errorf("%w: the test hub refuses the body copy (%s)", bus.ErrTooLarge, bodyState(item))
	}
	return p.Publisher.PublishEachWithin(ctx, item, published)
}

func (p *refusedCopyHub) HoldsWithin(ctx context.Context, item contracts.Envelope, since, until time.Time) (bool, error) {
	p.lookups++
	if !p.stall {
		return p.Publisher.HoldsWithin(ctx, item, since, until)
	}
	<-ctx.Done()
	return false, ctx.Err()
}

// A retry's body copy that no longer fits is left out, and the delivery still goes: the retry
// answers 200 and tells the merge-state observer. Where the stream holds no copy of the delivery
// (the attempt that stored its envelope failed on the copy), the retry logs one "github body copy
// omitted". Where the stream already holds the copy, the retry stores nothing and logs no
// omission. Each retry goes through a hub that refuses the copy as too large, with its body whole
// and then as the marker. The controls are the two refusals that hub counts, and, for the copy
// left out, a later retry through the hub itself, which stores it.
//
//nolint:paralleltest // captureLog changes the process-wide logger.
func TestARetrysBodyCopyThatNoLongerFitsIsLeftOut(t *testing.T) {
	logged := captureLog(t)
	url := testnats.URL(t)
	rig := newCILaneRigOn(t, url, nil)
	budget := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	body := bodyVariant(t, githubFixtureBody(t, "recorded/pull_request-opened.json"), func(decoded map[string]any) {
		decoded["pull_request"].(map[string]any)["body"] = strings.Repeat("A description long enough that its body copy outgrows the marker. ", 256)
	})
	production := func() Publisher {
		return ghrename.Publishing(rig.client, ghrename.Renames{}, logging.New("test"))
	}
	serve := func(publisher Publisher, observer *recordingObserver, delivery string) *httptest.ResponseRecorder {
		return serveSigned(GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, budget, WithBodies(true), WithMergeState(observer)), "pull_request", delivery, body, "", "")
	}
	for _, row := range []struct {
		name              string
		refuseFirstCopy   bool
		copies, omissions int
	}{
		{"the stream holds no copy, its first attempt failed on it", true, 0, 1},
		{"the stream holds the copy", false, 1, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			delivery := uuid.NewString()
			first, want := production(), http.StatusOK
			if row.refuseFirstCopy {
				first, want = &refusingBodyCopy{Publisher: first}, http.StatusServiceUnavailable
			}
			if rec := serve(first, &recordingObserver{}, delivery); rec.Code != want {
				t.Fatalf("the first attempt: HTTP %d %q, want %d", rec.Code, rec.Body.String(), want)
			}
			own, copies := storedOn(t, rig, openedPullRequestSubject, delivery), storedOn(t, rig, openedPullRequestBody, delivery)
			if len(own) != 1 || bodyState(own[0]) != "whole" || len(copies) != row.copies {
				t.Fatalf("after the first attempt the stream holds %d envelopes on %s and %d copies; want 1 with the body whole and %d", len(own), openedPullRequestSubject, len(copies), row.copies)
			}
			retry := &refusedCopyHub{Publisher: ghrename.Publishing(rig.client, ghrename.Renames{}, logging.New("test"))}

			logged.Reset()
			observer := &recordingObserver{}
			if rec := serve(retry, observer, delivery); rec.Code != http.StatusOK {
				t.Fatalf("GitHub's retry through a hub that refuses its body copy: HTTP %d %q, want 200", rec.Code, rec.Body.String())
			}
			if len(observer.events) != 1 || observer.events[0] != "pull_request" {
				t.Errorf("the retry told the merge-state observer of %q, want [pull_request]", observer.events)
			}
			if retry.refused != 2 {
				t.Errorf("control: the hub refused %d body copies of the retry, want the copy with its body whole and then its marker", retry.refused)
			}
			own, copies = storedOn(t, rig, openedPullRequestSubject, delivery), storedOn(t, rig, openedPullRequestBody, delivery)
			if len(own) != 1 || bodyState(own[0]) != "whole" {
				t.Errorf("after the retry the stream holds %d envelopes on %s, want the one with the body whole", len(own), openedPullRequestSubject)
			}
			if len(copies) != row.copies {
				t.Errorf("after the retry the stream holds %d body copies, want %d", len(copies), row.copies)
			}
			omitted := linesStarting(logged.String(), "github body copy omitted ")
			if len(omitted) != row.omissions {
				t.Errorf("the retry logged %d github body copy omitted lines, want %d:\n%s", len(omitted), row.omissions, logged.String())
			}
			for _, line := range omitted {
				if !strings.HasPrefix(line, fmt.Sprintf("github body copy omitted delivery=%q event=pull_request topic=%s ", delivery, openedPullRequestBody)) {
					t.Errorf("the omission line %q names another delivery, event or topic", line)
				}
			}
			for _, line := range linesStarting(logged.String(), "github published ") {
				if strings.Contains(line, " topic="+openedPullRequestBody+" ") {
					t.Errorf("the retry published a body copy: %s", line)
				}
			}

			if !row.refuseFirstCopy {
				return
			}
			if rec := serve(production(), &recordingObserver{}, delivery); rec.Code != http.StatusOK {
				t.Fatalf("control: GitHub's retry under the hub's limit: HTTP %d %q, want 200", rec.Code, rec.Body.String())
			}
			if copies := storedOn(t, rig, openedPullRequestBody, delivery); len(copies) != 1 || bodyState(copies[0]) != "whole" {
				t.Errorf("control: after the retry under the hub's limit the stream holds %d body copies, want 1 with the body whole", len(copies))
			}
		})
	}
}

// The line "github body copy omitted" of a retry whose body copy repeats the marker the stream
// holds names that marker's delivery, event and body size, the attempt that stored the delivery,
// and not the retry's: GitHub's retry here carries other bytes under the same delivery id. The
// control is the two requests' sizes, which differ, and the marker the stream holds, which names
// the first.
//
//nolint:paralleltest // captureLog changes the process-wide logger.
func TestABodyCopyOmissionNamesTheMarkerTheStreamHolds(t *testing.T) {
	logged := captureLog(t)
	rig := newCILaneRig(t, nil)
	budget := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	first := githubFixtureBody(t, "recorded/pull_request-opened.json")
	retried := bodyVariant(t, first, func(decoded map[string]any) {
		decoded["padding"] = strings.Repeat("p", 1000)
	})
	if len(first) == len(retried) {
		t.Fatalf("control: the first attempt and the retry both carry %d bytes", len(first))
	}
	production := ghrename.Publishing(rig.client, ghrename.Renames{}, logging.New("test"))
	serve := func(publisher Publisher, delivery string, body []byte) *httptest.ResponseRecorder {
		return serveSigned(GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, budget, WithBodies(true)), "pull_request", delivery, body, "", "")
	}
	delivery := uuid.NewString()
	marking := &refusingBodyCopy{Publisher: loweredPayload{Publisher: production, max: contracts.GithubBodyHeadroom + 1}}
	if rec := serve(marking, delivery, first); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("the first attempt, its body as the marker and its body copy refused: HTTP %d %q, want 503", rec.Code, rec.Body.String())
	}
	own := storedOn(t, rig, openedPullRequestSubject, delivery)
	if len(own) != 1 || bodyState(own[0]) != "marker" || own[0].GithubBodyOmitted.BodyBytes != int64(len(first)) {
		t.Fatalf("control: the stream holds %d envelopes on %s, want 1 with the marker of %d body bytes", len(own), openedPullRequestSubject, len(first))
	}

	logged.Reset()
	if rec := serve(production, delivery, retried); rec.Code != http.StatusOK {
		t.Fatalf("GitHub's retry: HTTP %d %q, want 200", rec.Code, rec.Body.String())
	}
	if copies := storedOn(t, rig, openedPullRequestBody, delivery); len(copies) != 1 || bodyState(copies[0]) != "marker" {
		t.Fatalf("the stream holds %d body copies, want 1 with the marker", len(copies))
	}
	want := fmt.Sprintf("github body copy omitted delivery=%q event=pull_request topic=%s body_bytes=%d ", delivery, openedPullRequestBody, len(first))
	if lines := linesStarting(logged.String(), "github body copy omitted "); len(lines) != 1 || !strings.HasPrefix(lines[0], want) {
		t.Errorf("the retry logged %q; want one line that starts %q (the retry's body is %d bytes)", lines, want, len(retried))
	}
}

// deadlineObserver is a merge-state observer that honours its context, as the listener's does (a
// branch push's scan reads the stream under it): a call whose context has ended fails with the
// context's error. Where hold is set, a call waits until only hold of its context's time is left.
// live counts the calls made while the context lasted.
type deadlineObserver struct {
	hold        time.Duration
	calls, live int
}

func (o *deadlineObserver) Observe(ctx context.Context, _ string, _ map[string]any) error {
	o.calls++
	if deadline, ok := ctx.Deadline(); ok && o.hold > 0 {
		select {
		case <-time.After(time.Until(deadline) - o.hold):
		case <-ctx.Done():
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	o.live++
	return nil
}

// serveWithin serves a signed pull_request delivery whose request context ends after left, which
// then is the handler's work deadline.
func serveWithin(handler http.Handler, delivery string, body []byte, left time.Duration) *httptest.ResponseRecorder {
	ctx, cancel := context.WithTimeout(context.Background(), left)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-GitHub-Event", "pull_request")
	req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// A body copy left out for its size is the delivery's optional step: it runs after the required
// work, the merge-state observer included, with only the time that work left, so a slow read of
// whether the stream holds the copy cannot fail the delivery. Each retry has 2 s left on its
// request; the stream holds the delivery's envelope with its body and no copy, and the retry goes
// through a hub that refuses the copy as too large, with its body whole and as the marker. In the
// first row the stream read stalls until its deadline. In the last the observer holds until 100 ms
// are left, less than the handler keeps for its answer, so the read is skipped. Both answer 200,
// with the observer told while its context lasted, and log the omission once. The controls are the
// same retry with a read that answers at once, and a retry whose copy write fails for a cause
// other than its size, which still fails the delivery before the observer is told.
//
//nolint:paralleltest // captureLog changes the process-wide logger.
func TestASlowBodyCopyReadSpendsNoneOfTheDeliverysTime(t *testing.T) {
	logged := captureLog(t)
	url := testnats.URL(t)
	rig := newCILaneRigOn(t, url, nil)
	budget := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	body := bodyVariant(t, githubFixtureBody(t, "recorded/pull_request-opened.json"), func(decoded map[string]any) {
		decoded["pull_request"].(map[string]any)["body"] = strings.Repeat("A description long enough that its body copy outgrows the marker. ", 256)
	})
	production := ghrename.Publishing(rig.client, ghrename.Renames{}, logging.New("test"))
	for _, row := range []struct {
		name                             string
		stall, refuseCopy                bool
		hold                             time.Duration
		status, live, lookups, omissions int
	}{
		{"the stream read stalls until its deadline", true, false, 0, http.StatusOK, 1, 1, 1},
		{"control: the stream read answers at once", false, false, 0, http.StatusOK, 1, 1, 1},
		{"control: the copy write fails for another cause than its size", true, true, 0, http.StatusServiceUnavailable, 0, 0, 0},
		{"the observer leaves less time than the answer keeps", true, false, 100 * time.Millisecond, http.StatusOK, 1, 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			delivery := uuid.NewString()
			first := GitHubHandler("s", "@legion", "", &refusingBodyCopy{Publisher: production}, &mockRecorder{}, budget, WithBodies(true))
			if rec := serveSigned(first, "pull_request", delivery, body, "", ""); rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("the first attempt, its body copy refused: HTTP %d %q, want 503", rec.Code, rec.Body.String())
			}
			own := storedOn(t, rig, openedPullRequestSubject, delivery)
			if len(own) != 1 || bodyState(own[0]) != "whole" {
				t.Fatalf("after the first attempt the stream holds %d envelopes on %s, want 1 with the body whole", len(own), openedPullRequestSubject)
			}
			lookup := &refusedCopyHub{Publisher: production, stall: row.stall}
			var publisher Publisher = lookup
			if row.refuseCopy {
				publisher = &refusingBodyCopy{Publisher: lookup}
			}
			observer := &deadlineObserver{hold: row.hold}

			logged.Reset()
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, budget, WithBodies(true), WithMergeState(observer))
			if rec := serveWithin(handler, delivery, body, 2*time.Second); rec.Code != row.status {
				t.Errorf("GitHub's retry with 2 s left: HTTP %d %q, want %d", rec.Code, rec.Body.String(), row.status)
			}
			if observer.live != row.live {
				t.Errorf("the merge-state observer was told %d times while its context lasted, of %d calls; want %d", observer.live, observer.calls, row.live)
			}
			if lookup.lookups != row.lookups {
				t.Errorf("the retry read the stream for the body copy %d times, want %d", lookup.lookups, row.lookups)
			}
			if omitted := linesStarting(logged.String(), "github body copy omitted "); len(omitted) != row.omissions {
				t.Errorf("the retry logged %d github body copy omitted lines, want %d:\n%s", len(omitted), row.omissions, logged.String())
			}
			if copies := storedOn(t, rig, openedPullRequestBody, delivery); len(copies) != 0 {
				t.Errorf("the stream holds %d body copies, want none", len(copies))
			}
		})
	}
}
