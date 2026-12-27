//go:build natslive

// The helpers the mark step's tests share: a world with the mark stores, wake-key, both
// ends-identity records and the reconciled identity records planted as partition 0 creates them,
// the owner's connection as the rig's owner account, its marks and the answers fan-out stores on
// its lane, and the records, copies and mailboxes a test reads at their leaders.

package scan_test

import (
	"context"
	"crypto/rand"
	"errors"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// marksWorld is a one-partition world with the mark stores, wake-key, both ends-identity records
// naming envoy_session_ends' identity, the stores' identity records and marks-reconciled naming the
// current identities (a plain start), and the owner's connection.
type marksWorld struct {
	*world
	owner jetstream.JetStream
	// wake is wake-key's random bytes, which key every answer id.
	wake []byte
}

// startMarksWorld starts a world of options with the mark stores and wake-key.
func startMarksWorld(t *testing.T, options fanouttest.Options) *marksWorld {
	t.Helper()
	return startMarksWorldWith(t, options, true)
}

// startMarksWorldWith starts a world of options with the mark stores, and wake-key where wake.
func startMarksWorldWith(t *testing.T, options fanouttest.Options, wake bool) *marksWorld {
	t.Helper()
	options.Marks = true
	w := &marksWorld{world: startWorld(t, 1, options)}
	if wake {
		w.wake = w.plantWakeKey(t)
	}
	ends := w.streamIdentity(t, "KV_"+native.EndsBucket)
	record, err := native.EncodeIdentityRecord(native.IdentityRecord{StreamID: ends})
	if err != nil {
		t.Fatalf("encode ends-identity: %v", err)
	}
	w.put(t, native.FanoutBucket, native.EndsIdentityKey, record)
	w.put(t, native.MarksBucket, native.EndsIdentityKey, record)
	w.plantReconciled(t)
	w.owner = jetStream(t, w.rig.Connect(t, 1, w.rig.Owner))
	return w
}

// fanoutKey is key's value in envoy_fanout, read at its leader; false for none.
func (w *marksWorld) fanoutKey(t *testing.T, key string) ([]byte, bool) {
	t.Helper()
	stream := "KV_" + native.FanoutBucket
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.FanoutBucket+"."+key)
	if errors.Is(err, bus.ErrNoMessage) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("read %s of envoy_fanout: %v", key, err)
	}
	if natsgo.Header(msg.Header).Get("KV-Operation") != "" {
		return nil, false
	}
	return msg.Data, true
}

func parseUint(s string) (uint64, error) { return strconv.ParseUint(s, 10, 64) }

// plantWakeKey puts a fresh wake-key into envoy_fanout and returns its bytes.
func (w *marksWorld) plantWakeKey(t *testing.T) []byte {
	t.Helper()
	var v native.WakeKeyValue
	if _, err := rand.Read(v.Key[:]); err != nil {
		t.Fatalf("draw wake-key: %v", err)
	}
	value, err := native.EncodeWakeKeyValue(v)
	if err != nil {
		t.Fatalf("encode wake-key: %v", err)
	}
	w.put(t, native.FanoutBucket, native.WakeKeyKey, value)
	return v.Key[:]
}

// put puts value at key of bucket as the operator.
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

// marksOn is the marks loop's configuration with the setting on and the rig's owner declared.
func marksOn() *scan.MarksLoopConfig {
	return &scan.MarksLoopConfig{Setting: true, OwnerLanes: []string{nativeaccounts.RigOwner}}
}

// marksConfig is holder's configuration on the world with marks.
func (w *marksWorld) marksConfig(holder string, marks *scan.MarksLoopConfig) scan.Config {
	cfg := w.config(holder)
	cfg.Marks = marks
	return cfg
}

// startMarked activates partition 0 of cfg, runs it, and waits until its marks gate answers On.
func (w *marksWorld) startMarked(t *testing.T, cfg scan.Config) *scan.Partition {
	t.Helper()
	p := w.startPartition(t, 0, cfg, 0)
	awaitGate(t, p)
	return p
}

// startVia activates partition 0 of cfg on a connection of its own through a proxy, which before
// may set up first, and runs it until the test ends. The pinned connection goes through a proxy
// of its own, so what before sets up holds the storage connection's requests alone.
func (w *marksWorld) startVia(t *testing.T, cfg scan.Config, before func(*testnats.Proxy)) (*scan.Partition, *testnats.Proxy) {
	t.Helper()
	p, proxy, _ := w.startPinnedVia(t, cfg, before)
	return p, proxy
}

func (w *marksWorld) startPinnedVia(t *testing.T, cfg scan.Config, before func(*testnats.Proxy)) (*scan.Partition, *testnats.Proxy, *testnats.Proxy) {
	t.Helper()
	conn, proxy := w.rig.ConnectFanout(t, 0)
	if before != nil {
		before(proxy)
	}
	_, pinned := w.rig.ConnectFanout(t, 0)
	p, err := scan.Activate(testnats.Context(t), conn, w.pinnedThrough(t, pinned, cfg), 0)
	if err != nil {
		t.Fatalf("activate partition 0 as %s: %v", cfg.Holder, err)
	}
	runUntilEnd(t, p)
	return p, proxy, pinned
}

