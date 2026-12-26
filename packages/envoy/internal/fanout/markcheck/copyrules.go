//go:build natslive

package markcheck

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// CopyHooks are a replica's test seams in a copy rules case (HookedFanoutOptions): the marks
// store's writes, each partition's mark work and its end reader, and each owner's turn.
type CopyHooks struct {
	Writes *fanouttest.MarkHooks
	Marks  scan.MarksHooks
	Ends   store.EndReaderHooks
	Hold   scan.HoldHooks
}

// HookedFanoutOptions are FanoutOptions(holder) with h's seams.
func (r *Rig) HookedFanoutOptions(holder string, h CopyHooks) service.Options {
	opts := r.FanoutOptions(holder)
	tests := &service.MarksTestHooks{Ends: h.Ends}
	if h.Writes != nil {
		tests.Writes = h.Writes.Hooks()
	}
	opts.Marks.TestHooks = tests
	opts.LagReadHooks = h.Marks
	opts.HoldHooks = h.Hold
	return opts
}

// crashDrain bounds a crashed replica's own end: its connections are cut, so nothing it sends
// arrives, and the bound only keeps its goroutines from outliving the case.
const crashDrain = 15 * time.Second

// Crash ends f as a crash does, once: its proxy cuts every connection and refuses new ones, so the
// replica commits no checkpoint, takes no liveness key out and sends nothing more; then each of
// release runs, so a write a test holds goes on into the cut; then the replica's goroutines end. Its
// partitions pass to another replica only once their liveness keys age out.
func (f *Fanout) Crash(t *testing.T, release ...func()) {
	t.Helper()
	f.once.Do(func() {
		f.Proxy.Cut()
		for _, r := range release {
			r()
		}
		ctx, cancel := context.WithTimeout(context.Background(), crashDrain)
		defer cancel()
		_ = f.Drain(ctx)
		f.conn.Close()
	})
}

// TakeOver has to take partition over from from: from's renewals of the partition's liveness key
// are withheld, so the key ages out while from still runs, deposed, and to takes the partition and
// opens its marks gate.
func (r *Rig) TakeOver(t *testing.T, from, to *Fanout, partition uint32) {
	t.Helper()
	from.Proxy.Withhold("$KV."+topology.FanoutLivenessBucket+"."+store.LivenessKey(partition), "")
	r.AwaitRuns(t, to, partition)
}

// AtScale is d, a record run's stated value, at the build's scale (Settings): d itself in a record
// run, and the scaled run's share of it.
func (r *Rig) AtScale(t *testing.T, d time.Duration) time.Duration {
	t.Helper()
	record := fanouttest.Settings(t, false, fanouttest.Scale{})
	return time.Duration(float64(d) * float64(r.Settings.ReWake) / float64(record.ReWake))
}

// lastAt is subject's last message in stream at its leader; false for none, and for a key-value
// delete or purge marker.
func (r *Rig) lastAt(t *testing.T, stream, subject string) (bus.SubjectMessage, bool) {
	t.Helper()
	msg, err := r.Ops.Leader(stream).LastBySubject(testnats.Context(t), stream, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		return bus.SubjectMessage{}, false
	}
	if err != nil {
		t.Fatalf("read %s in %s at its leader: %v", subject, stream, err)
	}
	return msg, natsgo.Header(msg.Header).Get("KV-Operation") == ""
}

