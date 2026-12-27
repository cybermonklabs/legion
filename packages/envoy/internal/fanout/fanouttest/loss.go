//go:build unix

package fanouttest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// ReplicaLossBound is the time within which each partition of a lost replica resumes copying,
// from the lost owner's last liveness renewal.
const ReplicaLossBound = 15 * time.Second

// RetryBound is the time from a crash or a restore of envoy_fanout within which a deposed-owner
// test's replica owns the slots and copies a direct message: the first owner crashed around its
// owner key's creation, or the restore took the owner keys and checkpoints away.
const RetryBound = 120 * time.Second

// SurvivorStart is how long after a lost owner's last liveness renewal a replica-loss test starts
// a surviving replica that reads the liveness keys once each every, so that its read finds the key
// past the bucket's age as late as that interval allows, 0.1 s short of a whole interval past the
// age: reading each second, at its eighth read, 7.9 s after the renewal; reading once each seven
// seconds, the age, at its second, 13.9 s after it.
func SurvivorStart(every time.Duration) time.Duration {
	return (topology.FanoutLivenessFixedSettings().Bucket.TTL - 100*time.Millisecond) % every
}

// AnsweredDeleteLate is how long a replica-loss test holds each fence delete, or its answer, that
// it does not drop: 0.6 s, just under store.DeleteTimeout, about the slowest an answered delete can
// be. It is fixed rather than taken from the timeout, so a build with a longer timeout meets the
// same answers.
const AnsweredDeleteLate = 600 * time.Millisecond

// SlowDeleteAnswer is how long a replica-loss test holds each answer it slows: 0.75 s, past
// store.DeleteTimeout, so the takeover counts each as lost though the stream answers it.
const SlowDeleteAnswer = 750 * time.Millisecond

// TakeoverRoundTrip is the round trip a replica-loss test's surviving replica has its proxy add
// (testnats.Proxy.SetLatency) in a row that must resume within ReplicaLossBound: 45 ms, as the
// benchmark rig's link adds. After the read that finds the key gone 8 s after the renewal, the
// takeover's delete waits and its about 51 round trips one after another still fit 15 seconds up to
// about 110 ms each, so the row's bound weighs its delete waits more than its round trips.
const TakeoverRoundTrip = 45 * time.Millisecond

// ReplicaLossStoreRoom is the room under /dev/shm that each cluster of a row bounded by
// ReplicaLossBound or FenceStreamLossBound checks for before its members keep their stores there
// (RigConfig.StoreRoom): the row times the servers' answers, and on a disk that other pods share a
// store write can wait most of a second on their write-back. One arm's 15-second rows and its
// 120-second row, run together, hold under 2 MiB there; 8 MiB is each cluster's room with margin.
const ReplicaLossStoreRoom = 8 << 20

// RequireStoresInMemory fails t unless every member of rig keeps its store under /dev/shm on a
// memory filesystem (testnats.StoreInMemory). A row bounded by ReplicaLossBound or
// FenceStreamLossBound calls it once its rig has started, so a world built without
// ReplicaLossStoreRoom, or a rig that ignores it, fails at once rather than timing a disk.
func RequireStoresInMemory(t testing.TB, rig *Rig) {
	t.Helper()
	for i, server := range rig.Cluster.Servers {
		if err := testnats.StoreInMemory(server.StoreDir()); err != nil {
			t.Fatalf("member %s keeps its store outside memory: %v", rig.Cluster.Name(i), err)
		}
	}
}

// AwaitRenewal waits, reading as the operator of the liveness bucket's account, for partition's
// owner to renew its liveness key next, and answers the time the bucket stored the renewal.
func AwaitRenewal(t testing.TB, ops Operators, partition uint32) time.Time {
	t.Helper()
	liveness, err := ops.JetStream("KV_"+topology.FanoutLivenessBucket).KeyValue(testnats.Context(t), topology.FanoutLivenessBucket)
	if err != nil {
		t.Fatalf("open %s: %v", topology.FanoutLivenessBucket, err)
	}
	watcher, err := liveness.Watch(testnats.Context(t), store.LivenessKey(partition), jetstream.UpdatesOnly())
	if err != nil {
		t.Fatalf("watch partition %d's liveness key: %v", partition, err)
	}
	defer func() { _ = watcher.Stop() }()
	for {
		entry := testwait.Receive(t, fmt.Sprintf("partition %d's owner to renew its liveness", partition), watcher.Updates())
		if entry != nil && entry.Operation() == jetstream.KeyValuePut {
			return entry.Created()
		}
	}
}

