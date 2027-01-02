package oldlog

import (
	"context"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (p *Pass) rewriteMarks(ctx context.Context) {
	for p.pause(ctx) == nil {
		for s, mark := p.dueMark(); s != nil; s, mark = p.dueMark() {
			if err := p.d.Slice.RewriteBehind(ctx, s.name, mark); err != nil {
				slog.WarnContext(ctx, "fanout: a mark stays at its older number", "slice", p.cfg.Slice, "session", s.name, "log_seq", mark.LogSeq, "error", err)
				continue
			}
			p.mu.Lock()
			s.mark = mark
			p.mu.Unlock()
		}
	}
}

func (p *Pass) dueMark() (*session, native.FanoutBehind) {
	now := p.cfg.Clock.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.sessions {
		w := s.written
		if s.joined || w == nil || w.seq <= s.mark.LogSeq || now.Before(s.marked.Add(p.cfg.MarkEvery)) {
			continue
		}
		s.marked = now
		return s, s.markAt(w.logID, w.seq, w.at, w.list)
	}
	return nil, native.FanoutBehind{}
}
