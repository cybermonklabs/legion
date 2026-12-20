//go:build unix

package fanouttest

import (
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// The reads a test answers as a deposed stream leader or a failed load answers them
// (testnats.Proxy.StaleAnswers, testnats.Proxy.NoMessageAnswers): fan-out's leader reads are
// stream message gets, each a request on MessageGet(stream) whose body bus.Client writes with
// encoding/json, so a filter's > is \u003e in it, and a body below names one request exactly.

// StateStream is envoy_fanout's stream.
const StateStream = "KV_" + topology.FanoutStateBucket

// StateSubject is key's subject in envoy_fanout.
func StateSubject(key string) string { return "$KV." + topology.FanoutStateBucket + "." + key }

// MessageGet is the subject of a stream message get of stream.
func MessageGet(stream string) string { return "$JS.API.STREAM.MSG.GET." + stream }

// NextRead is the body of fan-out's read of the first message at or after seq on filter
// (bus.Client.NextBySubject).
func NextRead(seq uint64, filter string) string {
	return body(struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{seq, filter})
}

// LastRead is the body of fan-out's read of the newest message on subject
// (bus.Client.LastBySubject).
func LastRead(subject string) string {
	return body(struct {
		LastFor string `json:"last_by_subj"`
	}{subject})
}

// SeqRead is the body of fan-out's read of the message at seq (bus.Client.MessageAt).
func SeqRead(seq uint64) string {
	return body(struct {
		Seq uint64 `json:"seq"`
	}{seq})
}

func body(request any) string {
	out, err := json.Marshal(request)
	if err != nil {
		panic(err)
	}
	return string(out)
}

// StateReadOf is the body of fan-out's takeover read of envoy_fanout that returns the message at
// seq (store.ReadState): the read of the stream's message at or after the sequence after the
// message before seq, as the takeover finds the stream, read at its leader through leader now. The
// takeover finds the stream as it is now below seq, since no former owner's batch lands after it,
// but for the keys of rewritten, whose messages it replaces before it reads (the owner key it
// writes, and the checkpoint it witnesses), each of which the bucket keeps one message of.
func StateReadOf(t testing.TB, leader *bus.Client, seq uint64, rewritten ...string) string {
	t.Helper()
	all := StateSubject(">")
	from := uint64(1)
	for next := uint64(1); ; {
		msg, err := leader.NextBySubject(testnats.Context(t), StateStream, all, next)
		if err != nil {
			t.Fatalf("read %s from %d at the leader: %v", StateStream, next, err)
		}
		if msg.Sequence >= seq {
			if msg.Sequence != seq {
				t.Fatalf("%s holds no message at %d", StateStream, seq)
			}
			return NextRead(from, all)
		}
		next = msg.Sequence + 1
		if !slices.ContainsFunc(rewritten, func(key string) bool { return msg.Subject == StateSubject(key) }) {
			from = next
		}
	}
}

// RequireReplaced fails t unless replaced has put its answer in place of the server's by the time
// the test's wait ends (testnats.ReplacedAnswers.Replaced), which names.
func RequireReplaced(t testing.TB, which string, replaced *testnats.ReplacedAnswers) {
	t.Helper()
	testwait.Receive(t, "the proxy to answer "+which+" as the test chose", replaced.Replaced())
}

// AwaitRereads waits until reads, the answers a test replaces of a read an owner makes again while
// the read decides nothing, has matched three requests, or until ended reports that the wait is
// over, as where the owner stopped or took a source the read holds back, and reports whether reads
// matched them. It fails t where they matched more than one each every, the owner's retry interval,
// from when the wait began: an owner that reads again at once, rather than a retry interval later,
// spins on the read. what names the reads.
func AwaitRereads(t testing.TB, what string, reads *testnats.ReplacedAnswers, every time.Duration, ended func() bool) bool {
	t.Helper()
	began := time.Now()
	n := testwait.Until(t, what+" to be made three times", func() (int, bool) {
		n := reads.Requests()
		return n, n >= 3 || ended()
	})
	if took := time.Since(began); n > int(took/every)+2 {
		t.Fatalf("%s were made %d times in %v, more than once each %v: the owner reads again at once", what, n, took, every)
	}
	return n >= 3
}

// LoggedError is the first error a record of records carries that is target (errors.Is), or nil:
// an arm logs the error its owner or router stopped with.
func LoggedError(records []slog.Record, target error) error {
	var found error
	for _, record := range records {
		record.Attrs(func(attr slog.Attr) bool {
			if err, ok := attr.Value.Any().(error); ok && errors.Is(err, target) {
				found = err
			}
			return found == nil
		})
		if found != nil {
			return found
		}
	}
	return nil
}

// notTakenFor is how long RequireNotTakenAgain watches a slot once no live owner holds it: many
// contention rounds of a test arm, and the first write of an acquisition after one.
const notTakenFor = 3 * time.Second

// RequireNotTakenAgain fails t where the partition at slot, or the router slot, is taken again
// after its owner stopped, reading as the operators ops: it waits until the slot's liveness key
// holds no value, as the stopped owner renews nothing, and then for notTakenFor more, and requires
// taken, a replica's report that it runs the slot, to stay false meanwhile, and the slot's owner
// key to hold the stopped owner's last write throughout, which any acquisition replaces first.
func RequireNotTakenAgain(t testing.TB, ops Operators, slot uint32, taken func() bool) {
	t.Helper()
	ownerKey := StateSubject(store.OwnerKey(slot))
	last := LastOn(t, ops.Leader(StateStream), StateStream, ownerKey).Sequence
	liveness, err := ops.JetStream("KV_"+topology.FanoutLivenessBucket).KeyValue(testnats.Context(t), topology.FanoutLivenessBucket)
	if err != nil {
		t.Fatalf("open %s: %v", topology.FanoutLivenessBucket, err)
	}
	notTaken := func() {
		t.Helper()
		if taken() {
			t.Fatalf("slot %d is run again after its owner stopped", slot)
		}
		if again := LastOn(t, ops.Leader(StateStream), StateStream, ownerKey).Sequence; again != last {
			t.Fatalf("slot %d's owner key is written again at %d after its owner stopped, its last write at %d: an acquisition took the slot", slot, again, last)
		}
	}
	testwait.Until(t, "the stopped owner's liveness key to age out", func() (bool, bool) {
		notTaken()
		_, err := liveness.Get(testnats.Context(t), store.LivenessKey(slot))
		return false, errors.Is(err, jetstream.ErrKeyNotFound)
	})
	for end := time.Now().Add(notTakenFor); time.Now().Before(end); testwait.Pause(100 * time.Millisecond) {
		notTaken()
	}
	notTaken()
}

// RequireDamageRelease fails t unless the replica that holds slot, the partition or the router
// slot whose owner stopped at damage under a clock advance moves, reads the damaged record again,
// on the reads that reads replaces, only once store.DamageRelease has passed since the stop and
// again since its last read, takes the slot no sooner while the damage holds, and takes it again
// within store.DamageRelease once end has ended the damage. It reads the slot's owner key as the
// operators ops, which any acquisition writes first.
func RequireDamageRelease(t testing.TB, ops Operators, slot uint32, advance func(time.Duration), reads *testnats.ReplacedAnswers, end func()) {
	t.Helper()
	ownerKey := StateSubject(store.OwnerKey(slot))
	last := LastOn(t, ops.Leader(StateStream), StateStream, ownerKey).Sequence
	requireHeld := func(what string) {
		t.Helper()
		if again := LastOn(t, ops.Leader(StateStream), StateStream, ownerKey).Sequence; again != last {
			t.Fatalf("%s: slot %d's owner key is written again at %d, after its owner's stop at damage at %d", what, slot, again, last)
		}
	}
	before := reads.Requests()
	advance(store.DamageRelease - time.Minute)
	testwait.Pause(notTakenFor)
	if n := reads.Requests(); n != before {
		t.Fatalf("the replica read the damaged record %d times before store.DamageRelease had passed since the stop", n-before)
	}
	requireHeld("before store.DamageRelease")
	advance(time.Minute)
	testwait.Until(t, "the replica's read of the damaged record once store.DamageRelease has passed", func() (int, bool) {
		n := reads.Requests()
		return n, n > before
	})
	testwait.Pause(notTakenFor)
	requireHeld("while the damage holds")
	end()
	advance(store.DamageRelease)
	for until := time.Now().Add(ReplicaLossBound); LastOn(t, ops.Leader(StateStream), StateStream, ownerKey).Sequence == last; testwait.Pause(100 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatalf("slot %d is not taken again within %v of a read store.DamageRelease after its damage ended", slot, ReplicaLossBound)
		}
	}
}

// DamageAlert is the stream and the sequence the first Error record of records names, the alert of
// an owner that a record it cannot load stops (store.DamagedError), and false where none does.
func DamageAlert(records []slog.Record) (stream string, seq uint64, ok bool) {
	for _, record := range records {
		if record.Level != slog.LevelError {
			continue
		}
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "stream":
				stream = attr.Value.String()
			case "seq":
				seq = attr.Value.Uint64()
			}
			return true
		})
		if stream != "" {
			return stream, seq, true
		}
	}
	return "", 0, false
}