// FanoutAt is key's last message in envoy_fanout, read at its leader; false for none, and for a key
// whose last message is a delete or a purge.
func (r *Rig) FanoutAt(t *testing.T, key string) (bus.SubjectMessage, bool) {
	t.Helper()
	return r.lastAt(t, "KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+key)
}

// MarksAt is key's last message in envoy_session_marks, read at its leader; false for none, and for
// a key whose last message is a delete or a purge.
func (r *Rig) MarksAt(t *testing.T, key string) (bus.SubjectMessage, bool) {
	t.Helper()
	return r.lastAt(t, "KV_"+native.MarksBucket, "$KV."+native.MarksBucket+"."+key)
}

// decoded is msg's value decoded by decode, failing the test where it does not decode.
func decoded[T any](t *testing.T, what string, msg bus.SubjectMessage, decode func([]byte) (T, error)) T {
	t.Helper()
	v, err := decode(msg.Data)
	if err != nil {
		t.Fatalf("%s at %d does not decode: %v", what, msg.Sequence, err)
	}
	return v
}

// MarkCopyOf is sid's copy, markcopy.<sid>, with its revision, read at envoy_fanout's leader; false
// for none.
func (r *Rig) MarkCopyOf(t *testing.T, sid string) (native.MarkCopy, uint64, bool) {
	t.Helper()
	msg, ok := r.FanoutAt(t, native.MarkCopyKeyPrefix+sid)
	if !ok {
		return native.MarkCopy{}, 0, false
	}
	return decoded(t, "markcopy."+sid, msg, native.DecodeMarkCopy), msg.Sequence, true
}

// RecordAt is sid's record, mark.<sid>, with its revision, read at envoy_session_marks' leader;
// false for none.
func (r *Rig) RecordAt(t *testing.T, sid string) (native.MarkRecord, uint64, bool) {
	t.Helper()
	msg, ok := r.MarksAt(t, native.MarkRecordKeyPrefix+sid)
	if !ok {
		return native.MarkRecord{}, 0, false
	}
	return decoded(t, "mark."+sid, msg, native.DecodeMarkRecord), msg.Sequence, true
}

// Reconciled is marks-reconciled, read at envoy_fanout's leader; false for none.
func (r *Rig) Reconciled(t *testing.T) (native.MarksReconciled, bool) {
	t.Helper()
	msg, ok := r.FanoutAt(t, native.MarksReconciledKey)
	if !ok {
		return native.MarksReconciled{}, false
	}
	return decoded(t, native.MarksReconciledKey, msg, native.DecodeMarksReconciled), true
}

// Generation is reconcile-gen, read at envoy_session_marks' leader; false for none.
func (r *Rig) Generation(t *testing.T) (native.ReconcileGen, bool) {
	t.Helper()
	msg, ok := r.MarksAt(t, native.ReconcileGenKey)
	if !ok {
		return native.ReconcileGen{}, false
	}
	return decoded(t, native.ReconcileGenKey, msg, native.DecodeReconcileGen), true
}

// MarkHeldOf is sid's markheld.<sid>, read at envoy_fanout's leader; false for none.
func (r *Rig) MarkHeldOf(t *testing.T, sid string) (native.MarkHeld, bool) {
	t.Helper()
	msg, ok := r.FanoutAt(t, native.MarkHeldKeyPrefix+sid)
	if !ok {
		return native.MarkHeld{}, false
	}
	return decoded(t, "markheld."+sid, msg, native.DecodeMarkHeld), true
}

// HeldStands reports whether sid's held.<sid> stands in envoy_session_marks.
func (r *Rig) HeldStands(t *testing.T, sid string) bool {
	t.Helper()
	_, ok := r.MarksAt(t, native.HeldKeyPrefix+sid)
	return ok
}

// putValue puts value on key of bucket as the operator of its account, and returns its sequence.
func (r *Rig) putValue(t *testing.T, bucket, key string, value []byte) uint64 {
	t.Helper()
	ack, err := r.Ops.JetStream("KV_"+bucket).Publish(testnats.Context(t), "$KV."+bucket+"."+key, value)
	if err != nil {
		t.Fatalf("put %s into %s: %v", key, bucket, err)
	}
	return ack.Sequence
}

// encoded is v encoded by encode, failing the test where it does not encode.
func encoded[T any](t *testing.T, what string, v T, encode func(T) ([]byte, error)) []byte {
	t.Helper()
	value, err := encode(v)
	if err != nil {
		t.Fatalf("encode %s: %v", what, err)
	}
	return value
}

// PutMarkCopy puts c as sid's copy into envoy_fanout, as the operator, and returns its revision.
func (r *Rig) PutMarkCopy(t *testing.T, sid string, c native.MarkCopy) uint64 {
	t.Helper()
	return r.putValue(t, native.FanoutBucket, native.MarkCopyKeyPrefix+sid, encoded(t, "the copy of "+sid, c, native.EncodeMarkCopy))
}

// PutMarkRecord puts rec as sid's record into envoy_session_marks, as the operator, and returns its
// revision.
func (r *Rig) PutMarkRecord(t *testing.T, sid string, rec native.MarkRecord) uint64 {
	t.Helper()
	return r.putValue(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid, encoded(t, "the record of "+sid, rec, native.EncodeMarkRecord))
}

// PutFanoutValue puts value on key of envoy_fanout, as the operator, and returns its revision.
func (r *Rig) PutFanoutValue(t *testing.T, key string, value []byte) uint64 {
	t.Helper()
	return r.putValue(t, native.FanoutBucket, key, value)
}

// PutMarksValue puts value on key of envoy_session_marks, as the operator, and returns its
// revision.
func (r *Rig) PutMarksValue(t *testing.T, key string, value []byte) uint64 {
	t.Helper()
	return r.putValue(t, native.MarksBucket, key, value)
}

// DeleteMessage removes stream's message at seq by STREAM.MSG.DELETE, as the operator of its
// account, leaving no marker.
func (r *Rig) DeleteMessage(t *testing.T, stream string, seq uint64) {
	t.Helper()
	s, err := r.Ops.JetStream(stream).Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	if err := s.DeleteMsg(testnats.Context(t), seq); err != nil {
		t.Fatalf("delete %s's message at %d: %v", stream, seq, err)
	}
}

// DeleteKey puts a key-value delete marker on key of bucket, as the operator, so the key reads
// missing.
func (r *Rig) DeleteKey(t *testing.T, bucket, key string) {
	t.Helper()
	msg := &natsgo.Msg{Subject: "$KV." + bucket + "." + key, Header: natsgo.Header{"KV-Operation": []string{"DEL"}}}
	if _, err := r.Ops.JetStream("KV_"+bucket).PublishMsg(testnats.Context(t), msg); err != nil {
		t.Fatalf("delete %s of %s: %v", key, bucket, err)
	}
}

// TimedAnswers are the answers to the requests a proxy carries on one subject whose bodies contain
// one string, each with when the proxy passed it on, unchanged (WatchAnswers).
type TimedAnswers struct {
	mu      sync.Mutex
	answers []TimedAnswer
	r       *testnats.RewrittenAnswers
}

// TimedAnswer is one answer TimedAnswers kept.
type TimedAnswer struct {
	testnats.Answer
	At time.Time
}

// WatchAnswers keeps each answer proxy passes on to a request on subject whose body contains
// contains, until the test ends.
func WatchAnswers(t *testing.T, proxy *testnats.Proxy, subject, contains string) *TimedAnswers {
	t.Helper()
	w := &TimedAnswers{}
	w.r = proxy.RewriteAnswers(subject, contains, func(a testnats.Answer) testnats.Answer {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.answers = append(w.answers, TimedAnswer{Answer: a, At: time.Now()})
		return a
	})
	t.Cleanup(w.r.Release)
	return w
}

// Answers are the answers kept so far, in the order passed on.
func (w *TimedAnswers) Answers() []TimedAnswer {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]TimedAnswer(nil), w.answers...)
}

