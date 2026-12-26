//go:build natslive

package markcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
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
	ReadStarted     time.Time
	ReadCompleted   time.Time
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
	readStarted := time.Now()
	_, key := sixthOwnerKey(t, r)
	if key.Holder != a.holder || key.Term != a.term || key.ControlFenceSeq == nil {
		t.Fatalf("sixth control fence: target=%s/%d owner key=%+v", a.holder, a.term, key)
	}
	status, err := r.Ops.Leader(topology.ControlStream).StreamStatus(testnats.Context(t), topology.ControlStream, "")
	if err != nil || status.ID == "" || status.ServerTime.IsZero() {
		t.Fatalf("read sixth control stream settings: status=%+v error=%v", status, err)
	}
	f := sixthFenceReceipt{ReadStarted: readStarted, Stream: topology.ControlStream, StreamID: status.ID, Sequence: *key.ControlFenceSeq,
		ConfiguredAge: status.MaxAge, ServerTime: status.ServerTime, RefreshEvery: opts.FenceRefreshEvery, PassEvery: opts.AuthorityPassEvery, RequiredThrough: through}
	msg, err := r.Ops.Leader(topology.ControlStream).MessageAt(testnats.Context(t), topology.ControlStream, f.Sequence)
	f.ReadCompleted = time.Now()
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
	f.ReadStarted = time.Now()
	f.ReadCompleted = time.Time{}
	f.ReadError = ""
	status, err := r.Ops.Leader(f.Stream).StreamStatus(testnats.Context(t), f.Stream, "")
	if err != nil {
		t.Fatalf("read sixth current fence age: %v", err)
	}
	if status.ID != f.StreamID || status.MaxAge != f.ConfiguredAge || status.ServerTime.IsZero() {
		t.Fatalf("sixth current fence stream changed: identity=%s age=%s, captured identity=%s age=%s", status.ID, status.MaxAge, f.StreamID, f.ConfiguredAge)
	}
	f.ServerTime = status.ServerTime
	msg, err := r.Ops.Leader(f.Stream).MessageAt(testnats.Context(t), f.Stream, f.Sequence)
	f.ReadCompleted = time.Now()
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

var (
	errSixthStoppedWithoutCheckpoint = errors.New("original stopped without its frontier-free checkpoint request")
	errSixthWrongStop                = errors.New("original acquisition stop does not match its checkpoint's server refusal")
)

func sixthRefusalSnapshot(trace *fanouttest.SocketTrace, stop func() error) ([]fanouttest.Exchange, error) {
	stopped := stop()
	return trace.Exchanges(), stopped
}

