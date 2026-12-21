//go:build unix

package fanouttest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func RestoreMailbox(t testing.TB, ops Operators, snapshot testnats.StreamSnapshot, identity string) {
	t.Helper()
	ctx := testnats.Context(t)
	js := ops.JetStream(native.MailboxStream)
	if err := js.DeleteStream(ctx, native.MailboxStream); err != nil {
		t.Fatal(err)
	}
	if err := testnats.RestoreStream(ctx, ops.Conn(native.MailboxStream), native.MailboxStream, snapshot); err != nil {
		t.Fatal(err)
	}
	legacy, err := ops.Conn(native.MailboxStream).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	testnats.AwaitStreamCopies(t, legacy, native.MailboxStream, 3)
	stream, err := js.Stream(ctx, native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	cfg := stream.CachedInfo().Config
	record, err := listenerwire.EncodeCatchup(listenerwire.CatchupRecoveryRecord{
		RecoveryID: "mailbox-predecessor-restore", PreviousStreamID: cfg.Metadata[bus.StreamIDMetadataKey],
		StreamID: identity, RestoredThrough: stream.CachedInfo().State.LastSeq,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Metadata[bus.StreamIDMetadataKey] = identity
	cfg.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+identity] = string(record)
	if _, err := js.UpdateStream(ctx, cfg); err != nil {
		t.Fatal(err)
	}
}

func RequireFirstRestoredMailboxWrite(t testing.TB, ops Operators, mailbox, identity string, before []bus.SubjectMessage, discarded uint64) {
	t.Helper()
	leader := ops.Leader(native.MailboxStream)
	last := before[len(before)-1]
	ctx, cancel := context.WithTimeout(testnats.Context(t), 10*time.Second)
	defer cancel()
	first, err := leader.NextBySubject(ctx, native.MailboxStream, mailbox, last.Sequence+1)
	if err != nil {
		t.Fatalf("read the restored mailbox's first write: %v", err)
	}
	h := natsgo.Header(first.Header)
	pred, ok := native.ParseMailboxPredecessor(h.Get(native.HeaderMailboxPredecessor))
	stored := last.Time.Add(time.Millisecond - time.Nanosecond).UnixMilli()
	if h.Get(native.HeaderMarker) != native.MarkerTerm || !ok || pred.Seq != last.Sequence || pred.UnixMs != stored || h.Get(native.HeaderMailboxStreamID) != identity {
		t.Fatalf("the first restored write at %d carries %v, want a term marker naming %d at %d under %s", first.Sequence, h, last.Sequence, stored, identity)
	}
	if first.Sequence >= discarded {
		t.Fatalf("the restored term marker at %d did not reuse a sequence below discarded tip %d", first.Sequence, discarded)
	}
	gap, err := leader.NextBySubject(ctx, native.MailboxStream, mailbox, first.Sequence+1)
	if err != nil || natsgo.Header(gap.Header).Get(native.HeaderGapKind) != native.GapKindStreamReplaced {
		t.Fatalf("the write after the restored term marker is %+v: %v, want its stream_replaced marker", gap, err)
	}
	gapPred, ok := native.ParseMailboxPredecessor(natsgo.Header(gap.Header).Get(native.HeaderMailboxPredecessor))
	if !ok || gapPred.Seq != first.Sequence || gapPred.Seq == discarded {
		t.Fatalf("the restored gap names predecessor %+v, want its new term marker %d, not discarded tip %d", gapPred, first.Sequence, discarded)
	}
}

func mailboxSubscription(t *testing.T, ops Operators, mailbox string) *natsgo.Subscription {
	t.Helper()
	live := strings.Replace(mailbox, native.SessionMailboxPrefix, native.SessionLivePrefix, 1)
	sub, err := ops.Conn(native.MailboxStream).SubscribeSync(live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := ops.Conn(native.MailboxStream).FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return sub
}

func mailboxCopy(t *testing.T, sub *natsgo.Subscription, source uint64) *natsgo.Msg {
	t.Helper()
	ctx, cancel := context.WithTimeout(testnats.Context(t), 10*time.Second)
	defer cancel()
	for {
		msg, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("receive the mailbox copy of source %d: %v", source, err)
		}
		if msg.Header.Get(native.HeaderMarker) == "" && msg.Header.Get(native.HeaderSourceSeq) == native.FormatSequence(source) {
			return msg
		}
	}
}

func throughMailbox(t *testing.T, through func(context.Context, uint64) error, source uint64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testnats.Context(t), 20*time.Second)
	defer cancel()
	if err := through(ctx, source); err != nil {
		t.Fatalf("copy and commit through source %d: %v", source, err)
	}
}

func RequireExpiredMailboxExit(t *testing.T, ops Operators, proxy *testnats.Proxy, mailbox string, publish func() uint64, through func(context.Context, uint64) error) {
	t.Helper()
	sub := mailboxSubscription(t, ops, mailbox)
	lost := proxy.LoseAnswers(mailbox, native.HeaderPublicationDigest+": ", 1, 0)
	first := publish()
	throughMailbox(t, through, first)
	original := mailboxCopy(t, sub, first)
	RequireLost(t, "the raw copy acknowledgement", lost)
	unknown, ok := native.ParseSequence(original.Header.Get(native.HeaderNatsSequence))
	if !ok {
		t.Fatalf("the original copy carries no sequence: %v", original.Header)
	}
	if _, err := ops.Leader(native.MailboxStream).MessageAt(testnats.Context(t), native.MailboxStream, unknown); !errors.Is(err, bus.ErrNoMessage) {
		t.Fatalf("the unconfirmed copy at %d: %v, want it expired before the duplicate read", unknown, err)
	}
	replacement := mailboxCopy(t, sub, first)
	replaced, ok := native.ParseSequence(replacement.Header.Get(native.HeaderNatsSequence))
	if !ok || replaced <= unknown {
		t.Fatalf("the raw duplicate was not republished: original %d, replacement %q", unknown, replacement.Header.Get(native.HeaderNatsSequence))
	}
	baseID := original.Header.Get(native.HeaderNatsMsgID)
	nonce, added := strings.CutPrefix(replacement.Header.Get(native.HeaderNatsMsgID), baseID+":")
	if !added || len(nonce) != 32 || replacement.Header.Get(native.HeaderPublicationDigest) != original.Header.Get(native.HeaderPublicationDigest) {
		t.Fatalf("the replacement changed its logical identity: original %v, replacement %v", original.Header, replacement.Header)
	}
	before, beforeOK := native.ParseMailboxPredecessor(original.Header.Get(native.HeaderMailboxPredecessor))
	retry, retryOK := native.ParseMailboxPredecessor(replacement.Header.Get(native.HeaderMailboxPredecessor))
	if !beforeOK || !retryOK || before.Seq != retry.Seq || retry.Seq == unknown {
		t.Fatalf("the unconfirmed sequence moved the mailbox tip: original %+v, replacement %+v, unknown %d", before, retry, unknown)
	}
	second := publish()
	throughMailbox(t, through, second)
	next := mailboxCopy(t, sub, second)
	pred, ok := native.ParseMailboxPredecessor(next.Header.Get(native.HeaderMailboxPredecessor))
	if !ok || pred.Seq != replaced || pred.UnixMs == 0 {
		t.Fatalf("the next copy names %+v, want the confirmed replacement %d with its acknowledgement time", pred, replaced)
	}
}

// The predecessor is already this owner's acknowledged write. Holding its later exact-sequence
// read until TTL expiry tests timestamp recovery without treating an unverified duplicate as owned.
func RequireExpiredMailboxReadBackExit(t *testing.T, ops Operators, proxy *testnats.Proxy, mailbox string, publish func() uint64, through func(context.Context, uint64) error, advance func(time.Duration)) {
	t.Helper()
	sub := mailboxSubscription(t, ops, mailbox)
	warm := publish()
	throughMailbox(t, through, warm)
	warmCopy := mailboxCopy(t, sub, warm)
	warmSeq, ok := native.ParseSequence(warmCopy.Header.Get(native.HeaderNatsSequence))
	if !ok {
		t.Fatalf("the warm-up copy carries no sequence: %v", warmCopy.Header)
	}
	seq := warmSeq + 1
	held := proxy.WithholdPublishAck(native.MailboxStream, seq)
	t.Cleanup(held.Release)
	first := publish()
	ctx, cancel := context.WithTimeout(testnats.Context(t), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- through(ctx, first) }()
	testwait.Receive(t, "the predecessor's held acknowledgement", held.Held())
	advance(30 * time.Second)
	held.Release()
	if err := testwait.Receive(t, "the predecessor's copy and commit", done); err != nil {
		t.Fatal(err)
	}
	mailboxCopy(t, sub, first)
	cancel()
	read := proxy.Withhold(MessageGet(native.MailboxStream), SeqRead(seq))
	t.Cleanup(read.Release)
	second := publish()
	ctx, cancel = context.WithTimeout(testnats.Context(t), 20*time.Second)
	defer cancel()
	go func() { done <- through(ctx, second) }()
	testwait.Receive(t, "the late predecessor's stored-time read", read.Held())
	expires, stop := context.WithTimeout(testnats.Context(t), 5*time.Second)
	defer stop()
	for {
		_, err := ops.Leader(native.MailboxStream).MessageAt(expires, native.MailboxStream, seq)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			t.Fatalf("wait for predecessor %d to expire: %v", seq, err)
		}
		if err := clock.Real().Sleep(expires, 20*time.Millisecond); err != nil {
			t.Fatalf("predecessor %d did not expire: %v", seq, err)
		}
	}
	read.Release()
	if err := testwait.Receive(t, "the copy after the expired read-back predecessor", done); err != nil {
		t.Fatal(err)
	}
	next := mailboxCopy(t, sub, second)
	if got, want := next.Header.Get(native.HeaderMailboxPredecessor), fmt.Sprintf("%d 0", seq); got != want {
		t.Fatalf("the next copy names predecessor %q, want expired read-back predecessor %q", got, want)
	}
}
