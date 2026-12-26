//go:build natslive

package store_test

import (
	"bytes"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// requireHeader fails the test unless msg carries name with the one value want.
func requireHeader(t *testing.T, what string, msg *bus.SubjectMessage, name, want string) {
	t.Helper()
	if got := natsgo.Header(msg.Header).Values(name); !slices.Equal(got, []string{want}) {
		t.Fatalf("%s carries %s %q, want %q", what, name, got, want)
	}
}

// Each copy is stored once, under envoy-fanout: and its copy id, with the shared function's digest
// over the source's stated sender, its publication id and its stored subject, the stored subject
// as its origin subject, the project fan-out resolved as its origin project, ENVOY_MAILBOXES'
// identity, its source's position, and the source's body unchanged: a source with a Nats-Msg-Id
// takes it as its publication id, one with none its stream position, and a body that is no
// envelope states no sender. Each marker is stored under envoy-fanout: and its marker id, with
// ENVOY_MAILBOXES' identity. A copy or marker stored again is the same message.
func TestACopyCarriesItsIdDigestOriginAndStreamHeaders(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	notifications, mailboxes := w.streamID(t, bus.Stream), w.streamID(t, native.MailboxStream)
	subject := sourceSubjectOf(p)
	const sender = "ses_stated_sender"

	withID := natsgo.Header{}
	withID.Set(jetstream.MsgIDHeader, "publication-1")
	rows := []struct {
		name          string
		msg           *natsgo.Msg
		sender, pubID string
	}{
		{"a source with a Nats-Msg-Id", &natsgo.Msg{Subject: subject, Header: withID, Data: envelope(sender)}, sender, "publication-1"},
		{"a source with no Nats-Msg-Id", &natsgo.Msg{Subject: subject, Data: envelope(sender)}, sender, ""},
		{"a source whose body is no envelope", &natsgo.Msg{Subject: subject, Data: []byte("plain text")}, "", ""},
	}
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			src := w.storedSource(t, w.publishMsg(t, row.msg))
			publication := native.PositionPublicationID(notifications, src.Seq)
			if row.pubID != "" {
				publication = native.MsgIDPublicationID(row.pubID)
			}
			ctx := ctxN(i + 1)
			write := copyTo(src, sid(p), ctx, ctx, ctxN(100))
			digest := digestOf(t, row.sender, publication, subject)
			seq := storeOne(t, cw, write, src)
			msg := w.requireOneMessage(t, write.Mailbox, seq)
			what := "the copy of " + row.name
			requireHeader(t, what, msg, jetstream.MsgIDHeader, native.FanoutMsgIDPrefix+copyIDOf(t, digest, write.Mailbox))
			requireHeader(t, what, msg, native.HeaderPublicationDigest, digest.String())
			requireHeader(t, what, msg, native.HeaderOriginSubject, subject)
			requireHeader(t, what, msg, native.HeaderOriginProject, project)
			requireHeader(t, what, msg, native.HeaderMailboxStreamID, mailboxes)
			requireHeader(t, what, msg, native.HeaderSourceStreamID, notifications)
			requireHeader(t, what, msg, native.HeaderSourceSeq, native.FormatSequence(src.Seq))
			want, _ := native.SessionContextsHeaderValue([]string{ctx, ctxN(100)}, contextCap)
			requireHeader(t, what, msg, native.HeaderSessionContexts, want)
			if !bytes.Equal(msg.Data, src.Data) {
				t.Fatalf("%s holds the body %q, want the source's %q", what, msg.Data, src.Data)
			}
			if again := storeOne(t, cw, write, src); again != seq {
				t.Fatalf("%s stored again is at %d, want the copy at %d", what, again, seq)
			}
			w.requireOneMessage(t, write.Mailbox, seq)
		})
	}

	t.Run("a registration marker and a repository_withheld marker", func(t *testing.T) {
		src := w.storedSource(t, w.source(t, p))
		ctx := ctxN(9)
		mailbox := mailboxOf(t, sid(p), ctx)
		markers := []struct {
			write protocol.Write
			in    native.FanoutMarker
		}{
			{
				protocol.Write{Kind: protocol.WriteMarker, Marker: native.MarkerRegistration, Session: sid(p), Context: ctx, Mailbox: mailbox, Source: src.Position(),
					RegistrationOrigin: recordsOrigin, RegistrationRevision: 1},
				native.FanoutMarker{Kind: native.MarkerRegistration, MailboxSubject: mailbox, SourceStreamID: notifications, SourceSeq: src.Seq,
					RegistrationOrigin: recordsOrigin, RegistrationRevision: 1, NotificationsStreamID: notifications},
			},
			{
				protocol.Write{Kind: protocol.WriteMarker, Marker: native.GapKindRepositoryWithheld, Session: sid(p), Context: ctx, Mailbox: mailbox, Source: src.Position()},
				native.FanoutMarker{Kind: native.GapKindRepositoryWithheld, MailboxSubject: mailbox, GapStreamID: notifications, GapFirstSeq: src.Seq},
			},
		}
		var seqs []uint64
		for _, m := range markers {
			seq := storeOne(t, cw, m.write, src)
			msg := w.messageAt(t, native.MailboxStream, seq)
			what := "the " + m.write.Marker + " marker"
			requireHeader(t, what, msg, jetstream.MsgIDHeader, native.FanoutMsgIDPrefix+markerIDOf(t, m.in))
			requireHeader(t, what, msg, native.HeaderMailboxStreamID, mailboxes)
			if again := storeOne(t, cw, m.write, src); again != seq {
				t.Fatalf("%s stored again is at %d, want the marker at %d", what, again, seq)
			}
			seqs = append(seqs, seq)
		}
		var got []uint64
		for _, msg := range w.mailboxItems(t, mailbox) {
			got = append(got, msg.Sequence)
		}
		if !slices.Equal(got, seqs) {
			t.Fatalf("the mailbox holds messages at %v, want the two markers at %v", got, seqs)
		}
	})
}

