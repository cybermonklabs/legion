//go:build natslive

package markcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type sixthOwnerStore struct {
	scan.MarkStore
	owner *atomic.Pointer[store.Owner]
}

func (s sixthOwnerStore) Write(ctx context.Context, owner *store.Owner, w store.MarkWrite) (store.WriteResult, error) {
	s.owner.CompareAndSwap(nil, owner)
	return s.MarkStore.Write(ctx, owner, w)
}

type sixthAcquisition struct {
	f        *Fanout
	p        *scan.Partition
	holder   string
	term     uint64
	revision uint64
}

type sixthFenceReceipt struct {
	Stream          string
	StreamID        string
	Sequence        uint64
	Subject         string
	Stored          time.Time
	ConfiguredAge   time.Duration
	ServerTime      time.Time
	Expires         time.Time
	Remaining       time.Duration
	Present         bool
	ReadError       string
	RefreshEvery    time.Duration
	PassEvery       time.Duration
	RequiredThrough time.Time
	AgeBoundary     bool
}

type sixthPhaseReceipt struct {
	At               time.Time
	Phase            string
	Holder           string
	Term             uint64
	PartitionPointer string
	ObservedPointer  string
	OwnerError       string
	Owned            []uint32
	PendingType      string
	PendingValue     string
	CapturedRevision uint64
	OwnerKey         bus.SubjectMessage
	OwnerRecord      listenerwire.FanoutOwner
	Checkpoint       bus.SubjectMessage
	CheckpointRecord listenerwire.FanoutCheckpoint
	ControlFence     *sixthFenceReceipt
}

func sixthCapture(t *testing.T, r *Rig, f *Fanout) sixthAcquisition {
	t.Helper()
	p := testwait.Until(t, "the sixth replica's first partition-0 acquisition", func() (*scan.Partition, bool) {
		p := f.Owner(0)
		return p, p != nil
	})
	a := sixthAcquisition{f: f, p: p, holder: f.Holder, term: p.Term()}
	msg, key := sixthOwnerKey(t, r)
	a.revision = msg.Sequence
	if key.Holder != a.holder || key.Term != a.term || key.Phase != listenerwire.FanoutPhaseActive || p.Err() != nil || !slices.Equal(f.Owned(), []uint32{0}) {
		t.Fatalf("sixth acquisition: pointer=%p error=%v owned=%v owner=%+v revision=%d", p, p.Err(), f.Owned(), key, msg.Sequence)
	}
	return a
}

func sixthOwnerKey(t *testing.T, r *Rig) (bus.SubjectMessage, listenerwire.FanoutOwner) {
	t.Helper()
	msg, err := r.Ops.Leader(fanouttest.StateStream).LastBySubject(testnats.Context(t), fanouttest.StateStream, fanouttest.StateSubject(store.OwnerKey(0)))
	if err != nil {
		t.Fatalf("read sixth owner key: %v", err)
	}
	key, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](msg.Data)
	if err != nil {
		t.Fatalf("decode sixth owner key at %d: body=%q error=%v", msg.Sequence, msg.Data, err)
	}
	return msg, key
}

func (a sixthAcquisition) phase(t *testing.T, r *Rig, phase string, fence *sixthFenceReceipt) sixthPhaseReceipt {
	t.Helper()
	pending := a.p.MarkPending(heldSession)
	msg, key := sixthOwnerKey(t, r)
	cp, err := r.Ops.Leader(fanouttest.StateStream).LastBySubject(testnats.Context(t), fanouttest.StateStream, fanouttest.StateSubject(listenerwire.CheckpointKey(0)))
	if err != nil {
		t.Fatalf("%s: read sixth checkpoint: %v", phase, err)
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](cp.Data)
	if err != nil {
		t.Fatalf("%s: decode sixth checkpoint: body=%q error=%v", phase, cp.Data, err)
	}
	receipt := sixthPhaseReceipt{
		At: time.Now(), Phase: phase, Holder: a.holder, Term: a.term,
		PartitionPointer: fmt.Sprintf("%p", a.p), ObservedPointer: fmt.Sprintf("%p", a.f.Owner(0)),
		OwnerError: fmt.Sprint(a.p.Err()), Owned: a.f.Owned(), PendingType: fmt.Sprintf("%T", pending), PendingValue: fmt.Sprintf("%+v", pending),
		CapturedRevision: a.revision, OwnerKey: msg, OwnerRecord: key, Checkpoint: cp, CheckpointRecord: checkpoint, ControlFence: fence,
	}
	encoded, err := json.Marshal(receipt)
	if err != nil {
		t.Fatalf("encode sixth phase receipt: %v", err)
	}
	t.Logf("sixth phase receipt: %s", encoded)
	return receipt
}