func sixthCheckpointRefusal(a sixthAcquisition, exchanges []fanouttest.Exchange, stopped error, replaced bool) (string, bool, error) {
	var request *fanouttest.Exchange
	for i := range exchanges {
		if exchanges[i].Subject != fanouttest.StateSubject(listenerwire.CheckpointKey(0)) {
			continue
		}
		if request != nil {
			return "", false, errors.New("original checkpoint request is ambiguous")
		}
		request = &exchanges[i]
	}
	if request == nil {
		if stopped != nil || replaced {
			return "", false, fmt.Errorf("%w: %v", errSixthStoppedWithoutCheckpoint, stopped)
		}
		return "no original-term checkpoint request yet", false, nil
	}
	e := *request
	if sixthHeader(e.Header, jetstream.ExpectedLastSubjSeqHeader) != strconv.FormatUint(a.revision, 10) || sixthHeader(e.Header, jetstream.ExpectedLastSubjSeqSubjHeader) != fanouttest.StateSubject(store.OwnerKey(0)) {
		return "", false, errors.New("a checkpoint from a different acquisition cannot satisfy the original-term proof")
	}
	var fields map[string]json.RawMessage
	cp, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](e.Data)
	if err != nil || json.Unmarshal(e.Data, &fields) != nil {
		return "", false, fmt.Errorf("original checkpoint request does not decode: body=%q error=%v", e.Data, err)
	}
	_, carriesFrontier := fields["ends_frontier_at"]
	if carriesFrontier || !cp.EndsFrontierAt.IsZero() || sixthHeader(e.Header, "Nats-Batch-Commit") != "1" || sixthHeader(e.Header, "Nats-Batch-Id") == "" || sixthHeader(e.Header, jetstream.ExpectedStreamHeader) != fanouttest.StateStream {
		return "", false, errors.New("original stale checkpoint must be an actual frontier-free state-batch commit under the original owner revision")
	}
	if len(e.Replies) == 0 {
		if stopped != nil || replaced {
			return "", false, errors.New("original stopped without its checkpoint's actual server reply")
		}
		return "original checkpoint awaits its actual server reply", false, nil
	}
	if len(e.Replies) != 1 {
		return "", false, errors.New("original checkpoint server reply is ambiguous")
	}
	reply := e.Replies[0]
	if e.Connection <= 0 || e.ReplySubject == "" || reply.Read <= e.Wrote || reply.Status != "" {
		return "", false, errors.New("original checkpoint has no causal paired server reply")
	}
	for i := range exchanges {
		other := &exchanges[i]
		if other != request && other.Connection == e.Connection && other.ReplySubject == e.ReplySubject {
			return "", false, errors.New("original checkpoint reply subject is shared by another request")
		}
	}
	var answer struct {
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil || answer.Error == nil || (answer.Error.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequence && answer.Error.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequenceConstant) {
		return "", false, fmt.Errorf("original checkpoint has no server owner-condition refusal: body=%q error=%v", reply.Data, err)
	}
	if stopped == nil {
		return "server refused the original checkpoint; awaiting that term's stop", false, nil
	}
	var stop *store.StopError
	var refused *jetstream.APIError
	if !errors.Is(stopped, store.ErrStateWriteRefused) || !errors.As(stopped, &stop) || stop.Term != a.term || stop.Partition != 0 || !errors.Is(stop.Cause, store.ErrStateWriteRefused) || !errors.As(stop.Err, &refused) || refused.ErrorCode != answer.Error.ErrorCode || !strings.Contains(stop.Err.Error(), "commit the checkpoint") || !strings.Contains(stop.Err.Error(), "state batch "+sixthHeader(e.Header, "Nats-Batch-Id")) {
		return "", false, fmt.Errorf("%w: original acquisition stop=%v, want exact term %d ErrStateWriteRefused from this checkpoint's server refusal %+v", errSixthWrongStop, stopped, a.term, answer.Error)
	}
	return fmt.Sprintf("holder=%s term=%d pointer=%p revision=%d refused=%+v stop=%v", a.holder, a.term, a.p, a.revision, answer.Error, stopped), true, nil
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
		replaced := o.f.Owner(0) != o.acquisition.p
		snapshot, stopped := sixthRefusalSnapshot(o.ordinary, o.acquisition.p.Err)
		result, ready, err := sixthCheckpointRefusal(o.acquisition, fanouttest.Since(snapshot, after), stopped, replaced)
		if err != nil {
			switch {
			case errors.Is(err, errSixthStoppedWithoutCheckpoint):
				o.acquisition.phase(t, r, "original-stopped-without-checkpoint", nil)
			case errors.Is(err, errSixthWrongStop):
				o.acquisition.phase(t, r, "original-wrong-stop", nil)
			}
			t.Fatal(err)
		}
		if ready {
			owner := o.owner.Load()
			if owner == nil || owner.Err() != stopped || owner.Revision() != o.acquisition.revision || o.f.Owner(0) != o.acquisition.p {
				o.acquisition.phase(t, r, "original-wrong-stop", nil)
				t.Fatalf("original acquisition identity changed after its checkpoint's refusal: %s", result)
			}
		}
		return result, ready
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

func sixthRequireLandedCreate(t *testing.T, r *Rig, o *sixthOriginal, current sixthAcquisition) store.Record {
	t.Helper()
	stateID := r.StreamIdentity(t, fanouttest.StateStream)
	marksID := r.StreamIdentity(t, "KV_"+native.MarksBucket)
	landed := testwait.Until(t, "the original acquisition's held create to land", func() (store.Record, bool) {
		current.requireCurrent(t, r, "landed-create")
		msg, ok := r.MarksAt(t, native.MarkRecordKeyPrefix+heldSession)
		if !ok {
			return store.Record{}, false
		}
		rec, err := native.DecodeMarkRecord(msg.Data)
		if err != nil || rec.Term.Counter != o.acquisition.term || rec.Term.StreamID != stateID || rec.N != 1 || rec.Ended != nil {
			t.Fatalf("landed create belongs to a different acquisition or mark: %+v error=%v; original term=%d state identity=%s", rec, err, o.acquisition.term, stateID)
		}
		return store.Record{Found: true, Value: msg.Data, Revision: msg.Sequence, StreamID: marksID}, true
	})
	testwait.Until(t, "the exact landed create's real pinned acknowledgement", func() (string, bool) {
		current.requireCurrent(t, r, "landed-create-acknowledgement")
		for _, e := range o.pinned.Exchanges() {
			if e.Subject != "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+heldSession || !bytes.Equal(e.Data, landed.Value) {
				continue
			}
			reply, answered := e.Last()
			var ack struct {
				Stream   string              `json:"stream"`
				Sequence uint64              `json:"seq"`
				Error    *jetstream.APIError `json:"error"`
			}
			if !answered || json.Unmarshal(reply.Data, &ack) != nil || ack.Error != nil || ack.Stream != "KV_"+native.MarksBucket || ack.Sequence != landed.Revision {
				continue
			}
			sixthLogExchange(t, "pinned-landed-create", e)
			t.Logf("sixth create acknowledged: observed_at=%s revision=%d stream_identity=%s original_holder=%s original_term=%d original_pointer=%p", time.Now().Format(time.RFC3339Nano), landed.Revision, landed.StreamID, o.acquisition.holder, o.acquisition.term, o.acquisition.p)
			return fmt.Sprintf("revision=%d stream_identity=%s reply_read_at=%s", landed.Revision, landed.StreamID, reply.ReadAt.Format(time.RFC3339Nano)), true
		}
		return "the exact landed create has no successful pinned acknowledgement yet", false
	})
	return landed
}

