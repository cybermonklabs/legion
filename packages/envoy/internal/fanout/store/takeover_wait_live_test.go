//go:build natslive

package store_test

import (
	"bytes"
	"context"
	"strconv"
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
)

// takeoverResume is R5's bound on a takeover's resume, within which a takeover that a dropped write
// or a write in process meets still activates.
const takeoverResume = 15 * time.Second

// A takeover whose owner-key write the proxy drops once still activates within 15 s: the write
// waits its bound for an answer, and the takeover reads and writes again. Owner A holds partition
// 1; contender B's connection drops B's first write of the owner key, and B's acquisition, bounded
// by 15 s, activates B at a term above A's.
func TestATakeoverWhoseOwnerKeyWriteIsDroppedOnceStillActivates(t *testing.T) {
	w := startWorld(t)
	const p = 1
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	conn, _, proxy := w.fanout(t, 1)
	dropped := proxy.Withhold(stateSubject(store.OwnerKey(p)), "")
	go func() {
		<-dropped.Held()
		dropped.Drop()
	}()
	ctx, cancel := context.WithTimeout(testnats.Context(t), takeoverResume)
	defer cancel()
	b, err := store.Acquire(ctx, conn, config(p, holderB))
	if err != nil {
		t.Fatalf("B's acquisition after its first write of the owner key was dropped: %v", err)
	}
	select {
	case <-dropped.Held():
	default:
		t.Fatal("no write of B's owner key was dropped")
	}
	record, ok := w.ownerKey(t, p)
	if !ok || record.Holder != holderB || record.Term != b.Term() || record.Phase != listenerwire.FanoutPhaseActive || b.Term() <= a.Term() {
		t.Fatalf("after B's acquisition the owner key is %+v (held %v), want B's active record at term %d, above A's %d", record, ok, b.Term(), a.Term())
	}
}

// A takeover whose owner-key write meets another write of the key still being applied waits and
// reads again, and activates: the stream's refusal then (JetStream 10164) proves no other value.
// Owner A holds partition 1, and member 0 leads envoy_fanout, ENVOY_NOTIFICATIONS and
// ENVOY_MAILBOXES, which contender B reads and writes through. With the cluster's routes frozen,
// a rewrite of A's record, standing for A's last write still in Raft, waits for its quorum at
// envoy_fanout's leader, and B's writes of the owner key are refused for it, at least maxAttempts
// times. Once the routes thaw and the rewrite lands, B takes the key at a term above A's and
// activates.
func TestATakeoverThatMeetsAnOwnerKeyWriteInProcessWaitsAndActivates(t *testing.T) {
	w := startWorld(t)
	const p = 1
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	for _, stream := range []string{stateStream, bus.Stream, native.MailboxStream} {
		testnats.MoveStreamLeaderOn(t, w.ops.Conn(stream), stream, w.rig.Name(0))
	}
	c, _, proxy := w.contender(t, 0, config(p, holderB))
	subject := stateSubject(store.OwnerKey(p))
	answers := proxy.RecordAnswers(subject, "")
	last, err := w.ops.Leader(stateStream).LastBySubject(testnats.Context(t), stateStream, subject)
	if err != nil {
		t.Fatalf("read A's owner key at envoy_fanout's leader: %v", err)
	}
	_, js, _ := w.fanout(t, 0)

	thaw := sync.OnceFunc(w.rig.FreezeRoutes(t))
	t.Cleanup(thaw)
	rewrite := natsgo.NewMsg(subject)
	rewrite.Data = last.Data
	rewrite.Header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(last.Sequence, 10))
	landed, err := js.PublishMsgAsync(rewrite)
	if err != nil {
		t.Fatalf("send the rewrite of A's record: %v", err)
	}
	taken := make(chan error, 1)
	go func() { taken <- c.TakeOwnerKey(testnats.Context(t)) }()
	var answered error
	done := false
	refusals := testwait.Until(t, "B's writes of the owner key to be refused for the write in process", func() (int, bool) {
		select {
		case answered = <-taken:
			done = true
		default:
		}
		n := 0
		for _, answer := range answers.Answers() {
			if bytes.Contains(answer.Data, []byte(`"err_code":10164`)) {
				n++
			}
		}
		return n, done || n >= 5
	})
	thaw()
	if !done {
		answered = testwait.Receive(t, "B's take of the owner key", taken)
	}
	if answered != nil {
		t.Fatalf("B's take answered %v after %d refusals for the write in process, want the key", answered, refusals)
	}
	testwait.Receive(t, "the rewrite of A's record to land", landed.Ok())
	installBoth(t, c)
	b, err := c.Activate(testnats.Context(t))
	if err != nil {
		t.Fatalf("activate B: %v", err)
	}
	record, ok := w.ownerKey(t, p)
	if !ok || record.Holder != holderB || record.Term != b.Term() || record.Phase != listenerwire.FanoutPhaseActive || b.Term() <= a.Term() {
		t.Fatalf("after B's activation the owner key is %+v (held %v), want B's active record at term %d, above A's %d", record, ok, b.Term(), a.Term())
	}
}
