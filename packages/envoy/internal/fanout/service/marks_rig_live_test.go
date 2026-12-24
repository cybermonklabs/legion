//go:build natslive

// The helpers the mark wiring's tests share: a hold world with the mark stores, wake-key, both
// ends-identity records and the reconciled identity records planted, so every partition starts
// plainly with marks on, the owner's connection as the rig's owner account, its marks, and the
// answers fan-out stores on its lane.

package service_test

import (
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// marksWorld is a hold world of partitions partitions with the mark stores, wake-key, the
// ends-identity records, both stores' identity records and marks-reconciled naming the current
// identities, and the owner's connection.
type marksWorld struct {
	*holdWorld
	owner jetstream.JetStream
}

// startMarksWorld starts a hold world of options with the mark stores and every key a plain start
// with marks on reads.
func startMarksWorld(t *testing.T, partitions uint32, options fanouttest.Options) *marksWorld {
	t.Helper()
	options.Marks = true
	w := &marksWorld{holdWorld: startHoldWorld(t, partitions, options)}
	var wake native.WakeKeyValue
	if _, err := rand.Read(wake.Key[:]); err != nil {
		t.Fatalf("draw wake-key: %v", err)
	}
	marks, fanout, ends := w.streamIdentity(t, "KV_"+native.MarksBucket), w.streamIdentity(t, "KV_"+native.FanoutBucket), w.streamIdentity(t, "KV_"+native.EndsBucket)
	w.put(t, native.FanoutBucket, native.WakeKeyKey, encoded(t, native.WakeKeyKey)(native.EncodeWakeKeyValue(wake)))
	w.put(t, native.FanoutBucket, native.EndsIdentityKey, encoded(t, native.EndsIdentityKey)(native.EncodeIdentityRecord(native.IdentityRecord{StreamID: ends})))
	w.put(t, native.MarksBucket, native.EndsIdentityKey, encoded(t, native.EndsIdentityKey)(native.EncodeIdentityRecord(native.IdentityRecord{StreamID: ends})))
	w.put(t, native.FanoutBucket, native.MarksIdentityKey, encoded(t, native.MarksIdentityKey)(native.EncodeIdentityRecord(native.IdentityRecord{StreamID: marks})))
	w.put(t, native.MarksBucket, native.FanoutIdentityKey, encoded(t, native.FanoutIdentityKey)(native.EncodeIdentityRecord(native.IdentityRecord{StreamID: fanout})))
	w.put(t, native.MarksBucket, native.ReconcileGenKey, encoded(t, native.ReconcileGenKey)(native.EncodeReconcileGen(native.ReconcileGen{Ended: true})))
	w.put(t, native.FanoutBucket, native.MarksReconciledKey, encoded(t, native.MarksReconciledKey)(native.EncodeMarksReconciled(native.MarksReconciled{MarksStreamID: marks, FanoutStreamID: fanout})))
	conn := w.rig.Connect(t, 1, w.rig.Owner)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open the owner's JetStream: %v", err)
	}
	w.owner = js
	return w
}

// encoded is the encoding of what, failing the test on an encoding error.
func encoded(t *testing.T, what string) func([]byte, error) []byte {
	return func(value []byte, err error) []byte {
		t.Helper()
		if err != nil {
			t.Fatalf("encode %s: %v", what, err)
		}
		return value
	}
}

// put puts value at key of bucket as the operator, and returns its revision.
func (w *marksWorld) put(t *testing.T, bucket, key string, value []byte) uint64 {
	t.Helper()
	ack, err := w.ops.JetStream("KV_"+bucket).Publish(testnats.Context(t), "$KV."+bucket+"."+key, value)
	if err != nil {
		t.Fatalf("put %s of %s: %v", key, bucket, err)
	}
	return ack.Sequence
}

// streamIdentity is stream's identity, read at its leader.
func (w *marksWorld) streamIdentity(t *testing.T, stream string) string {
	t.Helper()
	status, err := w.ops.Leader(stream).StreamStatus(testnats.Context(t), stream, "")
	if err != nil || status.ID == "" {
		t.Fatalf("read %s's identity: %q, %v", stream, status.ID, err)
	}
	return status.ID
}

// marksOptions are holder's service options with the mark rows wired, ENVOY_FANOUT_MARKS on and
// the rig's owner declared.
func (w *marksWorld) marksOptions(holder string) service.Options {
	opts := w.options(holder)
	opts.Settings.Marks = true
	opts.Settings.OwnerLanes = []string{nativeaccounts.RigOwner}
	opts.Marks = &service.MarksOptions{}
	return opts
}

// owned is session sid's context n, whose authority names the rig's owner at binding, registered.
func (w *marksWorld) owned(t *testing.T, sid, n string, binding uint64) *fanouttest.HeadContext {
	t.Helper()
	c := w.heads.ContextOf(sid, native.NewContextAuthority(native.ProjectScopePerson, false, contextProjects(t, n), nativeaccounts.RigOwner, binding))
	c.Register()
	return c
}

