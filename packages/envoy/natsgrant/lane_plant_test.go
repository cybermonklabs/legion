package natsgrant_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/laneaccept"
	"github.com/sjawhar/envoy/natsgrant"
)

// laneHub is a NATS server that admits its users by their real grants: the notification stream's
// owner (every subject), the webhook listener (natsgrant.WebhookListener), the only user that
// publishes GitHub's lane, Dispatch (natsgrant.Dispatch), the only user that publishes Dispatch's
// lane, and a host (natsgrant.Host), a user that publishes neither lane but may publish every agent
// subject, which the same stream stores under one duplicate window. The webhook listener's and
// Dispatch's clients count each republish on republished.
type laneHub struct {
	js                natsgo.JetStreamContext
	webhook, dispatch *bus.Client
	host              *natsgo.Conn
	registry          *metrics.Registry
}

func startLaneHub(t *testing.T) *laneHub {
	t.Helper()
	ownerSeed, ownerPublic := testnats.User(t)
	webhookSeed, webhookPublic := testnats.User(t)
	dispatchSeed, dispatchPublic := testnats.User(t)
	hostSeed, hostPublic := testnats.User(t)
	_, url := testnats.StartNkeyUsers(t,
		testnats.NkeyUser{Public: ownerPublic},
		testnats.NkeyUser{Public: webhookPublic, Permissions: laneGrant(natsgrant.WebhookListener("hook-a"))},
		testnats.NkeyUser{Public: dispatchPublic, Permissions: laneGrant(natsgrant.Dispatch("dispatch-a"))},
		testnats.NkeyUser{Public: hostPublic, Permissions: laneGrant(natsgrant.Host("box-c"))},
	)
	owner, err := bus.ConnectOwningStream([]string{url}, bustest.Answered(t, bus.WithReplicas(1), bus.WithName(t.Name()+"-owner"),
		bus.WithEnvironment(testnats.SeedOnly(ownerSeed)))...)
	if err != nil {
		t.Fatalf("start the stream's owner: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, owner) })
	registry := metrics.New()
	republished := bus.NewLaneRepublishCounter(registry)
	host, err := testnats.ConnectSeed(t, url, hostSeed)
	if err != nil {
		t.Fatalf("connect as the host: %v", err)
	}
	h := &laneHub{
		js:       owner.JS(),
		webhook:  bustest.Client(t, url, bus.WithEnvironment(testnats.SeedOnly(webhookSeed)), bus.WithName(t.Name()+"-webhook")),
		dispatch: bustest.Client(t, url, bus.WithEnvironment(testnats.SeedOnly(dispatchSeed)), bus.WithName(t.Name()+"-dispatch")),
		host:     host,
		registry: registry,
	}
	h.webhook.CountLaneRepublishes(republished)
	h.dispatch.CountLaneRepublishes(republished)
	return h
}

// laneGrant is grant as the permissions of a user of a server's configuration, deny lists
// included, as the auth service answers it.
func laneGrant(grant natsgrant.Permissions) string {
	quote := func(subjects []string) string {
		quoted := make([]string, len(subjects))
		for i, subject := range subjects {
			quoted[i] = strconv.Quote(subject)
		}
		return strings.Join(quoted, ", ")
	}
	rules := func(allow, deny []string) string {
		if len(deny) == 0 {
			return fmt.Sprintf("{ allow: [%s] }", quote(allow))
		}
		return fmt.Sprintf("{ allow: [%s], deny: [%s] }", quote(allow), quote(deny))
	}
	return fmt.Sprintf("{ publish: %s, subscribe: %s }", rules(grant.Publish, grant.PublishDeny), rules(grant.Subscribe, grant.SubscribeDeny))
}

// plant has the host publish a message of its own on an agent subject under Nats-Msg-Id id, the id
// a lane's publisher will publish a genuine message under, and returns the sequence the stream
// stored it at.
func (h *laneHub) plant(t *testing.T, subject, id string) uint64 {
	t.Helper()
	msg := natsgo.NewMsg(subject)
	msg.Header.Set(natsgo.MsgIdHdr, id)
	msg.Data = []byte(`{"event_id":"planted","topic":"` + subject + `","payload":"planted"}`)
	if err := h.host.PublishMsg(msg); err != nil {
		t.Fatalf("plant %s on %s: %v", id, subject, err)
	}
	if err := h.host.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the plant: %v", err)
	}
	stored, err := h.js.GetLastMsg(bus.Stream, subject)
	if err != nil {
		t.Fatalf("the stream holds no plant on %s: %v", subject, err)
	}
	if got := stored.Header.Get(natsgo.MsgIdHdr); got != id {
		t.Fatalf("the plant on %s is stored under %q, want %q", subject, got, id)
	}
	return stored.Sequence
}

// copies is every message the stream holds on subject, in stream order.
func (h *laneHub) copies(t *testing.T, subject string) []*natsgo.RawStreamMsg {
	t.Helper()
	info, err := h.js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	var held []*natsgo.RawStreamMsg
	for seq := info.State.FirstSeq; seq != 0 && seq <= info.State.LastSeq && uint64(len(held)) < info.State.Subjects[subject]; seq++ {
		msg, err := h.js.GetMsg(bus.Stream, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatalf("read sequence %d: %v", seq, err)
		}
		if msg.Subject == subject {
			held = append(held, msg)
		}
	}
	return held
}

// republished is the count of the republishes of lane the two clients made.
func (h *laneHub) republished(lane string) string {
	for line := range strings.Lines(string(h.registry.Text(bus.LaneRepublishMetric))) {
		if strings.Contains(line, `lane="`+lane+`"`) {
			return strings.TrimSpace(line[strings.LastIndexByte(line, ' ')+1:])
		}
	}
	return "0"
}

// githubPush is a push delivery as the webhook listener's route builds it, under GitHub's delivery
// id guid.
func githubPush(t *testing.T, guid string) contracts.Envelope {
	t.Helper()
	var body map[string]any
	push := `{"ref":"refs/heads/main","after":"` + strings.Repeat("a", 40) + `","repository":{"name":"octo-repo","owner":{"login":"octo-org"},"full_name":"octo-org/octo-repo"}}`
	if err := json.Unmarshal([]byte(push), &body); err != nil {
		t.Fatal(err)
	}
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "push", Delivery: guid, Body: body, EventID: "event-" + guid, TraceID: "trace-" + guid,
	}, "@legion")
	if len(items) != 1 || !strings.HasPrefix(items[0].Topic, contracts.GithubTopicPrefix) {
		t.Fatalf("a push makes %d envelopes (%+v), want one on GitHub's lane", len(items), items)
	}
	return items[0]
}