type sixthRecordRead struct {
	Attempt          uint64
	Holder           string
	Term             uint64
	PartitionPointer string
	Entered          time.Time
	HookEntered      time.Time
	HookSignaled     time.Time
	Observed         time.Time
	ReleaseRequested time.Time
	HookReleased     time.Time
	Returned         time.Time
	Found            bool
	Revision         uint64
	StreamID         string
	Value            []byte
	ReadError        string
	target           *sixthAcquisition
}

type sixthRecordReads struct {
	t        *testing.T
	mu       sync.Mutex
	target   *sixthAcquisition
	armedAt  time.Time
	streamID string
	calls    []*sixthRecordRead
	active   map[*sixthRecordRead]bool
	held     *sixthRecordRead
	boundary string
	hold     *vcopyHold
}

type sixthRecordStore struct {
	scan.MarkStore
	reads *sixthRecordReads
}

func newSixthRecordReads(t *testing.T) *sixthRecordReads {
	t.Helper()
	return &sixthRecordReads{t: t, active: map[*sixthRecordRead]bool{}, hold: newVcopyHold(t)}
}

func (s sixthRecordStore) Record(ctx context.Context, sid string) (store.Record, error) {
	if sid != heldSession {
		return s.MarkStore.Record(ctx, sid)
	}
	h := s.reads
	h.mu.Lock()
	call := &sixthRecordRead{Attempt: uint64(len(h.calls) + 1), Entered: time.Now(), target: h.target}
	if a := call.target; a != nil {
		call.Holder, call.Term, call.PartitionPointer = a.holder, a.term, fmt.Sprintf("%p", a.p)
	}
	h.calls = append(h.calls, call)
	h.active[call] = true
	h.logLocked("record-entry", call)
	h.mu.Unlock()
	record, err := s.MarkStore.Record(ctx, sid)
	h.mu.Lock()
	call.Returned, call.Found, call.Revision, call.StreamID, call.Value = time.Now(), record.Found, record.Revision, record.StreamID, bytes.Clone(record.Value)
	if err != nil {
		call.ReadError = err.Error()
	}
	delete(h.active, call)
	h.logLocked("record-return", call)
	h.mu.Unlock()
	return record, err
}

