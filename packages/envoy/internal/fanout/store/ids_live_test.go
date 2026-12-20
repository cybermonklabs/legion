//go:build natslive

package store_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// idForm is the Nats-Msg-Id a write kind's writes carry.
type idForm string

const (
	// idDerived is envoy-fanout: and the write's copy or marker id.
	idDerived idForm = "envoy-fanout: and its copy or marker id"
	// idNone is no Nats-Msg-Id at all.
	idNone idForm = "none"
)

// writeKindRow is one write kind's row: the id form its writes carry and the one condition each
// keeps, and how the test makes one write of the kind through the code that writes it.
type writeKindRow struct {
	form idForm
	// condition names the subject whose last sequence the write expects.
	condition string
	// write makes one write of the kind and answers the stored message, the id its Nats-Msg-Id must
	// name after envoy-fanout: (for idDerived), and the subject and sequence its condition must
	// name, the subject "" where it is the write's own.
	write func(t *testing.T) (msg *bus.SubjectMessage, id, subject string, seq uint64)
	// held says why no code writes the kind, where the plan holds its writer.
	held string
}

// Every kind of write fan-out makes, in its closed list (fanouttest.WriteKinds), has a row naming
// its id form and its condition, and a write of each kind, made through the code that writes it and
// read back at its stream's leader, carries that id form and that condition: a session copy and
// each marker kind under envoy-fanout: and its copy or marker id, conditional on the partition's
// mailbox fence; each fence record with no Nats-Msg-Id, conditional on its own subject's last
// sequence; and authority change, pass and retirement request records with no Nats-Msg-Id,
// conditional on the partition's copy fence. The registration confirmation waits for its writer.
func TestEveryFanoutWriteKindHasItsIdFormAndCondition(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	sidB, ctxB := sid(p), ctxN(1)
	mailbox := mailboxOf(t, sidB, ctxB)
	notifications, mailboxes := w.streamID(t, bus.Stream), w.streamID(t, native.MailboxStream)
	source := w.storedSource(t, w.source(t, p))

	mailboxFenced := func(write func(t *testing.T) (uint64, string)) func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
		return func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
			seq, id := write(t)
			return w.messageAt(t, native.MailboxStream, seq), id, native.MailboxFenceSubject(p), a.MailboxFence().Seq
		}
	}
	marker := func(m store.Marker, in native.FanoutMarker) writeKindRow {
		in.MailboxSubject = mailbox
		return writeKindRow{
			form: idDerived, condition: "the partition's mailbox fence",
			write: mailboxFenced(func(t *testing.T) (uint64, string) {
				m.Mailbox = mailbox
				seq, err := cw.StoreMarker(testnats.Context(t), m)
				if err != nil {
					t.Fatalf("store the %s marker: %v", m.Kind, err)
				}
				return seq, markerIDOf(t, in)
			}),
		}
	}
	fence := func(stream string, subject func(uint64) string) writeKindRow {
		return writeKindRow{
			form: idNone, condition: "its own subject's last sequence",
			write: func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
				if err := a.RefreshFences(testnats.Context(t)); err != nil {
					t.Fatalf("refresh the fences: %v", err)
				}
				v := w.requireVersions(t, stream, subject(p), 1)[0]
				return w.messageAt(t, stream, v.seq), "", "", v.fence.FenceSeq
			},
		}
	}
	cipher := startCipher(t, project)
	cipher.dispatch.answer(project, "acme/kinds")
	authority := authorityWriter(t, a, cipher, store.AuthorityConfig{}, project)
	// authorityWrite makes one authority pass and answers the record of it that pick chooses.
	authorityWrite := func(pick func(records []authorityRecord) authorityRecord) func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
		return func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
			after := w.lastSeq(t)
			pass(t, authority)
			return pick(w.authorityRecords(t, after)).msg, "", native.CopyFenceSubject(p), a.CopyFence().Seq
		}
	}
	const confirmationHeld = "its writer, which writes the head key again with the registration's position before the owner applies the registration, is not written yet"
	rows := map[string]writeKindRow{
		"session copy": {
			form: idDerived, condition: "the partition's mailbox fence",
			write: mailboxFenced(func(t *testing.T) (uint64, string) {
				write := copyTo(source, sidB, ctxB)
				digest := digestOf(t, "", native.PositionPublicationID(notifications, source.Seq), source.Subject)
				return storeOne(t, cw, write, source), copyIDOf(t, digest, mailbox)
			}),
		},
		"registration marker": marker(
			store.Marker{Kind: native.MarkerRegistration, Registration: source.Position(), RegistrationOrigin: recordsOrigin, RegistrationRevision: 1},
			native.FanoutMarker{Kind: native.MarkerRegistration, SourceStreamID: notifications, SourceSeq: source.Seq,
				RegistrationOrigin: recordsOrigin, RegistrationRevision: 1, NotificationsStreamID: notifications}),
		"rebuild_complete marker": marker(
			store.Marker{Kind: native.MarkerRebuildComplete, RecoveryID: "recovery-1"},
			native.FanoutMarker{Kind: native.MarkerRebuildComplete, RecoveryID: "recovery-1"}),
		"retention marker": marker(
			store.Marker{Kind: native.GapKindRetention, Gap: protocol.Position{StreamID: notifications, Seq: 1}},
			native.FanoutMarker{Kind: native.GapKindRetention, GapStreamID: notifications, GapFirstSeq: 1}),
		"stream_replaced marker": marker(
			store.Marker{Kind: native.GapKindStreamReplaced, Gap: protocol.Position{StreamID: mailboxes, Seq: 1}},
			native.FanoutMarker{Kind: native.GapKindStreamReplaced, GapStreamID: mailboxes, GapFirstSeq: 1}),
		"repository_withheld marker": marker(
			store.Marker{Kind: native.GapKindRepositoryWithheld, Gap: source.Position()},
			native.FanoutMarker{Kind: native.GapKindRepositoryWithheld, GapStreamID: notifications, GapFirstSeq: source.Seq}),
		"copy-fence record":    fence(bus.Stream, native.CopyFenceSubject),
		"mailbox-fence record": fence(native.MailboxStream, native.MailboxFenceSubject),
		"authority change": {
			form: idNone, condition: "the partition's copy fence",
			write: authorityWrite(func(records []authorityRecord) authorityRecord { return records[0] }),
		},
		"pass record": {
			form: idNone, condition: "the partition's copy fence",
			write: authorityWrite(func(records []authorityRecord) authorityRecord { return records[len(records)-1] }),
		},
		"retirement request": {
			form: idNone, condition: "the partition's copy fence",
			write: func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
				seq, err := a.RequestRetirement(testnats.Context(t), sidB, ctxB, 1)
				if err != nil {
					t.Fatalf("store the retirement request: %v", err)
				}
				return w.messageAt(t, bus.Stream, seq), "", native.CopyFenceSubject(p), a.CopyFence().Seq
			},
		},
		"registration confirmation": {form: idNone, condition: "the registration's revision of its head key", held: confirmationHeld},
	}

	for _, kind := range fanouttest.WriteKinds() {
		t.Run(kind, func(t *testing.T) {
			row, ok := rows[kind]
			if !ok || row.form == "" || row.condition == "" {
				t.Fatalf("the write kind %q has no row naming its id form and its condition", kind)
			}
			if row.held != "" {
				t.Skipf("the kind %q, with %s as its id form and %s as its condition, is held: %s", kind, row.form, row.condition, row.held)
			}
			msg, id, subject, seq := row.write(t)
			if msg == nil {
				t.Fatalf("the %s is not stored", kind)
			}
			msgID, hasID := msg.Header[jetstream.MsgIDHeader]
			switch row.form {
			case idDerived:
				if !slices.Equal(msgID, []string{native.FanoutMsgIDPrefix + id}) {
					t.Errorf("the %s carries Nats-Msg-Id %q, want %s", kind, msgID, native.FanoutMsgIDPrefix+id)
				}
			case idNone:
				if hasID {
					t.Errorf("the %s carries Nats-Msg-Id %q, want none", kind, msgID)
				}
			}
			if got := natsgo.Header(msg.Header).Get(jetstream.ExpectedLastSubjSeqHeader); got != native.FormatSequence(seq) {
				t.Errorf("the %s expects the last sequence %q, want %d (%s)", kind, got, seq, row.condition)
			}
			gotSubject, named := msg.Header[jetstream.ExpectedLastSubjSeqSubjHeader]
			if subject == "" && named || subject != "" && !slices.Equal(gotSubject, []string{subject}) {
				t.Errorf("the %s names the condition's subject %q, want %q (%s)", kind, gotSubject, subject, row.condition)
			}
		})
	}
}