// ErrCode is the JetStream error code an answer carries, 0 for none.
func ErrCode(a testnats.Answer) int {
	var answer struct {
		Error *struct {
			Code int `json:"err_code"`
		} `json:"error"`
	}
	if json.Unmarshal(a.Data, &answer) != nil || answer.Error == nil {
		return 0
	}
	return answer.Error.Code
}

// RestoreFanout restores envoy_fanout alone from snap, as the operator of its account, under a new
// identity, which it answers: run while no replica of fan-out runs, as under the writer hold.
func (r *Rig) RestoreFanout(t *testing.T, snap fanouttest.BucketSnapshot) string {
	t.Helper()
	identity := id.New()
	fanouttest.RestoreBucket(t, r.Ops, native.FanoutBucket, snap, r.partitions, identity, "restore-"+native.FanoutBucket+"-"+identity)
	return identity
}

// RestoreWakesOf are the restore wakes on owner's lane, in the order stored.
func (r *Rig) RestoreWakesOf(t *testing.T, owner string) []LaneMessage {
	t.Helper()
	var out []LaneMessage
	for _, m := range r.Lane(t, owner) {
		if m.MarksRestored != nil {
			out = append(out, m)
		}
	}
	return out
}

// AwaitCopy waits until sid's copy, or its absence, holds, and answers it.
func (r *Rig) AwaitCopy(t *testing.T, what, sid string, holds func(native.MarkCopy, bool) bool) native.MarkCopy {
	t.Helper()
	return testwait.Until(t, what, func() (native.MarkCopy, bool) {
		c, _, ok := r.MarkCopyOf(t, sid)
		return c, holds(c, ok)
	})
}