// RenewTogether has proxy, the connection of the owners of slots, hold back each later write of
// their liveness keys (testnats.Proxy.Withhold), and then writes each of those keys again at once,
// as the operator of the liveness bucket's account, with the value its owner last wrote. It times
// that burst from trace, a surviving replica's trace of its storage connection, whose liveness
// reads go out in rounds, one each read interval after the last ended: once trace holds three
// rounds of reads of the first slot's key, the burst comes ageOutAfterRead after the time a later
// round is to be written, read from the pace of those three, less the bucket's age. A replica-loss
// test that crashes the owners next leaves every key to age out together, just after that round's
// read and well before the next round's, so the survivor finds each gone at the same liveness read
// (RequireGoneAtOneRead) about 7.9 s after the burst.
func RenewTogether(t testing.TB, ops Operators, proxy *testnats.Proxy, trace *SocketTrace, slots ...uint32) {
	t.Helper()
	liveness, err := ops.JetStream("KV_"+topology.FanoutLivenessBucket).KeyValue(testnats.Context(t), topology.FanoutLivenessBucket)
	if err != nil {
		t.Fatalf("open %s: %v", topology.FanoutLivenessBucket, err)
	}
	read := DirectLastGet(LivenessStream, LivenessSubject(store.LivenessKey(slots[0])))
	rounds := testwait.Until(t, "three rounds of the survivor's liveness reads", func() ([]time.Time, bool) {
		var at []time.Time
		for _, e := range trace.Exchanges() {
			if e.Subject == read {
				at = append(at, e.WroteAt)
			}
		}
		return at, len(at) >= 3
	})
	last := rounds[len(rounds)-1]
	pace := last.Sub(rounds[len(rounds)-3]) / 2
	burst := last.Add(ageOutAfterRead - topology.FanoutLivenessFixedSettings().Bucket.TTL)
	for burst.Before(time.Now().Add(pace)) {
		burst = burst.Add(pace)
	}
	values := make([][]byte, len(slots))
	for i, slot := range slots {
		proxy.Withhold(LivenessSubject(store.LivenessKey(slot)), "")
		entry, err := liveness.Get(testnats.Context(t), store.LivenessKey(slot))
		if err != nil {
			t.Fatalf("read the liveness key %s: %v", store.LivenessKey(slot), err)
		}
		values[i] = entry.Value()
	}
	testwait.Pause(time.Until(burst))
	for i, slot := range slots {
		if _, err := liveness.Put(testnats.Context(t), store.LivenessKey(slot), values[i]); err != nil {
			t.Fatalf("renew the liveness key %s: %v", store.LivenessKey(slot), err)
		}
	}
}

// ageOutAfterRead is how long after a survivor's liveness read RenewTogether has the renewed keys
// age out: past the half round trip in which that read reaches the server, and short of the next
// read by most of the read interval, room for the server's lag in removing an aged-out key.
const ageOutAfterRead = 150 * time.Millisecond

// DeleteLabels label fan-out's deletes of the messages at seqs, {"seq":<seq>,"no_erase":true}, as
// partition's requests (DescribeTakeover).
func DeleteLabels(partition string, seqs ...uint64) []Label {
	labels := make([]Label, len(seqs))
	for i, seq := range seqs {
		labels[i] = Label{Fragment: fmt.Sprintf(`{"seq":%d,"no_erase"`, seq), Partition: partition}
	}
	return labels
}

// RequireGoneAtOneRead fails t unless exchanges, a surviving replica's trace of its storage
// connection, first found the liveness key of each of slots gone at the same liveness read, and
// names each key's read otherwise. Each round of the replica's liveness reads reads every slot's
// key once, so the round of a key's first read that found it gone is how many reads of that key
// the trace holds up to it.
func RequireGoneAtOneRead(t testing.TB, exchanges []Exchange, slots ...uint32) {
	t.Helper()
	reads := make([]int, len(slots))
	named := make([]string, len(slots))
	for i, slot := range slots {
		subject := DirectLastGet(LivenessStream, LivenessSubject(store.LivenessKey(slot)))
		n := 0
		for _, e := range exchanges {
			if e.Subject != subject {
				continue
			}
			n++
			if last, ok := e.Last(); ok && strings.HasPrefix(last.Status, "NATS/1.0 404") {
				reads[i] = n
				break
			}
		}
		named[i] = fmt.Sprintf("the key %s at read %d", store.LivenessKey(slot), reads[i])
	}
	if slices.Contains(reads, 0) || slices.Min(reads) != slices.Max(reads) {
		t.Fatalf("the survivor first found the crashed owners' liveness keys gone at different liveness reads (0 for none): %s; each must age out before the same read",
			strings.Join(named, ", "))
	}
}

// RequireLivenessReadsEvery fails t unless exchanges, a surviving replica's trace of its storage
// connection, holds liveness reads of slot's key up to the first that found it gone, each written
// within every and half of it after the one before. A crashed owner's loss is seen within the
// bucket's age and one read only at that pace; the time of the read that sees it also depends on
// when the server removes the aged-out key, which the test does not set.
func RequireLivenessReadsEvery(t testing.TB, exchanges []Exchange, slot uint32, every time.Duration) {
	t.Helper()
	read := DirectLastGet(LivenessStream, LivenessSubject(store.LivenessKey(slot)))
	var at []time.Time
	for _, e := range exchanges {
		if e.Subject != read {
			continue
		}
		at = append(at, e.WroteAt)
		if last, ok := e.Last(); ok && strings.HasPrefix(last.Status, "NATS/1.0 404") {
			break
		}
	}
	if len(at) < 2 {
		t.Fatalf("the survivor's trace holds %d liveness reads of the key %s up to the first that found it gone, want at least two", len(at), store.LivenessKey(slot))
	}
	for i := 1; i < len(at); i++ {
		if gap := at[i].Sub(at[i-1]); gap > every+every/2 {
			t.Fatalf("the survivor wrote its liveness reads %d and %d of the key %s %v apart, past %v: it reads the key less often than each %v",
				i, i+1, store.LivenessKey(slot), gap, every+every/2, every)
		}
	}
}

// LoseDeleteAnswers has proxy drop the answers to the next n deletes of the message at seq of
// stream that fan-out sends, {"seq":<seq>,"no_erase":true}, and hold the answer to each later one
// for AnsweredDeleteLate; each delete reaches the stream.
func LoseDeleteAnswers(proxy *testnats.Proxy, stream string, seq uint64, n int) *testnats.LostAnswers {
	subject, contains := deleteOf(stream, seq)
	return proxy.LoseAnswers(subject, contains, n, AnsweredDeleteLate)
}