// A copy's header is rebuilt from bounded fields alone. A source's own header block is at the
// largest JetStream stores, 65,535 bytes, and holds a Nats-Msg-Id and a Nats-Expected-Stream, a
// publisher's Envoy-Origin-, digest, session-contexts and stream-identity headers, and padding.
// The copy carries exactly the headers fan-out's builder writes, in a block within the copy header
// bound of the context cap, and none of the source's values.
func TestACopyOfASourceWithA64KiBHeaderBlockCarriesABoundedRebuiltHeader(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	subject := sourceSubjectOf(p)

	header := natsgo.Header{}
	header.Set(jetstream.MsgIDHeader, "publication-64k")
	header.Set(jetstream.ExpectedStreamHeader, bus.Stream)
	header.Set(native.HeaderPublicationDigest, strings.Repeat("ab", 32))
	header.Set(native.HeaderOriginSubject, "notifications.legion.forged.subject")
	header.Set(native.HeaderOriginProject, "FORGED")
	header.Set("Envoy-Origin-Event", "forged-event")
	header.Set(native.HeaderSessionContexts, ctxN(77))
	header.Set(native.HeaderMailboxStreamID, "forged-stream")
	block := headerBlockBytes(t, header)
	const padName = "X-Pad"
	pad := native.JetStreamHeaderMaxBytes - block - len(padName) - len(": \r\n")
	header.Set(padName, strings.Repeat("p", pad))
	if got := headerBlockBytes(t, header); got != native.JetStreamHeaderMaxBytes {
		t.Fatalf("the source's header block is %d bytes, want %d", got, native.JetStreamHeaderMaxBytes)
	}
	// A service import adds Nats-Request-Info before storage, so the maximal stored header must
	// enter from the operator in the store account rather than through the test writer's import.
	ack, err := w.ops.JetStream(bus.Stream).PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: subject, Header: header, Data: envelope("ses_stated_sender")})
	if err != nil {
		t.Fatalf("store the source with the maximal header in its own account: %v", err)
	}
	src := w.storedSource(t, ack.Sequence)
	if got := headerBlockBytes(t, natsgo.Header(src.Header)); got != native.JetStreamHeaderMaxBytes {
		t.Fatalf("the stored source's header block is %d bytes, want %d", got, native.JetStreamHeaderMaxBytes)
	}

	write := copyTo(src, sid(p), ctxN(1))
	seq, err := cw.Store(testnats.Context(t), write, src)
	if err != nil {
		t.Fatalf("store the copy of the source with a %d-byte header block: %v", native.JetStreamHeaderMaxBytes, err)
	}
	msg := w.requireOneMessage(t, write.Mailbox, seq)
	wantNames := []string{
		native.HeaderNatsTTL, native.HeaderNatsMsgID, native.HeaderNatsExpectedLastSubjectSequence,
		native.HeaderNatsExpectedLastSubjectSequenceSubject, native.HeaderPublicationDigest, native.HeaderOriginSubject,
		native.HeaderOriginProject, native.HeaderMailboxStreamID, native.HeaderSourceStreamID, native.HeaderSourceSeq,
		native.HeaderSessionContexts, native.HeaderMailboxPredecessor,
	}
	if got := slices.Sorted(maps.Keys(msg.Header)); !slices.Equal(got, slices.Sorted(slices.Values(wantNames))) {
		t.Fatalf("the copy carries the headers %q, want exactly %q", got, slices.Sorted(slices.Values(wantNames)))
	}
	bound, err := native.FanoutCopyHeaderMaxBytes(contextCap)
	if err != nil {
		t.Fatalf("the copy header bound: %v", err)
	}
	if got := headerBlockBytes(t, msg.Header); got > bound {
		t.Fatalf("the copy's header block is %d bytes, past the bound %d", got, bound)
	}
	for name, values := range header {
		for _, value := range values {
			for copied, got := range msg.Header {
				if slices.Contains(got, value) {
					t.Fatalf("the copy's %s carries the source's %s value %q", copied, name, value)
				}
			}
		}
	}
	if !bytes.Equal(msg.Data, src.Data) {
		t.Fatalf("the copy holds the body %q, want the source's %q", msg.Data, src.Data)
	}
}