// AwaitRecordOf waits until sid's record, or its absence, holds, and answers it.
func (r *Rig) AwaitRecordOf(t *testing.T, what, sid string, holds func(native.MarkRecord, bool) bool) native.MarkRecord {
	t.Helper()
	return testwait.Until(t, what, func() (native.MarkRecord, bool) {
		rec, _, ok := r.RecordAt(t, sid)
		return rec, holds(rec, ok)
	})
}

// AwaitReconciled waits until marks-reconciled holds.
func (r *Rig) AwaitReconciled(t *testing.T, what string, holds func(native.MarksReconciled) bool) native.MarksReconciled {
	t.Helper()
	return testwait.Until(t, what, func() (native.MarksReconciled, bool) {
		m, ok := r.Reconciled(t)
		return m, ok && holds(m)
	})
}

// SeriesSample is one sample of a series f serves: its labels and its value.
type SeriesSample struct {
	Labels map[string]string
	Value  float64
}

// Series are f's samples of the series name now (Scrape).
func (f *Fanout) Series(t *testing.T, name string) []SeriesSample {
	t.Helper()
	var out []SeriesSample
	for key, value := range f.Scrape(t) {
		series, labels, _ := strings.Cut(key, "{")
		if series != name {
			continue
		}
		s := SeriesSample{Labels: map[string]string{}, Value: value}
		for pair := range strings.SplitSeq(strings.TrimSuffix(labels, "}"), ",") {
			k, v, ok := strings.Cut(pair, "=")
			if !ok {
				continue
			}
			unquoted, err := strconv.Unquote(v)
			if err != nil {
				t.Fatalf("%s's label %s=%s is not quoted", name, k, v)
			}
			s.Labels[k] = unquoted
		}
		out = append(out, s)
	}
	return out
}

// ReconcileHeld is f's envoy_marks_reconcile_held sample of partition at step and key, 0 where it
// serves none.
func (f *Fanout) ReconcileHeld(t *testing.T, partition uint32, step, key string) float64 {
	t.Helper()
	for _, s := range f.Series(t, service.ReconcileHeldSeries) {
		if s.Labels["partition"] == listenerwire.PartitionToken(partition) && s.Labels["step"] == step && s.Labels["key"] == key {
			return s.Value
		}
	}
	return 0
}

// HeldSessions is f's envoy_marks_held_sessions sample of partition, 0 where it serves none.
func (f *Fanout) HeldSessions(t *testing.T, partition uint32) float64 {
	t.Helper()
	for _, s := range f.Series(t, service.HeldSessionsSeries) {
		if s.Labels["partition"] == listenerwire.PartitionToken(partition) {
			return s.Value
		}
	}
	return 0
}

// RegisteredContext is session sid's context 1, naming the rig's owner at binding, registered.
func (r *Rig) RegisteredContext(t *testing.T, sid string, binding uint64) *fanouttest.HeadContext {
	t.Helper()
	c := r.Context(sid, 1, binding)
	c.Register()
	r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
	return c
}

// MarkAnswered publishes the rig owner's mark of sid at n of binding (Mark) and waits for its first
// answer, which it answers with the mark's publication id and P.
func (r *Rig) MarkAnswered(t *testing.T, sid string, binding, n uint64) (LaneAnswer, string, uint64) {
	t.Helper()
	id, p := r.Mark(t, sid, binding, n)
	return r.AwaitAnswer(t, sid, id), id, p
}