// A duplicate answer counts as stored only once the leader read of the answered sequence finds the
// write's own message. A test session has the role-service stand-in store a role copy under
// envoy-fanout: and the copy id of a copy fan-out will store into session B's mailbox. Fan-out's
// store of the copy is answered as a duplicate of it; the owner creates the copy's nonce key, which
// names the source as the one that settles it, before the copy is stored again under the copy id
// and that nonce, which the test holds back to read the key first; the event is counted; and B's
// mailbox holds the copy once. A retry of the store goes under the recorded nonce and finds the
// copy, so B still holds it once, and the checkpoint that passes the source purges the key.
func TestADuplicateAnswerFromAForeignMessageIsStoredAgainUnderARecordedNonce(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, proxy := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	src := w.storedSource(t, w.source(t, p))
	w.advanceTo(t, a, src.Seq-1)

	write := copyTo(src, sid(p), ctxN(1))
	digest := digestOf(t, "", native.PositionPublicationID(src.StreamID, src.Seq), src.Subject)
	copyID := copyIDOf(t, digest, write.Mailbox)
	foreign := w.roleCopy(t, w.roleService(t, 1), native.FanoutMsgIDPrefix+copyID)

	held := proxy.Withhold(write.Mailbox, native.FanoutMsgIDPrefix+copyID+":")
	type stored struct {
		seq uint64
		err error
	}
	done := make(chan stored, 1)
	go func() {
		seq, err := cw.Store(testnats.Context(t), write, src)
		done <- stored{seq, err}
	}()
	// The store either holds at its store again, or ends without one, which fails the test at once.
	testwait.Until(t, "the copy's store again under a nonce, or the store's end", func() (int, bool) {
		select {
		case <-held.Held():
			return 0, true
		default:
		}
		return len(done), len(done) > 0
	})
	select {
	case <-held.Held():
	default:
		r := <-done
		t.Fatalf("the copy's store answered %d, %v with no store again under a nonce", r.seq, r.err)
	}
	nonces := w.nonceKeys(t, p)
	recorded, ok := nonces[copyID]
	if len(nonces) != 1 || !ok || recorded.SettleSeq != src.Seq {
		t.Fatalf("while the copy's store again is held, partition %d's nonce keys are %+v, want the copy id %s's alone, settled by the source at %d", p, nonces, copyID, src.Seq)
	}
	if checkpoint, _ := w.checkpoint(t, p); checkpoint.SourceSeq != src.Seq-1 {
		t.Fatalf("while the copy's store again is held, the checkpoint is at %d, want %d", checkpoint.SourceSeq, src.Seq-1)
	}
	nonce := recorded.Nonce
	held.Release()
	first := testwait.Receive(t, "the copy's store", done)
	if first.err != nil {
		t.Fatalf("the copy's store: %v", first.err)
	}
	msg := w.requireOneMessage(t, write.Mailbox, first.seq)
	header := natsgo.Header(msg.Header)
	if got := header.Get(jetstream.MsgIDHeader); got != native.FanoutMsgIDPrefix+copyID+":"+nonce {
		t.Fatalf("B's copy carries Nats-Msg-Id %q, want %s:%s", got, native.FanoutMsgIDPrefix+copyID, nonce)
	}
	if got := header.Get(native.HeaderPublicationDigest); got != digest.String() {
		t.Fatalf("B's copy carries the digest %q, want %s", got, digest)
	}
	w.requireStored(t, native.MailboxStream, "the role copy", foreign)
	if got := cw.ForeignDuplicates(); got != 1 {
		t.Fatalf("the writer counted %d duplicate answers of a foreign message, want 1", got)
	}

	again, err := cw.Store(testnats.Context(t), write, src)
	if err != nil || again != first.seq {
		t.Fatalf("the copy's store again: %d, %v; want the copy at %d", again, err, first.seq)
	}
	w.requireOneMessage(t, write.Mailbox, first.seq)
	if got := cw.ForeignDuplicates(); got != 1 {
		t.Fatalf("the writer counted %d duplicate answers of a foreign message after the retry, want 1", got)
	}

	w.advanceTo(t, a, src.Seq)
	if nonces := w.nonceKeys(t, p); len(nonces) != 0 {
		t.Fatalf("once the checkpoint passes the source, partition %d's nonce keys are %+v, want none", p, nonces)
	}
}

