package outbox

import (
	"context"
	"log/slog"
	"sync"
)

type priorSends struct {
	mu       sync.Mutex
	through  int64
	unmarked map[int64]struct{}
}

func (p *priorSends) startTurn(through int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.through, p.unmarked = through, map[int64]struct{}{}
}

func (p *priorSends) mayInclude(event int64) bool {
	if p == nil {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, unmarked := p.unmarked[event]
	return unmarked || event <= p.through
}

func (p *priorSends) sending(chains []*chain) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range chains {
		for _, send := range c.sends {
			if ownerTopicSend(send.dest) {
				p.unmarked[send.event.event.ID] = struct{}{}
			}
		}
	}
}

func (p *priorSends) recorded(outcomes []outcome) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, result := range outcomes {
		if result.state == published {
			delete(p.unmarked, result.id)
		}
	}
}

func (o *Outbox) readPriorSends(ctx context.Context) holdEnd {
	var last int64
	if err := o.deps.Store.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&last); err != nil {
		if ctx.Err() != nil {
			return stopping
		}
		slog.Error("dispatch outbox: read the last event an earlier holder may have sent", "instance", o.instance, "error", err)
		return priorSendsUnread
	}
	o.deps.prior.startTurn(last)
	return ""
}
