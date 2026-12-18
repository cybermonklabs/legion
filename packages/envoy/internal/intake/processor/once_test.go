//go:build unix

package processor_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/webhook"
)

// The listener of main publishes a GitHub delivery, a Slack event whose event_id ends with a space
// and one whose event_id is 300 bytes, each through its own route (webhook.GitHubHandler and
// webhook.SlackHandler over its bus client), and each stored Nats-Msg-Id reads back as that build
// spells its key (listenerKey). Then each goes to intake, and again after the intake stream's
// duplicate window: the processor publishes under the same keys, so the notification stream still
// holds one envelope for each topic (R5).
func TestAnEnvelopeKeyIsTheListenersWhereverItFits(t *testing.T) {
	t.Parallel()
	window := time.Second
	rig := stateRig(t, intaketest.DuplicateWindow(window))
	listener, err := bus.Connect([]string{rig.URL})
	require.NoError(t, err)
	t.Cleanup(listener.Close)
	budget := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	github := httptest.NewServer(webhook.GitHubHandler(intaketest.GitHubSecret, "", "", listener, rig.CI, budget))
	t.Cleanup(github.Close)
	slack := httptest.NewServer(webhook.SlackHandler(intaketest.SlackSecret, listener, budget))
	t.Cleanup(slack.Close)

	d := twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000101")
	trailing := "Ev0TRAILING "
	long := strings.Repeat("L", 299) + "9"
	topic := slackTopic(t)
	var want []string
	for _, each := range d.topics(t) {
		want = append(want, listenerKey(delivery.GitHub, d.id, each))
	}
	want = append(want, listenerKey(delivery.Slack, trailing, topic), listenerKey(delivery.Slack, long, topic))

	requireAnswered(t, http.StatusOK, intaketest.Send(t, intaketest.GitHubRequest(t, github.URL, d.event, d.id, d.body, nil)), "the listener's GitHub route")
	for _, id := range []string{trailing, long} {
		requireAnswered(t, http.StatusOK, intaketest.Send(t, intaketest.SlackRequest(t, slack.URL, slackBody(t, id), time.Now())), "the listener's Slack route")
	}
	requireEachOnce(t, rig, want)

	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	sendAll := func(what string) {
		t.Helper()
		requireStored(t, send(t, at, d), "the GitHub delivery "+what)
		for _, id := range []string{trailing, long} {
			requireStored(t, sendSlack(t, at, slackBody(t, id), time.Now()), "the Slack event "+what)
		}
	}
	sendAll("sent to intake")
	rig.StartProcessor(t, proctest.ProcessorSetup{})
	awaitAcknowledged(t, rig)
	requireEachOnce(t, rig, want)

	afterTheWindow(window)
	sendAll("sent to intake again after the intake stream's window")
	awaitAcknowledged(t, rig)
	requireEachOnce(t, rig, want)
}

// The token key never meets a listener key (R5). Through intake: a Slack event whose event_id ends
// with a space and another whose event_id is the literal token of the first are each stored once,
// under listener keys of their own; of two Slack events whose envelopes' whole encoded header
// blocks under the listener's key are 65,535 and 65,536 bytes, the first is stored once under its
// listener key and the second once under its token key, and an event whose event_id is the
// literal token of the second keeps a listener key of its own beside it; each Nats-Msg-Id is read
// back. Each sent again after the intake stream's duplicate window adds no envelope.
func TestTheTokenKeyNeverMeetsAListenerKey(t *testing.T) {
	t.Parallel()
	window := time.Second
	rig := stateRig(t, intaketest.DuplicateWindow(window))
	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	rig.StartProcessor(t, proctest.ProcessorSetup{})
	topic := slackTopic(t)
	// framing is what nats.go writes around the one header of a webhook envelope's publish: the
	// version line, Nats-Msg-Id's name, its colon and space, its line end, and the blank line that
	// ends the block.
	const framing = len("NATS/1.0\r\n") + len("Nats-Msg-Id") + len(": ") + len("\r\n") + len("\r\n")
	ofBlock := func(block int, fill string) string {
		id := strings.Repeat(fill, block-framing-len(listenerKey(delivery.Slack, "", topic)))
		require.Equal(t, block, framing+len(listenerKey(delivery.Slack, id, topic)))
		return id
	}
	trailing := "Ev0TRAILING "
	fits, past := ofBlock(65535, "f"), ofBlock(65536, "p")
	cases := []struct {
		name, id, key string
	}{
		{"an event_id ending with a space", trailing, listenerKey(delivery.Slack, trailing, topic)},
		{"an event_id that is the literal token of the first", bus.SenderToken(trailing), listenerKey(delivery.Slack, bus.SenderToken(trailing), topic)},
		{"a header block of 65,535 bytes under the listener's key", fits, listenerKey(delivery.Slack, fits, topic)},
		{"a header block of 65,536 bytes under the listener's key", past, tokenKey(delivery.Slack, past, topic)},
		{"an event_id that is the literal token of the one past the bound", bus.SenderToken(past), listenerKey(delivery.Slack, bus.SenderToken(past), topic)},
	}
	var want []string
	for _, c := range cases {
		want = append(want, c.key)
	}
	for _, round := range []string{"first", "again after the intake stream's window"} {
		for _, c := range cases {
			requireStored(t, sendSlack(t, at, slackBody(t, c.id), time.Now()), c.name+", "+round)
		}
		awaitAcknowledged(t, rig)
		got := rig.PublicationIDs(t)
		for _, c := range cases {
			require.Equal(t, 1, got[c.key], "%s, %s: its envelope is stored %d times under %.80q… (%d bytes)", c.name, round, got[c.key], c.key, len(c.key))
		}
		require.Len(t, got, len(want), "%s: the notification stream holds envelopes under other ids", round)
		afterTheWindow(window)
	}
}

