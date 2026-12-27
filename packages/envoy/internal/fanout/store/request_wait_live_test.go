//go:build natslive

package store_test

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func noDeadline(t *testing.T) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return ctx
}

// A takeover read that meets a stream with no leader, which answers nothing, ends the takeover's
// attempt within twice store.StorageRequestWait, far short of bus.RequestTimeout, and the next
// attempt, as the arm's next round makes it, takes partition 1's owner key, which another holder
// wrote first: the read of the checkpoint through the replica's storage client
// (store.StorageClient), the guard's read of the owner key, and the guard's read of the
// checkpoint's index after its read answered no message. Each attempt runs under a context with
// no deadline, as the arm's does.
func TestATakeoverReadThatMeetsAStreamWithNoLeaderEndsItsAttemptWithinTheRequestWait(t *testing.T) {
	w := startWorld(t)
	const p = 1
	checkpoint := stateSubject(listenerwire.CheckpointKey(p))
	owner := stateSubject(store.OwnerKey(p))
	first, _, _ := w.contender(t, 0, config(p, holderA))
	takeKey(t, first)
	for _, row := range []struct {
		name, holder string
		fault        func(t *testing.T, proxy *testnats.Proxy)
	}{
		{"the checkpoint's read", holderB, func(t *testing.T, proxy *testnats.Proxy) {
			proxy.LoseAnswers(fanouttest.MessageGet(stateStream), fanouttest.LastRead(checkpoint), 1, 0)
		}},
		{"the owner key's guard read", holderC, func(t *testing.T, proxy *testnats.Proxy) {
			proxy.LoseAnswers(fanouttest.MessageGet(stateStream), fanouttest.LastRead(owner), 1, 0)
		}},
		{"the checkpoint's guard read after no message", holderA, func(t *testing.T, proxy *testnats.Proxy) {
			proxy.NoMessageAnswers(t, fanouttest.MessageGet(stateStream), fanouttest.LastRead(checkpoint), 1)
			proxy.LoseAnswers(fanouttest.StreamInfo(stateStream), checkpoint, 1, 0)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, _, proxy := w.contender(t, 0, config(p, row.holder))
			row.fault(t, proxy)
			ctx := noDeadline(t)
			began := time.Now()
			err := c.TakeOwnerKey(ctx)
			if took := time.Since(began); err == nil || took >= 2*store.StorageRequestWait {
				t.Fatalf("the attempt whose %s got no answer ended after %v with %v; want it failed within %v", row.name, took, err, 2*store.StorageRequestWait)
			}
			if err := c.TakeOwnerKey(ctx); err != nil {
				t.Fatalf("the next attempt after %s got no answer: %v", row.name, err)
			}
			if record, ok := w.ownerKey(t, p); !ok || record.Holder != row.holder {
				t.Fatalf("after the next attempt the owner key is %+v (held %v), want %s's", record, ok, row.holder)
			}
		})
	}
}

// An activation of partition 1's routed owner whose first reset of its presence reader's durable is
// answered only after store.OpenRequestWait fails that attempt at the reset, and the next attempt,
// made as the arm contends again (activateRouted), resets the durable again and activates the
// partition.
func TestAnActivationWhoseFirstReaderResetIsAnsweredLateActivatesAtItsNextAttempt(t *testing.T) {
	w := startWorld(t)
	fanouttest.ContextHeads(t, w.ops)
	conn, proxy := w.rig.ConnectFanout(t, 0)
	durable := scan.ReaderDurable(native.PresenceBucket, 1)
	late := proxy.SlowAnswers("$JS.API.CONSUMER.RESET.KV_"+native.PresenceBucket+"."+durable, "", 1, 2*store.OpenRequestWait)
	p, err := activateRouted(testnats.Context(t), conn, routedConfig(holderA, w.rig.KeepPinned(t, proxy.URL())), 1)
	if err != nil {
		t.Fatalf("activate partition 1 after the first reset of %s was answered late: %v", durable, err)
	}
	t.Cleanup(p.Close)
	if n := late.Requests(); n < 2 {
		t.Fatalf("the activation reset %s %d times; want it reset again after its first reset was answered late", durable, n)
	}
	testwait.Receive(t, "the late answer to the first reset of "+durable, late.Lost())
}

