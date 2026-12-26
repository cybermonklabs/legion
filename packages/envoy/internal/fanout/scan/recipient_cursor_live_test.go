//go:build natslive

package scan_test

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func cursorForeignDuplicate(t *testing.T, w *world, source uint64, mailbox string) string {
	t.Helper()
	ctx := testnats.Context(t)
	msg, err := w.ops.Leader(bus.Stream).MessageAt(ctx, bus.Stream, source)
	if err != nil {
		t.Fatal(err)
	}
	publication, _ := native.SourcePublicationID(natsgo.Header(msg.Header).Get(jetstream.MsgIDHeader), w.notifications, source)
	digest, err := native.ComputePublicationDigest(native.StatedSender(msg.Data), publication, msg.Subject)
	if err != nil {
		t.Fatal(err)
	}
	copyID, err := native.CopyID(digest, mailbox)
	if err != nil {
		t.Fatal(err)
	}
	roleMailbox, err := native.RoleMailboxSubject(project, "implementer")
	if err != nil {
		t.Fatal(err)
	}
	var predecessor uint64
	if messages := w.messagesOn(t, native.MailboxStream, roleMailbox); len(messages) > 0 {
		predecessor = messages[len(messages)-1].Sequence
	}
	mailboxes, err := w.ops.Leader(native.MailboxStream).StreamStatus(ctx, native.MailboxStream, "")
	if err != nil {
		t.Fatal(err)
	}
	msgID := native.FanoutMsgIDPrefix + copyID
	headers, err := native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject: "notifications.team.role-test", Sender: "ses_role_sender",
		PublicationID: native.MsgIDPublicationID(msgID), OriginProject: project,
		MailboxSubject: roleMailbox, MailboxStreamID: mailboxes.ID, Predecessor: predecessor,
	})
	if err != nil {
		t.Fatal(err)
	}
	header := natsgo.Header(headers.Map())
	header.Set(jetstream.MsgIDHeader, msgID)
	if ack, err := w.role.PublishMsg(ctx, &natsgo.Msg{Subject: roleMailbox, Header: header, Data: []byte(`{"test":"foreign duplicate"}`)}); err != nil || ack.Duplicate {
		t.Fatalf("plant the foreign copy id %s: %+v, %v", copyID, ack, err)
	}
	return copyID
}

func cursorNonces(t *testing.T, w *world) map[string]listenerwire.FanoutNonce {
	t.Helper()
	values := map[string]listenerwire.FanoutNonce{}
	for _, msg := range w.messagesOn(t, fanouttest.StateStream, fanouttest.StateSubject(store.NonceKey(0, ""))+">") {
		if natsgo.Header(msg.Header).Get("KV-Operation") != "" {
			continue
		}
		value, err := listenerwire.DecodeFanout[listenerwire.FanoutNonce](msg.Data)
		if err != nil {
			t.Fatal(err)
		}
		values[msg.Subject] = value
	}
	return values
}

