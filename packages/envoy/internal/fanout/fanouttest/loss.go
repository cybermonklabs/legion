//go:build unix

package fanouttest

import (
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// ReplicaLossBound is the time within which each partition of a lost replica resumes copying,
// from the lost owner's last liveness renewal.
const ReplicaLossBound = 15 * time.Second

// SurvivorStart is how long after a lost owner's last liveness renewal a replica-loss test starts
// the surviving replica, so that its read finds the key past the bucket's ten-second age as late as
// its read interval allows: reading each second, at its seventh read, 10.9 s after the renewal;
// reading every five seconds, at its third, 14.9 s after it.
const SurvivorStart = 4900 * time.Millisecond

// AnsweredDeleteLate is how long a replica-loss test holds the answer to each fence delete it does
// not drop: just under store.DeleteTimeout, the slowest an answered delete can be.
const AnsweredDeleteLate = 900 * time.Millisecond

// AwaitRenewal waits, reading through js, for partition's owner to renew its liveness key next,
// and answers the time the bucket stored the renewal.
func AwaitRenewal(t testing.TB, js jetstream.JetStream, partition uint32) time.Time {
	t.Helper()
	liveness, err := js.KeyValue(testnats.Context(t), topology.FanoutLivenessBucket)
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

// LoseDeleteAnswers has proxy drop the answers to the next n deletes of the message at seq of
// stream that fan-out sends, {"seq":<seq>,"no_erase":true}, and hold the answer to each later one
// for AnsweredDeleteLate; each delete reaches the stream.
func LoseDeleteAnswers(proxy *testnats.Proxy, stream string, seq uint64, n int) *testnats.LostAnswers {
	return proxy.LoseAnswers("$JS.API.STREAM.MSG.DELETE."+stream, fmt.Sprintf(`{"seq":%d,`, seq), n, AnsweredDeleteLate)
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
func Unavailable(records []slog.Record) error {
	var found error
	for _, record := range records {
		record.Attrs(func(attr slog.Attr) bool {
			if err, ok := attr.Value.Any().(error); ok && errors.Is(err, store.ErrUnavailable) {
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
