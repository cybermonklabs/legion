package slice

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (c *core) doubt(s *session) {
	own := look.Copy{MailboxID: c.mailboxID, Session: s.name, Seq: s.row.Copy, MessageID: s.row.MessageID, StoredAt: s.row.StoredAt}
	c.workers.Add(1)
	go func() {
		defer c.workers.Done()
		var newest copywrite.Result
		_, verdict, err := c.d.OwnCopies.Search(c.ctx, own, func(ctx context.Context) (uint64, error) {
			ctx, cancel := context.WithTimeout(ctx, requestTimeout)
			defer cancel()
			var err error
			newest, err = c.newestCopy(ctx, s.name)
			return newest.Answer.Seq, err
		}, func() { c.r.queue.put(func() { c.searchWrong(s) }) })
		if err == nil && verdict == look.Above {
			c.r.queue.put(func() { c.standShort(s) })
			if verdict, err = c.d.OwnCopies.Tail(c.ctx, own); err == nil && verdict != look.Sign {
				c.r.queue.put(func() { c.doubt(s) })
				return
			}
		}
		c.r.queue.put(func() {
			if err == nil && s.row.Copy != own.Seq {
				c.doubt(s)
				return
			}
			c.doubtEnds(s, newest, verdict, err)
		})
	}()
}

func (c *core) searchWrong(s *session) {
	slog.ErrorContext(c.ctx, "fanout: the mailboxes' leader names a lower number than a copy that stands, so the session waits",
		"slice", c.cfg.Slice, "session", s.name, "copy", s.row.Copy)
	c.waitBehind(s)
}

func (c *core) waitBehind(s *session) {
	if s.behind == nil {
		c.fallBehind(s, native.FanoutBehindCopiesInLine)
	}
}

func (c *core) standShort(s *session) {
	c.short[s] = true
	c.stand(native.FanoutStopLossLook)
}

func (c *core) doubtEnds(s *session, newest copywrite.Result, verdict look.Verdict, err error) {
	switch {
	case err != nil:
		slog.WarnContext(c.ctx, "fanout: a session's newest copy cannot be settled yet", "slice", c.cfg.Slice, "session", s.name, "copy", s.row.Copy, "error", err)
		c.waitBehind(s)
		c.later(func() { c.doubt(s) })
		return
	case verdict == look.Sign:
		slog.ErrorContext(c.ctx, "fanout: the mailboxes show a sign of loss at a session's newest copy, so the slice copies nothing",
			"slice", c.cfg.Slice, "session", s.name, "copy", s.row.Copy)
		c.standShort(s)
		return
	case verdict == look.Uncounted:
		c.stop(ErrStoreChanged)
		return
	case verdict == look.Damaged:
		slog.ErrorContext(c.ctx, "fanout: a session's newest copy is damaged, and its next one goes on past it", "slice", c.cfg.Slice, "session", s.name, "copy", s.row.Copy)
	}
	s.settling, s.tell = false, false
	c.d.Writer.Recover(s.name, s.row.Copy, s.row.StoredAt, min(newest.Answer.Seq, s.row.Copy))
	if c.short[s] {
		delete(c.short, s)
		c.copyAgain()
	}
	if s.judging {
		c.judged(s, newest)
		return
	}
	if newest.Answer.Seq > s.row.Copy {
		c.landed(s, newest)
	}
	c.send(s)
}

func (c *core) copyAgain() {
	if len(c.short) > 0 {
		return
	}
	if !c.holed {
		c.stopCause = ""
	}
	for _, s := range c.sessions {
		c.send(s)
	}
}