// LoseDeleteAnswersOnly is LoseDeleteAnswers with each later answer passed on at once, for a case
// that weighs where a takeover stops rather than how long it takes.
func LoseDeleteAnswersOnly(proxy *testnats.Proxy, stream string, seq uint64, n int) *testnats.LostAnswers {
	subject, contains := deleteOf(stream, seq)
	return proxy.LoseAnswers(subject, contains, n, 0)
}

// SlowDeleteAnswers has proxy hold the answers to the next n deletes of the message at seq of
// stream that fan-out sends for SlowDeleteAnswer each, and pass each later one on at once.
func SlowDeleteAnswers(proxy *testnats.Proxy, stream string, seq uint64, n int) *testnats.LostAnswers {
	subject, contains := deleteOf(stream, seq)
	return proxy.SlowAnswers(subject, contains, n, SlowDeleteAnswer)
}

// RequireLost fails t unless lost dropped every answer it was to drop, which names.
func RequireLost(t testing.TB, which string, lost *testnats.LostAnswers) {
	t.Helper()
	select {
	case <-lost.Lost():
	default:
		t.Fatalf("the proxy did not drop every answer to %s it was to drop", which)
	}
}

// Unavailable is the first error a record of records carries that reports NATS unavailable
// (store.ErrUnavailable), or nil.
func Unavailable(records []slog.Record) error { return Logged(records, store.ErrUnavailable) }

// Logged is the first error a record of records carries that is target (errors.Is), or nil.
func Logged(records []slog.Record, target error) error {
	_, err := LoggedAt(records, target)
	return err
}

// LoggedAt is the time of the first record of records that carries an error that is target
// (errors.Is), and that error; nil for none.
func LoggedAt(records []slog.Record, target error) (time.Time, error) {
	var found error
	for _, record := range records {
		record.Attrs(func(attr slog.Attr) bool {
			if err, ok := attr.Value.Any().(error); ok && errors.Is(err, target) {
				found = err
			}
			return found == nil
		})
		if found != nil {
			return record.Time, found
		}
	}
	return time.Time{}, nil
}

// Renewal is one write of a slot's liveness key as the liveness stream stored it: its revision,
// when the stream stored it, and the holder and term it names, none for a delete or purge marker.
type Renewal struct {
	Revision uint64
	At       time.Time
	Holder   string
	Term     uint64
}

// Renewals are the writes of a slot's liveness key from WatchRenewals on, each as the liveness
// stream stored it, in the stream's order, and the times a read of the key at the stream's leader
// found it holding no value.
type Renewals struct {
	mu     sync.Mutex
	writes []Renewal
	gone   []time.Time
	err    error
}

// renewalReadEvery is how often WatchRenewals reads the key at its stream's leader, so a key that
// ages out is seen gone within it.
const renewalReadEvery = 100 * time.Millisecond

// RenewalSlack is how much later than store.LivenessEvery after the one before a renewal of a live
// owner may be stored: the renewal's own round trip and its timer's lateness on a loaded machine,
// well below the wait of any write a test holds back.
const RenewalSlack = time.Second

// WatchRenewals records slot's liveness key until the test ends: every write the liveness stream
// stores, through a watch of the key as the operator of the bucket's account, which takes each
// write in the stream's order however soon the next one replaces it, and through a read at the
// stream's leader each renewalReadEvery, which also finds the key holding no value.
func WatchRenewals(t testing.TB, ops Operators, slot uint32) *Renewals {
	t.Helper()
	liveness, err := ops.JetStream(LivenessStream).KeyValue(testnats.Context(t), topology.FanoutLivenessBucket)
	if err != nil {
		t.Fatalf("open %s: %v", topology.FanoutLivenessBucket, err)
	}
	key := store.LivenessKey(slot)
	watcher, err := liveness.Watch(testnats.Context(t), key, jetstream.UpdatesOnly())
	if err != nil {
		t.Fatalf("watch the liveness key %s: %v", key, err)
	}
	leader, subject := ops.Leader(LivenessStream), LivenessSubject(key)
	r := &Renewals{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-done
		_ = watcher.Stop()
	})
	go func() {
		defer close(done)
		reads := time.NewTicker(renewalReadEvery)
		defer reads.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case entry, open := <-watcher.Updates():
				if !open {
					return
				}
				if entry != nil {
					r.add(entry.Revision(), entry.Created(), entry.Operation() != jetstream.KeyValuePut, entry.Value())
				}
			case <-reads.C:
				msg, err := leader.LastBySubject(ctx, LivenessStream, subject)
				if err == nil {
					r.add(msg.Sequence, msg.Time, natsgo.Header(msg.Header).Get("KV-Operation") != "", msg.Data)
				}
				r.read(ctx, err)
			}
		}
	}()
	return r
}

// add takes the write at revision, stored at at, a delete or purge marker where marker holds, else
// a renewal whose value is data, unless it holds that revision already.
func (r *Renewals) add(revision uint64, at time.Time, marker bool, data []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i, found := slices.BinarySearchFunc(r.writes, revision, func(w Renewal, revision uint64) int { return cmp.Compare(w.Revision, revision) })
	if found {
		return
	}
	write := Renewal{Revision: revision, At: at}
	if !marker {
		value, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](data)
		if err != nil {
			r.err = cmp.Or(r.err, fmt.Errorf("decode the liveness key's write at %d: %w", revision, err))
			return
		}
		write.Holder, write.Term = value.Holder, value.Term
	}
	r.writes = slices.Insert(r.writes, i, write)
}

