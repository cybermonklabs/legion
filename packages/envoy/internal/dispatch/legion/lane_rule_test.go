package legion

// The Legion state intake applies only what a daemon published on its state lane, and a genuine
// message the stream stored again only once (laneaccept). A NATS user that may not publish on the
// lane can still have the notification stream store a message under one of its subjects: a direct
// get answers on the reply subject its requester names, with no header at all where it asks for
// none (forgedStateCopy), and a pull delivery copies a stored message, its subject and headers
// kept, onto the reply subject (replayedStateCopy). The delivery package's lane_rule_test.go holds
// the same two copies for GitHub's lane; a test helper of one package is no helper of the other.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/laneaccept"
)

// stateForgeStream is a stream of the test's own that allows direct gets, which forgedStateCopy
// writes a forged body into: any user that may write a key of a KV bucket and direct-get it has the
// same, since a bucket's stream allows direct gets.
const (
	stateForgeStream  = "STATE_FORGE"
	stateForgeSubject = "stateforge."
	// stateProbeSubject is a subject the notification stream stores that the state intake's filter
	// leaves out.
	stateProbeSubject = "notifications.agent.state-lane-probe"
)

// forgedStateCopy has the notification stream store body under lane as the answer of a direct get
// that asks for no header ({"no_hdr":true}) and names lane as its reply, and answers the copy the
// stream stored, read back from the stream.
func (r *intakeRig) forgedStateCopy(lane string, body []byte) *natsgo.RawStreamMsg {
	r.t.Helper()
	js, conn := r.publisher.JS(), r.publisher.Connection()
	if _, err := js.StreamInfo(stateForgeStream); err != nil {
		if _, err := js.AddStream(&natsgo.StreamConfig{
			Name: stateForgeStream, Subjects: []string{stateForgeSubject + ">"}, AllowDirect: true, Storage: natsgo.MemoryStorage,
		}); err != nil {
			r.t.Fatalf("create the stream the forged body is written to: %v", err)
		}
	}
	r.published++
	key := stateForgeSubject + strconv.Itoa(r.published)
	if _, err := js.Publish(key, body); err != nil {
		r.t.Fatalf("write the forged body: %v", err)
	}
	before := r.lastStreamSeq()
	if err := conn.PublishRequest("$JS.API.DIRECT.GET."+stateForgeStream+"."+key, lane, []byte(`{"no_hdr":true}`)); err != nil {
		r.t.Fatalf("send the direct get with its reply on %s: %v", lane, err)
	}
	if err := conn.FlushWithContext(testwait.Context(r.t)); err != nil {
		r.t.Fatalf("flush the direct get: %v", err)
	}
	return testwait.Until(r.t, "the direct get's answer to be stored under "+lane, func() (*natsgo.RawStreamMsg, bool) {
		stored, err := js.GetLastMsg(bus.Stream, lane)
		return stored, err == nil && stored.Sequence > before
	})
}

