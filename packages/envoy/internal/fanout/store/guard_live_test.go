//go:build natslive

// The expect-empty guard at fan-out's four writes that expect their subject to hold nothing (rows
// C1 to C4 of INFRA-7055's inventory): the owner key's create, a nonce key's create and each
// fence's first install, each made through bus.CreateIfAbsent.

package store_test

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// guardWriter is the writer label of every series fan-out's guard counts on.
const guardWriter = "fanout"

// guarded is holder's configuration for partition, counting the guard's unreadable subjects on a
// registry of its own, which it answers.
func guarded(partition uint32, holder string) (store.Config, *metrics.Registry) {
	registry := metrics.New()
	cfg := config(partition, holder)
	cfg.Unreadable = bus.RegisterUnreadableSubjects(registry)
	return cfg, registry
}

// guardSeries is what registry's envoy_unreadable_subject_total holds for stream under fan-out's
// writer label, and whether it exports that series.
func guardSeries(t *testing.T, registry *metrics.Registry, stream string) (int64, bool) {
	t.Helper()
	const name = "envoy_unreadable_subject_total"
	series := fmt.Sprintf("%s{stream=%q,writer=%q} ", name, stream, guardWriter)
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		if value, ok := strings.CutPrefix(line, series); ok {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read %q: %v", line, err)
			}
			return count, true
		}
	}
	return 0, false
}

// guardInfo is the guard's read of subject in stream's index: a STREAM.INFO filtered to it.
func guardInfo(stream, subject string) fanouttest.Request {
	return fanouttest.Request{Subject: fanouttest.StreamInfo(stream), Data: filterOf(subject)}
}

// lastBySubject is what a stream message get of subject's last message carries in its request.
func lastBySubject(subject string) string { return `"last_by_subj":"` + subject + `"` }

// requireUnavailable fails the test unless err is a write's answer to a record its stream's leader
// lists and cannot read: unavailable (store.ErrKeyUnavailable over bus.ErrUnreadableSubject), no
// loss of the partition (store.ErrSuperseded), the guard's series of stream at counted, and none
// of subjects published since proxy's last TakeSubjects.
func requireUnavailable(t *testing.T, what string, err error, registry *metrics.Registry, stream string, counted int64, proxy *testnats.Proxy, subjects ...string) {
	t.Helper()
	if !errors.Is(err, store.ErrKeyUnavailable) || !errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, store.ErrSuperseded) {
		t.Fatalf("%s over a record its leader cannot read answered %v, want store.ErrKeyUnavailable over bus.ErrUnreadableSubject, not a lost partition", what, err)
	}
	for _, sent := range proxy.TakeSubjects(t) {
		if slices.Contains(subjects, sent) {
			t.Fatalf("%s over a record its leader cannot read published on %s", what, sent)
		}
	}
	if count, _ := guardSeries(t, registry, stream); count != counted {
		t.Fatalf("%s left the guard's series of %s under writer %s at %d, want %d", what, stream, guardWriter, count, counted)
	}
}

// wrongLastSequence is a stream's refusal of a write whose expected last sequence it does not
// hold, under code: 10071, or 10164 from the leader of a replicated stream.
func wrongLastSequence(code int) testnats.Answer {
	return testnats.Answer{Data: fmt.Appendf(nil, `{"error":{"code":400,"err_code":%d,"description":"wrong last sequence"}}`, code)}
}

// refusedWrites has the rig's proxy answer each write on subject whose request holds contains as a
// wrong last sequence, 10071 the first and 10164 each after, until release: the stream stores each
// write, and its writer hears the refusal, as one that cannot weigh such an answer hears a write
// the stream's leader refused while the write's condition held.
type refusedWrites struct{ first, rest *testnats.ReplacedAnswers }

func refuseWrites(proxy *testnats.Proxy, subject, contains string) refusedWrites {
	return refusedWrites{
		first: proxy.StaleAnswers(subject, contains, 1, wrongLastSequence(10071)),
		rest:  proxy.StaleAnswers(subject, contains, testnats.UntilReleased, wrongLastSequence(10164)),
	}
}