// dispatchComment is an issue event as Dispatch's outbox publishes it on Dispatch's lane.
func dispatchComment(eventID int) contracts.Envelope {
	key := "dispatch-" + strconv.Itoa(eventID)
	return contracts.Envelope{
		EventID: key, Source: "dispatch", SourceEventID: strconv.Itoa(eventID), DedupeKey: key,
		Topic:    bus.DispatchTopicPrefix + "issue.OCTO.OCTO-7.comment.created",
		IssuedAt: 1, PayloadSummary: "comment created", Payload: `{"id":` + strconv.Itoa(eventID) + `,"type":"comment.created"}`, TraceID: "trace-" + key,
	}
}

// requireTakenAt checks that the one copy the stream holds on item's topic is item, under id, and
// that a reader of the lane takes it.
func requireTakenAt(t *testing.T, h *laneHub, item contracts.Envelope, id string) {
	t.Helper()
	held := h.copies(t, item.Topic)
	if len(held) != 1 {
		t.Fatalf("the stream holds %d copies on %s, want the genuine publish once", len(held), item.Topic)
	}
	if got := held[0].Header.Get(natsgo.MsgIdHdr); got != id {
		t.Fatalf("the copy on %s is stored under %q, want %q", item.Topic, got, id)
	}
	stored, reason := laneaccept.Notification(held[0].Subject, held[0].Header, held[0].Data)
	if reason != laneaccept.OK || stored.Payload != item.Payload || stored.DedupeKey != item.DedupeKey {
		t.Fatalf("a reader of the lane judges the copy %q (payload %q), want ok and the publisher's envelope", reason, stored.Payload)
	}
}

// The id a reader of a lane holds a copy to (laneaccept.MsgID) is the one each lane's real publisher
// stores its message under, through its own path and grant: the webhook listener's route publish
// (bus.Client.PublishEachWithin) of a GitHub delivery, under the delivery's key and its topic, and
// Dispatch's outbox window (bus.Client.WindowUntil) of an issue event, under its key and its topic.
func TestMsgIDIsWhatThePublisherSends(t *testing.T) {
	t.Parallel()
	h := startLaneHub(t)
	delivery := githubPush(t, "8c2f5a0d-3b1e-4f7a-9d6c-1e2b3c4d5e6f")
	if err := h.webhook.PublishEachWithin(testnats.Context(t), delivery, nil); err != nil {
		t.Fatalf("publish the delivery: %v", err)
	}
	event := dispatchComment(44)
	if err := <-h.dispatch.WindowUntil(nil).PublishAsync(event); err != nil {
		t.Fatalf("publish the event: %v", err)
	}
	for _, row := range []struct {
		item contracts.Envelope
		want string
	}{
		{delivery, "github.8c2f5a0d-3b1e-4f7a-9d6c-1e2b3c4d5e6f:" + delivery.Topic},
		{event, "dispatch-44:" + event.Topic},
	} {
		if got := laneaccept.MsgID(row.item); got != row.want {
			t.Errorf("MsgID of %s = %q, want %q", row.item.Topic, got, row.want)
		}
		requireTakenAt(t, h, row.item, row.want)
	}
}

