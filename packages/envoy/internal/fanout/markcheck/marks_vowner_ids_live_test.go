//go:build natslive

package markcheck

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// wakeKey is wake-key's random bytes in envoy_fanout, read at its leader once partition 0 has
// written them.
func wakeKey(t *testing.T, r *Rig) []byte {
	t.Helper()
	stream := "KV_" + native.FanoutBucket
	msg, err := r.Ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.FanoutBucket+"."+native.WakeKeyKey)
	if err != nil {
		t.Fatalf("read wake-key at the leader: %v", err)
	}
	v, err := native.DecodeWakeKeyValue(msg.Data)
	if err != nil {
		t.Fatalf("decode wake-key: %v", err)
	}
	return v.Key[:]
}

// laneIDs are the Nats-Msg-Ids on owner's lane, each with its message.
func laneIDs(t *testing.T, r *Rig, owner string) map[string]bus.SubjectMessage {
	t.Helper()
	out := map[string]bus.SubjectMessage{}
	for _, msg := range r.Messages(t, bus.Stream, native.OwnerWakePrefix+owner) {
		out[natsgo.Header(msg.Header).Get(jetstream.MsgIDHeader)] = msg
	}
	return out
}

// plant has the host session store, on its own direct subject in ENVOY_NOTIFICATIONS, a message
// under the Nats-Msg-Id id, and requires it stored as a new message.
func plant(t *testing.T, host *fanouttest.HostSession, id string) {
	t.Helper()
	if _, err := host.Publish(testnats.Context(t), Project, id, []byte(`{"test":"planted"}`)); err != nil {
		t.Fatalf("plant the id %s on the host's own subject: %v", id, err)
	}
}

// markUnder publishes the owner's mark of sid at n of binding 1 from the owner stand-in's
// connection under the publication id id, its one header, and answers its sequence.
func markUnder(t *testing.T, r *Rig, sid, id string, n uint64) uint64 {
	t.Helper()
	body, err := native.EncodeMarkSource(native.MarkSource{Owner: nativeaccounts.RigOwner, Session: sid, PublicationID: id, Actor: fanouttest.OwnerActor, N: n, BindingGeneration: 1})
	if err != nil {
		t.Fatalf("encode the mark of %s under %s: %v", sid, id, err)
	}
	subject, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
	if err != nil {
		t.Fatalf("the mark subject of %s: %v", sid, err)
	}
	return ownerPublish(t, r, &natsgo.Msg{Subject: subject, Data: body, Header: natsgo.Header{jetstream.MsgIDHeader: []string{id}}})
}

// requireRead fails the test unless the owner stand-in read and took the lane message at seq.
func requireRead(t *testing.T, r *Rig, what string, seq uint64) {
	t.Helper()
	r.Owner.AwaitRead(t, seq)
	for _, refused := range r.Owner.Refused() {
		if refused.Seq == seq {
			t.Errorf("%s: the owner refused the lane message at %d: %s", what, seq, refused.Reason)
		}
	}
}

