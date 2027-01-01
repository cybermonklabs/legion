package oldlog

import (
	"context"
	"errors"
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/logread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (p *Pass) tellUnread(ctx context.Context, s *session, unread *UnreadError, entries []route.ListEntry) error {
	judge := unread.Next
	for i := range entries {
		if entries[i].Session == s.name {
			judge = &entries[i]
		}
	}
	p.mu.Lock()
	told := s.toldUnread
	m := route.Message{LogID: s.mark.LogID, Seq: s.from}
	p.mu.Unlock()
	if told {
		return nil
	}
	if judge == nil || judge.Rights == nil {
		return unread
	}
	at, err := p.d.StoredAt(ctx, m.Seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
		p.loseOf(s, &logread.Hole{First: m.Seq, Last: m.Seq})
	}
	if err != nil {
		return err
	}
	m.StoredAt = at.UnixNano()
	gap := native.FanoutGap{Reason: native.FanoutGapChainNotReadable, Since: uint64(at.UnixMilli())}
	c, err := route.Gap(s.name, *judge, gap, m.LogID)
	if err != nil {
		return err
	}
	slog.ErrorContext(ctx, "fanout: a session that is behind gets no copy by lists that cannot be read",
		"slice", p.cfg.Slice, "session", s.name, "log_seq", m.Seq, "error", unread)
	p.mu.Lock()
	o := &owed{logID: m.LogID, seq: m.Seq, at: m.StoredAt, list: s.list, copies: []route.Copy{c}}
	s.handed, s.toldUnread = append(s.handed, o), true
	s.unwritten++
	p.mu.Unlock()
	p.d.Slice.Owed(s.name, s.turn, m, o.copies, func(err error) { p.stored(s, o, err) })
	return nil
}
