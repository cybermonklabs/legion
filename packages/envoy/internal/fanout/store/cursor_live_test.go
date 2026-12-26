//go:build natslive

package store_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func commitRecipientCursor(t *testing.T, w *world, owner *store.Owner, cw *store.CopyWriter, source protocol.Source, writer store.RecipientWriter) {
	t.Helper()
	cursor := cw.Progress(writer)
	checkpoint := w.checkpointAt(t, source.Seq-1)
	seq := cursor.Source.Seq
	checkpoint.CursorStreamID, checkpoint.CursorSeq = cursor.Source.StreamID, &seq
	checkpoint.CursorPhase, checkpoint.CursorMailboxHash = cursor.Phase, cursor.MailboxHash
	if writer.Kind == store.RecipientBackfill {
		checkpoint.BackfillThrough = &seq
		registration := writer.Backfill.Seq
		checkpoint.CursorStreamID, checkpoint.CursorSeq = writer.Backfill.StreamID, &registration
	}
	if err := owner.AdvanceRecipients(testnats.Context(t), checkpoint, nil, cw.RecipientProgress()); err != nil {
		t.Fatal(err)
	}
	if err := owner.Checkpoint(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func TestRecipientCursorBoundsForeignDuplicateNonceKeys(t *testing.T) {
	w := startWorld(t)
	const p, batch = 0, 4
	cfg := config(p, holderA)
	cfg.RecipientCursor, cfg.NonceBatch = true, batch
	owner, _, _ := w.acquire(t, 0, cfg)
	cw := writerOf(t, owner, 0)
	src := w.storedSource(t, w.source(t, p))
	w.advanceTo(t, owner, src.Seq-1)
	role := w.roleService(t, 1)
	digest := digestOf(t, "", native.PositionPublicationID(src.StreamID, src.Seq), src.Subject)
	writer := store.RecipientWriter{Kind: store.RecipientHead}
	writes := make([]protocol.Write, 2*batch+1)
	for i := range writes {
		writes[i] = copyTo(src, fmt.Sprintf("ses_cursor_%03d", i), ctxN(1))
		w.roleCopy(t, role, native.FanoutMsgIDPrefix+copyIDOf(t, digest, writes[i].Mailbox))
	}
	store.OrderRecipients(writes)
	for _, write := range writes {
		for {
			seq, err := cw.StoreProgress(testnats.Context(t), write, src, writer)
			if err == nil {
				w.requireOneMessage(t, write.Mailbox, seq)
				break
			}
			if !owner.NonceCommitDue() {
				t.Fatalf("store the foreign duplicate for %s: %v", write.Mailbox, err)
			}
			commitRecipientCursor(t, w, owner, cw, src, writer)
		}
		if got := len(w.nonceKeys(t, p)); got > 2*batch {
			t.Fatalf("live nonce keys reached %d, want at most %d", got, 2*batch)
		}
	}
	for id, value := range w.nonceKeys(t, p) {
		if value.SourceSeq == nil || *value.SourceSeq != src.Seq ||
			value.Phase != listenerwire.FanoutCursorPhaseCopy || len(value.MailboxHash) != 64 {
			t.Fatalf("nonce key %s does not bind its head recipient: %+v", id, value)
		}
	}
}

func TestNoncePurgesWaitOneSecondAfterTheLastStoredMarker(t *testing.T) {
	w := startWorld(t)
	const p = 0
	cfg := config(p, holderA)
	cfg.RecipientCursor, cfg.NonceBatch = true, 1
	owner, _, _ := w.acquire(t, 0, cfg)
	cw := writerOf(t, owner, 0)
	src := w.storedSource(t, w.source(t, p))
	w.advanceTo(t, owner, src.Seq-1)
	role := w.roleService(t, 1)
	digest := digestOf(t, "", native.PositionPublicationID(src.StreamID, src.Seq), src.Subject)
	writer := store.RecipientWriter{Kind: store.RecipientHead}
	writes := make([]protocol.Write, 3)
	for i := range writes {
		writes[i] = copyTo(src, fmt.Sprintf("ses_purge_%03d", i), ctxN(1))
		w.roleCopy(t, role, native.FanoutMsgIDPrefix+copyIDOf(t, digest, writes[i].Mailbox))
	}
	store.OrderRecipients(writes)
	var last time.Time
	for _, write := range writes {
		if _, err := cw.StoreProgress(testnats.Context(t), write, src, writer); err != nil {
			t.Fatal(err)
		}
		commitRecipientCursor(t, w, owner, cw, src, writer)
		key := stateSubject(store.NonceKey(p, copyIDOf(t, digest, write.Mailbox)))
		marker, err := w.ops.Leader(stateStream).LastBySubject(testnats.Context(t), stateStream, key)
		if err != nil {
			t.Fatal(err)
		}
		if marker.Header["KV-Operation"][0] != "PURGE" {
			t.Fatalf("the committed recipient left no purge marker: %+v", marker)
		}
		if !last.IsZero() && marker.Time.Sub(last) < time.Second {
			t.Fatalf("a purge began %s after the previous last stored marker, want at least 1s", marker.Time.Sub(last))
		}
		last = marker.Time
	}
}