// headerBlockBytes is the encoded bytes of header's block as NATS sends it.
func headerBlockBytes(t *testing.T, header natsgo.Header) int {
	t.Helper()
	var fields native.Headers
	for name, values := range header {
		for _, value := range values {
			fields = append(fields, native.HeaderField{Name: name, Value: value})
		}
	}
	block, err := native.EncodeHeaderBlock(fields)
	if err != nil {
		t.Fatalf("encode a header block: %v", err)
	}
	return len(block)
}

// Each copy names in Envoy-Session-Contexts every context of its session the same source is copied
// to, from the follow state at the source's position, and a marker names none. Session S's
// contexts c1 and c2 follow a topic before a source on it is stored and c3 follows it only after;
// a context of session T follows it too. The core decides each stored record and source in order,
// and every copy and marker it owes is stored: S's copies name c1 and c2 and not c3, T's copy names
// its own context alone, c3's mailbox holds no copy, and no marker carries the header.
func TestEachCopyCarriesTheSessionContextsOfItsSourceAndNoMarkerDoes(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	const topic = "notifications.team.alpha"
	sidS, sidT := sid(p), "ses_store_other"
	c1, c2, c3, cT := ctxN(1), ctxN(2), ctxN(3), ctxN(4)
	core := coreOf(t)

	var markers []uint64
	for _, rec := range []struct {
		sid, ctx string
		topics   []string
	}{{sidS, c1, []string{topic}}, {sidS, c2, []string{topic}}, {sidS, c3, nil}, {sidT, cT, []string{topic}}} {
		src := w.contextRecord(t, rec.sid, rec.ctx, registrationOf(rec.topics...))
		markers = append(markers, storeAll(t, cw, src, mailboxWrites(t, core, src))...)
	}
	source := w.storedSource(t, w.publish(t, topic, bus.Stream))
	copies := mailboxWrites(t, core, source)
	seqs := storeAll(t, cw, source, copies)
	follow := followOf(registrationOf(), topic)
	followSrc := w.contextRecord(t, sidS, c3, follow)
	markers = append(markers, storeAll(t, cw, followSrc, mailboxWrites(t, core, followSrc))...)

	wantS, _ := native.SessionContextsHeaderValue([]string{c1, c2}, contextCap)
	wantT, _ := native.SessionContextsHeaderValue([]string{cT}, contextCap)
	want := map[string]string{mailboxOf(t, sidS, c1): wantS, mailboxOf(t, sidS, c2): wantS, mailboxOf(t, sidT, cT): wantT}
	if len(copies) != len(want) {
		t.Fatalf("the source owes %d copies, want one into each of %d mailboxes", len(copies), len(want))
	}
	for i, write := range copies {
		msg := w.messageAt(t, native.MailboxStream, seqs[i])
		if msg == nil || msg.Subject != write.Mailbox {
			t.Fatalf("the copy into %s at %d is not stored there", write.Mailbox, seqs[i])
		}
		requireHeader(t, "the copy into "+write.Mailbox, msg, native.HeaderSessionContexts, want[write.Mailbox])
	}
	for _, msg := range w.messagesOn(t, native.MailboxStream, mailboxOf(t, sidS, c3)) {
		if natsgo.Header(msg.Header).Get(native.HeaderMarker) == "" {
			t.Fatalf("c3, which followed the topic only after the source, holds a copy at %d", msg.Sequence)
		}
	}
	if len(markers) != 4 {
		t.Fatalf("the four registrations stored %d markers, want 4", len(markers))
	}
	for _, seq := range markers {
		msg := w.messageAt(t, native.MailboxStream, seq)
		if natsgo.Header(msg.Header).Get(native.HeaderMarker) != native.MarkerRegistration {
			t.Fatalf("the message at %d is no registration marker: %v", seq, msg.Header)
		}
		if values, ok := msg.Header[native.HeaderSessionContexts]; ok {
			t.Fatalf("the registration marker at %d carries %s %q, want none", seq, native.HeaderSessionContexts, values)
		}
	}
}