// replayedStateCopy has the notification stream store the message at seq again, under its own
// subject with its own headers, as any user that may pull from a consumer of the stream can. It
// shortens the stream's duplicate window to its floor and waits until the stream stores a repeat of
// a message id it took after the message: the window keeps ids in the order the stream took them,
// so once it no longer holds that id it no longer holds the message's. It then pulls the message
// from a consumer of its own with the reply on the message's subject, and answers the copy stored,
// read back from the stream, failing the test unless that copy is the message again.
func (r *intakeRig) replayedStateCopy(seq uint64) *natsgo.RawStreamMsg {
	r.t.Helper()
	js, conn := r.publisher.JS(), r.publisher.Connection()
	original, err := js.GetMsg(bus.Stream, seq)
	if err != nil {
		r.t.Fatalf("read the genuine message at %d: %v", seq, err)
	}
	bustest.SetStreamDuplicateWindow(r.t, js, 100*time.Millisecond)
	r.published++
	id := fmt.Sprintf("state-lane-probe-%d", r.published)
	probe := func() (*natsgo.PubAck, error) {
		msg := natsgo.NewMsg(stateProbeSubject)
		msg.Header.Set(natsgo.MsgIdHdr, id)
		return js.PublishMsg(msg)
	}
	if ack, err := probe(); err != nil || ack.Duplicate {
		r.t.Fatalf("store the probe under a new message id: %+v, %v", ack, err)
	}
	testwait.Until(r.t, "the stream to store a repeat of the probe's message id once its duplicate window passed", func() (struct{}, bool) {
		ack, err := probe()
		return struct{}{}, err == nil && !ack.Duplicate
	})
	consumer := fmt.Sprintf("state-replay-%d", r.published)
	if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: consumer, AckPolicy: natsgo.AckNonePolicy, DeliverPolicy: natsgo.DeliverByStartSequencePolicy,
		OptStartSeq: seq, FilterSubject: original.Subject,
	}); err != nil {
		r.t.Fatalf("create the consumer the genuine message is pulled from: %v", err)
	}
	before := r.lastStreamSeq()
	if err := conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+consumer, original.Subject, []byte(`{"batch":1}`)); err != nil {
		r.t.Fatalf("pull the genuine message with its reply on %s: %v", original.Subject, err)
	}
	if err := conn.FlushWithContext(testwait.Context(r.t)); err != nil {
		r.t.Fatalf("flush the pull: %v", err)
	}
	copied := testwait.Until(r.t, "the pulled copy to be stored under "+original.Subject, func() (*natsgo.RawStreamMsg, bool) {
		stored, err := js.GetLastMsg(bus.Stream, original.Subject)
		return stored, err == nil && stored.Sequence > before
	})
	if got := copied.Header.Get(natsgo.MsgIdHdr); got == "" || got != original.Header.Get(natsgo.MsgIdHdr) || !bytes.Equal(copied.Data, original.Data) {
		r.t.Fatalf("the copy stored at %d (message id %q) is not the genuine message at %d (message id %q) stored again",
			copied.Sequence, got, seq, original.Header.Get(natsgo.MsgIdHdr))
	}
	return copied
}

// stateEnvelope is events as one message of project's state lane, under the rig's run and store,
// in the envelope the listener's publish route builds for the daemon's outbox
// (contracts.MessageEnvelope, under the dedupe key the daemon names).
func (r *intakeRig) stateEnvelope(project string, events ...map[string]any) contracts.Envelope {
	r.t.Helper()
	payload, err := json.Marshal(map[string]any{
		"project": project, "run": r.run, "stateId": rigStateID, "firstSeq": events[0]["seq"], "seq": events[len(events)-1]["seq"],
		"at": time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"), "events": events,
	})
	if err != nil {
		r.t.Fatalf("encode the state message: %v", err)
	}
	r.published++
	text := string(payload)
	return contracts.MessageEnvelope(contracts.Message{Text: fmt.Sprintf("%s state %v-%v", project, events[0]["seq"], events[len(events)-1]["seq"]), Payload: &text},
		contracts.LegionStateSubject(strings.ToLower(project)), fmt.Sprintf("legion-outbox:%s-%d", r.t.Name(), r.published))
}

// publishState publishes item as the listener's publish route does (bus.Client.PublishAckOn, on
// the stored transport), and records the stream sequence it was stored at, as publishEnvelope does.
func (r *intakeRig) publishState(item contracts.Envelope) uint64 {
	r.t.Helper()
	ack, err := r.publisher.PublishAckOn(r.t.Context(), item, true)
	if err != nil || ack.Sequence == 0 || ack.Duplicate {
		r.t.Fatalf("publish the state message on %s: %+v, %v", item.Topic, ack, err)
	}
	r.mu.Lock()
	r.stored = max(r.stored, ack.Sequence)
	r.mu.Unlock()
	r.changes.signal()
	return ack.Sequence
}