// MarkApplied is MarkAnswered, failing the test unless the answer is applied.
func (r *Rig) MarkApplied(t *testing.T, sid string, binding, n uint64) (string, uint64) {
	t.Helper()
	answer, id, p := r.MarkAnswered(t, sid, binding, n)
	if answer.Applied == nil {
		t.Fatalf("the mark of %s at N %d of binding %d (P %d) is answered %+v, want applied", sid, n, binding, p, answer.MarkAnswer)
	}
	return id, p
}

// SameMark reports whether a and b are one write of one mark: its N, publication id, version and
// term.
func SameMark(a, b native.MarkRecord) bool {
	return a.N == b.N && a.PublicationID == b.PublicationID && a.Version == b.Version && a.Term == b.Term
}

// CopiesRecord reports whether c is the copy of rec alone: rec's write, with no pending mark.
func CopiesRecord(c native.MarkCopy, rec native.MarkRecord) bool {
	return c.Record != nil && SameMark(*c.Record, rec) && c.Pending == nil && c.Tombstone == nil
}

// AwaitCheckpointPast waits until partition's checkpoint is at or past seq.
func (r *Rig) AwaitCheckpointPast(t *testing.T, partition uint32, seq uint64) {
	t.Helper()
	testwait.Until(t, "partition "+listenerwire.PartitionToken(partition)+"'s checkpoint to pass "+strconv.FormatUint(seq, 10), func() (uint64, bool) {
		got := r.Checkpoint(t, partition)
		return got, got >= seq
	})
}

// FillMarks fills envoy_session_marks, which the case's rig gives a byte limit
// (RigOptions.MarksMaxBytes), with filler keys no reader of fan-out's takes, as the operator, ever
// smaller ones until a byte fits, and answers their sequences.
func (r *Rig) FillMarks(t *testing.T) []uint64 {
	t.Helper()
	var seqs []uint64
	js := r.Ops.JetStream("KV_" + native.MarksBucket)
	for n, size := 0, 0; size < 3; size++ {
		for ; ; n++ {
			ack, err := js.Publish(testnats.Context(t), "$KV."+native.MarksBucket+".filler."+strconv.Itoa(n), make([]byte, []int{1 << 10, 64, 1}[size]))
			if err != nil {
				if !strings.Contains(err.Error(), "maximum bytes exceeded") {
					t.Fatalf("store filler in %s: %v", native.MarksBucket, err)
				}
				break
			}
			seqs = append(seqs, ack.Sequence)
		}
	}
	return seqs
}

// FreeMarks deletes the filler at seqs from envoy_session_marks, as the operator.
func (r *Rig) FreeMarks(t *testing.T, seqs []uint64) {
	t.Helper()
	for _, seq := range seqs {
		r.DeleteMessage(t, "KV_"+native.MarksBucket, seq)
	}
}

// SessionGate holds each call of a hook for a session it names until Release: a test sets Wait as
// the hook.
type SessionGate struct {
	sids     map[string]chan struct{}
	released chan struct{}
	once     sync.Once
	mu       sync.Mutex
}

// NewSessionGate is a gate that holds the calls for sids.
func NewSessionGate(sids ...string) *SessionGate {
	g := &SessionGate{sids: map[string]chan struct{}{}, released: make(chan struct{})}
	for _, sid := range sids {
		g.sids[sid] = make(chan struct{})
	}
	return g
}

// Wait holds a call for sid until Release, once the gate names sid; any other call goes on.
func (g *SessionGate) Wait(sid string) {
	g.mu.Lock()
	reached, ok := g.sids[sid]
	if ok {
		select {
		case <-reached:
		default:
			close(reached)
		}
	}
	g.mu.Unlock()
	if ok {
		<-g.released
	}
}

// Reached is closed once a call for sid reached the gate.
func (g *SessionGate) Reached(sid string) <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sids[sid]
}

// Release lets every held call, and each later one, go on.
func (g *SessionGate) Release() { g.once.Do(func() { close(g.released) }) }

// Signals closes one channel for each session the first time a hook names it: a test sets Fire as
// the hook.
type Signals struct {
	mu    sync.Mutex
	chans map[string]chan struct{}
}