// Every session copy and marker carries the writer's Nats-TTL, which the test shortens to a
// second through the writer's configuration, and both fences' records carry none. The copy and
// both markers leave ENVOY_MAILBOXES once their TTL passes, while the role-service stand-in's role
// copy with Nats-TTL never stays, and so does each fence's version, under which a later copy is
// still stored.
func TestEverySessionCopyAndMarkerCarriesTheTTLAndFencesCarryNone(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, time.Second)
	src := w.storedSource(t, w.source(t, p))
	ctx := ctxN(1)
	mailbox := mailboxOf(t, sid(p), ctx)
	roleSeq := w.roleCopy(t, w.roleService(t, 1), "role-copy:ttl-test")

	writes := []protocol.Write{
		copyTo(src, sid(p), ctx),
		{Kind: protocol.WriteMarker, Marker: native.MarkerRegistration, Session: sid(p), Context: ctx, Mailbox: mailbox, Source: src.Position(), RegistrationOrigin: recordsOrigin, RegistrationRevision: 1},
		{Kind: protocol.WriteMarker, Marker: native.GapKindRepositoryWithheld, Session: sid(p), Context: ctx, Mailbox: mailbox, Source: src.Position()},
	}
	seqs := storeAll(t, cw, src, writes)
	for _, seq := range seqs {
		requireHeader(t, "the session mailbox write at "+native.FormatSequence(seq), w.messageAt(t, native.MailboxStream, seq), native.HeaderNatsTTL, time.Second.String())
	}
	requireHeader(t, "the role copy", w.messageAt(t, native.MailboxStream, roleSeq), native.HeaderNatsTTL, native.RoleCopyTTL)
	fences := map[string]version{}
	for _, fence := range fenceKinds {
		v := w.requireVersions(t, fence.stream, fence.subject(p), 1)[0]
		if ttl, ok := v.header[native.HeaderNatsTTL]; ok {
			t.Fatalf("%s's version at %d carries Nats-TTL %q, want none", fence.name, v.seq, ttl)
		}
		fences[fence.name] = v
	}

	testwait.Until(t, "the session copy and both markers to leave ENVOY_MAILBOXES by their TTL", func() ([]uint64, bool) {
		var left []uint64
		for _, seq := range seqs {
			if w.messageAt(t, native.MailboxStream, seq) != nil {
				left = append(left, seq)
			}
		}
		return left, len(left) == 0
	})
	w.requireStored(t, native.MailboxStream, "the role copy with Nats-TTL never", roleSeq)
	for _, fence := range fenceKinds {
		if got := w.requireVersions(t, fence.stream, fence.subject(p), 1)[0]; got.seq != fences[fence.name].seq {
			t.Fatalf("%s holds its version at %d, want the one at %d", fence.name, got.seq, fences[fence.name].seq)
		}
	}
	later := w.storedSource(t, w.source(t, p))
	storeOne(t, cw, copyTo(later, sid(p), ctx), later)
}

