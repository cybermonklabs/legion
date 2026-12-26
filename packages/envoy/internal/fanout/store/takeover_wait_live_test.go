//go:build natslive

package store_test

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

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

type ownerKeyRetryClock struct {
	*clocktest.Fake
	reads   atomic.Int32
	retry   chan struct{}
	resumed chan struct{}
}

// Pausing between attempts leaves every storage request's deadline unchanged.
func (c *ownerKeyRetryClock) Now() time.Time {
	if c.reads.Add(1) == 2 {
		close(c.retry)
		<-c.resumed
	}
	return c.Fake.Now()
}

func TestAConditionalOwnerKeyRetryDoesNotReplaceANewLiveOwner(t *testing.T) {
	w := startWorld(t)
	for _, row := range []struct {
		name      string
		partition uint32
	}{
		{"timeout", 0},
		{"CAS refusal", 1},
		{"same-number 10164 retry", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := row.partition
			w.acquire(t, 0, config(p, holderC))
			bClock := clocktest.New(time.Now())
			bConfig := config(p, holderB)
			bConfig.Clock = bClock
			start := time.Now()
			aClock := &ownerKeyRetryClock{
				Fake: clocktest.New(start), retry: make(chan struct{}), resumed: make(chan struct{}),
			}
			release := sync.OnceFunc(func() { close(aClock.resumed) })
			defer release()
			aConfig := config(p, holderA)
			aConfig.Clock = aClock
			a, _, proxy := w.contender(t, 2, aConfig)
			defer a.Close()
			subject := stateSubject(store.OwnerKey(p))
			var casRefusal *testnats.ReplacedAnswers
			if row.name == "CAS refusal" {
				casRefusal = proxy.StaleAnswers(subject, "", 1, wrongLastSequence(10071))
				defer casRefusal.Release()
			}
			var inProcess *testnats.ReplacedAnswers
			if row.name == "same-number 10164 retry" {
				inProcess = proxy.StaleAnswers(subject, "", 1, wrongLastSequence(10164))
				defer inProcess.Release()
			}
			write := proxy.Withhold(subject, "")
			defer write.Drop()
			taken := make(chan error, 1)
			ctx, cancel := context.WithCancel(testnats.Context(t))
			defer cancel()
			go func() { taken <- a.TakeOwnerKeyIfFree(ctx) }()
			testwait.Receive(t, "A's first withheld owner-key write after its absence check", write.Held())
			if row.name != "timeout" {
				write.Release()
			}
			testwait.Receive(t, "A's retry after its first owner-key write failed", aClock.retry)
			conn, _, _ := w.fanout(t, 1)
			owner, err := store.AcquireIfFree(testnats.Context(t), conn, bConfig)
			if err != nil {
				t.Fatalf("B's ordinary conditional acquisition: %v", err)
			}
			running, stop := context.WithCancel(testnats.Context(t))
			ran := make(chan error, 1)
			go func() { ran <- owner.Run(running) }()
			defer func() {
				stop()
				testwait.Receive(t, "B's owner loop to stop", ran)
			}()
			testwait.Until(t, "B's ordinary liveness at its stream's leader", func() (listenerwire.FanoutLiveness, bool) {
				live, _, present := w.liveness(t, p)
				return live, present && live.Holder == holderB && live.Term == owner.Term()
			})
			before := fanouttest.LastOn(t, w.ops.Leader(stateStream), stateStream, subject)
			fences := []store.Fence{owner.CopyFence(), owner.MailboxFence(), owner.ControlFence()}
			versions := make([]bus.SubjectMessage, len(fences))
			for i, fence := range fences {
				if fence.Subject != "" {
					versions[i] = fanouttest.LastOn(t, w.ops.Leader(fence.Stream), fence.Stream, fence.Subject)
				}
			}
			write.Drop()
			release()
			switch row.name {
			case "CAS refusal":
				fanouttest.RequireReplaced(t, "A's owner-key write as a CAS refusal", casRefusal)
			case "same-number 10164 retry":
				fanouttest.RequireReplaced(t, "A's first owner-key write as 10164", inProcess)
				aClock.AwaitArmedAt(t, "A's retry within its first numbered attempt", start.Add(250*time.Millisecond))
				aClock.Set(start.Add(250 * time.Millisecond))
			}
			err = testwait.Receive(t, "A's conditional acquisition to refuse B's live ownership", taken)
			after := fanouttest.LastOn(t, w.ops.Leader(stateStream), stateStream, subject)
			if after.Sequence != before.Sequence || !bytes.Equal(after.Data, before.Data) {
				t.Fatalf("conditional retry displaced the live owner: B's owner key at revision %d was %s; now revision %d holds %s; A answered %v",
					before.Sequence, before.Data, after.Sequence, after.Data, err)
			}
			for i, fence := range fences {
				if fence.Subject == "" {
					continue
				}
				after := fanouttest.LastOn(t, w.ops.Leader(fence.Stream), fence.Stream, fence.Subject)
				if after.Sequence != versions[i].Sequence || !bytes.Equal(after.Data, versions[i].Data) {
					t.Fatalf("conditional retry changed B's fence %s: before %+v, after %+v", fence.Subject, versions[i], after)
				}
			}
			if !errors.Is(err, store.ErrLiveOwner) {
				t.Fatalf("A's conditional acquisition answered %v, want ErrLiveOwner", err)
			}
		})
	}
}