// runUntilEnd runs p, partition 0's owner, until the test ends.
func runUntilEnd(t *testing.T, p *scan.Partition) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "partition 0's run to end", done); err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("partition 0's run ended with %v", err)
		}
		p.Close()
	})
}

// awaitGate waits until p's marks gate answers On.
func awaitGate(t *testing.T, p *scan.Partition) {
	t.Helper()
	testwait.Until(t, "the marks gate to answer On", func() (scan.GateAnswer, bool) {
		answer := p.MarksGate().MarksOn(testnats.Context(t))
		_, on := answer.(scan.On)
		return answer, on
	})
}

// owned is session sid's context n, whose authority names the rig's owner at binding, registered.
func (w *marksWorld) owned(t *testing.T, sid, n string, binding uint64) *fanouttest.HeadContext {
	t.Helper()
	c := w.heads.ContextOf(sid, native.NewContextAuthority(native.ProjectScopePerson, false, contextProjects(t, n), nativeaccounts.RigOwner, binding))
	c.Register()
	return c
}

// mailbox is c's mailbox subject.
func mailbox(t *testing.T, c *fanouttest.HeadContext) string {
	t.Helper()
	subject, err := native.SessionMailboxSubject(c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("the mailbox of %s/%s: %v", c.SID, c.Ctx, err)
	}
	return subject
}

// mailboxCopies are the copies in c's mailbox, each with its source sequence, oldest first; a
// marker is left out.
func (w *marksWorld) mailboxCopies(t *testing.T, c *fanouttest.HeadContext) []bus.SubjectMessage {
	t.Helper()
	var out []bus.SubjectMessage
	for _, msg := range w.messagesOn(t, native.MailboxStream, mailbox(t, c)) {
		h := natsgo.Header(msg.Header)
		if h.Get(native.HeaderSourceSeq) != "" && h.Get(native.HeaderMarker) == "" {
			out = append(out, msg)
		}
	}
	return out
}

// awaitMailboxCopies waits until c's mailbox holds n copies and returns them.
func (w *marksWorld) awaitMailboxCopies(t *testing.T, c *fanouttest.HeadContext, n int) []bus.SubjectMessage {
	t.Helper()
	return testwait.Until(t, "the copies in "+c.SID+"/"+c.Ctx+"'s mailbox to number "+strconv.Itoa(n), func() ([]bus.SubjectMessage, bool) {
		copies := w.mailboxCopies(t, c)
		return copies, len(copies) == n
	})
}

// mark publishes the owner's mark of sid at n of binding under a fresh publication id, as the owner
// stand-in does, and returns the id and the mark's sequence, its P.
func (w *marksWorld) mark(t *testing.T, sid string, binding, n uint64) (string, uint64) {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("draw a publication id: %v", err)
	}
	id := hexOf(b[:])
	body, err := native.EncodeMarkSource(native.MarkSource{Owner: nativeaccounts.RigOwner, Session: sid, PublicationID: id, Actor: fanouttest.OwnerActor, N: n, BindingGeneration: binding})
	if err != nil {
		t.Fatalf("encode the mark: %v", err)
	}
	return id, w.markWith(t, sid, id, body)
}

// markWith publishes body on sid's mark subject with id as its Nats-Msg-Id, as the owner, and
// returns its sequence.
func (w *marksWorld) markWith(t *testing.T, sid, id string, body []byte) uint64 {
	t.Helper()
	subject, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
	if err != nil {
		t.Fatalf("the mark subject of %s: %v", sid, err)
	}
	return w.publish(t, w.owner, &natsgo.Msg{Subject: subject, Header: natsgo.Header{jetstream.MsgIDHeader: []string{id}}, Data: body})
}

func hexOf(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 2*len(b))
	for i, c := range b {
		out[2*i], out[2*i+1] = digits[c>>4], digits[c&15]
	}
	return string(out)
}

// laneMessage is a message fan-out stored on the owner's lane: its Nats-Msg-Id and what it holds.
type laneMessage struct {
	id  string
	msg native.LaneMessage
}

// lane is every message on the owner's lane, oldest first.
func (w *marksWorld) lane(t *testing.T) []laneMessage {
	t.Helper()
	var out []laneMessage
	for _, msg := range w.messagesOn(t, bus.Stream, native.OwnerWakePrefix+nativeaccounts.RigOwner) {
		m, err := native.DecodeLaneMessage(msg.Data)
		if err != nil {
			t.Fatalf("a message on the owner's lane at %d does not decode: %v", msg.Sequence, err)
		}
		out = append(out, laneMessage{id: natsgo.Header(msg.Header).Get(jetstream.MsgIDHeader), msg: m})
	}
	return out
}