// The copy's digest is the shared function's over the source's stated sender, publication id and
// stored subject, whatever the source supplies: a source carries a valid-looking but incorrect
// Envoy-Publication-Digest, the digest of the same publication under another sender, and the copy
// carries the recomputed digest, which differs from it.
func TestTheCopyDigestIsRecomputedOverAValidLookingSourceDigest(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	subject := sourceSubjectOf(p)
	const sender = "ses_stated_sender"

	header := natsgo.Header{}
	header.Set(jetstream.MsgIDHeader, "publication-digest")
	forged := digestOf(t, "ses_forger", native.MsgIDPublicationID("publication-digest"), subject)
	header.Set(native.HeaderPublicationDigest, forged.String())
	src := w.storedSource(t, w.publishMsg(t, &natsgo.Msg{Subject: subject, Header: header, Data: envelope(sender)}))

	want := digestOf(t, sender, native.MsgIDPublicationID("publication-digest"), subject)
	if want == forged {
		t.Fatalf("the source's digest is the correct one, %s", forged)
	}
	write := copyTo(src, sid(p), ctxN(1))
	msg := w.messageAt(t, native.MailboxStream, storeOne(t, cw, write, src))
	requireHeader(t, "the copy", msg, native.HeaderPublicationDigest, want.String())
	requireHeader(t, "the copy", msg, jetstream.MsgIDHeader, native.FanoutMsgIDPrefix+copyIDOf(t, want, write.Mailbox))
}

