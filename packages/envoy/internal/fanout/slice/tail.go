package slice

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const mailReads = 16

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
		gets, at := errgroup.WithContext(ctx)
		for i := range read {
			gets.Go(func() error {
				ctx, cancel := context.WithTimeout(at, requestTimeout)
				defer cancel()
				raw, err := c.reads.GetMsg(native.MailboxStream, first+uint64(i), nats.Context(ctx))
				if errors.Is(err, nats.ErrMsgNotFound) {
					return nil
				}
				read[i] = raw
				return err
			})
		}
		if err := gets.Wait(); err != nil {
			return err
		}
		for i, raw := range read {
			seq := first + uint64(i)
			c.r.holds.mailDue(seq)
			select {
			case c.mailRoom <- struct{}{}:
			case <-ctx.Done():
				return ctx.Err()
			}
			*next = seq + 1
			c.r.queue.put(func() { c.found(seq, raw) })
		}
	}
	return nil
}

func (c *core) found(seq uint64, raw *nats.RawStreamMsg) {
	<-c.mailRoom
	defer c.mailThrough(seq)
	if raw == nil {
		return
	}
	name, ok := mailboxSession(raw.Subject)
	if !ok || !c.owns(name) {
		return
	}
	s := c.session(name)
	if seq == s.row.Copy || seq <= s.rowCopy {
		return
	}
	r, err := resultOf(raw)
	if err != nil {
		slog.ErrorContext(c.ctx, "fanout: a stored copy is not readable", "slice", c.cfg.Slice, "session", name, "copy", seq, "error", err)
		return
	}
	if s.sent == nil {
		c.landed(s, r)
		return
	}
	s.seen = append(s.seen, seenCopy{r: r, w: c.front.found(r)})
}

func mailboxSession(subject string) (string, bool) {
	rest, ok := strings.CutPrefix(subject, native.SessionMailboxPrefix)
	if !ok {
		return "", false
	}
	name, _, _ := strings.Cut(rest, ".")
	return name, true
}

func (c *core) landed(s *session, r copywrite.Result) {
	s.seen = append(s.seen, seenCopy{r: r, w: c.front.found(r)})
	c.takeSeen(s)
	c.writeRow(s)
}

func (c *core) takeSeen(s *session) {
	for _, seen := range s.seen {
		if seen.r.Answer.Seq > s.row.Copy {
			c.noneCanLand(s)
			applyCopy(&s.row, seen.r)
			s.tell = true
		}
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
		if err == nil && store.id != c.mailboxID {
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
	if header.Kind == native.CopyKindGap {
		r.Gap, err = native.DecodeFanoutGap(raw.Data)
	}
	return r, err
}
