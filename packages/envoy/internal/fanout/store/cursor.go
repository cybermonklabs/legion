package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"sort"

	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// RecipientCursor identifies confirmed work under one mailbox-stream identity.
type RecipientCursor struct {
	Source protocol.Position
	Phase listenerwire.FanoutCursorPhase
	MailboxHash string
}

// RecipientWriter separates independent writers that can revisit the same source.
type RecipientWriter struct {
	Kind string
	SessionHash string
	Backfill protocol.Position
}

const (
	RecipientHead = "head"
	RecipientBackfill = "backfill"
	RecipientRebuild = "rebuild"
)

func MailboxHash(mailbox string) string {
	sum := sha256.Sum256([]byte(mailbox))
	return hex.EncodeToString(sum[:])
}

func WritePhase(write protocol.Write) listenerwire.FanoutCursorPhase {
	if write.Kind == protocol.WriteCopy || write.Marker == native.GapKindRepositoryWithheld {
		return listenerwire.FanoutCursorPhaseCopy
	}
	return listenerwire.FanoutCursorPhase(write.Marker)
}

type recipientOrder struct {
	writes []protocol.Write
	hashes [][sha256.Size]byte
}

func (r recipientOrder) Len() int { return len(r.writes) }
func (r recipientOrder) Less(i, j int) bool { return bytes.Compare(r.hashes[i][:], r.hashes[j][:]) < 0 }
func (r recipientOrder) Swap(i, j int) {
	r.writes[i], r.writes[j] = r.writes[j], r.writes[i]
	r.hashes[i], r.hashes[j] = r.hashes[j], r.hashes[i]
}

// OrderRecipients preserves source and phase order while ordering each phase's recipients.
func OrderRecipients(writes []protocol.Write) {
	if len(writes) < 2 {
		return
	}
	hashes := make([][sha256.Size]byte, len(writes))
	for i := range writes {
		hashes[i] = sha256.Sum256([]byte(writes[i].Mailbox))
	}
	for first := 0; first < len(writes); {
		last := first + 1
		for last < len(writes) && writes[last].Source == writes[first].Source && WritePhase(writes[last]) == WritePhase(writes[first]) {
			last++
		}
		sort.Sort(recipientOrder{writes: writes[first:last], hashes: hashes[first:last]})
		first = last
	}
}

func cursorReaches(through, at RecipientCursor) bool {
	if through.Source.StreamID == "" || through.Source.StreamID != at.Source.StreamID {
		return false
	}
	if through.Source.Seq != at.Source.Seq {
		return through.Source.Seq > at.Source.Seq
	}
	if through.Phase == "" {
		return true
	}
	return through.Phase == at.Phase && through.MailboxHash >= at.MailboxHash
}

func (w *CopyWriter) Progress(writer RecipientWriter) RecipientCursor {
	w.owner.mu.Lock()
	defer w.owner.mu.Unlock()
	return w.owner.recipientProgress[writer]
}

func (w *CopyWriter) ResumeProgress(mailboxes string, writer RecipientWriter, cursor RecipientCursor) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.owner.cfg.RecipientCursor || mailboxes != w.identity || cursor.Source.StreamID == "" {
		return
	}
	w.owner.mu.Lock()
	defer w.owner.mu.Unlock()
	w.owner.recipientProgress[writer] = cursor
	w.owner.committedRecipients[writer] = cursor
}

func (w *CopyWriter) confirmedRecipient(writer RecipientWriter, cursor RecipientCursor) {
	if !w.owner.cfg.RecipientCursor {
		return
	}
	w.owner.mu.Lock()
	defer w.owner.mu.Unlock()
	w.owner.recipientProgress[writer] = cursor
}

func (w *CopyWriter) ResetProgress() {
	w.owner.mu.Lock()
	defer w.owner.mu.Unlock()
	clear(w.owner.recipientProgress)
	clear(w.owner.committedRecipients)
}

// CompleteSource records a source only after every write of that writer has confirmed.
func (w *CopyWriter) CompleteSource(writer RecipientWriter, source protocol.Position) {
	w.confirmedRecipient(writer, RecipientCursor{Source: source})
}

func (w *CopyWriter) StoreProgress(ctx context.Context, write protocol.Write, src protocol.Source, writer RecipientWriter) (uint64, error) {
	if !w.owner.cfg.RecipientCursor {
		return w.Store(ctx, write, src)
	}
	cursor := RecipientCursor{Source: write.Source, Phase: WritePhase(write), MailboxHash: MailboxHash(write.Mailbox)}
	if cursorReaches(w.Progress(writer), cursor) {
		return 0, nil
	}
	var seq uint64
	var err error
	switch write.Kind {
	case protocol.WriteCopy:
		var mw mailboxWrite
		mw, err = w.copyOf(ctx, write, src)
		if err == nil {
			mw.owning, mw.cursor, mw.writer = src.Seq, cursor, writer
			if writer.Kind == RecipientBackfill {
				mw.owning = writer.Backfill.Seq
			}
			seq, err = w.store(ctx, mw)
		}
	case protocol.WriteMarker:
		m := markerOf(write)
		if ids := w.rebuiltMarkerIDs(); ids != nil && m.Kind == native.MarkerRegistration {
			m.RebuildPlace, m.RebuildRecoveryIDs = native.RebuildPlaceRebuilt, ids
		}
		owning := src.Seq
		if writer.Kind == RecipientBackfill {
			owning = writer.Backfill.Seq
		}
		seq, err = w.storeMarkerProgress(ctx, m, owning, writer, cursor)
		if err == nil && write.Marker == native.MarkerRegistration {
			err = w.storeReplaced(ctx, write.Mailbox)
		}
	}
	if err == nil {
		w.confirmedRecipient(writer, cursor)
	}
	return seq, err
}

func (w *CopyWriter) StoreMarkerProgress(ctx context.Context, marker Marker, source protocol.Position, writer RecipientWriter) (uint64, error) {
	if !w.owner.cfg.RecipientCursor {
		return w.StoreMarker(ctx, marker)
	}
	cursor := RecipientCursor{Source: source, Phase: listenerwire.FanoutCursorPhase(marker.Kind), MailboxHash: MailboxHash(marker.Mailbox)}
	if cursorReaches(w.Progress(writer), cursor) {
		return 0, nil
	}
	seq, err := w.storeMarkerProgress(ctx, marker, source.Seq, writer, cursor)
	if err == nil {
		w.confirmedRecipient(writer, cursor)
	}
	return seq, err
}

func (o *Owner) recipientSettledLocked(record recordedNonce, committed bool) bool {
	if record.cursor.Source.StreamID == "" || record.writer.Kind == "" {
		return record.owning <= o.accepted
	}
	progress := o.recipientProgress
	if committed {
		progress = o.committedRecipients
	}
	if cursorReaches(progress[record.writer], record.cursor) {
		return true
	}
	return record.owning <= o.accepted && record.cursor.Source.StreamID == o.acceptedStream
}

func (o *Owner) NonceCommitDue() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.cfg.RecipientCursor && o.nonceRoomShort
}

// AdvanceRecipients couples progress with the exact atomic state batch that persists it.
func (o *Owner) AdvanceRecipients(ctx context.Context, checkpoint listenerwire.FanoutCheckpoint, state map[string][]byte, recipients map[RecipientWriter]RecipientCursor) error {
	return o.advance(ctx, checkpoint, state, recipients)
}

func (w *CopyWriter) RecipientProgress() map[RecipientWriter]RecipientCursor {
	w.owner.mu.Lock()
	defer w.owner.mu.Unlock()
	return maps.Clone(w.owner.recipientProgress)
}
