package envoyload

// relay_refusal_events.go is side B's relay refusal maker (COUNTERS.md, "Side B's event
// catalogue"): the event relay_refusal has a session's relay refuse count messages the harness
// stores, for the one reason it names, and records each of them, the evidence outside the program
// that envoy_session_delivery_outcomes_total{outcome="refused"} and
// envoy_session_delivery_refusals_total{reason} are compared with. The listener counts both only
// at a relay's first refusal of a message (cmd/listener/delivery_identity.go, refusedLocked), under
// a reason docs/architecture.md lists for the second.
//
// A message the harness stores can cause too_large alone: a message within the server's max
// payload whose frame, the message with the relay's headers, NATS refuses as past it, which the
// relay then acknowledges unsent (cmd/listener/session_relay.go, publishFrame and passTooLarge).
// Every other reason is an edge verdict's, or none, and no harness input causes it
// (RelayRefusalsNotExercised).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
)

// relayRefusalEvent is the event of relay_refusal_events.go, recorded under events.relay_refusal.
const relayRefusalEvent = "relay_refusal"

// relayRefusalTooLarge is the reason envoy_session_delivery_refusals_total counts a message under
// whose frame NATS refused as past the server's max payload (cmd/listener's refusalTooLarge): the
// one reason relay_refusal makes.
const relayRefusalTooLarge = "too_large"

const (
	// relayRefusalFrameMargin is how many bytes below the server's max payload the body of a
	// too_large message ends. The stream stores the body whole, with no header of its own, and the
	// relay's frame of it adds headers longer than this (cmd/listener's publishFrame: Envoy-Subject,
	// which names the session's agent subject, Envoy-Stream-Seq, Envoy-Stream-Id, Envoy-Delivered
	// and Envoy-Stored-At), so the frame is past the max payload and NATS refuses it before it is
	// sent (internal/bus's SessionConsumers.Publish, ErrTooLarge).
	relayRefusalFrameMargin = 64
	// relayRefusalWithin bounds relay_refusal from its first store to its relay's settle of its
	// last message, so its refusals fall well inside one minute window of the comparison.
	relayRefusalWithin = 20 * time.Second
	// relayRefusalFrameBound is how long after its last store relay_refusal reads its session's
	// transcript: a frame its relay sent reaches the session well within it.
	relayRefusalFrameBound = 5 * time.Second
	// relayRefusalPoll is how often relay_refusal reads its session's consumer while it waits for
	// the relay's settle: each read is a JetStream API request of the harness's own user.
	relayRefusalPoll = 250 * time.Millisecond
	// relayRefusalCount is relay_refusal's count where its run file names none.
	relayRefusalCount = 3
)

// relayEdgeVerdict is why no harness input causes a reason of the edge's verdict on a frame: only
// the edge listener judges a frame, of a session it admitted, and the harness places no
// consumer-delivery session there.
const relayEdgeVerdict = "; only an edge listener judges a frame, of a session it admitted " +
	"(cmd/listener/session_relay.go, edgeWithholds, which passes every frame at a listener that serves no edge projects; " +
	"cmd/listener/relay_socket.go, withhold), and no consumer-delivery session of the harness registers with the edge listener, " +
	"whose workload is refusal-only (run rule counters-no-consumer-session-on-the-edge)"

// relayRefusalsNotExercised is each reason of envoy_session_delivery_refusals_total that
// docs/architecture.md lists and no harness input causes, with why.
var relayRefusalsNotExercised = map[string]string{
	"not_in_project": "a GitHub event of a repository that no fresh answer of the session's projects names " +
		"(cmd/listener/edge_repositories.go, relayVerdict)" + relayEdgeVerdict,
	"project_not_held": "a frame of a project the session's token does not list (cmd/listener/edge_frames.go, edgeFrameVerdict)" +
		relayEdgeVerdict,
	"ambiguous_key": "a frame that names a field the edge judges by under more than one key (cmd/listener/edge_frames.go, " +
		"frameKeyWithheld)" + relayEdgeVerdict,
	"prototype_key": "a frame with a top-level __proto__ key (cmd/listener/edge_frames.go, frameKeyWithheld)" + relayEdgeVerdict,
	"dispatch_project_unread": "a Dispatch frame the edge cannot place in a project (cmd/listener/edge_frames.go, " +
		"dispatchFrameWithheld)" + relayEdgeVerdict,
	"answer_unknown": "a GitHub event read while a project of the session has no fresh repository answer " +
		"(cmd/listener/edge_repositories.go, relayVerdict)" + relayEdgeVerdict,
	"other": "a reason outside the list, which no refusal of a relay names: passTooLarge names too_large and the edge's verdicts " +
		"their own reasons (cmd/listener/session_relay.go); only a session's reply that carries the relay socket's withheld mark " +
		"with another reason counts it (cmd/listener/delivery_identity.go, relayAnswerOf), and a stored message makes no reply",
}