func (r *Renewals) read(ctx context.Context, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		r.gone = append(r.gone, time.Now())
	case err != nil && ctx.Err() == nil:
		r.err = cmp.Or(r.err, fmt.Errorf("read the liveness key at its stream's leader: %w", err))
	}
}

// Writes are the writes recorded so far, in the stream's order; a read or decode that failed fails
// t.
func (r *Renewals) Writes(t testing.TB) []Renewal {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		t.Fatalf("the record of the liveness key: %v", r.err)
	}
	return slices.Clone(r.writes)
}

// GoneBetween is the first read of the key at its stream's leader from from to to that found it
// holding no value, and whether one did.
func (r *Renewals) GoneBetween(from, to time.Time) (time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, at := range r.gone {
		if !at.Before(from) && !at.After(to) {
			return at, true
		}
	}
	return time.Time{}, false
}

// RequireRenewedEvery fails t unless renewals hold holder's writes of the key from from to to,
// each stored at most every after the one before it, the first of them within every of from and
// the last within every of to, and unless no read of the key at its stream's leader between them
// found it gone. It logs the longest interval between those writes.
func RequireRenewedEvery(t testing.TB, renewals *Renewals, holder string, from, to time.Time, every time.Duration) {
	t.Helper()
	var at []time.Time
	for _, write := range renewals.Writes(t) {
		if write.Holder == holder && !write.At.Before(from.Add(-every)) && !write.At.After(to) {
			at = append(at, write.At)
		}
	}
	if gone, ok := renewals.GoneBetween(from, to); ok {
		t.Fatalf("a read of %s's liveness key at its stream's leader found it gone at %s, %v into the span from %s; %s's writes then were stored at %v",
			holder, gone.Format(time.RFC3339Nano), gone.Sub(from), from.Format(time.RFC3339Nano), holder, at)
	}
	if len(at) == 0 || at[0].Sub(from) > every || to.Sub(at[len(at)-1]) > every {
		t.Fatalf("%s's liveness writes from %s to %s were stored at %v, want one within %v of each end", holder, from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano), at, every)
	}
	longest := time.Duration(0)
	for i := 1; i < len(at); i++ {
		gap := at[i].Sub(at[i-1])
		if gap > every {
			t.Fatalf("%s's liveness write at %s was stored %v after the one before it, past %v: its writes were stored at %v", holder, at[i].Format(time.RFC3339Nano), gap, every, at)
		}
		longest = max(longest, gap)
	}
	t.Logf("%s renewed its liveness %d times from %s to %s, at most %v apart", holder, len(at), from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano), longest)
}

// RequireNoRenewalAfter fails t if renewals hold a write of the key naming holder stored after
// after.
func RequireNoRenewalAfter(t testing.TB, renewals *Renewals, holder string, after time.Time) {
	t.Helper()
	writes := renewals.Writes(t)
	for _, write := range writes {
		if write.Holder == holder && write.At.After(after) {
			t.Fatalf("a write of the liveness key naming %s was stored at revision %d at %s, %v after %s: %+v",
				holder, write.Revision, write.At.Format(time.RFC3339Nano), write.At.Sub(after), after.Format(time.RFC3339Nano), writes)
		}
	}
}

// RequireNoWriteAfter fails t unless writes, a liveness key's writes in the stream's order, hold no
// write naming former after the first naming taker.
func RequireNoWriteAfter(t testing.TB, writes []Renewal, former, taker string) {
	t.Helper()
	took := slices.IndexFunc(writes, func(w Renewal) bool { return w.Holder == taker })
	if took < 0 {
		t.Fatalf("the liveness key holds no write naming %s: %+v", taker, writes)
	}
	for _, write := range writes[took:] {
		if write.Holder == former {
			t.Fatalf("a write naming %s at term %d was stored at revision %d, %v after %s's first at revision %d: %+v",
				former, write.Term, write.Revision, write.At.Sub(writes[took].At), taker, writes[took].Revision, writes)
		}
	}
	t.Logf("the liveness key's writes from %s's first: %+v", taker, writes[took:])
}

// AwaitPassRecord waits until the newest message on partition 0's pass subject, read at
// ENVOY_NOTIFICATIONS' leader through ops, is a pass record rather than a validation record: the
// writer's term has proved the subject, so its next pass stores the pass record alone there.
func AwaitPassRecord(t testing.TB, ops Operators) {
	t.Helper()
	testwait.Until(t, "partition 0's pass record", func() (uint64, bool) {
		msg, err := ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, native.AuthorityPassSubject)
		if errors.Is(err, bus.ErrNoMessage) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("read the pass subject at its leader: %v", err)
		}
		return msg.Sequence, len(msg.Header[listenerwire.CatchupAuthorityValidationHeader]) == 0
	})
}

// LastOn is the last message stream holds on subject, read at the stream's leader through leader.
func LastOn(t testing.TB, leader *bus.Client, stream, subject string) bus.SubjectMessage {
	t.Helper()
	msg, err := leader.LastBySubject(testnats.Context(t), stream, subject)
	if err != nil {
		t.Fatalf("read the last message on %s of %s: %v", subject, stream, err)
	}
	return msg
}