// A settled nonce key leaves envoy_fanout whole. A copy's store is answered as a duplicate of a
// role copy, so the owner creates the copy's nonce key and stores the copy again under its nonce.
// The checkpoint that passes the source sends, in a state batch conditional on the owner key's
// revision, a purge marker of the key that rolls up its subject and carries Nats-TTL 1s, and the
// key's value is gone from the stream once the checkpoint commits. Once the TTL passes, the marker
// is gone too: envoy_fanout holds no message on the key's subject, read at its leader.
func TestASettledNonceKeysPurgeMarkerLeavesAfterItsTTL(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	src := w.storedSource(t, w.source(t, p))
	w.advanceTo(t, a, src.Seq-1)
	write := copyTo(src, sid(p), ctxN(1))
	digest := digestOf(t, "", native.PositionPublicationID(src.StreamID, src.Seq), src.Subject)
	copyID := copyIDOf(t, digest, write.Mailbox)
	w.roleCopy(t, w.roleService(t, 1), native.FanoutMsgIDPrefix+copyID)
	storeOne(t, cw, write, src)
	key := store.NonceKey(p, copyID)
	if _, ok := w.nonceKeys(t, p)[copyID]; !ok {
		t.Fatalf("the copy's nonce key %s holds no value before the checkpoint passes the source", key)
	}
	_, valueSeq, _ := w.stateAt(t, key)

	subject := stateSubject(key)
	sent := make(chan *natsgo.Msg, 1)
	sub, err := w.ops.Conn(stateStream).ChanSubscribe(subject, sent)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", subject, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := w.ops.Conn(stateStream).Flush(); err != nil {
		t.Fatalf("flush the subscription to %s: %v", subject, err)
	}
	w.advanceTo(t, a, src.Seq)
	marker := testwait.Receive(t, "the message the checkpoint's batch sends on the nonce key", sent)
	for name, want := range map[string]string{
		"KV-Operation":                          "PURGE",
		jetstream.MsgRollup:                     jetstream.MsgRollupSubject,
		jetstream.MsgTTLHeader:                  "1s",
		jetstream.ExpectedLastSubjSeqSubjHeader: stateSubject(store.OwnerKey(p)),
	} {
		if got := marker.Header.Get(name); got != want {
			t.Fatalf("the message the checkpoint sends on %s carries %s %q, want %q", subject, name, got, want)
		}
	}
	if marker.Header.Get("Nats-Batch-Id") == "" {
		t.Fatalf("the message the checkpoint sends on %s belongs to no atomic batch", subject)
	}
	if w.stored(t, stateStream, valueSeq) {
		t.Fatalf("the nonce key's value at %d is stored still once the checkpoint that purges it committed", valueSeq)
	}
	testwait.Until(t, "the purge marker to leave the key's subject", func() (uint64, bool) {
		_, seq, held := w.stateAt(t, key)
		return seq, !held
	})
	stream, err := w.ops.JetStream(stateStream).Stream(testnats.Context(t), stateStream)
	if err != nil {
		t.Fatalf("open %s: %v", stateStream, err)
	}
	info, err := stream.Info(testnats.Context(t), jetstream.WithSubjectFilter(subject))
	if err != nil {
		t.Fatalf("read %s's state on %s: %v", stateStream, subject, err)
	}
	if held := info.State.Subjects[subject]; held != 0 {
		t.Fatalf("%s holds %d messages on %s after the marker's TTL, want none", stateStream, held, subject)
	}
}

