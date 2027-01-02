package slice

import (
	"context"
	"log/slog"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (c *core) doubt(s *session) {
	own := look.Copy{MailboxID: c.mailboxID, Session: s.name, Seq: s.row.Copy, MessageID: s.row.MessageID, StoredAt: s.row.StoredAt}
	row, to := s.row, c.reachOf(s)
	c.workers.Add(1)
	go func() {
		defer c.workers.Done()
		var newest storedEntry
		_, verdict, err := c.d.OwnCopies.Search(c.ctx, own, func(ctx context.Context) (uint64, error) {
			var err error
			newest, err = c.newestCopy(ctx, s.name, row, to)
			return newest.at, err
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

func (c *core) doubtAgain(s *session) {
	if c.signed {
		c.later(func() { c.doubtAgain(s) })
		return
	}
	c.doubt(s)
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
	c.causes()
}

func (c *core) doubtEnds(s *session, newest storedEntry, verdict look.Verdict, err error) {
	switch {
	case err != nil:
		slog.WarnContext(c.ctx, "fanout: a session's newest copy cannot be settled yet", "slice", c.cfg.Slice, "session", s.name, "copy", s.row.Copy, "error", err)
		c.waitBehind(s)
		c.later(func() { c.doubt(s) })
		return
	case verdict == look.Sign:
		slog.ErrorContext(c.ctx, "fanout: the mailboxes show a sign of loss at a session's newest copy, so the slice copies nothing",
			"slice", c.cfg.Slice, "session", s.name, "copy", s.row.Copy)
		c.noteLoss(native.FanoutSign{Store: c.mailboxID, Seq: s.row.Copy, PublicationDigest: s.row.MessageID, StoredAt: millis(s.row.StoredAt)})
		c.later(func() { c.doubtAgain(s) })
		return
	case verdict == look.Uncounted:
		c.stop(ErrStoreChanged)
		return
	case verdict == look.Damaged:
		slog.ErrorContext(c.ctx, "fanout: a session's newest copy is damaged, and its next one goes on past it", "slice", c.cfg.Slice, "session", s.name, "copy", s.row.Copy)
		c.entries.listed(s.row.Copy)
		c.entries.judgedMissing(c.ctx, s.row.Copy, nil)
	}
	before, stands := s.row.Copy, min(newest.Answer.Seq, s.row.Copy)
	switch {
	case newest.at > newest.Answer.Seq:
		before, stands = newest.at, newest.at
	case newest.damaged:
		before = stands
	}
	if !c.d.Writer.Recover(s.name, before, s.row.StoredAt, stands) {
		c.later(func() { c.doubt(s) })
		return
	}
	s.settling, s.tell = false, false
	if verdict == look.Damaged || newest.damaged {
		c.tellDamaged(s, due{})
	}
	if c.short[s] {
		delete(c.short, s)
		c.causes()
	}
	if s.judging {
		c.judged(s, newest)
		return
	}
	if newest.Answer.Seq > s.row.Copy {
		c.landed(s, newest)
	} else {
		c.prove(s, newest)
	}
	c.send(s)
}

func (c *core) tellDamaged(s *session, holds due) {
	since := look.NewJudge().RowLostSince(c.now())
	list, ok := s.listAt(c.applied)
	if !ok || s.rowLostGap() != nil || s.stood != nil && s.stood.asked.Since <= since {
		return
	}
	next := route.Message{LogID: c.logID, Seq: c.front.p.LogSeq + 1}
	if len(s.open) > 0 {
		next = s.open[0].m
	}
	gap := native.FanoutGap{Reason: native.FanoutGapRowLost, Since: since}
	if o := c.ownGap(s, list, gap, next, holds.work); o != nil {
		o.byID, o.owed = true, holds.owed
		if o.owed != nil {
			o.owed.left++
		}
		at := 0
		if s.sent != nil {
			at = 1
		}
		s.open = slices.Insert(s.open, at, o)
	}
}

func (o *openCopy) gap() native.FanoutGap {
	if o.copy.Kind != native.SessionLiveGap {
		return native.FanoutGap{}
	}
	gap, _ := native.DecodeFanoutGap(o.copy.Body)
	return gap
}

func (s *session) rowLostGap() *openCopy {
	at := slices.IndexFunc(s.open, func(o *openCopy) bool { return o.gap().Reason == native.FanoutGapRowLost })
	if at < 0 {
		return nil
	}
	return s.open[at]
}