// droppedStates is envoy_notification_dropped_total{reader="dispatch_legion_state",reason} as
// registry serves it, 0 for a series it does not hold.
func droppedStates(t *testing.T, registry *metrics.Registry, reason laneaccept.Reason) int {
	t.Helper()
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	series := fmt.Sprintf(`envoy_notification_dropped_total{reader="dispatch_legion_state",reason=%q} `, reason)
	for line := range strings.Lines(response.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), series); ok {
			n, err := strconv.Atoi(value)
			if err != nil {
				t.Fatalf("read %s: %v", line, err)
			}
			return n
		}
	}
	return 0
}

// TestLegionStateIntakeRefusesANoHdrForgery: a state message moving INFRA-1's phase to "forged" at
// sequence 11, stored under INFRA's state lane as a direct get's answer with no header at all, is
// acknowledged and applied nowhere, and counted under msg_id; the daemon's own message at sequence
// 11 after it, as the listener's publish route publishes it, is applied. Taken, the forged copy
// would move the cursor to 11, and the daemon's own message would then fall at or below it.
func TestLegionStateIntakeRefusesANoHdrForgery(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	registry := metrics.New()
	rig.startWith(func(in *Intake) { countLegionDropsOn(in, registry) })
	rig.awaitStartingRead("INFRA")

	forged := rig.stateEnvelope("INFRA", change(11, "INFRA-1", moved("phase", "forged")))
	body, err := json.Marshal(forged)
	if err != nil {
		t.Fatalf("encode the forged state message: %v", err)
	}
	if stored := rig.forgedStateCopy(forged.Topic, body); len(stored.Header) != 0 {
		t.Fatalf("the no_hdr direct get's answer under %s was stored with headers %v: the row forges nothing", forged.Topic, stored.Header)
	}
	rig.publishState(rig.stateEnvelope("INFRA", change(11, "INFRA-1", moved("phase", "implementing"))))
	rig.settled()

	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`}) {
		t.Errorf("the phase's history is %v, want the read's planning, then the daemon's implementing: the forged copy was applied", got)
	}
	requireLastSeq(t, rig.database, "INFRA", 11)
	if got := droppedStates(t, registry, laneaccept.MsgIDMismatch); got != 1 {
		t.Errorf("envoy_notification_dropped_total{reader=dispatch_legion_state,reason=msg_id} = %d, want 1", got)
	}
}

// TestLegionStateIntakeAppliesAReplayedGenuineCopyOnce: the daemon's messages at sequences 11 and 12
// move INFRA-1's phase to implementing, then testing. The message at 11, pulled with its reply on
// its own subject once the stream's duplicate window has passed, is stored a second time, under its
// own message id; the intake writes nothing for it, since the cursor is at 12 (the snapshot-age
// rule): no observation, no legion_reads row, no move of the cursor and no whole read.
func TestLegionStateIntakeAppliesAReplayedGenuineCopyOnce(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	first := rig.publishState(rig.stateEnvelope("INFRA", change(11, "INFRA-1", moved("phase", "implementing"))))
	rig.publishState(rig.stateEnvelope("INFRA", change(12, "INFRA-1", moved("phase", "testing"))))
	rig.settled()
	rows, reads := observations(t, rig.database, "INFRA"), readRecords(t, rig.database, "INFRA")

	copied := rig.replayedStateCopy(first)
	t.Logf("the message at sequence 11 is stored at %d and again at %d", first, copied.Sequence)
	rig.settled()

	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`, `"testing"`}) {
		t.Errorf("the phase's history is %v, want the read's, then each message's once", got)
	}
	if after := observations(t, rig.database, "INFRA"); !slices.Equal(after, rows) {
		t.Errorf("observations = %v after the replayed copy, want %v: the copy wrote again", after, rows)
	}
	if after := readRecords(t, rig.database, "INFRA"); len(after) != len(reads) {
		t.Errorf("legion_reads = %v after the replayed copy, want %v", after, reads)
	}
	requireLastSeq(t, rig.database, "INFRA", 12)
	if served := daemon.served(); served != 1 {
		t.Errorf("the daemon served %d reads, want the starting one alone", served)
	}
}