// Every copy and marker written before a restore of ENVOY_MAILBOXES names the identity before it,
// and every one written after names the new identity. The restore holds the owner's storage
// connection, as a restore's writer hold does; the owner repairs its mailbox fence, which the
// restored stream lacks; and its next copy and marker name the new identity, as do those of an
// owner that takes the partition over and reads the identity at its activation.
func TestCopiesAfterARestoreNameTheNewIdentity(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, aConn, aProxy := w.acquireReconnecting(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	ctx := ctxN(1)
	mailbox := mailboxOf(t, sid(p), ctx)
	old := w.streamID(t, native.MailboxStream)

	writeBoth := func(t *testing.T, cw *store.CopyWriter, want string) {
		t.Helper()
		src := w.storedSource(t, w.source(t, p))
		writes := []protocol.Write{
			copyTo(src, sid(p), ctx),
			{Kind: protocol.WriteMarker, Marker: native.MarkerRegistration, Session: sid(p), Context: ctx, Mailbox: mailbox, Source: src.Position(), RegistrationOrigin: recordsOrigin, RegistrationRevision: 1},
		}
		for i, seq := range storeAll(t, cw, src, writes) {
			requireHeader(t, "the "+string(writes[i].Kind)+" at "+native.FormatSequence(seq), w.messageAt(t, native.MailboxStream, seq), native.HeaderMailboxStreamID, want)
		}
	}
	writeBoth(t, cw, old)

	const restored = "mailboxes-restored"
	w.restoreWithIdentity(t, native.MailboxStream, restored)
	holdWriter(t, aConn, aProxy)
	if err := a.RefreshFences(testnats.Context(t)); err != nil {
		t.Fatalf("A's repair of its fences after the restore: %v", err)
	}
	writeBoth(t, cw, restored)

	b, _, _ := w.acquire(t, 1, config(p, holderB))
	writeBoth(t, writerOf(t, b, 0), restored)
}

// An owner that cannot read ENVOY_MAILBOXES' identity writes nothing. With the identity taken out
// of the stream's metadata, the owner's copy writer is refused. Once the stream names an identity,
// the writer stores a copy naming it. The identity is taken out again and a writer hold follows:
// the next copy is refused and the mailbox holds the first copy alone; once the stream names an
// identity again, that copy is stored naming it.
func TestAnOwnerThatCannotReadTheMailboxIdentityWritesNothing(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, aConn, aProxy := w.acquireReconnecting(t, 0, config(p, holderA))
	ctx := ctxN(1)
	mailbox := mailboxOf(t, sid(p), ctx)

	w.setMailboxIdentity(t, "")
	if _, err := a.CopyWriter(testnats.Context(t), store.WriterConfig{ContextCap: contextCap}); !errors.Is(err, store.ErrNoMailboxIdentity) {
		t.Fatalf("a copy writer with no identity to read: %v, want ErrNoMailboxIdentity", err)
	}
	if got := w.messagesOn(t, native.MailboxStream, mailbox); len(got) != 0 {
		t.Fatalf("the mailbox holds %d messages, want none", len(got))
	}

	w.setMailboxIdentity(t, "mailboxes-second")
	cw := writerOf(t, a, 0)
	first := w.storedSource(t, w.source(t, p))
	firstSeq := storeOne(t, cw, copyTo(first, sid(p), ctx), first)
	requireHeader(t, "the first copy", w.messageAt(t, native.MailboxStream, firstSeq), native.HeaderMailboxStreamID, "mailboxes-second")

	w.setMailboxIdentity(t, "")
	holdWriter(t, aConn, aProxy)
	second := w.storedSource(t, w.source(t, p))
	if _, err := cw.Store(testnats.Context(t), copyTo(second, sid(p), ctx), second); !errors.Is(err, store.ErrNoMailboxIdentity) {
		t.Fatalf("a copy after a writer hold with no identity to read: %v, want ErrNoMailboxIdentity", err)
	}
	if _, err := cw.MailboxStreamID(testnats.Context(t)); !errors.Is(err, store.ErrNoMailboxIdentity) {
		t.Fatalf("the writer's identity with none to read: %v, want ErrNoMailboxIdentity", err)
	}
	w.requireOneMessage(t, mailbox, firstSeq)

	w.setMailboxIdentity(t, "mailboxes-third")
	secondSeq := storeOne(t, cw, copyTo(second, sid(p), ctx), second)
	requireHeader(t, "the second copy", w.messageAt(t, native.MailboxStream, secondSeq), native.HeaderMailboxStreamID, "mailboxes-third")
}

// A writer hold makes the writer read ENVOY_MAILBOXES' identity again before its next write. The
// identity changes in the stream's metadata, then the owner's storage connection reconnects: the
// next copy names the new identity. It changes again, then the server refuses a publish of the
// connection outside its permissions: the next copy names that identity, as the writer's
// identity does.
func TestAReconnectReadsTheIdentityAgainBeforeTheNextWrite(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, conn, aProxy := w.acquireReconnecting(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	ctx := ctxN(1)

	copyNaming := func(t *testing.T, want string) {
		t.Helper()
		src := w.storedSource(t, w.source(t, p))
		seq := storeOne(t, cw, copyTo(src, sid(p), ctx), src)
		requireHeader(t, "the copy of the source at "+native.FormatSequence(src.Seq), w.messageAt(t, native.MailboxStream, seq), native.HeaderMailboxStreamID, want)
	}
	copyNaming(t, w.streamID(t, native.MailboxStream))

	w.setMailboxIdentity(t, "mailboxes-after-reconnect")
	holdWriter(t, conn, aProxy)
	copyNaming(t, "mailboxes-after-reconnect")

	w.setMailboxIdentity(t, "mailboxes-after-refusal")
	if err := conn.Publish(roleMailbox(t), []byte(`{"test":"outside the grant"}`)); err != nil {
		t.Fatalf("publish outside the storage user's permissions: %v", err)
	}
	testwait.Until(t, "the server's refusal of the publish outside the permissions", func() (error, bool) {
		err := conn.LastError()
		return err, errors.Is(err, natsgo.ErrPermissionViolation)
	})
	copyNaming(t, "mailboxes-after-refusal")
	if got, err := cw.MailboxStreamID(testnats.Context(t)); err != nil || got != "mailboxes-after-refusal" {
		t.Fatalf("the writer's identity is %q, %v; want mailboxes-after-refusal", got, err)
	}
}

// Each registration the core applies, a first one or one again after the context was retired,
// appends one registration marker to the context's mailbox, whose id derives from the
// registration record's position, the registration identity its head names and the identity of
// ENVOY_NOTIFICATIONS: a retirement appends none, so the mailbox holds two markers, each naming its
// own record. The first head's identity names no revision, which is the head key's revision of its
// record; the second is a rewrite of a commit, whose identity names the commit's revision.
func TestEachAppliedRegistrationAppendsOneRegistrationMarker(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	core := coreOf(t)
	ctx := ctxN(1)
	mailbox := mailboxOf(t, sid(p), ctx)
	notifications := w.streamID(t, bus.Stream)

	var registrations []uint64
	first, again := registrationOf("notifications.team.alpha"), registrationOf("notifications.team.alpha")
	commit := uint64(1)
	again.Head.Registration.Identity.Revision = &commit
	revisions := []uint64{first.Revision, commit}
	for _, rec := range []protocol.ContextRecord{first, retirementOf(first), again} {
		src := w.contextRecord(t, sid(p), ctx, rec)
		writes := mailboxWrites(t, core, src)
		if rec.Head.Status == listenerwire.CatchupStatusRetired {
			if len(writes) != 0 {
				t.Fatalf("the retirement at %d owes %d mailbox writes, want none", src.Seq, len(writes))
			}
			continue
		}
		storeAll(t, cw, src, writes)
		registrations = append(registrations, src.Seq)
	}
	got := w.mailboxItems(t, mailbox)
	if len(got) != len(registrations) {
		t.Fatalf("the mailbox holds %d messages, want one registration marker for each of the registrations at %v", len(got), registrations)
	}
	for i, msg := range got {
		what := "the registration marker of the record at " + native.FormatSequence(registrations[i])
		requireHeader(t, what, &msg, native.HeaderMarker, native.MarkerRegistration)
		requireHeader(t, what, &msg, native.HeaderSourceSeq, native.FormatSequence(registrations[i]))
		requireHeader(t, what, &msg, jetstream.MsgIDHeader, native.FanoutMsgIDPrefix+markerIDOf(t, native.FanoutMarker{
			Kind: native.MarkerRegistration, MailboxSubject: mailbox, SourceStreamID: notifications, SourceSeq: registrations[i],
			RegistrationOrigin: recordsOrigin, RegistrationRevision: revisions[i], NotificationsStreamID: notifications,
		}))
	}
}

// A retried registration writes no second marker. The marker of a registration stored again, by
// the same owner or by one that takes the partition over and processes the head again, is the
// marker stored first; and a later head that repeats the registration's change, as its confirmation
// or a restore's store of the same head again does, owes no marker. The mailbox holds one marker
// throughout.
func TestARetriedRegistrationWritesNoSecondMarker(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	core := coreOf(t)
	ctx := ctxN(1)
	mailbox := mailboxOf(t, sid(p), ctx)

	registration := registrationOf("notifications.team.alpha")
	src := w.contextRecord(t, sid(p), ctx, registration)
	writes := mailboxWrites(t, core, src)
	if len(writes) != 1 || writes[0].Marker != native.MarkerRegistration {
		t.Fatalf("the registration owes %+v, want its registration marker", writes)
	}
	seq := storeOne(t, cw, writes[0], src)
	if again := storeOne(t, cw, writes[0], src); again != seq {
		t.Fatalf("the marker stored again is at %d, want the one at %d", again, seq)
	}
	repeated := registration
	repeated.Revision = headRevisions.Add(1)
	retried := w.contextRecord(t, sid(p), ctx, repeated)
	if writes := mailboxWrites(t, core, retried); len(writes) != 0 {
		t.Fatalf("a head repeating the registration in force owes %+v, want nothing", writes)
	}

	b, _, _ := w.acquire(t, 1, config(p, holderB))
	if again := storeOne(t, writerOf(t, b, 0), writes[0], src); again != seq {
		t.Fatalf("the marker the owner after the takeover stores is at %d, want the one at %d", again, seq)
	}
	w.requireOneMessage(t, mailbox, seq)
}

// Envoy-Origin-Subject is always the stored source's subject, and no publisher's Envoy-Origin-
// header reaches a copy. A source of direct mail to session B carries a forged
// Envoy-Origin-Subject, Envoy-Origin-Project and Envoy-Origin-Event; the core decides it for B's
// context, and the copy names the stored subject and the project the core resolved, and carries no
// other Envoy-Origin- header.
func TestAPublishersOriginHeadersNeverReachACopy(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	core := coreOf(t)
	ctx := ctxN(1)
	registration := w.contextRecord(t, sid(p), ctx, registrationOf())
	storeAll(t, cw, registration, mailboxWrites(t, core, registration))

	subject := contracts.AgentSubject(project, sid(p))
	header := natsgo.Header{}
	header.Set(native.HeaderOriginSubject, "notifications.legion.forged.subject")
	header.Set(native.HeaderOriginProject, "FORGED")
	header.Set("Envoy-Origin-Event", "forged-event")
	src := w.storedSource(t, w.publishMsg(t, &natsgo.Msg{Subject: subject, Header: header, Data: envelope("ses_stated_sender")}))
	writes := mailboxWrites(t, core, src)
	if len(writes) != 1 || writes[0].Kind != protocol.WriteCopy {
		t.Fatalf("direct mail of B owes %+v, want one copy into B's context", writes)
	}
	msg := w.messageAt(t, native.MailboxStream, storeOne(t, cw, writes[0], src))
	requireHeader(t, "the copy", msg, native.HeaderOriginSubject, subject)
	requireHeader(t, "the copy", msg, native.HeaderOriginProject, project)
	for name := range msg.Header {
		if strings.HasPrefix(name, "Envoy-Origin-") && name != native.HeaderOriginSubject && name != native.HeaderOriginProject {
			t.Fatalf("the copy carries the publisher's %s %q", name, natsgo.Header(msg.Header).Values(name))
		}
	}
}
