//go:build natslive

package store_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// A takeover's reads that wait on no other read's answer go out together, each two written before
// either answer is read, on a link that adds fanouttest.TakeoverRoundTrip to each round trip: the
// contender's opening reads of envoy_fanout's stream and the liveness bucket's; its step-1 reads,
// the owner key's read in envoy_fanout's leader's index, the leader reads of partition 0's three
// fences, the copy fence, the mailbox fence and the control fence in ENVOY_CONTROL, and of the
// checkpoint, and ENVOY_NOTIFICATIONS' and ENVOY_MAILBOXES' information; the copy writer's five, the
// chains of recovery records of ENVOY_NOTIFICATIONS, ENVOY_MAILBOXES and envoy_fanout,
// ENVOY_MAILBOXES' identity, and ENVOY_NOTIFICATIONS' first and last sequences, which the recovery
// that follows takes with no read of its own (store.CopyWriter.Recover); the two reads of the
// bucket's source epoch (store.ReadContextEpoch); and both readers' opening reads, each bucket
// stream's identity and its reader durable (store.Owner.ReadReaders), each durable's reset written
// once the read of that durable was answered.
func TestATakeoverSendsItsIndependentReadsTogether(t *testing.T) {
	w := startWorld(t)
	fanouttest.ContextHeads(t, w.ops)
	const p = 0
	ctx := testnats.Context(t)
	trace := &fanouttest.SocketTrace{}
	conn, proxy := w.rig.ConnectFanout(t, 1, trace.Dialer())
	proxy.SetLatency(fanouttest.TakeoverRoundTrip)
	info := func(stream string) fanouttest.Request {
		return fanouttest.Request{Subject: fanouttest.StreamInfo(stream)}
	}

	mark := trace.Mark()
	owner, err := store.Acquire(ctx, conn, config(p, holderA))
	if err != nil {
		t.Fatalf("acquire partition %d: %v", p, err)
	}
	acquired := fanouttest.Since(trace.Exchanges(), mark)
	fanouttest.RequireSentTogether(t, "the contender's opening reads", acquired, info(stateStream), info(fanouttest.LivenessStream))
	lastOn := func(stream, subject string) fanouttest.Request {
		return fanouttest.Request{Subject: fanouttest.MessageGet(stream), Data: fanouttest.LastRead(subject)}
	}
	fanouttest.RequireSentTogether(t, "the contender's step-1 reads", acquired,
		guardInfo(stateStream, stateSubject(store.OwnerKey(p))),
		lastOn(bus.Stream, native.CopyFenceSubject(p)), lastOn(native.MailboxStream, native.MailboxFenceSubject(p)),
		lastOn(topology.ControlStream, store.ControlFenceSubject),
		lastOn(stateStream, stateSubject(listenerwire.CheckpointKey(p))), info(bus.Stream), info(native.MailboxStream))

	mark = trace.Mark()
	cw, err := owner.CopyWriter(ctx, store.WriterConfig{ContextCap: contextCap})
	if err != nil {
		t.Fatalf("the owner's copy writer: %v", err)
	}
	fanouttest.RequireSentTogether(t, "the copy writer's opening reads", fanouttest.Since(trace.Exchanges(), mark),
		info(bus.Stream), info(native.MailboxStream), info(stateStream), info(native.MailboxStream), info(bus.Stream))
	mark = trace.Mark()
	if _, err := cw.Recover(ctx); err != nil {
		t.Fatalf("the owner's recovery: %v", err)
	}
	if sent := fanouttest.Since(trace.Exchanges(), mark); len(sent) != 0 {
		t.Fatalf("the recovery sent %d requests after the copy writer's reads, want none:\n%s", len(sent), fanouttest.Describe(sent))
	}

	mark = trace.Mark()
	if _, err := store.ReadContextEpoch(ctx, &bus.Client{Conn: conn}); err != nil {
		t.Fatalf("the epoch of the bucket's source: %v", err)
	}
	fanouttest.RequireSentTogether(t, "the reads of the bucket's source epoch", fanouttest.Since(trace.Exchanges(), mark),
		info(store.ContextRecordsStream), info(bus.Stream))

	mark = trace.Mark()
	presenceDurable, positionsDurable := scan.ReaderDurable(native.PresenceBucket, p), scan.ReaderDurable(native.PositionsBucket, p)
	presence, positions, err := owner.ReadReaders(ctx, readerPartitions, presenceDurable, store.ReaderPosition{}, positionsDurable, store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's readers: %v", err)
	}
	presence.Stop()
	positions.Stop()
	window := fanouttest.Since(trace.Exchanges(), mark)
	consumer := func(verb, bucket, durable string) fanouttest.Request {
		return fanouttest.Request{Subject: "$JS.API.CONSUMER." + verb + ".KV_" + bucket + "." + durable}
	}
	fanouttest.RequireSentTogether(t, "the readers' opening reads", window,
		info("KV_"+native.PresenceBucket), consumer("INFO", native.PresenceBucket, presenceDurable),
		info("KV_"+native.PositionsBucket), consumer("INFO", native.PositionsBucket, positionsDurable))
	fanouttest.RequireSentAfterAnswer(t, "the presence durable's reset", window,
		consumer("INFO", native.PresenceBucket, presenceDurable), consumer("RESET", native.PresenceBucket, presenceDurable))
	fanouttest.RequireSentAfterAnswer(t, "the positions durable's reset", window,
		consumer("INFO", native.PositionsBucket, positionsDurable), consumer("RESET", native.PositionsBucket, positionsDurable))
}

// Each delete of a mailbox-fence version reads the version at ENVOY_MAILBOXES' leader, then, once
// that read is answered, the stream's identity, and is written once both are answered: a takeover's
// delete of a crashed owner's leftover before its store, its owner's cleanup's delete of the version
// the takeover replaced, and a refresh's delete of the version it replaced. B's trace of its storage
// connection shows each, in that order.
func TestEachMailboxFenceDeleteReadsItsVersionAndThenTheIdentity(t *testing.T) {
	w := startWorld(t)
	const p = 0
	ctx := testnats.Context(t)
	w.acquire(t, 0, config(p, holderA))
	leftover, newest := fanouttest.StoreLeftover(t, w.ops.Leader(native.MailboxStream), w.ops.JetStream(native.MailboxStream), native.MailboxStream, native.MailboxFenceSubject(p))
	trace := &fanouttest.SocketTrace{}
	conn, _ := w.rig.ConnectFanout(t, 1, trace.Dialer())
	owner, err := store.Acquire(ctx, conn, config(p, holderB))
	if err != nil {
		t.Fatalf("B's takeover: %v", err)
	}
	if err := owner.CleanUpFence(ctx); err != nil {
		t.Fatalf("B's cleanup: %v", err)
	}
	installed := owner.MailboxFence().Seq
	if err := owner.RefreshFences(ctx); err != nil {
		t.Fatalf("B's refresh: %v", err)
	}
	if got, want := fanouttest.RequireMailboxFenceDeletesAfterTheirReads(t, trace.Exchanges(), p), []uint64{leftover, newest, installed}; !slices.Equal(got, want) {
		t.Fatalf("B deleted the mailbox-fence versions at %v, want the leftover, the version its takeover replaced and the one its refresh replaced, %v", got, want)
	}
}