func TestAConditionalOwnerKeyWhoseWriteLandsWithoutAnAnswerStillActivates(t *testing.T) {
	w := startWorld(t)
	for _, row := range []struct {
		name      string
		partition uint32
		existing  bool
	}{
		{"create", 0, false},
		{"update", 1, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := row.partition
			if row.existing {
				w.acquire(t, 0, config(p, holderC))
			}
			conn, _, proxy := w.fanout(t, 1)
			lost := proxy.LoseAnswers(stateSubject(store.OwnerKey(p)), "", 1, 0)
			defer lost.Stop()
			owner, err := store.AcquireIfFree(testnats.Context(t), conn, config(p, holderA))
			if err != nil {
				t.Fatalf("conditional acquisition after its owner-key write landed without an answer: %v", err)
			}
			testwait.Receive(t, "the landed owner-key write's answer to be lost", lost.Lost())
			w.requireOwner(t, p, owner.Term(), holderA, listenerwire.FanoutPhaseActive, owner)
			for _, fence := range []store.Fence{owner.CopyFence(), owner.MailboxFence(), owner.ControlFence()} {
				if fence.Subject == "" {
					continue
				}
				last := fanouttest.LastOn(t, w.ops.Leader(fence.Stream), fence.Stream, fence.Subject)
				value, err := listenerwire.DecodeFanout[listenerwire.FanoutFence](last.Data)
				if err != nil || last.Sequence != fence.Seq || value.Term != owner.Term() || value.Holder != holderA {
					t.Fatalf("the activated owner's fence %s at %d holds %+v, decode error %v", fence.Subject, last.Sequence, value, err)
				}
			}
			notifications, err := w.ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, "")
			if err != nil {
				t.Fatalf("read the notification stream's identity: %v", err)
			}
			mailboxes, err := w.ops.Leader(native.MailboxStream).StreamStatus(testnats.Context(t), native.MailboxStream, "")
			if err != nil {
				t.Fatalf("read the mailbox stream's identity: %v", err)
			}
			checkpoint, present := w.checkpoint(t, p)
			if !present || checkpoint.SourceStreamID != notifications.ID || checkpoint.MailboxStreamID != mailboxes.ID {
				t.Fatalf("the activated owner's checkpoint is %+v (present %t), want streams %s and %s",
					checkpoint, present, notifications.ID, mailboxes.ID)
			}
		})
	}
}