// An activation of partition 1's routed owner whose first store of its mailbox fence, the fence it
// installs after its copy fence, is answered only after that write's wait fails the attempt with
// its copy fence stored (store.ErrCopyFenceStored), and the next attempt, made as the arm contends
// again (fanouttest.Activate), stores the mailbox fence again at its next term and activates the
// partition.
func TestAnActivationWhoseFirstMailboxFenceWriteIsAnsweredLateActivatesAtItsNextAttempt(t *testing.T) {
	w := startWorld(t)
	fanouttest.ContextHeads(t, w.ops)
	conn, proxy := w.rig.ConnectFanout(t, 0)
	fence := native.MailboxFenceSubject(1)
	late := proxy.SlowAnswers(fence, "", 1, 2*time.Second)
	p, err := activateRouted(testnats.Context(t), conn, routedConfig(holderA, w.rig.KeepPinned(t, proxy.URL())), 1)
	if err != nil {
		t.Fatalf("activate partition 1 after the first store of %s was answered late: %v", fence, err)
	}
	t.Cleanup(p.Close)
	if n := late.Requests(); n < 2 {
		t.Fatalf("the activation stored %s %d times; want it stored again after its first store was answered late", fence, n)
	}
	testwait.Receive(t, "the late answer to the first store of "+fence, late.Lost())
}

// An activation of partition 0's owner whose first validation record on ENVOY_CONTROL's pass
// subject is answered only after that write's wait stops that attempt (store.ErrUnanswered), and
// the next attempt, made as the arm contends again (fanouttest.Activate), activates at a later term
// and writes the validation record again.
func TestAnActivationWhoseFirstValidationRecordIsAnsweredLateActivatesAtItsNextAttempt(t *testing.T) {
	w := startWorld(t, scan.Durable(0))
	fanouttest.ContextHeads(t, w.ops)
	if _, err := w.ops.JetStream(bus.Stream).CreateConsumer(testnats.Context(t), bus.Stream, scan.ConsumerConfig(0)); err != nil {
		t.Fatalf("create partition 0's durable: %v", err)
	}
	cipher := startCipher(t, project)
	conn, proxy := w.rig.ConnectFanout(t, 0)
	cfg := routedConfig(holderA, w.rig.KeepPinned(t, proxy.URL()))
	cfg.Authority = store.AuthorityConfig{
		Projects: []string{project}, CipherURL: cipher.url, CipherAccount: cipher.account,
		Visibility: privateProjects{}, PassEvery: time.Hour,
	}
	late := proxy.SlowAnswers(store.ControlPassSubject, listenerwire.CatchupAuthorityValidationHeader, 1, 2*time.Second)
	p, err := activatePartition(testnats.Context(t), conn, cfg, 0)
	if err != nil {
		t.Fatalf("activate partition 0 after the first validation record on %s was answered late: %v", store.ControlPassSubject, err)
	}
	t.Cleanup(p.Close)
	if p.Term() < 2 {
		t.Fatalf("partition 0 activated at term %d; want a later term after the first attempt's validation record was answered late", p.Term())
	}
	if n := late.Requests(); n < 2 {
		t.Fatalf("the activation wrote a validation record on %s %d times; want it written again after the first was answered late", store.ControlPassSubject, n)
	}
	var validations int
	for _, msg := range w.messagesOn(t, topology.ControlStream, store.ControlPassSubject) {
		if len(msg.Header[listenerwire.CatchupAuthorityValidationHeader]) > 0 {
			validations++
		}
	}
	if validations < 2 {
		t.Fatalf("%s holds %d validation records on %s; want the record written again after the late first answer", topology.ControlStream, validations, store.ControlPassSubject)
	}
	testwait.Receive(t, "the late answer to the first validation record on "+store.ControlPassSubject, late.Lost())
}

func activateRouted(ctx context.Context, conn *natsgo.Conn, cfg scan.Config, partition uint32) (*scan.Partition, error) {
	return fanouttest.Activate(ctx, func(ctx context.Context) (*scan.Partition, error) {
		return scan.ActivateRouted(ctx, conn, cfg, partition)
	})
}