func (a sixthAcquisition) requireCurrent(t *testing.T, r *Rig, phase string) {
	t.Helper()
	_, key := sixthOwnerKey(t, r)
	if a.f.Owner(0) != a.p || a.p.Err() != nil || !slices.Equal(a.f.Owned(), []uint32{0}) || key.Holder != a.holder || key.Term != a.term || key.Phase != listenerwire.FanoutPhaseActive {
		a.phase(t, r, phase+"-acquisition-changed", nil)
		t.Fatalf("%s: target acquisition changed; no replacement owner is accepted", phase)
	}
}

func (a sixthAcquisition) awaitPending(t *testing.T, r *Rig, phase string) {
	t.Helper()
	testwait.Until(t, phase, func() (string, bool) {
		a.requireCurrent(t, r, phase)
		pending := a.p.MarkPending(heldSession)
		_, ok := pending.(marks.PendingWrittenBack)
		return fmt.Sprintf("holder=%s term=%d pointer=%p pending=%T value=%+v error=%v owned=%v", a.holder, a.term, a.p, pending, pending, a.p.Err(), a.f.Owned()), ok
	})
	if _, ok := vcopyRawKey(t, r, native.FanoutBucket, native.MarkHeldKeyPrefix+heldSession); ok {
		t.Fatalf("%s: markheld.%s stands, want A held pending instead", phase, heldSession)
	}
	a.phase(t, r, phase, nil)
}

func (a sixthAcquisition) fence(t *testing.T, r *Rig, opts service.Options, through time.Time) sixthFenceReceipt {
	t.Helper()
	_, key := sixthOwnerKey(t, r)
	if key.Holder != a.holder || key.Term != a.term || key.ControlFenceSeq == nil {
		t.Fatalf("sixth control fence: target=%s/%d owner key=%+v", a.holder, a.term, key)
	}
	status, err := r.Ops.Leader(topology.ControlStream).StreamStatus(testnats.Context(t), topology.ControlStream, "")
	if err != nil || status.ID == "" || status.ServerTime.IsZero() {
		t.Fatalf("read sixth control stream settings: status=%+v error=%v", status, err)
	}
	f := sixthFenceReceipt{Stream: topology.ControlStream, StreamID: status.ID, Sequence: *key.ControlFenceSeq,
		ConfiguredAge: status.MaxAge, ServerTime: status.ServerTime, RefreshEvery: opts.FenceRefreshEvery, PassEvery: opts.AuthorityPassEvery, RequiredThrough: through}
	msg, err := r.Ops.Leader(topology.ControlStream).MessageAt(testnats.Context(t), topology.ControlStream, f.Sequence)
	if err != nil {
		f.ReadError = err.Error()
		return f
	}
	f.Present, f.Subject, f.Stored = true, msg.Subject, msg.Time
	version, err := listenerwire.DecodeFanout[listenerwire.FanoutFence](msg.Data)
	if err != nil || version.Holder != a.holder || version.Term != a.term {
		t.Fatalf("sixth current control fence at %d: body=%q error=%v target=%s/%d", f.Sequence, msg.Data, err, a.holder, a.term)
	}
	if f.ConfiguredAge > 0 {
		f.Expires = f.Stored.Add(f.ConfiguredAge)
		f.Remaining = f.Expires.Sub(f.ServerTime)
		f.AgeBoundary = !through.IsZero() && !through.Before(f.Expires) || !f.ServerTime.Before(f.Expires)
	}
	return f
}

