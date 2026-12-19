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

// ownCopy is the copy at sequence 7 that the route's own earlier publish of a completed
// workflow_job under delivery stores, changed by change: the route's envelope of that body, with
// an event id, a trace id and a time of its own, on the envelope's topic under the delivery's GUID.
func ownCopy(t *testing.T, body []byte, delivery string, change func(stored *bus.StoredMessage, item *contracts.Envelope)) bus.StoredMessage {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	item := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: contracts.GithubWorkflowJob, Delivery: delivery, Body: payload,
		EventID: "earlier-event", TraceID: "earlier-trace"}, body)
	stored := bus.StoredMessage{Sequence: 7, Subject: item.Topic, MsgID: delivery, Header: nats.Header{nats.MsgIdHdr: []string{delivery}}}
	if change != nil {
		change(&stored, &item)
	}
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	stored.Data = data
	return stored
}

// postScripted posts body as a completed workflow_job under delivery to a GitHub route whose CI
// lane is lane, requires a 200, and returns the lane's counter.
func postScripted(t *testing.T, lane *scriptedLane, delivery string, body []byte) *metrics.Registry {
	t.Helper()
	registry := metrics.New()
	handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, NewBodyBudget(DefaultBodyBudget, nil),
		WithCILane(lane, registry.NewCounter(ciLaneCounter, "test")))
	if rec := postToLane(t, handler, contracts.GithubWorkflowJob, delivery, body); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	return registry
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
		copy        func(delivery string) bus.StoredMessage
		result      string
		republished []uint64
	}{
		{"a copy planted while the connection was down", func(delivery string) bus.StoredMessage {
			return bus.StoredMessage{Sequence: 7, Subject: "notifications.ci.octo-org.octo-repo.workflow_job", Data: []byte("plant"), MsgID: delivery,
				Header: nats.Header{nats.MsgIdHdr: []string{delivery}}}
		}, ciLaneRepublished, []uint64{7}},
		{"the copy the first send stored", func(delivery string) bus.StoredMessage {
			return ownCopy(t, body, delivery, nil)
		}, ciLaneStored, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			delivery := uuid.NewString()
			lane := &scriptedLane{acks: []bus.StoredAck{{Sequence: 7, Duplicate: true, Resent: true}, {Sequence: 8}},
				copies: map[uint64]bus.StoredMessage{7: row.copy(delivery)}}
			registry := postScripted(t, lane, delivery, body)
			if lane.reads != 1 || !slices.Equal(lane.republished, row.republished) {
				t.Errorf("the route read %d copies and republished over %v, want 1 read and %v", lane.reads, lane.republished, row.republished)
			}
			if got := ciLaneRegistryCount(registry, contracts.GithubWorkflowJob, "completed", row.result); got != 1 {
				t.Errorf("counted %d %s, want 1:\n%s", got, row.result, registry.Text(ciLaneCounter))
			}
		})
	}
}

// A copy is the route's own only where it is the route's envelope of the delivery under the GUID,
// on the envelope's topic, with no direct-get header. Each row changes one thing of the route's
// own copy, which every other check passes: a direct-get header, as a direct get's copy carries
// (Nats-Stream); another subject, as a pull delivery's copy keeps the pulled message's own; and
// another dedupe key, under which a reader would file the fact. Each is republished; the control,
// the copy unchanged, is counted duplicate. Mutants: the header check removed, the subject check
// removed, the comparison of the fields beside the payload removed (each fails its row).
func TestACopyOfTheRoutesEnvelopeIsItsOwnOnlyWhereNothingElseDiffers(t *testing.T) {
	t.Parallel()
	body := recordedJob(t, "completed")
	for _, row := range []struct {
		name        string
		change      func(stored *bus.StoredMessage, item *contracts.Envelope)
		result      string
		republished []uint64
	}{
		{"a direct-get header", func(stored *bus.StoredMessage, _ *contracts.Envelope) {
			stored.Header.Set(nats.JSStream, "KV_envoy_interests")
		}, ciLaneRepublished, []uint64{7}},
		{"another subject", func(stored *bus.StoredMessage, _ *contracts.Envelope) {
			stored.Subject = contracts.AgentTopicPrefix + "ses_plant"
		}, ciLaneRepublished, []uint64{7}},
		{"another dedupe key", func(_ *bus.StoredMessage, item *contracts.Envelope) {
			item.DedupeKey = "github.0f8fad5b-d9cb-469f-a165-70867728950e"
		}, ciLaneRepublished, []uint64{7}},
		{"the control: the route's own copy", nil, ciLaneDuplicate, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			delivery := uuid.NewString()
			lane := &scriptedLane{acks: []bus.StoredAck{{Sequence: 7, Duplicate: true}, {Sequence: 8}},
				copies: map[uint64]bus.StoredMessage{7: ownCopy(t, body, delivery, row.change)}}
			registry := postScripted(t, lane, delivery, body)
			if lane.reads != 1 || !slices.Equal(lane.republished, row.republished) {
				t.Errorf("the route read %d copies and republished over %v, want 1 read and %v", lane.reads, lane.republished, row.republished)
			}
			if got := ciLaneRegistryCount(registry, contracts.GithubWorkflowJob, "completed", row.result); got != 1 {
				t.Errorf("counted %d %s, want 1:\n%s", got, row.result, registry.Text(ciLaneCounter))
			}
		})
	}
}