func (h *sixthRecordReads) logLocked(phase string, call *sixthRecordRead) {
	data, err := json.Marshal(struct {
		At       time.Time
		Phase    string
		ArmedAt  time.Time
		Boundary string
		Read     *sixthRecordRead
	}{time.Now(), phase, h.armedAt, h.boundary, call})
	if err != nil {
		h.t.Errorf("encode sixth record-read receipt: %v", err)
		return
	}
	h.t.Logf("sixth record-read receipt: %s", data)
}

func (h *sixthRecordReads) options(opts service.Options) service.Options {
	opts.LagReadHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
		return sixthRecordStore{MarkStore: s, reads: h}
	}
	opts.Marks.TestHooks = &service.MarksTestHooks{Writes: store.MarkWriteHooks{AfterRecordRead: h.afterRead}}
	return opts
}

func (h *sixthRecordReads) afterRead(sid string) {
	if sid != heldSession {
		return
	}
	h.mu.Lock()
	if len(h.active) != 1 {
		h.boundary = fmt.Sprintf("AfterRecordRead cannot identify one real Record call: %d active calls", len(h.active))
		h.logLocked("hook-unattributed", nil)
		h.mu.Unlock()
		return
	}
	var call *sixthRecordRead
	for active := range h.active {
		call = active
	}
	call.HookEntered = time.Now()
	h.logLocked("after-leader-response-before-identity", call)
	a := h.target
	if a == nil || call.target != a || h.held != nil {
		h.mu.Unlock()
		return
	}
	if _, pending := a.p.MarkPending(heldSession).(marks.PendingWrittenBack); !pending || a.p.Err() != nil || a.f.Owner(0) != a.p {
		h.boundary = "the first armed record hook did not retain the captured PendingWrittenBack acquisition"
		h.logLocked("hook-ineligible", call)
		h.mu.Unlock()
		return
	}
	h.held = call
	h.hold.reachOnce.Do(func() {
		call.HookSignaled = time.Now()
		close(h.hold.reached)
	})
	h.logLocked("hook-signaled-hold", call)
	h.mu.Unlock()
	<-h.hold.released
	h.mu.Lock()
	call.HookReleased = time.Now()
	h.logLocked("hook-released-before-identity", call)
	h.mu.Unlock()
}

func (h *sixthRecordReads) armAndAwait(t *testing.T, r *Rig, a sixthAcquisition) {
	t.Helper()
	a.requireCurrent(t, r, "arming-earlier-record-read")
	if _, ok := a.p.MarkPending(heldSession).(marks.PendingWrittenBack); !ok {
		t.Fatal("arm earlier read: the captured acquisition is not PendingWrittenBack")
	}
	h.mu.Lock()
	h.target, h.armedAt = &a, time.Now()
	h.logLocked("main-armed", nil)
	h.mu.Unlock()
	if rec, ok := r.Record(t, heldSession); ok {
		t.Fatalf("arm earlier read: the original create already stands: %+v", rec)
	}
	streamID := r.StreamIdentity(t, "KV_"+native.MarksBucket)
	h.mu.Lock()
	h.streamID = streamID
	h.mu.Unlock()
	testwait.Until(t, "the first eligible real absent-record response to reach the current acquisition's hook", func() (string, bool) {
		a.requireCurrent(t, r, "awaiting-earlier-record-hook")
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.boundary != "" {
			t.Fatal(h.boundary)
		}
		select {
		case <-h.hold.reached:
			h.held.Observed = time.Now()
			h.logLocked("main-observed-hook-hold", h.held)
			return fmt.Sprintf("attempt=%d entered=%s hook_entered=%s hook_signaled=%s", h.held.Attempt, h.held.Entered, h.held.HookEntered, h.held.HookSignaled), true
		default:
			return "the captured acquisition has not admitted its first eligible read hook", false
		}
	})
	h.requireHeld(t, r, a, "earlier-record-hook-admitted")
	if rec, ok := r.Record(t, heldSession); ok {
		t.Fatalf("held leader response must precede the original create: %+v", rec)
	}
}

