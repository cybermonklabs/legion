package scan

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (p *Partition) storeLiveRetention(ctx context.Context, first uint64) error {
	if p.retentionFirst == 0 {
		p.retentionFirst = first
		if err := p.CommitStep(ctx); err != nil {
			return err
		}
	}
	gap := protocol.Position{StreamID: p.identity, Seq: p.retentionFirst}
	var writes []protocol.Write
	for key, state := range p.core.State().Contexts {
		if state.Status != listenerwire.FanoutContextStatusRegistered {
			continue
		}
		mailbox, err := native.SessionMailboxSubject(key.Session, key.Context)
		if err != nil {
			return err
		}
		writes = append(writes, protocol.Write{
			Kind: protocol.WriteMarker, Marker: native.GapKindRetention, Session: key.Session,
			Context: key.Context, Mailbox: mailbox, Source: gap,
		})
	}
	store.OrderRecipients(writes)
	for _, write := range writes {
		for {
			_, err := p.cw.StoreProgress(ctx, write, protocol.Source{StreamID: gap.StreamID, Seq: gap.Seq}, headWriter())
			if err == nil {
				break
			}
			if !p.owner.NonceCommitDue() {
				return err
			}
			if err := p.CommitStep(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *Partition) resumeLiveRetention(c *listenerwire.FanoutCheckpoint) {
	if c != nil && c.RetentionFirstSeq != nil && c.SourceStreamID == p.identity && p.resumeCursor != nil {
		p.retentionFirst = *c.RetentionFirstSeq
	}
}

func (p *Partition) finishLiveRetention(ctx context.Context, through uint64) error {
	p.seen, p.settled = max(p.seen, through), max(p.settled, through)
	p.retentionFirst = 0
	p.cw.CompleteSource(headWriter(), protocol.Position{StreamID: p.identity, Seq: p.settled})
	p.window = slices.DeleteFunc(p.window, func(seq uint64) bool { return seq <= p.settled })
	return p.CommitStep(ctx)
}
