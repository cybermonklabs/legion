//go:build natslive

package scan_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func senderNoticeBody(t *testing.T, sender string) []byte {
	t.Helper()
	letter := rolenotice.ServiceDeadLetter(rolenotice.Notice{
		Role: "INFRA/reviewer", Key: "notice-key",
		Copy: contracts.Envelope{
			EventID: "source-event", Source: "agent", SourceSession: sender, PayloadSummary: "a role message",
		},
		KeptAt: time.Unix(1, 0), DroppedAt: time.Unix(2, 0), Drop: rolenotice.Drop{Reason: rolenotice.Expired},
	}, "role-expired:source-event:notice")
	body, err := json.Marshal(letter)
	if err != nil {
		t.Fatalf("encode the sender notice: %v", err)
	}
	return body
}

func restoreSenderNoticeMailboxes(t *testing.T, w *world, snap testnats.StreamSnapshot) {
	t.Helper()
	ctx := testnats.Context(t)
	js := w.ops.JetStream(native.MailboxStream)
	if err := js.DeleteStream(ctx, native.MailboxStream); err != nil {
		t.Fatalf("delete the mailbox stream before its restore: %v", err)
	}
	if err := testnats.RestoreStream(ctx, w.ops.Conn(native.MailboxStream), native.MailboxStream, snap); err != nil {
		t.Fatalf("restore the mailbox stream: %v", err)
	}
	legacy, err := w.ops.Conn(native.MailboxStream).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the restored mailbox stream: %v", err)
	}
	testnats.AwaitStreamCopies(t, legacy, native.MailboxStream, 3)
	stream, err := js.Stream(ctx, native.MailboxStream)
	if err != nil {
		t.Fatalf("read the restored mailbox stream: %v", err)
	}
	info := stream.CachedInfo()
	const identity = "notice-mailboxes-restored"
	record, err := listenerwire.EncodeCatchup(listenerwire.CatchupRecoveryRecord{
		RecoveryID: "sender-notice-restore", PreviousStreamID: info.Config.Metadata[bus.StreamIDMetadataKey],
		StreamID: identity, RestoredThrough: info.State.LastSeq,
	})
	if err != nil {
		t.Fatalf("encode the mailbox restore record: %v", err)
	}
	config := info.Config
	config.Metadata[bus.StreamIDMetadataKey] = identity
	config.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+identity] = string(record)
	if _, err := js.UpdateStream(ctx, config); err != nil {
		t.Fatalf("record the mailbox restore: %v", err)
	}
}

