package webhook

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
)

// scriptedLane answers each publish and republish in turn with the next of acks, records the
// planted sequence each republish names, and answers a read of the copy at a sequence with
// copies[seq], or nats.ErrMsgNotFound where it holds none, counting the reads.
type scriptedLane struct {
	acks        []bus.StoredAck
	copies      map[uint64]bus.StoredMessage
	republished []uint64
	reads       int
}

func (l *scriptedLane) next() bus.StoredAck {
	ack := l.acks[0]
	l.acks = l.acks[1:]
	return ack
}

func (l *scriptedLane) PublishCI(context.Context, contracts.Envelope) (bus.StoredAck, error) {
	return l.next(), nil
}

func (l *scriptedLane) RepublishCI(_ context.Context, _ contracts.Envelope, planted uint64) (bus.StoredAck, error) {
	l.republished = append(l.republished, planted)
	return l.next(), nil
}

func (l *scriptedLane) StoredCI(_ context.Context, seq uint64) (bus.StoredMessage, error) {
	l.reads++
	stored, held := l.copies[seq]
	if !held {
		return bus.StoredMessage{}, nats.ErrMsgNotFound
	}
	return stored, nil
}

// A duplicate acknowledgement that answers the bus's resend after the connection's loss took the
// first send's answer (Resent) is checked as every other: the route reads the copy it names. A copy
// a user planted under the delivery's GUID while the connection was down is not the route's own, so
// the envelope is published again under its republish id, answered 200 and counted republished. The
// control: the copy the first send stored is the route's own, counted stored, with no republish.
// Mutant: a Resent duplicate taken as the route's own unread (the first row reads nothing,
// republishes nothing and counts stored).
func TestAResentDuplicateIsCheckedAsEveryOther(t *testing.T) {
	t.Parallel()
	body := recordedJob(t, "completed")
	for _, row := range []struct {
		name        string
		copy        func(delivery string, item contracts.Envelope) bus.StoredMessage
		acks        []bus.StoredAck
		result      string
		republished []uint64
	}{
		{"a copy planted while the connection was down", func(delivery string, item contracts.Envelope) bus.StoredMessage {
			return bus.StoredMessage{Sequence: 7, Subject: item.Topic, Data: []byte("plant"), MsgID: delivery,
				Header: nats.Header{nats.MsgIdHdr: []string{delivery}}}
		}, []bus.StoredAck{{Sequence: 7, Duplicate: true, Resent: true}, {Sequence: 8}}, ciLaneRepublished, []uint64{7}},
		{"the copy the first send stored", func(delivery string, item contracts.Envelope) bus.StoredMessage {
			own, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			return bus.StoredMessage{Sequence: 7, Subject: item.Topic, Data: own, MsgID: delivery,
				Header: nats.Header{nats.MsgIdHdr: []string{delivery}}}
		}, []bus.StoredAck{{Sequence: 7, Duplicate: true, Resent: true}}, ciLaneStored, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			delivery := uuid.NewString()
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatal(err)
			}
			item := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: contracts.GithubWorkflowJob, Delivery: delivery, Body: payload}, body)
			lane := &scriptedLane{acks: row.acks, copies: map[uint64]bus.StoredMessage{7: row.copy(delivery, item)}}
			registry := metrics.New()
			handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, NewBodyBudget(DefaultBodyBudget, nil),
				WithCILane(lane, registry.NewCounter(ciLaneCounter, "test")))
			if rec := postToLane(t, handler, contracts.GithubWorkflowJob, delivery, body); rec.Code != http.StatusOK {
				t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
			}
			if lane.reads != 1 || !slices.Equal(lane.republished, row.republished) {
				t.Errorf("the route read %d copies and republished over %v, want 1 read and %v", lane.reads, lane.republished, row.republished)
			}
			if got := ciLaneRegistryCount(registry, contracts.GithubWorkflowJob, "completed", row.result); got != 1 {
				t.Errorf("counted %d %s, want 1:\n%s", got, row.result, registry.Text(ciLaneCounter))
			}
		})
	}
}