// sent is how many writes r has matched.
func (r refusedWrites) sent() int { return r.rest.Requests() }

func (r refusedWrites) release() {
	r.first.Release()
	r.rest.Release()
}

// Each of fan-out's writes that expects its subject to hold nothing reads that subject in its
// stream leader's index first, through the guard (bus.CreateIfAbsent), and writes only once that
// read has answered: the owner key's create, each fence's first install and a nonce key's create on
// a partition never owned. The guard's series of each stream fan-out writes is exported at 0 from
// the contender's start. Over a record its leader lists and cannot read, which the rig's proxy
// stands in for by answering "no message" to every leader get of the subject while it stays
// listed, each writes nothing, counts the record once under writer fanout and answers unavailable,
// and the writer goes on: once the record reads again, the same contender or owner writes.
func TestEachFirstCreateReadsItsSubjectAtTheLeaderFirst(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)

	t.Run("the first owner-key create, fence installs and nonce-key create", func(t *testing.T) {
		const p = 0
		cfg, registry := guarded(p, holderA)
		trace := &fanouttest.SocketTrace{}
		conn, _ := w.rig.ConnectFanout(t, 0, trace.Dialer())
		owner, err := store.Acquire(ctx, conn, cfg)
		if err != nil {
			t.Fatalf("acquire partition %d: %v", p, err)
		}
		window := trace.Exchanges()
		for _, write := range []struct{ what, stream, subject string }{
			{"the owner key's create", stateStream, stateSubject(store.OwnerKey(p))},
			{"the copy fence's first install", bus.Stream, native.CopyFenceSubject(p)},
			{"the mailbox fence's first install", native.MailboxStream, native.MailboxFenceSubject(p)},
		} {
			fanouttest.RequireSentAfterAnswer(t, write.what, window, guardInfo(write.stream, write.subject), fanouttest.Request{Subject: write.subject})
		}
		for _, stream := range []string{stateStream, bus.Stream, native.MailboxStream} {
			if count, exported := guardSeries(t, registry, stream); !exported || count != 0 {
				t.Fatalf("the guard's series of %s under writer %s is at %d (exported %t), want exported at 0", stream, guardWriter, count, exported)
			}
		}

		cw := writerOf(t, owner, 0)
		src := w.storedSource(t, w.source(t, p))
		write := copyTo(src, sid(p), ctxN(1))
		copyID := copyIDOf(t, digestOf(t, "", native.PositionPublicationID(src.StreamID, src.Seq), src.Subject), write.Mailbox)
		w.roleCopy(t, w.roleService(t, 1), native.FanoutMsgIDPrefix+copyID)
		mark := trace.Mark()
		storeOne(t, cw, write, src)
		nonce := stateSubject(store.NonceKey(p, copyID))
		fanouttest.RequireSentAfterAnswer(t, "the nonce key's create", fanouttest.Since(trace.Exchanges(), mark),
			guardInfo(stateStream, nonce), fanouttest.Request{Subject: nonce})
	})

	t.Run("a nonce key its leader cannot read", func(t *testing.T) {
		const p = 1
		cfg, registry := guarded(p, holderA)
		conn, _, proxy := w.fanout(t, 0)
		owner, err := store.Acquire(ctx, conn, cfg)
		if err != nil {
			t.Fatalf("acquire partition %d: %v", p, err)
		}
		cw := writerOf(t, owner, 0)
		src := w.storedSource(t, w.source(t, p))
		write := copyTo(src, sid(p), ctxN(1))
		copyID := copyIDOf(t, digestOf(t, "", native.PositionPublicationID(src.StreamID, src.Seq), src.Subject), write.Mailbox)
		w.roleCopy(t, w.roleService(t, 1), native.FanoutMsgIDPrefix+copyID)
		nonce := stateSubject(store.NonceKey(p, copyID))
		// Another activation's key for the copy, created after this owner's activation read the
		// partition's nonce keys.
		value, err := listenerwire.EncodeFanout(listenerwire.FanoutNonce{Nonce: id.New(), SettleSeq: src.Seq})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.ops.Leader(stateStream).PublishIfLastSubjectSequence(ctx, stateStream, bus.SubjectWrite{Subject: nonce, Data: value}, "", 0); err != nil {
			t.Fatalf("store another activation's nonce key: %v", err)
		}
		unreadable := proxy.NoMessageAnswers(t, fanouttest.MessageGet(stateStream), lastBySubject(nonce), testnats.UntilReleased)
		proxy.TakeSubjects(t)
		_, err = cw.Store(ctx, write, src)
		requireUnavailable(t, "the nonce key's create", err, registry, stateStream, 1, proxy, nonce)
		if err := owner.Err(); err != nil {
			t.Fatalf("the owner stopped at a nonce key its leader cannot read: %v", err)
		}
		unreadable.Release()
		storeOne(t, cw, write, src)
	})

	t.Run("an owner key its leader cannot read", func(t *testing.T) {
		const p = 2
		w.acquire(t, 0, config(p, holderA))
		w.removeOwnerKey(t, p, "DEL")
		cfg, registry := guarded(p, holderB)
		b, _, proxy := w.contender(t, 1, cfg)
		defer b.Close()
		owner := stateSubject(store.OwnerKey(p))
		// The takeover reads the key at the leader before it creates the key, and that read finds
		// the delete marker: the proxy answers "no message" only to the create's own reads after it.
		takeover := proxy.Withhold(fanouttest.MessageGet(stateStream), lastBySubject(owner))
		proxy.TakeSubjects(t)
		done := make(chan error, 1)
		go func() { done <- b.TakeOwnerKey(ctx) }()
		testwait.Receive(t, "the takeover's leader get of the owner key", takeover.Held())
		read := proxy.NoMessageAnswers(t, fanouttest.MessageGet(stateStream), lastBySubject(owner), testnats.UntilReleased)
		takeover.Release()
		requireUnavailable(t, "the owner key's create", testwait.Receive(t, "B's step 1", done), registry, stateStream, 1, proxy, owner, stateSubject(listenerwire.CheckpointKey(p)))
		read.Release()
		takeKey(t, b)
	})

	t.Run("a copy fence its leader cannot read", func(t *testing.T) {
		const p = 3
		w.acquire(t, 0, config(p, holderA))
		cfg, registry := guarded(p, holderB)
		b, _, proxy := w.contender(t, 1, cfg)
		defer b.Close()
		takeKey(t, b)
		fence := native.CopyFenceSubject(p)
		read := proxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), lastBySubject(fence), testnats.UntilReleased)
		proxy.TakeSubjects(t)
		requireUnavailable(t, "the copy fence's first install", b.InstallCopyFence(ctx), registry, bus.Stream, 1, proxy, fence)
		read.Release()
		if err := b.InstallCopyFence(ctx); err != nil {
			t.Fatalf("install the copy fence once it reads again: %v", err)
		}
	})

	t.Run("a mailbox fence its leader cannot read", func(t *testing.T) {
		const p = 4
		w.acquire(t, 0, config(p, holderA))
		cfg, registry := guarded(p, holderB)
		b, _, proxy := w.contender(t, 1, cfg)
		defer b.Close()
		takeKey(t, b)
		if err := b.InstallCopyFence(ctx); err != nil {
			t.Fatalf("install the copy fence: %v", err)
		}
		fence := native.MailboxFenceSubject(p)
		read := proxy.NoMessageAnswers(t, fanouttest.MessageGet(native.MailboxStream), lastBySubject(fence), testnats.UntilReleased)
		proxy.TakeSubjects(t)
		requireUnavailable(t, "the mailbox fence's first install", b.InstallMailboxFence(ctx), registry, native.MailboxStream, 1, proxy, fence, fanouttest.MailboxDelete)
		read.Release()
		if err := b.InstallMailboxFence(ctx); err != nil {
			t.Fatalf("install the mailbox fence once it reads again: %v", err)
		}
	})
}