// A source with no Nats-Msg-Id takes its stream position as a publication id of its own kind. A
// test session publishes, with the stated sender and destination subject of a later source that
// carries no Nats-Msg-Id, a message whose Nats-Msg-Id is the text of that later source's stream
// position. The two copies into session B's mailbox carry different digests, each the shared
// function's over its own kind of publication id, and both are stored.
func TestAPositionAndAMessageIdOfTheSameTextGetDifferentCopyIds(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	const sender = "ses_stated_sender"
	subject := sourceSubjectOf(p)
	notifications := w.streamID(t, bus.Stream)

	s, err := w.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	info, err := s.Info(testnats.Context(t))
	if err != nil {
		t.Fatalf("read %s's state: %v", bus.Stream, err)
	}
	laterSeq := info.State.LastSeq + 2
	positionText := notifications + native.PublicationPositionSeparator + native.FormatSequence(laterSeq)
	header := natsgo.Header{}
	header.Set(jetstream.MsgIDHeader, positionText)
	first := w.publishMsg(t, &natsgo.Msg{Subject: subject, Header: header, Data: envelope(sender)})
	later := w.publishMsg(t, &natsgo.Msg{Subject: subject, Data: envelope(sender)})
	if later != laterSeq {
		t.Fatalf("the later source is at %d, want %d, the position the first one's message id names", later, laterSeq)
	}
	w.advanceTo(t, a, first-1)

	want := []native.PublicationDigest{
		digestOf(t, sender, native.MsgIDPublicationID(positionText), subject),
		digestOf(t, sender, native.PositionPublicationID(notifications, laterSeq), subject),
	}
	if want[0] == want[1] {
		t.Fatalf("the shared function gives a message id and a position of the same text one digest, %s", want[0])
	}
	var seqs []uint64
	for i, seq := range []uint64{first, later} {
		src := w.storedSource(t, seq)
		write := copyTo(src, sid(p), ctxN(1))
		stored := storeOne(t, cw, write, src)
		msg := w.messageAt(t, native.MailboxStream, stored)
		header := natsgo.Header(msg.Header)
		if got := header.Get(native.HeaderPublicationDigest); got != want[i].String() {
			t.Fatalf("the copy of the source at %d carries the digest %q, want %s", seq, got, want[i])
		}
		if got := header.Get(jetstream.MsgIDHeader); got != native.FanoutMsgIDPrefix+copyIDOf(t, want[i], write.Mailbox) {
			t.Fatalf("the copy of the source at %d carries Nats-Msg-Id %q, want its own copy id", seq, got)
		}
		seqs = append(seqs, stored)
	}
	var got []uint64
	for _, msg := range w.messagesOn(t, native.MailboxStream, mailboxOf(t, sid(p), ctxN(1))) {
		got = append(got, msg.Sequence)
	}
	if !slices.Equal(got, seqs) {
		t.Fatalf("B's mailbox holds messages at %v, want both copies at %v", got, seqs)
	}
}