// RelayRefusalsNotExercised is each reason of envoy_session_delivery_refusals_total that
// docs/architecture.md lists and no harness input causes, with why: every reason but too_large.
// The comparison carries it beside the refusals relay_refusal made.
func RelayRefusalsNotExercised() map[string]string { return maps.Clone(relayRefusalsNotExercised) }

// RelayRefusal is one message relay_refusal stored for its session's relay to refuse, an entry of
// its record's refused: the session it was stored for, its envelope's event id, its stream
// sequence and when the stream stored it, and whether the session's transcript holds a frame of
// it relayRefusalFrameBound after the event's last store.
type RelayRefusal struct {
	Session   string    `json:"session"`
	EventID   string    `json:"event_id"`
	StreamSeq uint64    `json:"stream_seq"`
	StoredAt  time.Time `json:"stored_at"`
	FrameSeen bool      `json:"frame_seen"`
}

// RelayRefusalStream is the optional extension of Sessions through which relay_refusal stores its
// messages and reads its session's consumer, as the harness's own NATS user: the max payload the
// servers gave its connection, a store of one envelope of a size on a subject, as the stream
// reader recorded it, and MakerStream's read of a session's consumer.
type RelayRefusalStream interface {
	MaxPayload() int64
	PublishSized(ctx context.Context, subject string, size int) (StoredMessage, error)
	SessionConsumer(ctx context.Context, sessionID string) (ConsumerRead, error)
}

var _ RelayRefusalStream = (*workloadSessions)(nil)

func init() {
	RegisterEventMaker(relayRefusalEvent, "event", makeRelayRefusal)
}

// makeRelayRefusal is the maker of relay_refusal. For a reason no harness input causes it starts
// and stores nothing, and records the cause under not_exercised. For too_large, a fresh
// direct-only session that answers every frame done starts at the first of targetReplicas, and
// count messages are stored on its own subject, one after another, each an envelope
// relayRefusalFrameMargin bytes below the server's max payload: the stream stores each, NATS
// refuses each one's frame, and the relay acknowledges it unsent and counts its first refusal under
// too_large. Within relayRefusalWithin of the first store the session consumer's acknowledgement
// floor must pass the last message, the relay's settle of each; relayRefusalFrameBound after the
// last store the session's transcript must hold no frame of any of them, and a frame there fails
// the step, naming its message. The session is then set absent: nothing more is stored for it, and
// the run's delivery accounting (CountStorageToReceipt) counts each message its relay refused as
// intentionally absent rather than lost, so no settle waits for its frame.
func makeRelayRefusal(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	reason := eventString(event.Params, "reason")
	record.Fields["reason"] = reason
	if cause, ok := relayRefusalsNotExercised[reason]; ok {
		record.Fields["not_exercised"] = cause
		return finishEvent(e, record, nil)
	}
	refused := []RelayRefusal{}
	record.Fields["count"], record.Fields["session_id"], record.Fields["listener"] = 0, "", nil
	record.Fields["max_payload"], record.Fields["size"], record.Fields["consumer"] = 0, 0, nil
	record.Fields["frames_read_at"], record.Fields["absent_at"] = nil, nil
	var spec SessionSpec
	defer func() {
		if spec.ID != "" {
			absent := AnswerPolicy{Absent: true}
			if policyErr := e.Sessions.SetAnswerPolicy(spec.ID, absent); policyErr != nil {
				err = errors.Join(err, fmt.Errorf("relay_refusal: set %s absent: %w", spec.ID, policyErr))
			} else {
				e.SessionSpecs[e.specIndex(spec.ID)].Policy = absent
				record.Fields["absent_at"] = e.now()
			}
		}
		record.Fields["refused"] = refused
		record, err = finishEvent(e, record, err)
	}()
	if reason != relayRefusalTooLarge {
		reasons := append([]string{relayRefusalTooLarge}, slices.Sorted(maps.Keys(relayRefusalsNotExercised))...)
		return record, fmt.Errorf("relay_refusal: reason %q is none of envoy_session_delivery_refusals_total's reasons: %s", reason, strings.Join(reasons, ", "))
	}
	count, err := eventCount(event.Params, "count", relayRefusalCount)
	if err != nil {
		return record, err
	}
	if count == 0 {
		return record, errors.New("relay_refusal: count is 0")
	}
	record.Fields["count"] = count
	stream, err := makerExtension[RelayRefusalStream](e, event.Name, "RelayRefusalStream")
	if err != nil {
		return record, err
	}
	replicas := targetReplicas(e)
	if len(replicas) == 0 {
		return record, errors.New("relay_refusal: no live listener replica")
	}
	maxPayload := stream.MaxPayload()
	size := int(maxPayload) - relayRefusalFrameMargin
	record.Fields["max_payload"], record.Fields["size"] = maxPayload, size
	id, err := freshSessionID(e, event.Name, "relay-refusal")
	if err != nil {
		return record, err
	}
	start := SessionSpec{ID: id, Listener: replicas[0].InstanceID, Policy: AnswerPolicy{DoneShare: 1}}
	record.Fields["session_id"], record.Fields["listener"] = start.ID, start.Listener
	if err := e.Sessions.StartSession(ctx, start); err != nil {
		return record, err
	}
	spec = start
	e.SessionSpecs = append(e.SessionSpecs, spec)

	subject := contracts.LegacyAgentSubject(spec.ID)
	first := e.now()
	for range count {
		stored, err := stream.PublishSized(ctx, subject, size)
		if err != nil {
			return record, fmt.Errorf("relay_refusal: store a message of %d bytes for %s: %w", size, spec.ID, err)
		}
		refused = append(refused, RelayRefusal{Session: spec.ID, EventID: stored.EventID, StreamSeq: stored.StreamSeq, StoredAt: stored.StoredAt})
	}
	lastStore, last := e.now(), refused[len(refused)-1].StreamSeq
	// The wait ends relayRefusalWithin after the first store, which awaitEvery's failure names as
	// the time left at its start.
	settled := awaitEvery(ctx, e, relayRefusalPoll, first.Add(relayRefusalWithin).Sub(e.now()),
		fmt.Sprintf("relay_refusal: the acknowledgement floor of %s's consumer at %s did not reach its last message %d", spec.ID, spec.Listener, last),
		func() (bool, error) {
			read, err := stream.SessionConsumer(ctx, spec.ID)
			if err != nil {
				return false, fmt.Errorf("relay_refusal: %w", err)
			}
			record.Fields["consumer"] = read
			return read.AckFloor >= last, nil
		})
	if err := e.sleep(ctx, lastStore.Add(relayRefusalFrameBound).Sub(e.now())); err != nil {
		return record, errors.Join(settled, err)
	}
	frames := e.Sessions.Transcripts()
	record.Fields["frames_read_at"] = e.now()
	var reached []string
	for i := range refused {
		refused[i].FrameSeen = slices.ContainsFunc(frames, func(f FrameTranscript) bool {
			return f.SessionID == spec.ID && f.StreamSeq == refused[i].StreamSeq
		})
		if refused[i].FrameSeen {
			reached = append(reached, fmt.Sprintf("message %d (event %s)", refused[i].StreamSeq, refused[i].EventID))
		}
	}
	if len(reached) > 0 {
		return record, errors.Join(settled, fmt.Errorf("relay_refusal: a frame of %s reached %s, which its relay must refuse as %s", strings.Join(reached, ", "), spec.ID, reason))
	}
	return record, settled
}