func (h *sixthRecordReads) requireHeld(t *testing.T, r *Rig, a sixthAcquisition, phase string) {
	t.Helper()
	a.requireCurrent(t, r, phase)
	pending := a.p.MarkPending(heldSession)
	if _, ok := pending.(marks.PendingWrittenBack); !ok {
		t.Fatalf("%s: pending=%T value=%+v, want PendingWrittenBack", phase, pending, pending)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.boundary != "" || h.held == nil || h.held.Entered.Before(h.armedAt) || h.held.HookSignaled.IsZero() || !h.held.Returned.IsZero() || !h.held.HookReleased.IsZero() || !h.held.ReleaseRequested.IsZero() {
		t.Fatalf("%s: held read=%+v boundary=%s", phase, h.held, h.boundary)
	}
	h.logLocked(phase, h.held)
}

func (h *sixthRecordReads) releaseAndAwaitSettlement(t *testing.T, r *Rig, a sixthAcquisition, landed store.Record) {
	t.Helper()
	h.requireHeld(t, r, a, "before-absent-read-release")
	h.mu.Lock()
	h.held.ReleaseRequested = time.Now()
	h.logLocked("main-releasing-absent-response", h.held)
	h.mu.Unlock()
	h.hold.Release()
	testwait.Until(t, "a later real read of the exact landed create and natural pending settlement", func() (string, bool) {
		a.requireCurrent(t, r, "settling-after-absent-response")
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.boundary != "" {
			t.Fatal(h.boundary)
		}
		held := h.held
		if held.Returned.IsZero() {
			return "the held absent response has not returned through identity confirmation", false
		}
		if held.ReadError != "" || held.Found || held.Revision != 0 || len(held.Value) != 0 || held.StreamID != h.streamID || held.HookReleased.IsZero() || held.HookReleased.Before(held.ReleaseRequested) {
			t.Fatalf("the initially held read did not return real absence under its original stream identity: %+v; want identity=%s", held, h.streamID)
		}
		var later *sixthRecordRead
		for _, call := range h.calls {
			if call.Attempt > held.Attempt && call.target == held.target && !call.Entered.Before(held.Returned) && !call.Returned.IsZero() && call.ReadError == "" && call.Found && call.Revision == landed.Revision && call.StreamID == landed.StreamID && bytes.Equal(call.Value, landed.Value) {
				later = call
				break
			}
		}
		pending := a.p.MarkPending(heldSession)
		_, settled := pending.(marks.NotPending)
		if later == nil {
			if settled {
				t.Fatal("pending settled without a later real read of the exact landed create; releasing held absence is not evidence of that read")
			}
			return fmt.Sprintf("held absent attempt=%d returned=%s; awaiting a later exact record read", held.Attempt, held.Returned), false
		}
		if !settled {
			return fmt.Sprintf("later exact read attempt=%d; pending=%T value=%+v", later.Attempt, pending, pending), false
		}
		view, standing := a.p.MarkView(heldSession).(protocol.Standing)
		rec, err := native.DecodeMarkRecord(landed.Value)
		copy, _, found := r.MarkCopyOf(t, heldSession)
		if err != nil || !standing || !SameMark(view.Record, rec) || view.Record.Ended != nil || !found || !CopiesRecord(copy, rec) {
			t.Fatalf("natural settlement does not stand on the exact landed create: view=%+v copy=%+v found=%t record=%+v decode_error=%v", view, copy, found, rec, err)
		}
		h.logLocked("main-observed-later-read-and-settlement", later)
		return fmt.Sprintf("held_absent_attempt=%d later_landed_attempt=%d revision=%d stream_identity=%s pending=%T", held.Attempt, later.Attempt, later.Revision, later.StreamID, pending), true
	})
}