// A host that plants GitHub's message id for a delivery on an agent subject, which the stream
// stores under its one duplicate window, does not make the webhook listener's publish of that
// delivery a duplicate the stream drops: the listener reads the copy the stream answered with,
// finds it is not its own, and publishes the delivery again under the republish id, which a reader
// of the lane takes.
func TestAPlantUnderAnAgentSubjectDoesNotSuppressAGitHubLanePublish(t *testing.T) {
	t.Parallel()
	h := startLaneHub(t)
	item := githubPush(t, "6fa459ea-ee8a-4ca4-894e-db77e160355e")
	id := laneaccept.MsgID(item)
	planted := h.plant(t, contracts.AgentTopicPrefix+"ses_planter", id)

	var duplicate bool
	if err := h.webhook.PublishEachWithin(testnats.Context(t), item, func(_ string, dup, _ bool) { duplicate = dup }); err != nil {
		t.Fatalf("publish the delivery after the plant: %v", err)
	}
	if duplicate {
		t.Fatal("the publish after the plant was answered as a duplicate: the stream holds the planted copy in place of the delivery")
	}
	requireTakenAt(t, h, item, laneaccept.RepublishMsgID(id, planted))
	if got := h.republished("github"); got != "1" {
		t.Fatalf("republishes of GitHub's lane counted %s, want 1", got)
	}
}

// The same for Dispatch's lane, which Dispatch's outbox publishes through a window
// (bus.Client.WindowUntil), under the id of the event's key and topic.
func TestAPlantDoesNotSuppressADispatchLanePublish(t *testing.T) {
	t.Parallel()
	h := startLaneHub(t)
	item := dispatchComment(41)
	id := laneaccept.MsgID(item)
	planted := h.plant(t, contracts.AgentTopicPrefix+"ses_planter", id)

	if err := <-h.dispatch.WindowUntil(nil).PublishAsync(item); err != nil {
		t.Fatalf("publish the event after the plant: %v", err)
	}
	requireTakenAt(t, h, item, laneaccept.RepublishMsgID(id, planted))
	if got := h.republished("dispatch"); got != "1" {
		t.Fatalf("republishes of Dispatch's lane counted %s, want 1", got)
	}
}

// A publisher's own retry of a publish the stream stored, whose acknowledgement it never read, is
// answered as a duplicate of its own copy: it is not published again, on either path.
func TestAPublishersOwnRetryIsNotRepublished(t *testing.T) {
	t.Parallel()
	h := startLaneHub(t)
	delivery := githubPush(t, "0b8b2e3c-8f7d-4c43-9d0d-6f7d3b6d2a11")
	for attempt := range 2 {
		var duplicate bool
		if err := h.webhook.PublishEachWithin(testnats.Context(t), delivery, func(_ string, dup, _ bool) { duplicate = dup }); err != nil {
			t.Fatalf("publish %d of the delivery: %v", attempt, err)
		}
		if duplicate != (attempt == 1) {
			t.Fatalf("publish %d of the delivery answered duplicate %v, want %v", attempt, duplicate, attempt == 1)
		}
	}
	requireTakenAt(t, h, delivery, laneaccept.MsgID(delivery))

	event := dispatchComment(42)
	for attempt := range 2 {
		if err := <-h.dispatch.WindowUntil(nil).PublishAsync(event); err != nil {
			t.Fatalf("publish %d of the event: %v", attempt, err)
		}
	}
	requireTakenAt(t, h, event, laneaccept.MsgID(event))
	if github, dispatch := h.republished("github"), h.republished("dispatch"); github != "0" || dispatch != "0" {
		t.Fatalf("republishes counted github %s, dispatch %s, want none", github, dispatch)
	}
}

// A planter that also plants each republish id ahead of the publisher stops the publish after its
// third republish: the publish fails (ErrPlantedDuplicate), so its caller retries it rather than
// treat it as stored.
func TestAPublishWhoseThreeRepublishesArePlantedFails(t *testing.T) {
	t.Parallel()
	h := startLaneHub(t)
	for _, row := range []struct {
		name    string
		item    contracts.Envelope
		publish func(contracts.Envelope) error
	}{
		{"GitHub's lane", githubPush(t, "1d3c6f0e-6b8a-4c6e-a4f1-2b7d9e0c5a33"), func(item contracts.Envelope) error {
			return h.webhook.PublishEachWithin(testnats.Context(t), item, nil)
		}},
		{"Dispatch's lane", dispatchComment(43), func(item contracts.Envelope) error {
			return <-h.dispatch.WindowUntil(nil).PublishAsync(item)
		}},
	} {
		id := laneaccept.MsgID(row.item)
		seq := h.plant(t, contracts.AgentTopicPrefix+"ses_planter", id)
		for range 3 {
			seq = h.plant(t, contracts.AgentTopicPrefix+"ses_planter", laneaccept.RepublishMsgID(id, seq))
		}
		if err := row.publish(row.item); !errors.Is(err, bus.ErrPlantedDuplicate) {
			t.Fatalf("%s: a publish whose republishes were all planted = %v, want ErrPlantedDuplicate", row.name, err)
		}
		if held := h.copies(t, row.item.Topic); len(held) != 0 {
			t.Fatalf("%s: the stream holds %d copies on %s, want none", row.name, len(held), row.item.Topic)
		}
	}
}