// NewSignals are signals of no session yet.
func NewSignals() *Signals { return &Signals{chans: map[string]chan struct{}{}} }

func (s *Signals) of(sid string) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch, ok := s.chans[sid]
	if !ok {
		ch = make(chan struct{})
		s.chans[sid] = ch
	}
	return ch
}

// Fire closes sid's channel, once.
func (s *Signals) Fire(sid string) {
	ch := s.of(sid)
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-ch:
	default:
		close(ch)
	}
}

// Of is closed once Fire names sid.
func (s *Signals) Of(sid string) <-chan struct{} { return s.of(sid) }

// UnreadableKeys has a partition's marks store (scan.MarksHooks.MarkStore, Wrap) answer the reads
// of the keys it names as keys the stream lists and cannot read (store.ErrKeyUnavailable), each
// until the test lets it read: keys of envoy_fanout (a markcopy.<sid>, marks-identity, wake-key)
// and of envoy_session_marks (fanout-identity, ends-identity), each while it holds a value, and the
// records of sessions.
type UnreadableKeys struct {
	mu      sync.Mutex
	keys    map[string]uint64
	records map[string]bool
	reads   map[string][]time.Time
}

// NewUnreadableKeys names no key yet.
func NewUnreadableKeys() *UnreadableKeys {
	return &UnreadableKeys{keys: map[string]uint64{}, records: map[string]bool{}, reads: map[string][]time.Time{}}
}

// Key makes key, of envoy_fanout or envoy_session_marks, unreadable while it holds any value.
func (u *UnreadableKeys) Key(key string) { u.KeyAt(key, 0) }

// KeyAt makes key unreadable while it holds its value at revision, any value where revision is 0:
// a later write of the key, or its purge, reads as the stream holds it.
func (u *UnreadableKeys) KeyAt(key string, revision uint64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.keys[key] = revision
}

// Record makes sid's record unreadable.
func (u *UnreadableKeys) Record(sid string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.records[sid] = true
}

// LetRead lets key, or sid's record where key is empty, read again.
func (u *UnreadableKeys) LetRead(key, sid string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.keys, key)
	delete(u.records, sid)
}

// Reads are the times a read of key was answered unreadable, in order.
func (u *UnreadableKeys) Reads(key string) []time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]time.Time(nil), u.reads[key]...)
}

// refused answers read, a read of key, unreadable where the test makes it so, and counts it.
func (u *UnreadableKeys) refused(key string, read store.FanoutKey) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	revision, ok := u.keys[key]
	if !ok || !read.Found || revision != 0 && read.Revision != revision {
		return nil
	}
	u.reads[key] = append(u.reads[key], time.Now())
	return fmt.Errorf("%w: the test reads %s as listed and unreadable", store.ErrKeyUnavailable, key)
}

func (u *UnreadableKeys) recordUnreadable(sid string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.records[sid]
}

// Wrap is the hook, scan.MarksHooks.MarkStore.
func (u *UnreadableKeys) Wrap(_ uint32, s scan.MarkStore) scan.MarkStore {
	return unreadableStore{MarkStore: s, u: u}
}

type unreadableStore struct {
	scan.MarkStore
	u *UnreadableKeys
}

func (s unreadableStore) ReadFanoutKey(ctx context.Context, key string) (store.FanoutKey, error) {
	read, err := s.MarkStore.ReadFanoutKey(ctx, key)
	if err != nil {
		return read, err
	}
	if err := s.u.refused(key, read); err != nil {
		return store.FanoutKey{}, err
	}
	return read, nil
}

func (s unreadableStore) ReadMarksKey(ctx context.Context, key string) (store.FanoutKey, error) {
	read, err := s.MarkStore.ReadMarksKey(ctx, key)
	if err != nil {
		return read, err
	}
	if err := s.u.refused(key, read); err != nil {
		return store.FanoutKey{}, err
	}
	return read, nil
}

func (s unreadableStore) Record(ctx context.Context, sid string) (store.Record, error) {
	if s.u.recordUnreadable(sid) {
		return store.Record{}, fmt.Errorf("%w: the test reads the record of %s as listed and unreadable", store.ErrKeyUnavailable, sid)
	}
	return s.MarkStore.Record(ctx, sid)
}

