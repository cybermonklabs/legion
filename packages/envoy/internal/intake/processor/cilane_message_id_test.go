//go:build unix

package processor_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/pending"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The CI stream keys a publication on its delivery alone, whether the GitHub durable or a pending
// copy publishes it. Each assertion reads real JetStream storage after the production publisher
// returned; GUIDs an HTTP header cannot carry enter through delivery.Message instead.
func TestTheCILaneMessageIdIsItsDedupeKey(t *testing.T) {
	t.Parallel()
	requireID := func(t *testing.T, msg *natsgo.RawStreamMsg, guid string, token bool) string {
		t.Helper()
		want := "github." + guid
		if token {
			want = "github:token:" + bus.SenderToken(guid)
			require.Len(t, want, 45)
		}
		id := msg.Header.Get(natsgo.MsgIdHdr)
		require.Len(t, id, len(want), "the CI message id must not carry the topic")
		require.Equal(t, want, id)
		require.Equal(t, bus.CIEventsStream, msg.Header.Get(natsgo.ExpectedStreamHdr))
		var item contracts.Envelope
		require.NoError(t, json.Unmarshal(msg.Data, &item))
		require.Equal(t, "github", item.Source)
		require.Equal(t, guid, item.SourceEventID, "the stored envelope must keep the raw GUID")
		require.Equal(t, "github."+guid, item.DedupeKey, "the stored envelope must keep the raw dedupe key")
		return id
	}
	store := func(t *testing.T, rig *proctest.Rig, guid string) {
		t.Helper()
		d := intaketest.Delivery(delivery.GitHub, guid, ciCaseBody(t, ciCases[0]))
		d.Hook, d.Event = intaketest.FirstAppHookID, ciCases[0].event
		storeAttempt(t, rig, d)
		awaitAcknowledged(t, rig)
	}

	t.Run("live durable and pending copy", func(t *testing.T) {
		rig := stateRig(t)
		at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
		first := ciCaseDelivery(t, "workflow_job-queued", ciGUID(40), nil)
		require.Len(t, first.id, 36)
		requireStored(t, send(t, at, first), "the first delivery")
		stored, err := rig.JS.GetLastMsg(bus.IntakeDeliveriesStream, delivery.Filter(delivery.GitHub))
		require.NoError(t, err)
		d, err := delivery.Read(testwait.Context(t), &natsgo.Msg{Subject: stored.Subject, Header: stored.Header, Data: stored.Data}, nil)
		require.NoError(t, err)
		require.Equal(t, first.id, d.SenderID)
		acks := make(chan bus.StoredAck, 3)
		p := rig.StartProcessor(t, proctest.ProcessorSetup{CIPublisher: func(under pending.Publisher) pending.Publisher {
			return ciPublisherFunc(func(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error) {
				ack, err := under.PublishCIObservation(ctx, item)
				if err == nil {
					acks <- ack
				}
				return ack, err
			})
		}})
		awaitAcknowledged(t, rig)
		live := testwait.Receive(t, "the live durable's CI acknowledgement", acks)
		require.False(t, live.Duplicate)
		require.NotZero(t, live.Sequence)
		storeCopy(t, rig.JS, d, "message-id-copy", "")
		awaitCopies(t, rig, 0)
		awaitCount(t, p.Metrics, pending.PublishedMetric, nil, 2)
		require.Len(t, rig.CIPublished(t), 1, "the live durable and pending copy must store one CI message for one delivery")
		copied := testwait.Receive(t, "the pending copy's CI acknowledgement", acks)
		require.True(t, copied.Duplicate)
		require.Equal(t, live.Sequence, copied.Sequence)

		second := ciCaseDelivery(t, "workflow_job-queued", ciGUID(41), nil)
		sendAndAwait(t, rig, at, second)
		awaitCopies(t, rig, 0)
		awaitCount(t, p.Metrics, pending.PublishedMetric, nil, 3)
		require.Len(t, rig.CIPublished(t), 2, "two different GUIDs must store two CI messages")
		another := testwait.Receive(t, "the second GUID's CI acknowledgement", acks)
		require.False(t, another.Duplicate)
		require.NotEqual(t, live.Sequence, another.Sequence)
		for _, guid := range []string{first.id, second.id} {
			messages := ciMessagesOf(t, rig, guid)
			require.Len(t, messages, 1)
			require.Len(t, requireID(t, messages[0], guid, false), 43, "a 36-byte GUID must have a 43-byte CI message id")
		}
	})

	for _, row := range []struct {
		name, raw, normalized string
	}{
		{"trailing space", ciGUID(42) + " ", ciGUID(42)},
		{"leading space", " " + ciGUID(43), ciGUID(43)},
		{"trailing tab", ciGUID(44) + "\t", ciGUID(44)},
		{"line feed", "ci\nmessage-id", "ci message-id"},
		{"carriage return", "ci\rmessage-id", "ci message-id"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := stateRig(t)
			rig.StartProcessor(t, proctest.ProcessorSetup{})
			store(t, rig, row.normalized)
			messages := rig.CIPublished(t)
			require.Len(t, messages, 1)
			normalizedID := requireID(t, messages[0], row.normalized, false)
			store(t, rig, row.raw)
			messages = rig.CIPublished(t)
			require.Len(t, messages, 2, "normalizing the GUID must not merge two deliveries")
			rawID := requireID(t, messages[1], row.raw, true)
			require.Len(t, rawID, 45)
			require.NotEqual(t, normalizedID, rawID)
		})
	}

	t.Run("oversized GUID", func(t *testing.T) {
		rig := stateRig(t)
		rig.StartProcessor(t, proctest.ProcessorSetup{})
		guid := strings.Repeat("g", 70<<10)
		store(t, rig, guid)
		messages := rig.CIPublished(t)
		require.Len(t, messages, 1)
		require.Len(t, requireID(t, messages[0], guid, true), 45)
	})
}