// answerTo is fan-out's answer to the mark of sid with publication id id, false for none yet; an id
// of "" matches an answer with no publication id, a bad_publication_id refusal's.
func (w *marksWorld) answerTo(t *testing.T, sid, id string) (native.MarkAnswer, string, bool) {
	t.Helper()
	for _, m := range w.lane(t) {
		if a := m.msg.MarkAnswer; a != nil && a.Session == sid && a.Echo.PublicationID == id {
			return *a, m.id, true
		}
	}
	return native.MarkAnswer{}, "", false
}

// answersTo is every answer on the owner's lane to the mark of sid with publication id id.
func (w *marksWorld) answersTo(t *testing.T, sid, id string) []native.MarkAnswer {
	t.Helper()
	var out []native.MarkAnswer
	for _, m := range w.lane(t) {
		if a := m.msg.MarkAnswer; a != nil && a.Session == sid && a.Echo.PublicationID == id {
			out = append(out, *a)
		}
	}
	return out
}

// awaitAnswer waits for fan-out's answer to sid's mark of publication id id.
func (w *marksWorld) awaitAnswer(t *testing.T, sid, id string) native.MarkAnswer {
	t.Helper()
	return testwait.Until(t, "fan-out's answer to the mark "+id+" of "+sid, func() (native.MarkAnswer, bool) {
		a, _, ok := w.answerTo(t, sid, id)
		return a, ok
	})
}

// markAnswered marks sid at n of binding as the owner does until fan-out answers: each mark under a
// fresh publication id, asked again where no answer comes within three seconds, since a mark
// decided while the session's own put is in flight is answered only once that put's outcome is in.
func (w *marksWorld) markAnswered(t *testing.T, sid string, binding, n uint64) native.MarkAnswer {
	t.Helper()
	return testwait.Until(t, "fan-out's answer to a mark of "+sid+" at N "+strconv.FormatUint(n, 10), func() (native.MarkAnswer, bool) {
		id, _ := w.mark(t, sid, binding, n)
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			if a, _, ok := w.answerTo(t, sid, id); ok {
				return a, true
			}
		}
		return native.MarkAnswer{}, false
	})
}

// requireNoAnswer fails the test where fan-out answers sid's mark of publication id id within wait.
func (w *marksWorld) requireNoAnswer(t *testing.T, what, sid, id string, wait time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(wait); ; time.Sleep(100 * time.Millisecond) {
		if a, _, ok := w.answerTo(t, sid, id); ok {
			t.Fatalf("%s: fan-out answered the mark %s of %s with %+v, want no answer", what, id, sid, a)
		}
		if time.Now().After(deadline) {
			return
		}
	}
}

// record is sid's record, read at envoy_session_marks' leader, with its revision; false for none.
func (w *marksWorld) record(t *testing.T, sid string) (native.MarkRecord, uint64, bool) {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+sid)
	if errors.Is(err, bus.ErrNoMessage) {
		return native.MarkRecord{}, 0, false
	}
	if err != nil {
		t.Fatalf("read %s's record: %v", sid, err)
	}
	if natsgo.Header(msg.Header).Get("KV-Operation") != "" {
		return native.MarkRecord{}, 0, false
	}
	rec, err := native.DecodeMarkRecord(msg.Data)
	if err != nil {
		t.Fatalf("%s's record does not decode: %v", sid, err)
	}
	return rec, msg.Sequence, true
}

// awaitRecord waits until sid's record stands with N n.
func (w *marksWorld) awaitRecord(t *testing.T, sid string, n uint64) native.MarkRecord {
	t.Helper()
	return testwait.Until(t, "the record of "+sid+" at N "+strconv.FormatUint(n, 10), func() (native.MarkRecord, bool) {
		rec, _, ok := w.record(t, sid)
		return rec, ok && rec.N == n
	})
}

// copyOf is sid's copy in envoy_fanout, read at its leader; false for none.
func (w *marksWorld) copyOf(t *testing.T, sid string) (native.MarkCopy, bool) {
	t.Helper()
	stream := "KV_" + native.FanoutBucket
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.FanoutBucket+"."+native.MarkCopyKeyPrefix+sid)
	if errors.Is(err, bus.ErrNoMessage) {
		return native.MarkCopy{}, false
	}
	if err != nil {
		t.Fatalf("read %s's copy: %v", sid, err)
	}
	if natsgo.Header(msg.Header).Get("KV-Operation") != "" {
		return native.MarkCopy{}, false
	}
	c, err := native.DecodeMarkCopy(msg.Data)
	if err != nil {
		t.Fatalf("%s's copy does not decode: %v", sid, err)
	}
	return c, true
}

// storedAt is the stored time of ENVOY_NOTIFICATIONS' message at seq.
func (w *marksWorld) storedAt(t *testing.T, seq uint64) time.Time {
	t.Helper()
	msg, err := w.ops.Leader(bus.Stream).MessageAt(testnats.Context(t), bus.Stream, seq)
	if err != nil {
		t.Fatalf("read %s at %d: %v", bus.Stream, seq, err)
	}
	return msg.Time
}

// within is a context bounded by d, for a step that must answer soon.
func within(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(testnats.Context(t), d)
	t.Cleanup(cancel)
	return ctx
}
