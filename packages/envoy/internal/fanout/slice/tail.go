package slice

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type seenCopy struct {
	r copywrite.Result
	w *copyWork
}

func (c *core) hold(taken time.Time) {
	ctx, cancel := context.WithCancel(c.ctx)
	c.endMail = cancel
	c.workers.Add(1)
	go c.readMail(ctx, c.front.p.MailboxSeq+1)
	time.AfterFunc(c.cfg.Hold-time.Since(taken), func() { c.r.queue.put(c.holdOver) })
}

func (c *core) readMail(ctx context.Context, next uint64) {
	defer c.workers.Done()
	for {
		if err := c.mailFrom(ctx, &next); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "fanout: a slice's reading of the mailboxes is tried again", "slice", c.cfg.Slice, "next", next, "error", err)
		}
		select {
		case <-time.After(c.cfg.RetryEvery):
		case <-ctx.Done():
			return
		}
	}
}

func (c *core) mailFrom(ctx context.Context, next *uint64) error {
	store, err := storeOf(ctx, c.d.Mailboxes, native.MailboxStream)
	if err != nil {
		return err
	}
	if store.first > *next {
		ended := store.first - 1
		*next = store.first
		c.r.queue.put(func() { c.mailThrough(ended) })
	}
	for *next <= store.last {
		first := *next
		read := make([]*nats.RawStreamMsg, min(mailReads, store.last-first+1))
		take := func(raw *nats.RawStreamMsg) { read[raw.Sequence-first] = raw }
		missing, err := c.entries.once(ctx, numbers(first, first+uint64(len(read))-1), take)
		if err == nil {
			err = c.entries.again(ctx, missing, take)
		}
		if err != nil {
			return err
		}
		for i, raw := range read {
			seq := first + uint64(i)
			entry, err := c.mailAt(ctx, raw)
			if err != nil {
				return err
			}
			c.r.holds.mailDue(seq)
			select {
			case c.mailRoom <- struct{}{}:
			case <-ctx.Done():
				return ctx.Err()
			}
			*next = seq + 1
			c.r.queue.put(func() { c.found(seq, entry) })
		}
	}
	return nil
}

type mailEntry struct {
	session string
	entry   storedEntry
	damaged error
}

func (c *core) mailAt(ctx context.Context, raw *nats.RawStreamMsg) (mailEntry, error) {
	if raw == nil {
		return mailEntry{}, nil
	}
	name, ok := mailboxSession(raw.Subject)
	if !ok || !c.owns(name) {
		return mailEntry{}, nil
	}
	r, damaged := resultOf(raw)
	if damaged != nil {
		return mailEntry{session: name, damaged: damaged}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	entry, err := c.withSource(ctx, raw, r, walk{read: []copywrite.Result{r}})
	return mailEntry{session: name, entry: entry}, err
}

func (c *core) found(seq uint64, mail mailEntry) {
	<-c.mailRoom
	defer c.mailThrough(seq)
	if mail.session == "" {
		return
	}
	s := c.session(mail.session)
	if seq == s.row.Copy || seq <= s.rowCopy {
		if mail.damaged == nil && highestNamed(mail.entry.Result) > c.stretch.start.Seq {
			c.front.found(mail.entry.Result).row = true
		}
		return
	}
	if mail.damaged != nil {
		slog.ErrorContext(c.ctx, "fanout: a stored copy is not readable", "slice", c.cfg.Slice, "session", mail.session, "copy", seq, "error", mail.damaged)
		return
	}
	if seq <= c.compared {
		c.takeFound(s, mail.entry)
		return
	}
	s.late = append(s.late, lateCopy{entry: mail.entry, held: c.front.beginCopy()})
	if len(s.late) == 1 {
		c.compareLate(s)
	}
}

func (c *core) takeFound(s *session, entry storedEntry) {
	switch seq := entry.Answer.Seq; {
	case seq == s.row.Copy || seq <= s.rowCopy:
	case s.sent == nil:
		c.landed(s, entry)
	default:
		c.see(s, entry)
	}
}

func mailboxSession(subject string) (string, bool) {
	rest, ok := strings.CutPrefix(subject, native.SessionMailboxPrefix)
	if !ok {
		return "", false
	}
	name, _, _ := strings.Cut(rest, ".")
	return name, true
}

func (c *core) see(s *session, entry storedEntry) {
	c.prove(s, entry)
	if entry.below != nil {
		s.seen = append(s.seen, seenCopy{r: *entry.below})
	}
	s.seen = append(s.seen, seenCopy{r: entry.Result, w: c.front.found(entry.Result)})
}

func (c *core) landed(s *session, entry storedEntry) {
	c.see(s, entry)
	c.takeSeen(s)
	c.writeRow(s)
}

func (c *core) takeSeen(s *session) {
	for _, seen := range s.seen {
		if seen.r.Answer.Seq > s.row.Copy {
			c.noneCanLand(s)
			s.tell = true
		}
		s.take(seen.r)
		if d := (due{copy: seen.w}); seen.r.Answer.Seq <= s.rowCopy {
			c.complete(s, d)
		} else {
			s.waiting = append(s.waiting, d)
		}
	}
	s.seen = nil
}

func (c *core) mailThrough(seq uint64) {
	c.front.mail = max(c.front.mail, seq)
	if c.holdEnds && c.front.holding && c.front.mail >= c.holdLast {
		c.front.endHold()
		c.endMail()
	}
}

func (c *core) holdOver() {
	c.work(func(ctx context.Context) func() {
		store, err := storeOf(ctx, c.d.Mailboxes, native.MailboxStream)
		if err == nil && store.id != c.stores.Mailboxes.Now.Stream {
			err = errors.New("the mailboxes have a new identity")
		}
		if err != nil {
			slog.WarnContext(ctx, "fanout: the end of a slice's hold is asked for again", "slice", c.cfg.Slice, "error", err)
			return func() { c.later(c.holdOver) }
		}
		return func() {
			c.holdEnds, c.holdLast = true, store.last
			c.mailThrough(0)
		}
	})
}

func resultOf(raw *nats.RawStreamMsg) (copywrite.Result, error) {
	header, err := native.ParseCopyHeader(raw.Header)
	if err != nil {
		return copywrite.Result{}, err
	}
	r := copywrite.Result{Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: raw.Sequence}, Before: header.MailboxBefore, At: raw.Time.UnixNano(), Header: header}
	if header.Kind == native.SessionLiveGap {
		r.Gap, err = native.DecodeFanoutGap(raw.Data)
	}
	return r, err
}