// No count of foreign duplicates stalls a partition. One source owes a copy into each of 300
// mailboxes, and the role-service stand-in stored a foreign message under each copy's id first.
// Owner A stores the first 150, each again under a nonce whose key it creates first; it creates
// the next copy's key too, and its connection is cut while that copy's store again is held back,
// so that store never lands. B takes the partition over, reads the 151 keys at its activation and
// processes the source again from the checkpoint before it: the copies A stored are found under
// their recorded nonces and stored no second time, the held copy is stored under its recorded
// nonce, and B stores the other 149 under nonces of its own, counting each duplicate answer. Every
// mailbox holds its copy once, and once B's checkpoint passes the source, every nonce key is gone.
func TestThreeHundredForeignDuplicatesOfOneSourceSettleAcrossATakeover(t *testing.T) {
	w := startWorld(t)
	const p = 0
	const duplicates, half = 300, 150
	a, _, aProxy := w.acquire(t, 0, config(p, holderA))
	aw := writerOf(t, a, 0)
	src := w.storedSource(t, w.source(t, p))
	w.advanceTo(t, a, src.Seq-1)

	writes := make([]protocol.Write, duplicates)
	ids := make([]string, duplicates)
	role := w.roleService(t, 1)
	digest := digestOf(t, "", native.PositionPublicationID(src.StreamID, src.Seq), src.Subject)
	for i := range writes {
		writes[i] = copyTo(src, fmt.Sprintf("ses_dup_%03d", i), ctxN(1))
		ids[i] = copyIDOf(t, digest, writes[i].Mailbox)
		w.roleCopy(t, role, native.FanoutMsgIDPrefix+ids[i])
	}
	aSeqs := storeAll(t, aw, src, writes[:half])

	held := aProxy.Withhold(writes[half].Mailbox, native.FanoutMsgIDPrefix+ids[half]+":")
	aDone := make(chan error, 1)
	go func() {
		_, err := aw.Store(testnats.Context(t), writes[half], src)
		aDone <- err
	}()
	testwait.Receive(t, "A's store again of the copy past the first half", held.Held())
	aProxy.Cut()
	if err := testwait.Receive(t, "A's store to end once its connection is cut", aDone); err == nil {
		t.Fatal("A's store again completed with its connection cut")
	}
	recorded := w.nonceKeys(t, p)
	if len(recorded) != half+1 {
		t.Fatalf("A left %d nonce keys, want one for each of the %d copies it stored again or began to", len(recorded), half+1)
	}
	for _, id := range ids[:half+1] {
		if n, ok := recorded[id]; !ok || n.SettleSeq != src.Seq {
			t.Fatalf("the nonce key of copy %s is %+v (present %t), want one settled by the source at %d", id, n, ok, src.Seq)
		}
	}

	b, _, _ := w.acquire(t, 1, config(p, holderB))
	bw := writerOf(t, b, 0)
	w.advanceTo(t, b, src.Seq-1)
	bSeqs := storeAll(t, bw, src, writes)
	for i, write := range writes {
		msg := w.requireOneMessage(t, write.Mailbox, bSeqs[i])
		if i < half && bSeqs[i] != aSeqs[i] {
			t.Fatalf("B stored the copy into %s at %d, want the one A stored at %d", write.Mailbox, bSeqs[i], aSeqs[i])
		}
		nonce := natsgo.Header(msg.Header).Get(jetstream.MsgIDHeader)
		if i <= half && nonce != native.FanoutMsgIDPrefix+ids[i]+":"+recorded[ids[i]].Nonce {
			t.Fatalf("the copy into %s carries Nats-Msg-Id %q, want its id and the nonce A recorded, %s", write.Mailbox, nonce, recorded[ids[i]].Nonce)
		}
		if !strings.HasPrefix(nonce, native.FanoutMsgIDPrefix+ids[i]+":") {
			t.Fatalf("the copy into %s carries Nats-Msg-Id %q, want its id and a nonce", write.Mailbox, nonce)
		}
	}
	if got := bw.ForeignDuplicates(); got != duplicates-half-1 {
		t.Fatalf("B counted %d duplicate answers of a foreign message, want %d, one for each copy past the ones A recorded", got, duplicates-half-1)
	}
	if got := len(w.nonceKeys(t, p)); got != duplicates {
		t.Fatalf("partition %d holds %d nonce keys before its checkpoint passes the source, want %d", p, got, duplicates)
	}

	w.advanceTo(t, b, src.Seq)
	if checkpoint, _ := w.checkpoint(t, p); checkpoint.SourceSeq != src.Seq {
		t.Fatalf("B's checkpoint is at %d, want the source at %d", checkpoint.SourceSeq, src.Seq)
	}
	if nonces := w.nonceKeys(t, p); len(nonces) != 0 {
		t.Fatalf("once B's checkpoint passes the source, partition %d holds %d nonce keys, want none", p, len(nonces))
	}
}