// sizedEnvelope is the JSON of a side B maker's envelope on subject (makerEnvelope) whose payload
// fills it to size bytes, or an error where the envelope with a payload of one byte takes more.
func sizedEnvelope(subject string, size int) ([]byte, error) {
	env := makerEnvelope(subject)
	env.Payload = "p"
	data, err := json.Marshal(env)
	if err != nil {
		return nil, err
	}
	if len(data) > size {
		return nil, fmt.Errorf("an envelope on %s takes %d bytes, more than %d", subject, len(data), size)
	}
	env.Payload += strings.Repeat("p", size-len(data))
	return json.Marshal(env)
}

// publishSized stores one envelope of size bytes on subject (sizedEnvelope) through js, and
// answers it as tracker, the stream reader, recorded it at the sequence the publish's
// acknowledgement gives.
func publishSized(ctx context.Context, js jetstream.JetStream, tracker *OfferedTracker, subject string, size int) (StoredMessage, error) {
	data, err := sizedEnvelope(subject, size)
	if err != nil {
		return StoredMessage{}, err
	}
	ack, err := js.Publish(ctx, subject, data)
	if err != nil {
		return StoredMessage{}, fmt.Errorf("publish %d bytes to %s: %w", len(data), subject, err)
	}
	if err := tracker.DrainTo(ctx, ack.Sequence); err != nil {
		return StoredMessage{}, err
	}
	stored := tracker.StoredAfter(ack.Sequence - 1)
	if len(stored) == 0 || stored[0].StreamSeq != ack.Sequence {
		return StoredMessage{}, fmt.Errorf("the stream reader holds no message at %d, the sequence the publish to %s was stored at", ack.Sequence, subject)
	}
	return stored[0], nil
}

// MaxPayload is RelayRefusalStream's max payload: the one the servers gave the workload's admin
// connection, the harness's own.
func (s *workloadSessions) MaxPayload() int64 { return s.work.conn.MaxPayload() }

// PublishSized is RelayRefusalStream's store of one envelope of size bytes on subject, through the
// workload's JetStream client, as its stream reader recorded it.
func (s *workloadSessions) PublishSized(ctx context.Context, subject string, size int) (StoredMessage, error) {
	return publishSized(ctx, s.work.js, s.work.tracker, subject, size)
}