func (a sixthAcquisition) requireFenceInterval(t *testing.T, r *Rig, phase string, f sixthFenceReceipt) {
	t.Helper()
	a.phase(t, r, phase, &f)
	if !f.Present || f.AgeBoundary {
		t.Fatalf("%s: current-acquisition control-fence age boundary: sequence=%d stored=%s age=%s expires=%s server_time=%s required_through=%s present=%t read_error=%s; no retention, current refresh, traffic or replacement-owner change is authorized", phase, f.Sequence, f.Stored, f.ConfiguredAge, f.Expires, f.ServerTime, f.RequiredThrough, f.Present, f.ReadError)
	}
}

func sixthFenceNow(t *testing.T, r *Rig, f sixthFenceReceipt) sixthFenceReceipt {
	t.Helper()
	status, err := r.Ops.Leader(f.Stream).StreamStatus(testnats.Context(t), f.Stream, "")
	if err != nil {
		t.Fatalf("read sixth current fence age: %v", err)
	}
	if status.ID != f.StreamID || status.MaxAge != f.ConfiguredAge || status.ServerTime.IsZero() {
		t.Fatalf("sixth current fence stream changed: identity=%s age=%s, captured identity=%s age=%s", status.ID, status.MaxAge, f.StreamID, f.ConfiguredAge)
	}
	f.ServerTime = status.ServerTime
	msg, err := r.Ops.Leader(f.Stream).MessageAt(testnats.Context(t), f.Stream, f.Sequence)
	f.Present = err == nil
	if err != nil {
		f.ReadError = err.Error()
	} else if msg.Subject != f.Subject || !msg.Time.Equal(f.Stored) {
		t.Fatalf("sixth current fence at %d changed: %+v, captured subject=%s stored=%s", f.Sequence, msg, f.Subject, f.Stored)
	}
	if f.ConfiguredAge > 0 {
		f.Remaining = f.Expires.Sub(f.ServerTime)
		f.AgeBoundary = !f.RequiredThrough.IsZero() && !f.RequiredThrough.Before(f.Expires) || !f.ServerTime.Before(f.Expires)
	}
	return f
}

func sixthRequireFenceTime(t *testing.T, r *Rig, a sixthAcquisition, f sixthFenceReceipt, phase string) {
	t.Helper()
	if !f.Expires.IsZero() && !time.Now().Before(f.Expires) {
		a.requireFenceInterval(t, r, phase, sixthFenceNow(t, r, f))
	}
}

type sixthOriginal struct {
	f           *Fanout
	acquisition sixthAcquisition
	owner       atomic.Pointer[store.Owner]
	arm         atomic.Bool
	pause       *vcopyHold
	commit      chan error
	ordinary    *fanouttest.SocketTrace
	pinned      *fanouttest.SocketTrace
	refuseLive  *testnats.ReplacedAnswers
	writes      *fanouttest.MarkHooks
}

