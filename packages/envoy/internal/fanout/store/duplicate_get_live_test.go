//go:build natslive

package store_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestADuplicateReadsOnlyItsAnsweredSequence(t *testing.T) {
	w := startWorld(t)
	a, js, proxy := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, a, 0)
	first := w.storedSource(t, w.source(t, 0))
	w.advanceTo(t, a, cw, first.Seq-1)
	write := copyTo(first, sid(0), ctxN(1))
	seq := storeOne(t, cw, write, first)
	second := w.storedSource(t, w.source(t, 0))
	later := storeOne(t, cw, copyTo(second, sid(0), ctxN(1)), second)
	read := fanouttest.MessageGet(native.MailboxStream)
	recorded := proxy.RecordAnswers(read, fanouttest.SeqRead(later))
	if _, err := (&bus.Client{Conn: js.Conn()}).MessageAt(testnats.Context(t), native.MailboxStream, later); err != nil {
		t.Fatal(err)
	}
	answers := recorded.Answers()
	if len(answers) != 1 {
		t.Fatalf("recorded %d later-copy answers, want one", len(answers))
	}
	proxy.StaleAnswers(read, fanouttest.NextRead(seq, write.Mailbox), testnats.UntilReleased, answers[0])
	missing := proxy.NoMessageAnswers(t, read, fanouttest.SeqRead(seq), 1)
	replacement := storeOne(t, cw, write, first)
	fanouttest.RequireReplaced(t, "the duplicate's exact sequence read", missing)
	if replacement <= later {
		t.Fatalf("the unconfirmed duplicate settled at %d, want a nonce republish after %d", replacement, later)
	}
	digest := digestOf(t, "", native.PositionPublicationID(first.StreamID, first.Seq), first.Subject)
	copyID := copyIDOf(t, digest, write.Mailbox)
	keys := w.nonceKeys(t, 0)
	nonce, ok := keys[copyID]
	if len(keys) != 1 || !ok || len(nonce.Nonce) != 32 || cw.ForeignDuplicates() != 0 || cw.UnconfirmedDuplicates() != 1 {
		t.Fatalf("exact-read failure was misidentified: keys %+v, foreign %d, unconfirmed %d", keys, cw.ForeignDuplicates(), cw.UnconfirmedDuplicates())
	}
	requireHeader(t, "the same logical copy", w.messageAt(t, native.MailboxStream, replacement), native.HeaderPublicationDigest, digest.String())
	if again := storeOne(t, cw, write, first); again != replacement {
		t.Fatalf("the persisted nonce named sequence %d, want %d", again, replacement)
	}
	if items := w.mailboxItems(t, write.Mailbox); len(items) != 3 {
		t.Fatalf("the mailbox holds %d application messages, want two originals and one nonce retry", len(items))
	}
}