// CopiedAt is when the mailbox on subject stored its copy of the source at seq, read at
// ENVOY_MAILBOXES' leader through leader.
func CopiedAt(t testing.TB, leader *bus.Client, subject string, seq uint64) time.Time {
	t.Helper()
	for next := uint64(0); ; {
		msg, err := leader.NextBySubject(testnats.Context(t), native.MailboxStream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			t.Fatalf("the mailbox on %s holds no copy of the source at %d", subject, seq)
		}
		if err != nil {
			t.Fatalf("read the mailbox on %s at the leader: %v", subject, err)
		}
		header := natsgo.Header(msg.Header)
		if header.Get(native.HeaderMarker) == "" && header.Get(native.HeaderSourceSeq) == fmt.Sprint(seq) {
			return msg.Time
		}
		next = msg.Sequence + 1
	}
}

// StoreLeftover stores, through js, a new version of the fence on subject of stream as the holder
// of its current version refreshes it, of the same term and holder and naming the current one,
// and answers both sequences: the current version's, which stays below the new one as a refresh
// that stopped before deleting the version it replaced leaves it, and the new version's.
func StoreLeftover(t testing.TB, leader *bus.Client, js jetstream.JetStream, stream, subject string) (leftover, newest uint64) {
	t.Helper()
	current := LastOn(t, leader, stream, subject)
	fence, err := listenerwire.DecodeFanout[listenerwire.FanoutFence](current.Data)
	if err != nil {
		t.Fatalf("the message at %d on %s is no fence version: %v", current.Sequence, subject, err)
	}
	body, err := listenerwire.EncodeFanout(listenerwire.FanoutFence{Term: fence.Term, Holder: fence.Holder, Phase: listenerwire.FanoutPhaseActive, FenceSeq: current.Sequence})
	if err != nil {
		t.Fatal(err)
	}
	ack, err := js.Publish(testnats.Context(t), subject, body, jetstream.WithExpectStream(stream), jetstream.WithExpectLastSequencePerSubject(current.Sequence))
	if err != nil {
		t.Fatalf("store a new version of %s above %d: %v", subject, current.Sequence, err)
	}
	return current.Sequence, ack.Sequence
}

// FenceVersions are the sequences of the messages stream holds on subject, oldest first, read at
// the stream's leader through leader.
func FenceVersions(t testing.TB, leader *bus.Client, stream, subject string) []uint64 {
	t.Helper()
	var out []uint64
	for next := uint64(0); ; {
		msg, err := leader.NextBySubject(testnats.Context(t), stream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return out
		}
		if err != nil {
			t.Fatalf("read %s on %s at the leader: %v", stream, subject, err)
		}
		out = append(out, msg.Sequence)
		next = msg.Sequence + 1
	}
}

// AwaitLeftoverDelete waits for a takeover's delete of the leftover at leftover of the fence on
// subject of stream, which held holds back (HoldDelete), requires the fence to hold the crashed
// owner's two versions alone then, leftover and newest, none of the takeover's, and lets the delete
// go on AnsweredDeleteLate after it was held. A read while it waits that finds a version past the
// crashed owner's two fails t at once: the takeover stored before it deleted the leftover.
func AwaitLeftoverDelete(t testing.TB, leader *bus.Client, held *testnats.Withheld, stream, subject string, leftover, newest uint64) {
	t.Helper()
	testwait.Until(t, "the takeover's delete of the crashed owner's leftover", func() ([]uint64, bool) {
		select {
		case <-held.Held():
			return nil, true
		default:
		}
		got := FenceVersions(t, leader, stream, subject)
		if !slices.Equal(got, []uint64{leftover, newest}) {
			t.Fatalf("%s holds versions at %v before the takeover deletes the crashed owner's leftover, want the crashed owner's two alone, at %d and %d", subject, got, leftover, newest)
		}
		return got, false
	})
	heldAt := time.Now()
	if got := FenceVersions(t, leader, stream, subject); !slices.Equal(got, []uint64{leftover, newest}) {
		t.Fatalf("%s holds versions at %v while the takeover deletes the crashed owner's leftover, want the crashed owner's two alone, at %d and %d: a store before that delete makes three", subject, got, leftover, newest)
	}
	testwait.Pause(time.Until(heldAt.Add(AnsweredDeleteLate)))
	held.Release()
}

// RequireNewVersionAlone fails t unless the fence on subject of stream holds one version alone,
// stored after newest, the crashed owner's newest: the new owner's, which no delete took.
func RequireNewVersionAlone(t testing.TB, leader *bus.Client, stream, subject string, newest uint64) {
	t.Helper()
	if got := FenceVersions(t, leader, stream, subject); len(got) != 1 || got[0] <= newest {
		t.Fatalf("%s holds versions at %v once the takeover copied, want the new owner's alone, stored after the crashed owner's newest at %d", subject, got, newest)
	}
}

// AwaitNewVersionAlone waits until the mailbox fence on subject holds one version alone, stored
// after newest, the crashed owner's newest: the new owner's, once its cleanup after the first copy
// has deleted the version its takeover replaced (store.Owner.CleanUpFence). It fails t at a read
// that finds more than two versions.
func AwaitNewVersionAlone(t testing.TB, leader *bus.Client, subject string, newest uint64) {
	t.Helper()
	testwait.Until(t, subject+" to hold the new owner's version alone", func() ([]uint64, bool) {
		got := FenceVersions(t, leader, native.MailboxStream, subject)
		if len(got) > 2 {
			t.Fatalf("%s holds versions at %v, want at most two at every read", subject, got)
		}
		return got, len(got) == 1 && got[0] > newest
	})
}