func activatePartition(ctx context.Context, conn *natsgo.Conn, cfg scan.Config, partition uint32) (*scan.Partition, error) {
	return fanouttest.Activate(ctx, func(ctx context.Context) (*scan.Partition, error) {
		return scan.Activate(ctx, conn, cfg, partition)
	})
}

func activateOwner(ctx context.Context, conn *natsgo.Conn, cfg router.Config, partition uint32) (*router.Owner, error) {
	return fanouttest.Activate(ctx, func(ctx context.Context) (*router.Owner, error) {
		return router.ActivateOwner(ctx, conn, cfg, partition)
	})
}

// An owner's copy writer whose two reads of ENVOY_MAILBOXES' state at its leader, its recovery
// records' and its identity's, get no answer, as reads of a stream with no leader get none, fails
// within twice store.StorageRequestWait, far short of nats.go's five seconds, and the next one
// reads the stream and writes.
func TestACopyWritersStreamReadWithNoAnswerFailsWithinTheRequestWait(t *testing.T) {
	w := startWorld(t)
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	proxy.LoseAnswers(fanouttest.StreamInfo(native.MailboxStream), "", 2, 0)
	began := time.Now()
	_, err := owner.CopyWriter(noDeadline(t), store.WriterConfig{ContextCap: contextCap})
	if took := time.Since(began); err == nil || took >= 2*store.StorageRequestWait {
		t.Fatalf("the copy writer whose read of %s got no answer ended after %v with %v; want it failed within %v", native.MailboxStream, took, err, 2*store.StorageRequestWait)
	}
	writerOf(t, owner, 0)
}

// A read back of a retirement request over a request subject that holds no message, as before a
// partition's first request is stored, reads the subject's newest message and then the stream's
// index of it before it takes the subject as empty (bus.Client.NextBySubject): one message get and
// one STREAM.INFO more than a read that ends at the subject's last message. Where that STREAM.INFO
// gets no answer, as a stream with no leader gives none, the resolution fails within twice
// store.StorageRequestWait, and the next resolution, an hour later, reads the request back and has
// it sent again.
func TestARetirementReadBackOverAnEmptyRequestSubjectReadsItsIndexWithinTheRequestWait(t *testing.T) {
	w := startWorld(t)
	const p = 6
	subject := native.RetirementRequestSubject(p)
	clk := clocktest.New(retirementStart)
	cfg := config(p, holderA)
	cfg.Clock = clk
	a, _, proxy := w.acquire(t, 0, cfg)
	held := proxy.Withhold(subject, "")
	t.Cleanup(held.Release)
	requestUnanswered(t, a, sid(p), ctxN(1), 1)
	testwait.Receive(t, "the request's first send held back", held.Held())
	clk.Advance(store.RetirementResolveEvery)
	gets := proxy.RecordAnswers(fanouttest.MessageGet(bus.Stream), fanouttest.LastRead(subject))
	lost := proxy.LoseAnswers(fanouttest.StreamInfo(bus.Stream), subject, 1, 0)
	began := time.Now()
	_, err := a.ResolveRetirements(noDeadline(t), clk.Now())
	if took := time.Since(began); err == nil || took >= 2*store.StorageRequestWait {
		t.Fatalf("the resolution whose read of the empty request subject's index got no answer ended after %v with %v; want it failed within %v", took, err, 2*store.StorageRequestWait)
	}
	select {
	case <-lost.Lost():
	default:
		t.Fatalf("the read back of the empty request subject %s sent no STREAM.INFO of it", subject)
	}
	if n := len(gets.Answers()); n != 1 {
		t.Fatalf("the read back of the empty request subject %s read its newest message %d times, want once", subject, n)
	}
	clk.Advance(store.RetirementResolveEvery)
	again, err := a.ResolveRetirements(testnats.Context(t), clk.Now())
	if err != nil {
		t.Fatalf("the next resolution: %v", err)
	}
	requireToSendAgain(t, again, sid(p), ctxN(1), 1)
}
