package scan

import (
	"context"

	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
)

func headWriter() store.RecipientWriter {
	return store.RecipientWriter{Kind: store.RecipientHead}
}

func rebuildWriter() store.RecipientWriter {
	return store.RecipientWriter{Kind: store.RecipientRebuild}
}

func (p *Partition) recipientWriter(o *owed) store.RecipientWriter {
	if o.writer == listenerwire.FanoutWriterKindDrain || o.end != nil {
		return store.RecipientWriter{}
	}
	if o.backfill != nil {
		if p.rebuilding && p.rec != nil && p.rec.OpenRebuild() != nil {
			return store.RecipientWriter{}
		}
		return store.RecipientWriter{Kind: store.RecipientBackfill, Backfill: o.src.Position()}
	}
	if p.rebuilding && p.rec != nil && p.rec.OpenRebuild() != nil {
		return store.RecipientWriter{}
	}
	return headWriter()
}

func checkpointCursor(c listenerwire.FanoutCheckpoint) store.RecipientCursor {
	if c.CursorSeq == nil {
		return store.RecipientCursor{}
	}
	return store.RecipientCursor{
		Source: protocol.Position{StreamID: c.CursorStreamID, Seq: *c.CursorSeq},
		Phase: c.CursorPhase, MailboxHash: c.CursorMailboxHash,
	}
}

func checkpointRecipients(c listenerwire.FanoutCheckpoint) map[store.RecipientWriter]store.RecipientCursor {
	recipients := map[store.RecipientWriter]store.RecipientCursor{}
	cursor := checkpointCursor(c)
	if cursor.Source.StreamID != "" {
		writer := headWriter()
		if c.BackfillThrough != nil {
			writer = store.RecipientWriter{Kind: store.RecipientBackfill, Backfill: cursor.Source}
			cursor.Source.Seq = *c.BackfillThrough
		}
		recipients[writer] = cursor
	}
	if c.OpenRebuild == nil {
		recipients[headWriter()] = laterCursor(recipients[headWriter()], store.RecipientCursor{
			Source: protocol.Position{StreamID: c.SourceStreamID, Seq: c.SourceSeq},
		})
		recipients[rebuildWriter()] = store.RecipientCursor{Source: protocol.Position{StreamID: c.SourceStreamID, Seq: c.SourceSeq}}
	}
	if open := c.OpenRebuild; open != nil && open.Progress != nil {
		recipients[rebuildWriter()] = store.RecipientCursor{
			Source: protocol.Position{StreamID: open.StreamID, Seq: *open.Progress},
		}
	}
	return recipients
}

func laterCursor(a, b store.RecipientCursor) store.RecipientCursor {
	if a.Source.StreamID == b.Source.StreamID && a.Source.Seq > b.Source.Seq {
		return a
	}
	return b
}

func (p *Partition) resumeRecipients(c *listenerwire.FanoutCheckpoint) {
	if !p.cfg.RecipientCursor || c == nil {
		return
	}
	for writer, cursor := range checkpointRecipients(*c) {
		p.cw.ResumeProgress(c.MailboxStreamID, writer, cursor)
	}
}

func (p *Partition) cursorFields(checkpoint *listenerwire.FanoutCheckpoint) {
	if !p.cfg.RecipientCursor || p.kept != nil || p.rec != nil && p.rec.OpenRebuild() != nil {
		return
	}
	cursor := p.cw.Progress(headWriter())
	if len(p.queue) > 0 && p.queue[0].backfill != nil {
		o := p.queue[0]
		cursor = p.cw.Progress(store.RecipientWriter{Kind: store.RecipientBackfill, Backfill: o.src.Position()})
		if cursor.Source.StreamID != "" {
			through := cursor.Source.Seq
			checkpoint.BackfillThrough = &through
			cursor.Source = o.src.Position()
		}
	} else if c := p.resumeCursor; c != nil && c.CursorSeq != nil && *c.CursorSeq > p.settled &&
		(cursor.Source.StreamID == "" || cursor.Source.Seq < *c.CursorSeq) {
		cursor = checkpointCursor(*c)
		checkpoint.BackfillThrough = c.BackfillThrough
	}
	if cursor.Phase != "" && cursor.Source.StreamID != "" {
		seq := cursor.Source.Seq
		checkpoint.CursorStreamID, checkpoint.CursorSeq = cursor.Source.StreamID, &seq
		checkpoint.CursorPhase, checkpoint.CursorMailboxHash = cursor.Phase, cursor.MailboxHash
	}
	if p.retentionFirst != 0 {
		first := p.retentionFirst
		checkpoint.RetentionFirstSeq = &first
	}
}

func (p *Partition) commitRecipients(checkpoint listenerwire.FanoutCheckpoint) map[store.RecipientWriter]store.RecipientCursor {
	if !p.cfg.RecipientCursor {
		return nil
	}
	return checkpointRecipients(checkpoint)
}

func (p *Partition) storeRecipient(ctx context.Context, o *owed, write protocol.Write) (uint64, error) {
	writer := p.recipientWriter(o)
	if !p.cfg.RecipientCursor || writer.Kind == "" {
		return p.cw.Store(ctx, write, o.src)
	}
	return p.cw.StoreProgress(ctx, write, o.src, writer)
}