// RequireReplacedDeletedAfterTheFirstCopy fails t unless exchanges, a surviving replica's trace of
// its storage connection, holds a delete of the mailbox-fence version at replaced, the one its
// takeover's install replaced, and each such delete was written only once the store of window's
// last request, the takeover's first copy (TakeoverWindow), was answered.
func RequireReplacedDeletedAfterTheFirstCopy(t testing.TB, exchanges, window []Exchange, replaced uint64) {
	t.Helper()
	copied := window[len(window)-1]
	answer, ok := copied.Last()
	_, request := deleteOf(native.MailboxStream, replaced)
	sent := 0
	for _, e := range Deletes(exchanges, native.MailboxStream) {
		if !bytes.HasPrefix(e.Data, []byte(request)) {
			continue
		}
		sent++
		if !ok || e.Wrote <= answer.Read {
			t.Fatalf("the survivor wrote its delete of the mailbox-fence version at %d its takeover replaced at %d, before the answer to its first copy at %d (answered %t):\n%s",
				replaced, e.Wrote, answer.Read, ok, Describe(window))
		}
	}
	if sent == 0 {
		t.Fatalf("the survivor sent no delete of the mailbox-fence version at %d its takeover replaced", replaced)
	}
}

// AwaitReplacedDeletedOnce waits until trace, a surviving replica's trace of its storage
// connection, holds an answered read at ENVOY_MAILBOXES' leader of the versions of the mailbox
// fence on subject from replaced on, written after a delete of the version at replaced: the read
// with which the owner's cleanup makes its next attempt once that delete's answer is lost
// (store.Owner.CleanUpFence). It fails t unless one delete of that version came before that read:
// each attempt sends its delete once, and the delete reached the stream, so the next attempt's read
// finds the version gone.
func AwaitReplacedDeletedOnce(t testing.TB, trace *SocketTrace, subject string, replaced uint64) {
	t.Helper()
	_, request := deleteOf(native.MailboxStream, replaced)
	read := NextRead(replaced, subject)
	deletes := testwait.Until(t, fmt.Sprintf("the cleanup's read of %s's versions from %d after its delete of that version", subject, replaced), func() (int, bool) {
		deletes := 0
		for _, e := range trace.Exchanges() {
			switch {
			case e.Subject == MailboxDelete && bytes.HasPrefix(e.Data, []byte(request)):
				deletes++
			case deletes > 0 && e.Subject == MessageGet(native.MailboxStream) && string(e.Data) == read && len(e.Replies) > 0:
				return deletes, true
			}
		}
		return deletes, false
	})
	if deletes != 1 {
		t.Fatalf("the survivor sent %d deletes of the mailbox-fence version at %d before its cleanup read the versions from it again, want one: a lost answer is followed by that read, not by the delete again", deletes, replaced)
	}
}

// LastRenewal is when the liveness bucket stored slot's key last, read at its stream's leader as
// the operator of its account.
func LastRenewal(t testing.TB, ops Operators, slot uint32) time.Time {
	t.Helper()
	return LastOn(t, ops.Leader(LivenessStream), LivenessStream, LivenessSubject(store.LivenessKey(slot))).Time
}

// Label names the partition of a request whose subject and payload name none: a request whose
// subject or payload holds Fragment, such as a session subject or a delete's sequence, is
// Partition's.
type Label struct{ Fragment, Partition string }

// partitionNamed finds the partition a fan-out request's subject or payload names: a key or fence
// subject of the slot (owner.<p>, checkpoint.<p>, mailbox.fence.<p>, a liveness key), a state key
// under the slot's token (nonce.<p>., context.<p>., authority.<p>.), or a durable of the partition
// (-p<p>).
var partitionNamed = regexp.MustCompile(`(?:\.owner\.|\.checkpoint\.|mailbox\.fence\.|envoy_fanout_liveness\.|envoy_fanout\.nonce\.|envoy_fanout\.context\.|envoy_fanout\.authority\.|-p)(\d+|router)\b`)

// PartitionOf is the partition e is a request of, as its subject or payload names it or, where
// neither does, as the first of labels whose fragment either holds says; "" for none: a read of a
// stream's information, among others, names no partition.
func PartitionOf(e Exchange, labels ...Label) string {
	text := e.Subject + " " + string(e.Data)
	if m := partitionNamed.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	for _, label := range labels {
		if strings.Contains(text, label.Fragment) {
			return label.Partition
		}
	}
	return ""
}

