package oldlog

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/route"
)

const (
	// blockMessages is about how many messages a block of the log holds.
	blockMessages = 20000
	// freeBelowList is how far below a first list the session's own mail costs no block: the log's servers have just
	// given those messages to every slice.
	freeBelowList = 1000
)

// ownRead is how far the reading of a new session's own names has come. list is the number of its first list.
type ownRead struct {
	search func(ctx context.Context, from uint64) (seq, passed uint64, err error)
	routes *route.State
	list   uint64
	paid   uint64
	ended  bool
	turn   uint64
}

// readOwn gives each new session the mail on its own names from below its first list, one message of each session in
// turn. It runs beside the passes, so that neither waits for the other's end.
func (p *Pass) readOwn(ctx context.Context) error {
	for ctx.Err() == nil {
		s, more := p.nextOwn()
		switch {
		case s != nil:
			if err := p.ownMessage(ctx, s); err != nil {
				return err
			}
		case more:
			retry := p.cfg.Clock.NewTimer(p.cfg.RetryEvery)
			select {
			case <-p.ownDue:
			case <-retry.C():
			case <-ctx.Done():
			}
			retry.Stop()
		default:
			select {
			case <-p.ownDue:
			case <-ctx.Done():
			}
		}
	}
	return context.Cause(ctx)
}

func (p *Pass) nextOwn() (next *session, more bool) {
	readable, now := p.d.RightsReadable(), p.cfg.Clock.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.sessions {
		if !s.own {
			continue
		}
		more = true
		if s.ownRead.ended && len(s.handed) > 0 || s.unwritten >= p.cfg.Unwritten || now.Before(s.notBefore) || s.noRights && !readable {
			continue
		}
		if next == nil || cmp.Or(cmp.Compare(s.ownRead.turn, next.ownRead.turn), cmp.Compare(s.name, next.name)) < 0 {
			next = s
		}
	}
	if next != nil {
		p.ownTurns++
		next.ownRead.turn, next.noRights = p.ownTurns, false
	}
	return next, more
}

func (p *Pass) ownMessage(ctx context.Context, s *session) error {
	own := &s.ownRead
	if own.routes == nil && !p.beginOwn(ctx, s) {
		return nil
	}
	const unread = "fanout: a new session's own mail cannot be read and is tried again"
	seq, passed, err := own.search(ctx, s.from)
	if err != nil {
		p.again(ctx, s, unread, err)
		return nil
	}
	stream, first, err := p.d.Own.First(ctx)
	switch {
	case err != nil:
		p.again(ctx, s, unread, err)
		return nil
	case stream != p.stream:
		return ErrLogChanged
	case first > s.from:
		p.loseOf(s, &logread.Hole{First: s.from, Last: first - 1})
		return nil
	}
	blocks := passed / blockMessages
	if seq != 0 && seq+freeBelowList < own.list && (own.paid == 0 || seq > own.paid+blockMessages) {
		blocks++
		own.paid = seq
	}
	for range blocks {
		if err := p.block(ctx); err != nil {
			return err
		}
	}
	if seq == 0 {
		p.endOwn(s)
		return nil
	}
	m, err := p.d.Own.Message(ctx, seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
		p.loseOf(s, &logread.Hole{First: seq, Last: seq})
		return nil
	}
	if err != nil {
		p.again(ctx, s, unread, err)
		return nil
	}
	m.LogID = p.cfg.LogID
	p.d.Slice.Read(m)
	verdict, err := own.routes.Apply(m)
	if err != nil {
		slog.ErrorContext(ctx, "fanout: a new session's own message cannot be routed", "slice", p.cfg.Slice, "session", s.name, "log_seq", m.Seq, "error", err)
		p.again(ctx, s, unread, err)
		return nil
	}
	p.mu.Lock()
	s.from, s.fromAt = m.Seq+1, m.StoredAt
	p.mu.Unlock()
	p.give(m, verdict, func(name string, _ uint64) *session {
		if name == s.name && p.sessions[name] == s {
			return s
		}
		return nil
	})
	if s.from == m.Seq {
		own.routes = nil
	}
	return nil
}

// beginOwn takes the lists for the reading. Where the mark's list is a renewal, the session's first list is the one
// that it renews, and where the list cannot be told, an ordinary pass answers for the session.
func (p *Pass) beginOwn(ctx context.Context, s *session) bool {
	routes := route.New(p.d.Lists, p.d.Visible, slices.Clone(p.d.Routing)...)
	routes.Owns(func(name string) bool { return name == s.name })
	entries, err := p.listsOf(ctx, s)
	if !p.takeLists(ctx, routes, s, entries, err) {
		return false
	}
	at := slices.IndexFunc(entries, func(e route.ListEntry) bool { return e.Session == s.name })
	if at >= 0 {
		s.ownRead.list = cmp.Or(entries[at].FirstSeq, s.list.seq)
	}
	if s.from >= s.ownRead.list {
		p.leaveOwn(s, s.from)
		return false
	}
	s.ownRead.routes = routes
	if s.ownRead.search == nil {
		s.ownRead.search = p.d.Own.Search(s.name, s.ownRead.list)
	}
	return true
}

func (p *Pass) endOwn(s *session) {
	p.mu.Lock()
	s.ownRead.ended = true
	waits := len(s.handed) > 0
	p.mu.Unlock()
	if !waits {
		p.leaveOwn(s, s.ownRead.list+1)
	}
}

func (p *Pass) leaveOwn(s *session, from uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if from != s.from {
		s.from, s.fromAt = from, 0
	}
	s.own, s.ownRead, s.prepaid, s.after = false, ownRead{}, true, p.passes
	p.arrived = append(p.arrived, s)
	p.wakeUp(s)
}