func (s unreadableStore) ReadRecordsUpTo(ctx context.Context, sids []string, upTo uint64) (map[string]store.Record, error) {
	records, err := s.MarkStore.ReadRecordsUpTo(ctx, sids, upTo)
	if err != nil {
		return records, err
	}
	for sid, rec := range records {
		if s.u.recordUnreadable(sid) {
			records[sid] = store.Record{StreamID: rec.StreamID}
		}
	}
	return records, nil
}

// FenceHold has a partition's marks store (scan.MarksHooks.MarkStore, Wrap) hold each fanout-fence
// put, once armed, until Release: a case fills envoy_session_marks after a restore's reconcile-gen
// put has landed and before the reconcile's fence put.
type FenceHold struct {
	armed    atomic.Bool
	reached  chan struct{}
	released chan struct{}
	once     sync.Once
	reach    sync.Once
}

// NewFenceHold holds nothing until Arm.
func NewFenceHold() *FenceHold {
	return &FenceHold{reached: make(chan struct{}), released: make(chan struct{})}
}

// Arm holds each fence put from now on until Release.
func (h *FenceHold) Arm() { h.armed.Store(true) }

// Reached is closed once an armed fence put is held.
func (h *FenceHold) Reached() <-chan struct{} { return h.reached }

// Release lets each held fence put, and each later one, go on.
func (h *FenceHold) Release() { h.once.Do(func() { close(h.released) }) }

// Wrap is the hook, scan.MarksHooks.MarkStore.
func (h *FenceHold) Wrap(_ uint32, s scan.MarkStore) scan.MarkStore {
	return fenceHeldStore{MarkStore: s, h: h}
}

type fenceHeldStore struct {
	scan.MarkStore
	h *FenceHold
}

func (s fenceHeldStore) PutFence(ctx context.Context) (uint64, error) {
	if s.h.armed.Load() {
		s.h.reach.Do(func() { close(s.h.reached) })
		select {
		case <-s.h.released:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	return s.MarkStore.PutFence(ctx)
}

// scrapeNow is f's /metrics as Scrape reads it, with an error in place of a failed test, for a
// goroutine of the test's.
func (f *Fanout) scrapeNow() (map[string]float64, error) {
	recorder := httptest.NewRecorder()
	f.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		return nil, fmt.Errorf("%s's /metrics answered %d", f.Holder, recorder.Code)
	}
	out := map[string]float64{}
	for line := range strings.Lines(recorder.Body.String()) {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		value, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			return nil, fmt.Errorf("%s's /metrics line %q holds no value: %w", f.Holder, line, err)
		}
		out[fields[0]] = value
	}
	return out, nil
}

// SeriesScrapeEvery is how often a SeriesScraper scrapes: promtool's step for JudgeRule.
const SeriesScrapeEvery = time.Second

// SeriesScraper scrapes the samples of one series from a replica each SeriesScrapeEvery, as
// Prometheus scrapes the rig, until the test ends, for JudgeRule.
type SeriesScraper struct {
	name string
	mu   sync.Mutex
	f    *Fanout
	out  []Sample
}

// StartSeriesScraper scrapes name from the replica Watch names until the test ends.
func StartSeriesScraper(t *testing.T, name string) *SeriesScraper {
	t.Helper()
	s := &SeriesScraper{name: name}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(SeriesScrapeEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				s.scrape(now)
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return s
}

// Watch scrapes f from now on.
func (s *SeriesScraper) Watch(f *Fanout) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.f = f
}

func (s *SeriesScraper) scrape(now time.Time) {
	s.mu.Lock()
	f := s.f
	s.mu.Unlock()
	if f == nil {
		return
	}
	values, err := f.scrapeNow()
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, value := range values {
		if series, _, _ := strings.Cut(key, "{"); series == s.name {
			s.out = append(s.out, Sample{Series: key, At: now, Value: value})
		}
	}
}

// Before are the samples scraped before at, in the order scraped.
func (s *SeriesScraper) Before(at time.Time) []Sample {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Sample
	for _, sample := range s.out {
		if sample.At.Before(at) {
			out = append(out, sample)
		}
	}
	return out
}