// DescribeTakeover is window, a takeover's requests from the liveness read that found its key gone
// to its first copy (TakeoverWindow), one line each: the partition it is a request of
// (PartitionOf, - for none), its API subject, when it was written and its first answer read, from
// the first request's write, and whether it was written once the request before it of the same
// partition, or the request before it where it names none, was answered (serial), while that one
// waited (overlapping), or after one that drew no answer; then the count of requests, of serial
// ones, and the time from the first write to the first copy's answer.
func DescribeTakeover(window []Exchange, labels ...Label) string {
	if len(window) == 0 {
		return "  (no request)\n"
	}
	origin := window[0].WroteAt
	ms := func(d time.Duration) string { return fmt.Sprintf("%8.1f ms", float64(d.Microseconds())/1000) }
	var out strings.Builder
	serial := 0
	last := map[string]int{}
	for i, e := range window {
		partition := PartitionOf(e, labels...)
		kind := "first"
		before, ok := last[partition]
		if partition == "" {
			before, ok = i-1, i > 0
		}
		if ok {
			switch b := window[before]; {
			case len(b.Replies) == 0:
				kind = "after-unanswered"
			case e.Wrote > b.Replies[0].Read:
				kind = "serial"
			default:
				kind = "overlapping"
			}
			if kind != "overlapping" {
				serial++
			}
		}
		if partition != "" {
			last[partition] = i
		}
		answer := "      no answer"
		if len(e.Replies) > 0 {
			answer = ms(e.Replies[0].ReadAt.Sub(origin))
		}
		fmt.Fprintf(&out, "  %3d %-6s %-16s start %s answer %s  %s %s\n", i, cmp.Or(partition, "-"), kind, ms(e.WroteAt.Sub(origin)), answer, strings.TrimPrefix(e.Subject, "$JS.API."), clip(e.Data))
	}
	total := "no answer"
	if last, ok := window[len(window)-1].Last(); ok {
		total = ms(last.ReadAt.Sub(origin))
	}
	fmt.Fprintf(&out, "  %d requests, %d written after the one before was answered or drew none; the first copy answered %s after the first write\n", len(window), serial, total)
	return out.String()
}

// FenceStreamLossBound is the time within which each affected partition resumes copying once a
// NATS server that leads a fence stream's group stops.
const FenceStreamLossBound = 120 * time.Second

// MoveLeader makes member the leader of stream, asking its leader through js, the operator's, to
// step down with member preferred ($JS.API.STREAM.LEADER.STEPDOWN with a placement), until the
// stream reports member as its leader with every other copy current.
func (r *Rig) MoveLeader(t testing.TB, js jetstream.JetStream, stream string, member int) {
	t.Helper()
	want := r.Name(member)
	request := []byte(fmt.Sprintf(`{"placement":{"preferred":%q}}`, want))
	testwait.Until(t, fmt.Sprintf("%s to be led by %s with every other copy current", stream, want), func() (string, bool) {
		s, err := js.Stream(testnats.Context(t), stream)
		if err != nil {
			return err.Error(), false
		}
		info := s.CachedInfo()
		if info.Cluster == nil {
			return "no cluster information", false
		}
		if info.Cluster.Leader == want {
			for _, replica := range info.Cluster.Replicas {
				if !replica.Current || replica.Offline {
					return fmt.Sprintf("led by %s, %s not current", want, replica.Name), false
				}
			}
			return want, len(info.Cluster.Replicas) == info.Config.Replicas-1
		}
		if info.Cluster.Leader != "" {
			if _, err := js.Conn().Request("$JS.API.STREAM.LEADER.STEPDOWN."+stream, request, time.Second); err != nil {
				return fmt.Sprintf("led by %s, whose step-down drew %v", info.Cluster.Leader, err), false
			}
		}
		return "led by " + info.Cluster.Leader, false
	})
}

// HoldDelete has proxy hold back each delete of the message at seq of stream that fan-out sends
// until the Withheld's Release (testnats.Proxy.Withhold).
func HoldDelete(proxy *testnats.Proxy, stream string, seq uint64) *testnats.Withheld {
	subject, contains := deleteOf(stream, seq)
	return proxy.Withhold(subject, contains)
}

// deleteOf is the subject of JetStream's delete of one message of stream, and the start of the
// request by which fan-out deletes the message at seq, {"seq":<seq>,"no_erase":true}.
func deleteOf(stream string, seq uint64) (subject, contains string) {
	return "$JS.API.STREAM.MSG.DELETE." + stream, fmt.Sprintf(`{"seq":%d,`, seq)
}

// Deletes are the requests of exchanges, a replica's trace of its storage connection, that delete a
// message of stream.
func Deletes(exchanges []Exchange, stream string) []Exchange {
	subject, _ := deleteOf(stream, 0)
	var out []Exchange
	for _, e := range exchanges {
		if e.Subject == subject {
			out = append(out, e)
		}
	}
	return out
}

// RequireCopyFenceKept fails t unless the copy fence on subject still holds the crashed owner's
// version at crashed, which no delete took, below a newer version, the new owner's.
func RequireCopyFenceKept(t testing.TB, leader *bus.Client, subject string, crashed uint64) {
	t.Helper()
	got := FenceVersions(t, leader, bus.Stream, subject)
	if !slices.Contains(got, crashed) || got[len(got)-1] <= crashed {
		t.Fatalf("%s holds versions at %v once the takeover copied, want the crashed owner's at %d kept below the new owner's", subject, got, crashed)
	}
}