func TestTheHeadAndHeldDrainsShareOneUnconfirmedNonceGate(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	fanouttest.RequireStoresInMemory(t, w.rig)
	ctx := testnats.Context(t)
	held := w.sessionIn(t, "ses_gate_a", 0)
	plain := w.sessionIn(t, "ses_gate_b", 0)
	head := w.sessionIn(t, "ses_gate_head", 0)
	w.register(t, held, ctxN(1), alpha)
	w.register(t, plain, ctxN(1), alpha)
	registration := w.register(t, head, ctxN(1))
	conn, proxy := w.rig.ConnectFanout(t, 0)
	cfg := w.config("gate-owner")
	cfg.CheckpointEvery, cfg.FenceRefreshEvery, cfg.Authority.PassEvery = time.Hour, time.Hour, time.Hour
	cfg.RecipientCursor = true
	owner, err := scan.Activate(ctx, conn, w.pinnedThrough(t, proxy, cfg), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	copyMailboxThrough(t, owner, registration)
	drained := w.topic(t, alpha)
	for _, sid := range []string{held, plain} {
		owner.HoldSession(sid, protocol.HoldUnavailable, contextOf(t, sid, ctxN(1)), protocol.Position{StreamID: w.notifications, Seq: drained}, time.Now())
	}
	copyMailboxThrough(t, owner, drained)
	heldMailbox, headMailbox := mailboxOf(t, held, ctxN(1)), mailboxOf(t, head, ctxN(1))
	heldID := cursorForeignDuplicate(t, w, drained, heldMailbox)
	live := w.directMail(t, head)
	headID := cursorForeignDuplicate(t, w, live, headMailbox)
	lost := proxy.LoseAnswers(headMailbox, native.FanoutMsgIDPrefix+headID+":", 1, 0)
	for owner.Seen() < live {
		copyStep(t, owner)
	}
	fanouttest.RequireLost(t, "the head's first nonced publish answer", lost)
	w.requireCopies(t, "the stored head copy with its answer lost", head, ctxN(1), live)
	messages := w.messagesOn(t, native.MailboxStream, headMailbox)
	stored := messages[len(messages)-1].Sequence
	missing := proxy.NoMessageAnswers(t, fanouttest.MessageGet(native.MailboxStream), fanouttest.SeqRead(stored), testnats.UntilReleased)
	defer missing.Release()
	for _, sid := range []string{held, plain} {
		owner.EndHoldCause(sid, protocol.HoldUnavailable, contextOf(t, sid, ctxN(1)))
	}
	attempted := proxy.RecordAnswers(heldMailbox, native.FanoutMsgIDPrefix+heldID+"\r\n")
	testwait.Until(t, "both held drains to run while the head's nonce is unconfirmed", func() (int, bool) {
		if err := owner.Turn(ctx); err != nil {
			t.Fatal(err)
		}
		keys := cursorNonces(t, w)
		if len(keys) != 1 {
			t.Fatalf("the head and held drain created %d nonce keys before the head's nonce confirmed, want one: %+v", len(keys), keys)
		}
		return len(attempted.Answers()), len(attempted.Answers()) > 0 && len(w.copiedSources(t, plain, ctxN(1))) == 1
	})
	w.requireCopies(t, "a drain that needs no nonce is not blocked", plain, ctxN(1), drained)
	w.requireCopies(t, "the foreign-duplicate drain waits for the head", held, ctxN(1))
	fanouttest.RequireReplaced(t, "the head's unconfirmed duplicate read", missing)
	missing.Release()
	testwait.Until(t, "the head's retry to confirm and release the held drain's nonce", func() ([]uint64, bool) {
		if err := owner.Turn(ctx); err != nil {
			t.Fatal(err)
		}
		got := w.copiedSources(t, held, ctxN(1))
		return got, len(got) == 1
	})
	w.requireCopies(t, "the drain after confirmation", held, ctxN(1), drained)
	w.requireCopies(t, "the head after confirmation", head, ctxN(1), live)
	if err := owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestASourcesCopiesFollowMailboxHashOrder(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	fanouttest.RequireStoresInMemory(t, w.rig)
	var sessions []string
	var last uint64
	for i := range 6 {
		sid := w.sessionIn(t, fmt.Sprintf("ses_hash_%d", i), 0)
		sessions = append(sessions, sid)
		last = w.register(t, sid, ctxN(1), alpha)
	}
	conn, proxy := w.rig.ConnectFanout(t, 0)
	cfg := w.config("hash-owner")
	cfg.CheckpointEvery, cfg.FenceRefreshEvery, cfg.Authority.PassEvery = time.Hour, time.Hour, time.Hour
	cfg.RecipientCursor = true
	owner, err := scan.Activate(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	copyMailboxThrough(t, owner, last)
	source := w.topic(t, alpha)
	copyMailboxThrough(t, owner, source)
	type recipient struct {
		mailbox string
		hash    string
		seq     uint64
	}
	var copied []recipient
	for _, sid := range sessions {
		w.requireCopies(t, "the hash-ordered source", sid, ctxN(1), source)
		mailbox := mailboxOf(t, sid, ctxN(1))
		for _, message := range w.messagesOn(t, native.MailboxStream, mailbox) {
			header := natsgo.Header(message.Header)
			if header.Get(native.HeaderPublicationDigest) != "" && header.Get(native.HeaderSourceSeq) == native.FormatSequence(source) {
				copied = append(copied, recipient{mailbox: mailbox, hash: fmt.Sprintf("%x", sha256.Sum256([]byte(mailbox))), seq: message.Sequence})
			}
		}
	}
	slices.SortFunc(copied, func(a, b recipient) int {
		if a.seq < b.seq {
			return -1
		}
		if a.seq > b.seq {
			return 1
		}
		return 0
	})
	if len(copied) != len(sessions) || !slices.IsSortedFunc(copied, func(a, b recipient) int {
		if a.hash < b.hash {
			return -1
		}
		if a.hash > b.hash {
			return 1
		}
		return 0
	}) {
		t.Fatalf("the mailbox stream stored the source's recipients out of ascending SHA-256 order: %+v", copied)
	}
}
