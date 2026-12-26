package scan

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (p *Partition) prepareContextReplays(rec *store.Recovery) {
	values := maps.Clone(p.saved.contexts)
	for key, record := range p.writers {
		value := values[key]
		start, first, last := record.start.Seq, record.first, record.last
		value.WriterKind, value.WriterStreamID, value.WriterStartSeq = record.kind, record.start.StreamID, &start
		value.WriterMailboxStreamID, value.WriterFirstSeq, value.WriterLastSeq, value.WriterSettledAt = record.mailboxes, &first, &last, record.settledAt
		values[key] = value
	}
	p.contextReplays = rec.ContextReplays(values)
	p.contextReplayReady = false
	rec.LogStart(p.contextReplays)
}

func (p *Partition) replayContexts(ctx context.Context) error {
	if p.contextReplayReady {
		return nil
	}
	for len(p.contextReplays) > 0 {
		plan := p.contextReplays[0]
		if err := p.cw.KeepContextCopies(ctx, plan); err != nil {
			return err
		}
		if !p.heldFor(plan.Key.Session) {
			if plan.Start.Seq <= p.rec.After.Seq {
				if err := p.replayContext(ctx, plan); err != nil {
					return err
				}
			} else if plan.Kind == listenerwire.FanoutWriterKindBackfill {
				p.core.ForgetContext(plan.Key)
			}
		}
		p.contextReplays = p.contextReplays[1:]
	}
	p.contextReplayReady = true
	return nil
}

func (p *Partition) replayContext(ctx context.Context, plan store.ContextReplay) error {
	core, err := p.core.ForkContext(plan.Key, protocol.Position{StreamID: p.identity, Seq: plan.Start.Seq - 1})
	if err != nil {
		return err
	}
	if plan.Kind == listenerwire.FanoutWriterKindBackfill {
		core.ForgetContext(plan.Key)
	}
	d := &sessionDrain{core: core, next: plan.Start.Seq, start: plan.Start}
	h := newSessionHold()
	h.drain = d
	for d.next <= p.rec.After.Seq || d.held != nil || len(d.queue) > 0 {
		if err := p.stopped(ctx); err != nil {
			return err
		}
		if err := p.passIfDue(ctx); err != nil {
			return err
		}
		for _, owed := range d.queue {
			owed.writer, owed.writerStart = plan.Kind, plan.Start
		}
		if err := p.storeDrain(ctx, h); err != nil {
			return err
		}
		if len(d.queue) > 0 {
			if err := p.clock.Sleep(ctx, p.retryEvery()); err != nil {
				return err
			}
			continue
		}
		if d.held != nil {
			done, err := p.drainResolve(ctx, d)
			if err != nil {
				return err
			}
			if !done {
				if err := p.passIfDue(ctx); err != nil {
					return err
				}
				if err := p.clock.Sleep(ctx, p.retryEvery()); err != nil {
					return err
				}
			}
			continue
		}
		if d.next > p.rec.After.Seq {
			break
		}
		msg, err := p.client.NextBySubject(ctx, bus.Stream, ">", d.next)
		err = store.CountUnreadable(p.cfg.Unreadable, bus.Stream, err)
		if err != nil {
			return fmt.Errorf("scan: read context replay at %d: %w: %w", d.next, store.ErrUndecided, err)
		}
		if msg.Sequence > p.rec.After.Seq {
			break
		}
		src := p.sourceOf(msg.Sequence, msg.Subject, msg.Time, msg.Header, msg.Data)
		cls := protocol.Classify(src.Subject)
		if cls.Class == protocol.ClassContextRecord && (cls.Session != plan.Key.Session || cls.Context != plan.Key.Context) {
			d.next = src.Seq + 1
			continue
		}
		if err := p.drainDecide(ctx, plan.Key.Session, h, d, src); err != nil {
			return err
		}
		if p.heldFor(plan.Key.Session) {
			return nil
		}
		if d.ahead != nil {
			return fmt.Errorf("scan: context replay waits for the source at %d: %w", src.Seq, store.ErrUndecided)
		}
	}
	p.core.JoinContext(plan.Key, core)
	return nil
}

func (p *Partition) releaseContextCopies() {
	if p.rebuilding {
		return
	}
	p.cw.ReleaseContextCopies(func(mailbox string) bool {
		for sid := range p.holds {
			if strings.HasPrefix(mailbox, native.SessionMailboxPrefix+sid+".") {
				return true
			}
		}
		p.log.Info("a context's kept copies are released", "mailbox", mailbox)
		return false
	})
}