// requireLaneIDVectors checks the shared lane-message id vectors of
// contracts/fixtures/envoy-native/marks.json against the marks package's id functions: each id
// from its key, kind and inputs.
func requireLaneIDVectors(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "envoy-native", "marks.json"))
	if err != nil {
		t.Fatalf("read the shared marks vectors: %v", err)
	}
	var v struct {
		LaneMsgIDs []struct {
			Name   string   `json:"name"`
			Key    string   `json:"key"`
			Kind   string   `json:"kind"`
			Inputs []string `json:"inputs"`
			ID     string   `json:"id"`
		} `json:"lane_msg_ids"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode the shared marks vectors: %v", err)
	}
	number := func(s string) uint64 {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			t.Fatalf("a vector input %q is no number: %v", s, err)
		}
		return n
	}
	kinds, restores := map[string]bool{}, 0
	for _, row := range v.LaneMsgIDs {
		key, err := hex.DecodeString(row.Key)
		if err != nil {
			t.Fatalf("vector %q's key does not decode: %v", row.Name, err)
		}
		in := row.Inputs
		var got string
		switch {
		case row.Kind == native.LaneKindMarkedMail && strings.Contains(row.Name, "re-store"):
			got = marks.RewakeID(key, in[0], in[1], number(in[2]), int64(number(in[3])))
			restores++
		case row.Kind == native.LaneKindMarkedMail && len(in) == 4:
			got = marks.WakeID(key, in[0], in[1], number(in[2]), number(in[3]))
		case row.Kind == native.LaneKindMarkedMail && len(in) == 5:
			got = marks.LapseWakeID(key, in[0], in[1], number(in[2]), number(in[3]), number(in[4]))
		case row.Kind == native.LaneKindMarkAnswer:
			got = marks.MarkAnswerID(key, in[0], in[1], number(in[2]), in[3])
		case row.Kind == native.LaneKindEndAnswer && len(in) == 5:
			got = marks.EndAnswerID(key, in[0], in[1], number(in[2]), marks.UnkeyedEnd{Case: marks.UnkeyedCase(in[3]), BindingGeneration: number(in[4])})
		case row.Kind == native.LaneKindEndAnswer && len(in) == 7:
			got = marks.EndAnswerID(key, in[0], in[1], number(in[2]), marks.KeyedEnd{Case: marks.KeyedCase(in[3]), Place: marks.EndKeyPlace{Subject: in[4], Seq: number(in[5]), StreamID: in[6]}})
		default:
			got = native.LaneMsgID(key, row.Kind, in...)
		}
		if got != row.ID {
			t.Errorf("the id vector %q gives %s from its inputs, want %s", row.Name, got, row.ID)
		}
		kinds[row.Kind+"/"+strconv.Itoa(len(in))] = true
	}
	for _, want := range []string{native.LaneKindMarkAnswer + "/4", native.LaneKindEndAnswer + "/5"} {
		if !kinds[want] {
			t.Errorf("the shared id vectors hold no %s row", want)
		}
	}
	if restores == 0 {
		t.Errorf("the shared id vectors hold no re-store row")
	}
}

// marks-v-owner (11): let a host session publish first, on its own subject in
// ENVOY_NOTIFICATIONS, a message whose Nats-Msg-Id is the answer id that a build without the key
// would give the next mark's answer, then let the owner mark the session, then retry the same N
// under a new publication_id; the same for an end (c) of a second marked session; run the
// answer-id vectors; then, for a third marked session whose owner is stopped, let a host plant the
// id that a build without the key would give that session's next re-stored wake. Pass: the real
// answers, the mark's and the end (c)'s, are stored and reach the owner, the third session's
// re-stored wake for that interval is stored on the owner's lane, the retry's answer carries a
// fresh id, and the vectors give each id from its inputs.
func TestMarksVOwner11(t *testing.T) {
	t.Parallel()
	const marked, ended, stopped = "ses_owner_answer_id", "ses_owner_end_c_id", "ses_owner_rewake_id"
	r, _ := startOwnerRig(t, RigOptions{})
	lane := native.OwnerWakePrefix + nativeaccounts.RigOwner
	host := r.Rig.HostSession(t, 2, SenderSession)
	cMarked, cEnded, cStopped := r.Context(marked, 1, 1), r.Context(ended, 1, 1), r.Context(stopped, 1, 1)
	registerContexts(t, r, cMarked, cEnded, cStopped)
	key := wakeKey(t, r)

	first, retry := fmt.Sprintf("%032x", 0xc001), fmt.Sprintf("%032x", 0xc002)
	plant(t, host, marks.MarkAnswerID(nil, marked, lane, 1, first))
	markUnder(t, r, marked, first, 1)
	answer := answerOf(t, r, "the mark under a pre-stored unkeyed answer id", marked, first)
	answerIDs := laneIDs(t, r, nativeaccounts.RigOwner)
	firstID := marks.MarkAnswerID(key, marked, lane, 1, first)
	if msg, ok := answerIDs[firstID]; !ok || answer.Seq != msg.Sequence {
		t.Fatalf("the mark's answer at %d is not stored under its keyed id %s", answer.Seq, firstID)
	}
	requireRead(t, r, "the mark's answer", answer.Seq)
	markUnder(t, r, marked, retry, 1)
	retried := answerOf(t, r, "the retry of the same N", marked, retry)
	retryID := marks.MarkAnswerID(key, marked, lane, 1, retry)
	if msg, ok := laneIDs(t, r, nativeaccounts.RigOwner)[retryID]; !ok || msg.Sequence != retried.Seq || retryID == firstID {
		t.Fatalf("the retry's answer at %d is not stored under a fresh id %s beside the first answer's %s", retried.Seq, retryID, firstID)
	}

	ownerMarkApplied(t, r, ended)
	plant(t, host, marks.EndAnswerID(nil, ended, lane, 1, marks.UnkeyedEnd{Case: marks.UnkeyedC, BindingGeneration: 1}))
	cEnded.Retire()
	endC := within(t, "the end (c) answer of "+ended, settleWithin, func() (LaneMessage, bool) {
		for _, m := range r.Lane(t, nativeaccounts.RigOwner) {
			if a := m.EndAnswer; a != nil && a.Session == ended && a.Ended != nil && a.Ended.Case == native.MarkEndCaseC {
				return m, true
			}
		}
		return LaneMessage{}, false
	})
	endCID := marks.EndAnswerID(key, ended, lane, 1, marks.UnkeyedEnd{Case: marks.UnkeyedC, BindingGeneration: 1})
	if msg, ok := laneIDs(t, r, nativeaccounts.RigOwner)[endCID]; !ok || msg.Sequence != endC.Seq {
		t.Fatalf("the end (c) answer at %d is not stored under its keyed id %s", endC.Seq, endCID)
	}
	requireRead(t, r, "the end (c) answer", endC.Seq)
	requireLaneIDVectors(t)

	ownerMarkApplied(t, r, stopped)
	rec, _, ok := r.RecordAt(t, stopped)
	if !ok {
		t.Fatalf("%s's record is missing after its mark applied", stopped)
	}
	r.Owner.Stop()
	if _, err := r.Senders.Daemon(testnats.Context(t), stopped, []byte(`{"test":"waits for the stopped owner"}`)); err != nil {
		t.Fatalf("store %s's mail: %v", stopped, err)
	}
	rewake := r.Settings.ReWake
	interval := time.Now().UnixNano()/int64(rewake) + 1
	plant(t, host, marks.RewakeID(nil, stopped, lane, rec.Source.Seq, interval))
	rewakeID := marks.RewakeID(key, stopped, lane, rec.Source.Seq, interval)
	within(t, fmt.Sprintf("the re-stored wake of %s for interval %d under %s", stopped, interval, rewakeID), 3*rewake, func() (string, bool) {
		msg, ok := laneIDs(t, r, nativeaccounts.RigOwner)[rewakeID]
		if !ok {
			return "", false
		}
		m, err := native.DecodeLaneMessage(msg.Data)
		if err != nil || m.MarkedMail == nil || m.MarkedMail.Session != stopped {
			return fmt.Sprintf("%+v, %v", m, err), false
		}
		return msg.Time.String(), true
	})
}