// A Nats-Msg-Id the digest function refuses counts as no id, and the writer counts each such source
// once, by its stream position. A source carries a Nats-Msg-Id that is not UTF-8: its copy is
// stored at once, with the digest of its stream position as a publication id of the position kind;
// its copy into a second mailbox and its first copy stored again leave the count at one, and a
// second such source raises it to two. A third such source's body is no supported envelope but
// names sender.session_id, a body of the shared stated-sender vectors: its digest takes the stated
// sender the shared rule reads, none, and the count is three. An owner that takes the partition
// over and stores both copies of the first source again, as a rebuild does, computes the same
// digest and copy ids, finds the copies stored, and counts the source once.
func TestAMessageIdTheDigestRefusesCountsAsNoMessageId(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	aw := writerOf(t, a, 0)
	const sender = "ses_stated_sender"
	refused := func(msgID string, body []byte) protocol.Source {
		t.Helper()
		header := natsgo.Header{}
		header.Set(jetstream.MsgIDHeader, msgID)
		src := w.storedSource(t, w.publishMsg(t, &natsgo.Msg{Subject: sourceSubjectOf(p), Header: header, Data: body}))
		if got := natsgo.Header(src.Header).Get(jetstream.MsgIDHeader); got != msgID {
			t.Fatalf("the stored source carries Nats-Msg-Id %q, want the one it was published with, %q", got, msgID)
		}
		if _, err := native.ComputePublicationDigest(sender, native.MsgIDPublicationID(msgID), src.Subject); err == nil {
			t.Fatalf("the digest function takes the Nats-Msg-Id %q", msgID)
		}
		return src
	}
	requireRefused := func(cw *store.CopyWriter, when string, want uint64) {
		t.Helper()
		if got := cw.MsgIDRefused(); got != want {
			t.Fatalf("%s, the writer counted %d sources whose message id the digest refuses, want %d", when, got, want)
		}
	}

	src := refused("refused-\xff\xfe-id", envelope(sender))
	writes := []protocol.Write{copyTo(src, sid(p), ctxN(1)), copyTo(src, "ses_refused_second", ctxN(1))}
	want := digestOf(t, sender, native.PositionPublicationID(src.StreamID, src.Seq), src.Subject)
	seqs := make([]uint64, len(writes))
	for i, write := range writes {
		seqs[i] = storeOne(t, aw, write, src)
		msg := w.requireOneMessage(t, write.Mailbox, seqs[i])
		requireHeader(t, "the copy", msg, native.HeaderPublicationDigest, want.String())
		requireHeader(t, "the copy", msg, jetstream.MsgIDHeader, native.FanoutMsgIDPrefix+copyIDOf(t, want, write.Mailbox))
	}
	if again := storeOne(t, aw, writes[0], src); again != seqs[0] {
		t.Fatalf("the first copy stored again is at %d, want the one at %d", again, seqs[0])
	}
	requireRefused(aw, "after two copies of the source and one stored again", 1)
	second := refused("refused-\xc0-second", envelope(sender))
	storeOne(t, aw, copyTo(second, "ses_refused_third", ctxN(1)), second)
	requireRefused(aw, "after the copy of a second such source", 2)
	unsupported := []byte(`{"sender":{"session_id":"ses_a"}}`)
	third := refused("refused-\xfe-third", unsupported)
	thirdWrite := copyTo(third, "ses_refused_fourth", ctxN(1))
	thirdWant := digestOf(t, "", native.PositionPublicationID(third.StreamID, third.Seq), third.Subject)
	thirdCopy := w.requireOneMessage(t, thirdWrite.Mailbox, storeOne(t, aw, thirdWrite, third))
	requireHeader(t, "the copy of a source whose body is no supported envelope", thirdCopy, native.HeaderPublicationDigest, thirdWant.String())
	requireRefused(aw, "after the copy of a third such source", 3)

	b, _, _ := w.acquire(t, 1, config(p, holderB))
	bw := writerOf(t, b, 0)
	for i, write := range writes {
		if again := storeOne(t, bw, write, src); again != seqs[i] {
			t.Fatalf("the copy into %s the owner after the takeover stores is at %d, want the one at %d", write.Mailbox, again, seqs[i])
		}
		w.requireOneMessage(t, write.Mailbox, seqs[i])
	}
	requireRefused(bw, "after the takeover", 1)
}