// MarkTitled is Mark with the mark's title, which its record keeps.
func (r *Rig) MarkTitled(t *testing.T, sid string, binding, n uint64, title string) (string, uint64) {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("draw a publication id: %v", err)
	}
	pid := hex.EncodeToString(b[:])
	body, err := native.EncodeMarkSource(native.MarkSource{Owner: nativeaccounts.RigOwner, Session: sid, PublicationID: pid, Actor: fanouttest.OwnerActor, N: n, BindingGeneration: binding, Title: title})
	if err != nil {
		t.Fatalf("encode the mark of %s at N %d: %v", sid, n, err)
	}
	subject, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
	if err != nil {
		t.Fatalf("the mark subject of %s: %v", sid, err)
	}
	js, err := jetstream.New(r.Owner.Conn())
	if err != nil {
		t.Fatalf("open the owner's JetStream: %v", err)
	}
	ack, err := js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: subject, Header: natsgo.Header{jetstream.MsgIDHeader: []string{pid}}, Data: body})
	if err != nil || ack.Stream != bus.Stream || ack.Duplicate {
		t.Fatalf("store the mark of %s at N %d: %+v, %v", sid, n, ack, err)
	}
	return pid, ack.Sequence
}

// RaiseMarksLimit raises envoy_session_marks' byte limit to bytes, as the operator frees the
// bucket.
func (r *Rig) RaiseMarksLimit(t *testing.T, bytes int64) {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	js := r.Ops.JetStream(stream)
	s, err := js.Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	config := s.CachedInfo().Config
	config.MaxBytes = bytes
	if _, err := js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatalf("raise %s's byte limit to %d: %v", stream, bytes, err)
	}
}

// KeyWrite is one write a KeyWatch saw: bucket/key, the stored time, the value and the headers.
type KeyWrite struct {
	Key    string
	At     time.Time
	Data   []byte
	Header natsgo.Header
}

// KeyWatch keeps the writes of the keys a test watches (Rig.WatchKeys), as their streams store them.
type KeyWatch struct {
	mu     sync.Mutex
	writes []KeyWrite
}

// WatchKeys watches keys of bucket from now on into kw, through an ordered consumer of the bucket's
// stream as the operator of its account, until the test ends; ">" watches every key.
func (r *Rig) WatchKeys(t *testing.T, kw *KeyWatch, bucket string, keys ...string) {
	t.Helper()
	stream := "KV_" + bucket
	var filters []string
	for _, k := range keys {
		filters = append(filters, "$KV."+bucket+"."+k)
	}
	c, err := r.Ops.JetStream(stream).OrderedConsumer(testnats.Context(t), stream, jetstream.OrderedConsumerConfig{FilterSubjects: filters, DeliverPolicy: jetstream.DeliverNewPolicy})
	if err != nil {
		t.Fatalf("watch %v of %s: %v", keys, bucket, err)
	}
	cc, err := c.Consume(func(msg jetstream.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			return
		}
		kw.mu.Lock()
		defer kw.mu.Unlock()
		kw.writes = append(kw.writes, KeyWrite{Key: bucket + "/" + strings.TrimPrefix(msg.Subject(), "$KV."+bucket+"."), At: meta.Timestamp, Data: msg.Data(), Header: msg.Headers()})
	})
	if err != nil {
		t.Fatalf("consume the watch of %s: %v", bucket, err)
	}
	t.Cleanup(cc.Stop)
}

// Seen are the writes kw saw, in their stored order.
func (kw *KeyWatch) Seen() []KeyWrite {
	kw.mu.Lock()
	defer kw.mu.Unlock()
	out := append([]KeyWrite(nil), kw.writes...)
	slices.SortStableFunc(out, func(a, b KeyWrite) int { return a.At.Compare(b.At) })
	return out
}

// Keys are the bucket/key of each write kw saw, in their stored order.
func (kw *KeyWatch) Keys() []string {
	var out []string
	for _, w := range kw.Seen() {
		out = append(out, w.Key)
	}
	return out
}