// LogTakeovers logs, for each slot of renewed, from exchanges, a surviving replica's trace of its
// storage connection: the slot's last liveness renewal before the kill; the liveness read of the
// slot's key at which the survivor found it gone, by its count among the survivor's reads of that
// key, and when it wrote that read; when its takeover started, at its first read of the slot's
// owner key after it, in envoy_fanout's leader's index; and when it wrote the owner key, each from
// the renewal.
func LogTakeovers(t testing.TB, exchanges []Exchange, renewed map[uint32]time.Time) {
	t.Helper()
	raw, err := json.Marshal(struct {
		Renewed   map[uint32]time.Time `json:"renewed"`
		Exchanges []Exchange           `json:"exchanges"`
	}{renewed, exchanges})
	if err != nil {
		t.Fatalf("encode takeover exchanges: %v", err)
	}
	t.Logf("takeover exchanges JSON: %s", raw)
	for _, slot := range slices.Sorted(maps.Keys(renewed)) {
		read, key, n := DirectLastGet(LivenessStream, LivenessSubject(store.LivenessKey(slot))), StateSubject(store.OwnerKey(slot)), 0
		var present, gone, start, owner *Exchange
		for i := range exchanges {
			e := &exchanges[i]
			switch {
			case gone == nil && e.Subject == read:
				n++
				if last, ok := e.Last(); ok {
					if strings.HasPrefix(last.Status, "NATS/1.0 404") {
						gone = e
					} else if headerValue(last.Header, "Nats-Sequence") != "" && headerValue(last.Header, "KV-Operation") == "" {
						present = e
					}
				}
			case gone != nil && start == nil && e.Subject == StreamInfo(StateStream) && string(e.Data) == IndexRead(key):
				start = e
			case gone != nil && owner == nil && e.Subject == key:
				owner = e
			}
		}
		if present != nil {
			answer, _ := present.Last()
			stored, err := time.Parse(time.RFC3339Nano, headerValue(answer.Header, "Nats-Time-Stamp"))
			if err != nil {
				t.Fatalf("the last present liveness answer holds no stored timestamp: %v:\n%s", err, Describe([]Exchange{*present}))
			}
			t.Logf("the key %s: last present read written at %s (%v after renewal), answered at %s (%v after renewal), stored at %s; key age at request %v and at answer %v",
				store.LivenessKey(slot), present.WroteAt.Format(time.RFC3339Nano), present.WroteAt.Sub(renewed[slot]), answer.ReadAt.Format(time.RFC3339Nano), answer.ReadAt.Sub(renewed[slot]), stored.Format(time.RFC3339Nano), present.WroteAt.Sub(stored), answer.ReadAt.Sub(stored))
		} else {
			t.Logf("the key %s: no present liveness answer precedes its gone read in the trace", store.LivenessKey(slot))
		}
		if gone == nil || start == nil || owner == nil {
			t.Logf("the survivor's trace holds no liveness read that found the key %s gone, or no owner-key read or write after it", store.LivenessKey(slot))
			continue
		}
		t.Logf("the key %s: last renewal before the kill at %s; found gone at the survivor's liveness read %d of it, written %v after the renewal; the takeover started %v after it and wrote the owner key %v after it",
			store.LivenessKey(slot), renewed[slot].Format(time.RFC3339Nano), n, gone.WroteAt.Sub(renewed[slot]), start.WroteAt.Sub(renewed[slot]), owner.WroteAt.Sub(renewed[slot]))
		answer, _ := gone.Last()
		t.Logf("the key %s: gone read written at %s and answered at %s; key age from last renewal at request %v and at answer %v",
			store.LivenessKey(slot), gone.WroteAt.Format(time.RFC3339Nano), answer.ReadAt.Format(time.RFC3339Nano), gone.WroteAt.Sub(renewed[slot]), answer.ReadAt.Sub(renewed[slot]))
	}
}

// RequireCopiedOrRetained fails t unless msgs, the messages of the mailbox on subject in its order,
// hold each of sources, each above checkpoint, a partition's committed checkpoint under
// ENVOY_NOTIFICATIONS' identity now, which it reads through ops, copied once, or no copy of it and,
// before any copy of a later source, the retention gap marker of the first sequence past checkpoint
// (native.FanoutMarkerID, which its Nats-Msg-Id names); and no other gap marker, so none names a
// source at or below the checkpoint.
func RequireCopiedOrRetained(t testing.TB, ops Operators, msgs []bus.SubjectMessage, subject string, checkpoint uint64, sources ...uint64) {
	t.Helper()
	status, err := ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, "")
	if err != nil {
		t.Fatalf("read %s's identity: %v", bus.Stream, err)
	}
	id, err := native.FanoutMarkerID(native.FanoutMarker{Kind: native.GapKindRetention, GapStreamID: status.ID, GapFirstSeq: checkpoint + 1, MailboxSubject: subject})
	if err != nil {
		t.Fatalf("the retention marker's id: %v", err)
	}
	want := native.FanoutMsgIDPrefix + id
	var copies []uint64
	markerAt := -1
	for _, msg := range msgs {
		header := natsgo.Header(msg.Header)
		if kind := header.Get(native.HeaderGapKind); kind != "" {
			if msgID := header.Get(jetstream.MsgIDHeader); kind != native.GapKindRetention || !strings.HasPrefix(msgID, want) || markerAt >= 0 {
				t.Fatalf("the mailbox on %s holds a %s gap marker %q after %d copies; want one retention marker alone, %s, from %d, past the committed checkpoint at %d",
					subject, kind, msgID, len(copies), want, checkpoint+1, checkpoint)
			}
			markerAt = len(copies)
			continue
		}
		if header.Get(native.HeaderMarker) != "" {
			continue
		}
		if seq, err := strconv.ParseUint(header.Get(native.HeaderSourceSeq), 10, 64); err == nil {
			copies = append(copies, seq)
		}
	}
	for _, src := range sources {
		n := 0
		for _, c := range copies {
			if c == src {
				n++
			}
		}
		switch {
		case n == 1:
			continue
		case n > 1:
			t.Fatalf("the mailbox on %s holds %d copies of the source at %d, want one: %v", subject, n, src, copies)
		}
		if markerAt < 0 || slices.ContainsFunc(copies[:markerAt], func(c uint64) bool { return c > src }) {
			t.Fatalf("the source at %d is neither copied in the mailbox on %s nor covered by a retention marker before any copy of a later source: copies %v, the marker after %d of them (-1 for none)",
				src, subject, copies, markerAt)
		}
	}
}