// mark publishes the owner's mark of sid at n of binding under a fresh publication id, as the owner
// stand-in does, and returns the id and the mark's sequence, its P.
func (w *marksWorld) mark(t *testing.T, sid string, binding, n uint64) (string, uint64) {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("draw a publication id: %v", err)
	}
	id := hex.EncodeToString(b[:])
	body, err := native.EncodeMarkSource(native.MarkSource{Owner: nativeaccounts.RigOwner, Session: sid, PublicationID: id, Actor: fanouttest.OwnerActor, N: n, BindingGeneration: binding})
	if err != nil {
		t.Fatalf("encode the mark: %v", err)
	}
	subject, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
	if err != nil {
		t.Fatalf("the mark subject of %s: %v", sid, err)
	}
	ack, err := w.owner.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: subject, Header: natsgo.Header{jetstream.MsgIDHeader: []string{id}}, Data: body})
	if err != nil || ack.Stream != bus.Stream {
		t.Fatalf("store the mark of %s at N %d: %+v, %v", sid, n, ack, err)
	}
	return id, ack.Sequence
}

// answersTo is every answer on the owner's lane to the mark of sid with publication id id.
func (w *marksWorld) answersTo(t *testing.T, sid, id string) []native.MarkAnswer {
	t.Helper()
	var out []native.MarkAnswer
	for _, msg := range w.messagesOn(t, bus.Stream, native.OwnerWakePrefix+nativeaccounts.RigOwner) {
		m, err := native.DecodeLaneMessage(msg.Data)
		if err != nil {
			t.Fatalf("a message on the owner's lane at %d does not decode: %v", msg.Sequence, err)
		}
		if a := m.MarkAnswer; a != nil && a.Session == sid && a.Echo.PublicationID == id {
			out = append(out, *a)
		}
	}
	return out
}

// awaitAnswer waits for fan-out's answer to sid's mark of publication id id.
func (w *marksWorld) awaitAnswer(t *testing.T, sid, id string) native.MarkAnswer {
	t.Helper()
	return testwait.Until(t, "fan-out's answer to the mark "+id+" of "+sid, func() (native.MarkAnswer, bool) {
		answers := w.answersTo(t, sid, id)
		if len(answers) == 0 {
			return native.MarkAnswer{}, false
		}
		return answers[0], true
	})
}

// requireNoAnswer fails the test where fan-out answers sid's mark of publication id id within wait.
func (w *marksWorld) requireNoAnswer(t *testing.T, what, sid, id string, wait time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(wait); ; time.Sleep(100 * time.Millisecond) {
		if answers := w.answersTo(t, sid, id); len(answers) != 0 {
			t.Fatalf("%s: fan-out answered the mark %s of %s with %+v, want no answer", what, id, sid, answers[0])
		}
		if time.Now().After(deadline) {
			return
		}
	}
}

// record is sid's record in envoy_session_marks, read at its leader; false for none.
func (w *marksWorld) record(t *testing.T, sid string) (native.MarkRecord, bool) {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+sid)
	if err != nil {
		return native.MarkRecord{}, false
	}
	if natsgo.Header(msg.Header).Get("KV-Operation") != "" {
		return native.MarkRecord{}, false
	}
	rec, err := native.DecodeMarkRecord(msg.Data)
	if err != nil {
		t.Fatalf("decode the record of %s: %v", sid, err)
	}
	return rec, true
}

// awaitRecord waits until sid's record stands at N n.
func (w *marksWorld) awaitRecord(t *testing.T, sid string, n uint64) native.MarkRecord {
	t.Helper()
	return testwait.Until(t, "the record of "+sid+" at N "+strconv.FormatUint(n, 10), func() (native.MarkRecord, bool) {
		rec, ok := w.record(t, sid)
		return rec, ok && rec.N == n && rec.Ended == nil
	})
}

// awaitRegistered waits until c's mailbox holds its registration marker.
func (w *marksWorld) awaitRegistered(t *testing.T, c *fanouttest.HeadContext) {
	t.Helper()
	mailbox, err := native.SessionMailboxSubject(c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("the mailbox of %s/%s: %v", c.SID, c.Ctx, err)
	}
	testwait.Until(t, "the registration marker in "+c.SID+"'s mailbox", func() (int, bool) {
		n := 0
		for _, msg := range w.messagesOn(t, native.MailboxStream, mailbox) {
			if natsgo.Header(msg.Header).Get(native.HeaderMarker) == registration {
				n++
			}
		}
		return n, n > 0
	})
}

// copyOf is sid's copy in envoy_fanout, read at its leader; false for none.
func (w *marksWorld) copyOf(t *testing.T, sid string) (native.MarkCopy, bool) {
	t.Helper()
	stream := "KV_" + native.FanoutBucket
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.FanoutBucket+"."+native.MarkCopyKeyPrefix+sid)
	if err != nil || natsgo.Header(msg.Header).Get("KV-Operation") != "" {
		return native.MarkCopy{}, false
	}
	c, err := native.DecodeMarkCopy(msg.Data)
	if err != nil {
		t.Fatalf("decode the copy of %s: %v", sid, err)
	}
	return c, true
}

// awaitGate waits until the replica runs every partition of the world and the marks gate of the
// partition caller's turns last took answers On.
func (w *marksWorld) awaitGate(t *testing.T, r *holdReplica, caller *turnCaller) {
	t.Helper()
	w.awaitOwned(t, r.Service, "the replica to run every partition")
	testwait.Until(t, "the marks gate to answer On", func() (scan.GateAnswer, bool) {
		p := caller.current()
		if p == nil {
			return nil, false
		}
		answer := p.MarksGate().MarksOn(testnats.Context(t))
		_, on := answer.(scan.On)
		return answer, on
	})
}