func startSixthOriginal(t *testing.T, r *Rig, holder string) *sixthOriginal {
	t.Helper()
	o := &sixthOriginal{pause: newVcopyHold(t), commit: make(chan error, 1), writes: fanouttest.NewMarkHooks()}
	opts := r.HookedFanoutOptions(holder, CopyHooks{Writes: o.writes})
	opts.FenceRefreshEvery = 24 * time.Hour
	opts.LagReadHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore { return sixthOwnerStore{MarkStore: s, owner: &o.owner} }
	opts.HoldHooks.Turn = func(ctx context.Context, partition uint32, p *scan.Partition) {
		o.f.mu.Lock()
		o.f.owners[partition] = p
		o.f.mu.Unlock()
		if partition != 0 || !o.arm.CompareAndSwap(true, false) {
			return
		}
		o.pause.wait()
		// Drain the real put's hand-off before the next authority pass can stop
		// this term for a different fence. These are the partition's normal steps,
		// on its own goroutine; no pending view or frontier is set by the test.
		for {
			if err := p.Err(); err != nil {
				o.commit <- err
				return
			}
			if err := p.CheckAbsence(ctx, time.Now()); err != nil {
				o.commit <- err
				return
			}
			if _, settled := p.MarkPending(heldSession).(marks.NotPending); settled {
				o.commit <- p.CommitStep(ctx)
				return
			}
			select {
			case <-ctx.Done():
				o.commit <- ctx.Err()
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	ordinaryURL, ordinary := fanouttest.RelaySocketTrace(t, r.Servers[0].URL())
	pinnedURL, pinned := fanouttest.RelaySocketTrace(t, r.Servers[0].URL())
	proxy := testnats.StartProxy(t, ordinaryURL, testnats.ProxyRecordSubjects())
	o.ordinary, o.pinned = ordinary, pinned
	conn, err := store.DialStorage(t.Name()+"-sixth-original", []string{proxy.URL()}, r.Fanout.Seed, slog.Default())
	if err != nil {
		t.Fatalf("dial sixth original storage connection: %v", err)
	}
	t.Cleanup(conn.Close)
	testwait.Until(t, "the sixth original storage connection", func() (natsgo.Status, bool) { return conn.Status(), conn.Status() == natsgo.CONNECTED })
	opts.Pinned = r.KeepPinned(t, pinnedURL)
	o.f = &Fanout{Holder: holder, Proxy: proxy, conn: conn, owners: map[uint32]*scan.Partition{}}
	s, err := service.Run(conn, opts)
	if err != nil {
		t.Fatalf("run sixth original: %v", err)
	}
	o.f.Service = s
	t.Cleanup(func() { o.f.Stop(t) })
	return o
}

func (o *sixthOriginal) pauseOriginal(t *testing.T, r *Rig) {
	t.Helper()
	o.acquisition = sixthCapture(t, r, o.f)
	o.acquisition.phase(t, r, "original-before-pause", nil)
	o.arm.Store(true)
	o.pause.await(t, "the original acquisition's partition loop to pause")
	owner := o.owner.Load()
	if owner == nil || owner.Term() != o.acquisition.term || owner.Err() != nil || o.f.Owner(0) != o.acquisition.p {
		t.Fatalf("original owner seam: owner=%p partition=%p error=%v", owner, o.acquisition.p, o.acquisition.p.Err())
	}
	o.acquisition.revision = owner.Revision()
	ownerKey, record := sixthOwnerKey(t, r)
	if ownerKey.Sequence != o.acquisition.revision || record.Holder != o.acquisition.holder || record.Term != o.acquisition.term {
		t.Fatalf("original acquisition's captured owner revision does not match the stored key: owner_pointer=%p revision=%d key=%+v record=%+v", owner, o.acquisition.revision, ownerKey, record)
	}
	o.acquisition.phase(t, r, "original-paused-before-liveness-substitution", nil)
	t.Logf("sixth original owner identity: holder=%s term=%d owner_pointer=%p partition_pointer=%p owner_revision=%d", o.acquisition.holder, o.acquisition.term, owner, o.acquisition.p, o.acquisition.revision)
	livenessMark := o.ordinary.Mark()
	body, err := listenerwire.EncodeFanout(listenerwire.FanoutLiveness{Holder: o.acquisition.holder, Term: o.acquisition.term})
	if err != nil {
		t.Fatalf("encode original liveness match: %v", err)
	}
	o.refuseLive = o.f.Proxy.RefuseRequests("$KV."+topology.FanoutLivenessBucket+"."+store.LivenessKey(0), string(body))
	t.Cleanup(o.refuseLive.Release)
	t.Logf("sixth liveness reply substitution: holder=%s term=%d body=%q; matching requests still reach the server, only replies become 503; later acquisitions do not match; original FenceRefreshEvery=%s", o.acquisition.holder, o.acquisition.term, body, 24*time.Hour)
	testwait.Until(t, "the original acquisition's liveness key to age out", func() (bool, bool) {
		o.requireAlive(t, r, "liveness-age")
		_, found := vcopyRawKey(t, r, topology.FanoutLivenessBucket, store.LivenessKey(0))
		return found, !found
	})
	for _, e := range fanouttest.Since(o.ordinary.Exchanges(), livenessMark) {
		if e.Subject == "$KV."+topology.FanoutLivenessBucket+"."+store.LivenessKey(0) {
			sixthLogExchange(t, "ordinary-server-side-liveness", e)
		}
	}
	t.Logf("sixth original liveness replies substituted: holder=%s term=%d requests=%d", o.acquisition.holder, o.acquisition.term, o.refuseLive.Requests())
	if o.refuseLive.Requests() == 0 {
		t.Fatal("the original holder and term's liveness reply substitution matched no request")
	}
	o.acquisition.phase(t, r, "original-paused-liveness-gone", nil)
}

func (o *sixthOriginal) requireAlive(t *testing.T, r *Rig, phase string) {
	t.Helper()
	if o.f.Owner(0) != o.acquisition.p || o.acquisition.p.Err() != nil || o.owner.Load().Err() != nil || o.owner.Load().Term() != o.acquisition.term {
		o.acquisition.phase(t, r, phase+"-original-stopped-early", nil)
		t.Fatalf("%s: original acquisition stopped or was replaced before its stale checkpoint attempt", phase)
	}
}

func sixthHeader(raw []byte, key string) string {
	for line := range strings.SplitSeq(string(raw), "\r\n") {
		name, value, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(name, key) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func sixthLogExchange(t *testing.T, connection string, e fanouttest.Exchange) {
	t.Helper()
	t.Logf("sixth wire: connection=%s socket=%d reply_subject=%s wrote=%d at=%s subject=%s complete_header=%q complete_body=%q", connection, e.Connection, e.ReplySubject, e.Wrote, e.WroteAt.Format(time.RFC3339Nano), e.Subject, e.Header, e.Data)
	for _, reply := range e.Replies {
		t.Logf("sixth wire reply: connection=%s socket=%d reply_subject=%s read=%d at=%s complete_header=%q complete_body=%q", connection, e.Connection, e.ReplySubject, reply.Read, reply.ReadAt.Format(time.RFC3339Nano), reply.Header, reply.Data)
	}
}

func (o *sixthOriginal) requireRefusal(t *testing.T, r *Rig, current sixthAcquisition, frontier time.Time, after int) {
	t.Helper()
	defer func() {
		for _, connection := range []struct {
			name  string
			trace *fanouttest.SocketTrace
		}{{"ordinary", o.ordinary}, {"pinned", o.pinned}} {
			for _, e := range connection.trace.Exchanges() {
				if e.Subject == fanouttest.StateSubject(listenerwire.CheckpointKey(0)) || e.Subject == fanouttest.StateSubject(store.OwnerKey(0)) || e.Subject == "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+heldSession {
					sixthLogExchange(t, connection.name, e)
				}
			}
		}
	}()
	result := testwait.Until(t, "the original term's frontier-free checkpoint request and server refusal", func() (string, bool) {
		current.requireCurrent(t, r, "original-checkpoint-refusal")
		for _, e := range fanouttest.Since(o.ordinary.Exchanges(), after) {
			if e.Subject != fanouttest.StateSubject(listenerwire.CheckpointKey(0)) {
				continue
			}
			if sixthHeader(e.Header, jetstream.ExpectedLastSubjSeqHeader) != strconv.FormatUint(o.acquisition.revision, 10) || sixthHeader(e.Header, jetstream.ExpectedLastSubjSeqSubjHeader) != fanouttest.StateSubject(store.OwnerKey(0)) {
				sixthLogExchange(t, "ordinary", e)
				t.Fatal("a checkpoint from a different acquisition cannot satisfy the original-term proof")
			}
			var fields map[string]json.RawMessage
			cp, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](e.Data)
			if err != nil || json.Unmarshal(e.Data, &fields) != nil {
				t.Fatalf("original checkpoint request does not decode: body=%q error=%v", e.Data, err)
			}
			_, carriesFrontier := fields["ends_frontier_at"]
			if carriesFrontier || !cp.EndsFrontierAt.IsZero() || sixthHeader(e.Header, "Nats-Batch-Commit") != "1" || sixthHeader(e.Header, "Nats-Batch-Id") == "" || sixthHeader(e.Header, jetstream.ExpectedStreamHeader) != fanouttest.StateStream {
				sixthLogExchange(t, "ordinary", e)
				t.Fatal("original stale checkpoint must be an actual frontier-free state-batch commit under the original owner revision")
			}
			reply, answered := e.Last()
			if !answered {
				return "original checkpoint awaits its actual server reply", false
			}
			var answer struct {
				Error *jetstream.APIError `json:"error"`
			}
			if err := json.Unmarshal(reply.Data, &answer); err != nil || answer.Error == nil || (answer.Error.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequence && answer.Error.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequenceConstant) {
				sixthLogExchange(t, "ordinary", e)
				t.Fatalf("original checkpoint has no server owner-condition refusal: body=%q error=%v", reply.Data, err)
			}
			err = o.acquisition.p.Err()
			if err == nil {
				return "server refused the original checkpoint; awaiting that term's stop", false
			}
			var stop *store.StopError
			var refused *jetstream.APIError
			if !errors.Is(err, store.ErrStateWriteRefused) || !errors.As(err, &stop) || stop.Term != o.acquisition.term || stop.Partition != 0 || !errors.Is(stop.Cause, store.ErrStateWriteRefused) || !errors.As(stop.Err, &refused) || refused.ErrorCode != answer.Error.ErrorCode || !strings.Contains(stop.Err.Error(), "commit the checkpoint") || !strings.Contains(stop.Err.Error(), "state batch "+sixthHeader(e.Header, "Nats-Batch-Id")) || o.owner.Load().Err() != err || o.owner.Load().Revision() != o.acquisition.revision || o.f.Owner(0) != o.acquisition.p {
				o.acquisition.phase(t, r, "original-wrong-stop", nil)
				t.Fatalf("original acquisition stop=%v, want exact term %d ErrStateWriteRefused from this checkpoint's server refusal %+v", err, o.acquisition.term, answer.Error)
			}
			return fmt.Sprintf("holder=%s term=%d pointer=%p revision=%d refused=%+v stop=%v", o.acquisition.holder, o.acquisition.term, o.acquisition.p, o.acquisition.revision, answer.Error, err), true
		}
		if err := o.acquisition.p.Err(); err != nil || o.f.Owner(0) != o.acquisition.p {
			o.acquisition.phase(t, r, "original-stopped-without-checkpoint", nil)
			t.Fatalf("original stopped without its frontier-free checkpoint request: %v", err)
		}
		return "no original-term checkpoint request yet", false
	})
	t.Logf("sixth original checkpoint refusal: %s", result)
	commitErr := testwait.Receive(t, "the original partition's actual CommitStep result", o.commit)
	if !errors.Is(commitErr, store.ErrStateWriteRefused) || commitErr != o.acquisition.p.Err() {
		t.Fatalf("original CommitStep returned %v, want that exact owner's ErrStateWriteRefused stop %v", commitErr, o.acquisition.p.Err())
	}
	current.requireCurrent(t, r, "after-original-refusal")
	o.acquisition.phase(t, r, "original-checkpoint-refused", nil)
	receipt := current.phase(t, r, "current-after-original-refusal", nil)
	if !receipt.CheckpointRecord.EndsFrontierAt.Equal(frontier) || receipt.OwnerKey.Sequence <= o.acquisition.revision {
		t.Fatalf("original stale checkpoint changed the current frontier or owner: %+v", receipt)
	}
	var pinnedCreate bool
	for _, e := range o.pinned.Exchanges() {
		if e.Subject != "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+heldSession {
			continue
		}
		rec, err := native.DecodeMarkRecord(e.Data)
		reply, answered := e.Last()
		var ack struct {
			Stream   string              `json:"stream"`
			Sequence uint64              `json:"seq"`
			Error    *jetstream.APIError `json:"error"`
		}
		if err == nil && rec.Term.Counter == o.acquisition.term && answered && json.Unmarshal(reply.Data, &ack) == nil && ack.Error == nil && ack.Stream == "KV_"+native.MarksBucket && ack.Sequence > 0 {
			pinnedCreate = true
		}
	}
	if !pinnedCreate {
		t.Fatal("original create has no successful real pinned-connection request/reply receipt")
	}
}

func sixthRequireLandedCreate(t *testing.T, r *Rig, o *sixthOriginal, current sixthAcquisition) {
	t.Helper()
	stateID := r.StreamIdentity(t, fanouttest.StateStream)
	testwait.Until(t, "the original acquisition's held create to land", func() (native.MarkRecord, bool) {
		current.requireCurrent(t, r, "landed-create")
		rec, ok := r.Record(t, heldSession)
		if ok && (rec.Term.Counter != o.acquisition.term || rec.Term.StreamID != stateID) {
			t.Fatalf("landed create belongs to a different acquisition: %+v; original term=%d state identity=%s", rec, o.acquisition.term, stateID)
		}
		return rec, ok && rec.N == 1 && rec.Ended == nil
	})
}