func TestTheScanArmRefusesMalformedSenderNoticesAndPassesTheirSources(t *testing.T) {
	w := startWorld(t, 2, fanouttest.Options{})
	sender := w.sessionIn(t, "ses_notice", 1)
	other := w.sessionIn(t, "ses_other", 0)
	longest := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	for _, sid := range []string{sender, longest} {
		w.register(t, sid, ctxN(1))
		w.register(t, sid, ctxN(2))
	}
	w.register(t, other, ctxN(1), "notifications.>")
	cfg := w.config("notice-owner", unbounded)
	cfg.Authority.PassEvery = time.Hour
	a := w.startArm(t, 0, cfg)
	w.awaitOwned(t, a.Arm, "the sender-notice arm to own both partitions")
	for _, sid := range []string{sender, longest} {
		w.awaitMarker(t, sid, ctxN(1))
		w.awaitMarker(t, sid, ctxN(2))
	}
	w.awaitMarker(t, other, ctxN(1))
	snap, err := testnats.SnapshotStream(testnats.Context(t), w.ops.Conn(native.MailboxStream), native.MailboxStream)
	if err != nil {
		t.Fatalf("snapshot the mailboxes before any sender notice: %v", err)
	}
	body := senderNoticeBody(t, other)
	bound := rolenotice.MaxBody(sender)
	if len(body) > bound {
		t.Fatalf("the fixture has %d bytes before padding, past the decoder's bound %d", len(body), bound)
	}
	atBound := append(slices.Clone(body), bytes.Repeat([]byte(" "), bound-len(body))...)
	subject := contracts.KeptSessionSubjectPrefix + "LEGION." + sender
	invalid := [][]byte{
		[]byte(`{"event_id":`),
		append(slices.Clone(atBound), ' '),
		bytes.Replace(body, []byte(`"source":"envoy"`), []byte(`"source":"unsupported"`), 1),
	}
	for _, refused := range invalid {
		if _, err := rolenotice.DecodeSenderNotice(subject, refused); !errors.Is(err, rolenotice.ErrMalformed) {
			t.Fatalf("the invalid fixture was not refused by the shared decoder: %v", err)
		}
		w.publish(t, w.role, &natsgo.Msg{Subject: subject, Data: refused})
	}
	valid := w.publish(t, w.role, &natsgo.Msg{
		Subject: subject, Data: body,
		Header: natsgo.Header{native.HeaderOriginSubject: {contracts.AgentSubject(project, other)}},
	})
	w.awaitCheckpoint(t, 0, valid)
	w.awaitCheckpoint(t, 1, valid)
	for _, ctx := range []string{ctxN(1), ctxN(2)} {
		w.requireCopies(t, "only the valid notice after the refused sources", sender, ctx, valid)
	}
	w.requireCopies(t, "the subject names no other recipient", other, ctxN(1))
	if got := a.Counts().RefusedSenderNotices; got != uint64(len(invalid)) {
		t.Fatalf("the arm counted %d refused sender notices, want %d, once at the addressed owner", got, len(invalid))
	}
	a.drain(t)
	if got := a.Counts().RefusedSenderNotices; got != uint64(len(invalid)) {
		t.Fatalf("the drained arm counted %d refused sender notices, want %d", got, len(invalid))
	}
	restoreSenderNoticeMailboxes(t, w, snap)
	cfg.Holder = "notice-successor"
	b := w.startArm(t, 1, cfg)
	w.awaitOwned(t, b.Arm, "the successor to rebuild both partitions after the mailbox restore")
	for _, ctx := range []string{ctxN(1), ctxN(2)} {
		w.awaitCopies(t, "the valid notice rebuilt without a refused notice", sender, ctx, valid)
		if !slices.Contains(w.markers(t, sender, ctx), native.MarkerRebuildComplete) {
			t.Errorf("the rebuilt mailbox has no rebuild_complete marker")
		}
	}
	w.requireCopies(t, "the rebuilt notice still names no other recipient", other, ctxN(1))
	if got := b.Counts().RefusedSenderNotices; got != 0 {
		t.Fatalf("the successor counted %d refusals during recovery replay, want none", got)
	}

	maximal := senderNoticeBody(t, longest)
	if len(maximal) > rolenotice.MaxBody(longest) {
		t.Fatalf("the longest sender's fixture has %d bytes before padding, past its shared bound", len(maximal))
	}
	maximal = append(maximal, bytes.Repeat([]byte(" "), rolenotice.MaxBody(longest)-len(maximal))...)
	longSubject := contracts.KeptSessionSubjectPrefix + "LEGION." + longest
	if _, err := rolenotice.DecodeSenderNotice(longSubject, maximal); err != nil {
		t.Fatalf("the maximal fixture is not accepted by the shared decoder: %v", err)
	}
	last := w.publish(t, w.role, &natsgo.Msg{Subject: longSubject, Data: maximal})
	for p := range w.partitions {
		w.awaitCheckpoint(t, p, last)
		testwait.Until(t, "the partition durable to acknowledge past every refused notice", func() (uint64, bool) {
			c, err := w.ops.JetStream(bus.Stream).Consumer(testnats.Context(t), bus.Stream, scan.Durable(p))
			if err != nil {
				t.Fatalf("read the partition durable: %v", err)
			}
			info, err := c.Info(testnats.Context(t))
			if err != nil {
				t.Fatalf("read the partition durable's acknowledgements: %v", err)
			}
			return info.AckFloor.Stream, info.AckFloor.Stream >= last
		})
	}
	for _, ctx := range []string{ctxN(1), ctxN(2)} {
		w.requireCopies(t, "the maximal accepted notice", longest, ctx, last)
		for _, msg := range w.messagesOn(t, native.MailboxStream, mailboxOf(t, longest, ctx)) {
			if natsgo.Header(msg.Header).Get(native.HeaderMarker) == "" && !bytes.Equal(msg.Data, maximal) {
				t.Errorf("the maximal accepted notice's body changed in its mailbox copy")
			}
		}
	}
	b.drain(t)
	if got := b.Counts().RefusedSenderNotices; got != 0 {
		t.Errorf("the successor counted %d refused sender notices, want none for replay or valid notices", got)
	}
}