// Each GitHub delivery and Slack event sent again 1 hour and 71 hours after the first, each copy
// stored again after the intake stream's duplicate window, publishes no new envelope: each
// envelope's publication id is keyed on the sender's id and the topic, within
// ENVOY_NOTIFICATIONS' 72-hour window, and no copy is counted late (R5). The hours are the
// receiver's received times; the processor runs on the wall clock, so the first copy is 71 hours
// old when it is processed. The row "the record's revision and settled answers" sends a check
// run's delivery the same way to a processor that hosts the fold, and counts the head's settled
// answers and the record's revision in envoy_ci_state. The fold's revisions on ENVOY_CI_REVISIONS
// are not counted: no code publishes them yet (INFRA-3663's change feed owes them).
func TestALateRedeliveryPublishesNoNewEnvelope(t *testing.T) {
	t.Parallel()
	window := time.Second
	first := time.Now().Add(-71 * time.Hour)
	copies := []struct {
		name string
		at   time.Time
	}{
		{"the first copy", first},
		{"a copy 1 hour after the first", first.Add(time.Hour)},
		{"a copy 71 hours after the first", first.Add(71 * time.Hour)},
	}

	t.Run("envelopes", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t, intaketest.DuplicateWindow(window))
		running := rig.StartProcessor(t, proctest.ProcessorSetup{})
		d := twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000201")
		eventID := "Ev0LATEREDELIVERY"
		want := d.publicationIDs(t)
		want = append(want, listenerKey(delivery.Slack, eventID, slackTopic(t)))
		for _, c := range copies {
			at := rig.StartReceiver(t, intaketest.ReceiverSetup{Clock: clocktest.New(c.at)})
			requireStored(t, send(t, at, d), c.name+" of the GitHub delivery")
			requireStored(t, sendSlack(t, at, slackBody(t, eventID), c.at), c.name+" of the Slack event")
			for _, route := range delivery.Routes() {
				require.Equal(t, int64(1), intaketest.Count(at.Metrics, receiver.DeliveriesMetric, map[string]string{"route": string(route), "outcome": "stored"}),
					"%s of the %s route was not stored again", c.name, route)
			}
			awaitAcknowledged(t, rig)
			requireEachOnce(t, rig, want)
			afterTheWindow(window)
		}
		require.Zero(t, intaketest.Count(running.Metrics, processor.LateCopiesMetric, nil), "a copy within 72 hours was counted late")
	})

	t.Run("the record's revision and settled answers", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t, intaketest.DuplicateWindow(window))
		rig.StartProcessor(t, proctest.ProcessorSetup{Fold: true})
		d := githubDelivery{event: ciEvent, id: "a1d2c3e4-0000-4000-8000-000000000202", body: intaketest.GitHubFixture(t, ciFixture)}
		head := ciHead(t, d)
		var settled uint64
		for i, c := range copies {
			requireStored(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{Clock: clocktest.New(c.at)}), d), c.name+" of the check run")
			awaitAcknowledged(t, rig)
			if i == 0 {
				awaitSettlements(t, rig, head, 1)
				settled = awaitRecordSettled(t, rig, head)
			} else {
				require.Equal(t, settled, recordRevision(t, rig, head), "%s changed the head's record", c.name)
			}
			require.Len(t, settlementsOf(t, rig, head), 1, "%s: the head's settled answers", c.name)
			afterTheWindow(window)
		}
	})
}

// A copy the processor takes more than 72 hours after the receiver stored it, past
// ENVOY_NOTIFICATIONS' window for its envelopes' publication ids, publishes its envelopes again
// and is counted by its hook (R5). The notification stream's window stands for its 72 hours: the
// first copy's envelopes are published, and once that window has passed a second copy, taken by a
// processor whose clock is 72 hours and a minute past the copy's received time, publishes each
// envelope a second time and counts the copy under its hook; the first processor counted nothing.
func TestALateCopyIsPublishedAgainAndCounted(t *testing.T) {
	t.Parallel()
	window := time.Second
	rig := stateRig(t, intaketest.DuplicateWindow(window))
	notificationWindow(t, rig, window)
	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	d := twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000301")
	requireStored(t, send(t, at, d), "the first copy")
	prompt := rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "prompt"})
	awaitPublished(t, rig, d.publicationIDs(t))
	awaitAcknowledged(t, rig)
	prompt.Kill(t)
	require.Zero(t, intaketest.Count(prompt.Metrics, processor.LateCopiesMetric, nil), "a copy taken at once was counted late")

	afterTheWindow(window)
	stored := time.Now()
	requireStored(t, send(t, at, d), "the second copy")
	late := rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "late", Clock: clocktest.New(stored.Add(processor.LateCopyAge + time.Minute))})
	awaitAcknowledged(t, rig)
	got := rig.PublicationIDs(t)
	for _, id := range d.publicationIDs(t) {
		require.Equal(t, 2, got[id], "the late copy's envelope %s is stored %d times, want once more", id, got[id])
	}
	hook := delivery.HookLabel(proctest.GitHubHeaders(proctest.FirstApp.Hook)["X-GitHub-Hook-ID"])
	require.Equal(t, int64(1), intaketest.Count(late.Metrics, processor.LateCopiesMetric, map[string]string{"hook": hook}),
		"%s:\n%s", processor.LateCopiesMetric, late.Metrics.Text(processor.LateCopiesMetric))
	t.Run("body-token control receipt", lateBodyTokenReceipt)
}
