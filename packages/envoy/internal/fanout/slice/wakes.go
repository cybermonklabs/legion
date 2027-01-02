package slice

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/notice"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Recorded is what the session records say of a session at their leader. Newest is its newest list entry, nil
// where it has none. Place and OthersPlace are the mailbox numbers up to which the session and its successors
// have handled its mailbox.
type Recorded struct {
	Newest             *route.ListEntry
	Place, OthersPlace uint64
}

// Records reads the session records at their leader. It fails where a record cannot be read, or cannot be
// trusted yet because the records came back from a backup: nobody is woken then.
type Records interface {
	Recorded(ctx context.Context, session string) (Recorded, error)
}

// Wakes is what a slice wakes absent sessions with, and tells a project's daemon of a session's new path. All
// of its fields are required but Border and Clock.
//
// Publisher stores a wake on the lanes of a project. Project reads the token of the project whose daemon runs a
// session, "" where it has none, and fails where that cannot be read. PrivateProjects gives the names of the
// private projects from memory, because a wake that holds the slice's place asks it at each try, and fails while
// they are not known or too old to count. Border is when the log takes daemon instructions, zero where that is
// not set.
type Wakes struct {
	Publisher       notice.Publisher
	Presences       notice.Presences
	Records         Records
	Project         func(ctx context.Context, session string) (project string, err error)
	PrivateProjects func() (names []string, err error)
	Border          time.Time
	Clock           clock.Clock
}

type wakes struct {
	c       *core
	d       Wakes
	notices *notice.Notices
	held    map[notice.Copy]*logWork
	backlog uint64
}

func newWakes(c *core, d *Wakes) *wakes {
	if d == nil {
		return nil
	}
	w := &wakes{c: c, d: *d, held: make(map[notice.Copy]*logWork)}
	if w.d.Clock == nil {
		w.d.Clock = clock.Real()
	}
	w.notices = notice.New(d.Publisher, notice.Config{Presences: d.Presences, Slice: w, Border: d.Border, Clock: w.d.Clock})
	return w
}

func (w *wakes) begin(start Start) {
	if w == nil {
		return
	}
	w.backlog = start.backlog
	for name, s := range w.c.sessions {
		if w.holdsMail(s) {
			w.notices.TakeUp(causeOf(name, s.row))
		}
		if s.row.ReadyOwed != nil {
			w.notices.OweReady(name, *s.row.ReadyOwed)
		}
	}
	w.passed(start.Place)
	w.c.workers.Add(1)
	go func() {
		defer w.c.workers.Done()
		_ = w.notices.Run(w.c.ctx)
	}()
}

func causeOf(session string, row native.FanoutRow) notice.Copy {
	return notice.Copy{Session: session, LogID: row.LogID, LogSeq: row.LogSeq}
}

func (w *wakes) holdsMail(s *session) bool {
	return s != nil && s.row.Copy != 0 && w.c.now().Sub(time.Unix(0, s.row.StoredAt)) < look.Kept
}

func (w *wakes) copied(session string, row native.FanoutRow) {
	if w != nil {
		w.notices.Copied(causeOf(session, row))
	}
}

// withoutList wakes a session that gets no copy of m. Until the wake is settled, m holds the slice's place, so a
// new owner reads m again. What the log held before fan-out's first start wakes nobody: the old path woke for it.
func (w *wakes) withoutList(session string, m route.Message, work *logWork) {
	if w == nil || m.Seq <= w.backlog {
		return
	}
	cause := notice.Copy{Session: session, LogID: m.LogID, LogSeq: m.Seq}
	work.open++
	w.held[cause] = work
	w.notices.WakeWithoutList(cause, m.StoredAt)
}

func (w *wakes) passed(place native.FanoutPlace) {
	if w != nil {
		w.notices.Passed(place.LogSeq, place.LogAt)
	}
}

func (w *wakes) oweReady(s *session, list StoredList) {
	if w != nil && list.Entry.Kind == route.EntryList && w.c.isNewer(s.named, list) {
		s.row.ReadyOwed = w.notices.OweReady(s.name, native.FanoutListID{LogSeq: list.ownSeq(), WriteID: list.Entry.WriteID})
	}
}

func (w *wakes) oweReadyAgain(s *session) {
	if s.passed != nil {
		w.oweReady(s, *s.passed)
	} else if s.entry != nil {
		w.oweReady(s, *s.entry)
	}
}

func (w *wakes) movedBack(s *session) {
	if w != nil {
		s.row.ReadyOwed = nil
		w.notices.Forget(s.name)
	}
}

func asked[T any](ctx context.Context, r *Runner, question func() T) (T, error) {
	answered := make(chan T, 1)
	r.queue.put(func() { answered <- question() })
	select {
	case answer := <-answered:
		return answer, nil
	case <-ctx.Done():
		var none T
		return none, ctx.Err()
	}
}

func (w *wakes) End(ctx context.Context, mailbox string) (string, error) {
	return asked(ctx, w.c.r, func() string {
		if !w.holdsMail(w.c.sessions[mailbox]) {
			return ""
		}
		end, _ := w.c.route.End(mailbox, w.c.now().UnixNano())
		return end
	})
}

func (w *wakes) Unread(ctx context.Context, mailbox string) (session string, isUnread bool, err error) {
	newest, err := asked(ctx, w.c.r, func() uint64 { return w.c.sessions[mailbox].row.Copy })
	if err != nil {
		return "", false, err
	}
	record, err := w.recorded(ctx, mailbox)
	if err != nil {
		return "", false, err
	}
	kind := ""
	if record.Newest != nil {
		kind = record.Newest.Kind
	}
	isUnread, err = w.holdsUnread(ctx, newest, max(record.Place, record.OthersPlace), kind == route.EntryHandover)
	if err != nil || !isUnread || kind == route.EntryMoveBackEnd {
		return "", isUnread, err
	}
	session, err = route.EndOf(mailbox, func(name string) (*route.ListEntry, error) {
		if name == mailbox {
			return record.Newest, nil
		}
		next, err := w.recorded(ctx, name)
		return next.Newest, err
	})
	return session, true, err
}

func (w *wakes) recorded(ctx context.Context, session string) (Recorded, error) {
	ctx, cancel := context.WithTimeout(ctx, w.c.step)
	defer cancel()
	return w.d.Records.Recorded(ctx, session)
}

func (w *wakes) holdsUnread(ctx context.Context, newest, handled uint64, isReplaced bool) (bool, error) {
	for seq := newest; seq > handled; {
		raw, err := w.c.entries.at(ctx, seq)
		switch {
		case errors.Is(err, errDamaged):
			return true, nil
		case errors.Is(err, nats.ErrMsgNotFound):
			return false, nil
		}
		if err != nil {
			return false, err
		}
		header, err := native.ParseCopyHeader(raw.Header)
		if err != nil {
			return false, err
		}
		if header.Kind != native.SessionLiveGap {
			isInput, err := isDaemonInput(raw.Data)
			if err != nil || !isInput || !isReplaced {
				return err == nil, err
			}
		}
		if header.MailboxBefore >= seq {
			slog.ErrorContext(ctx, "fanout: an entry of a mailbox names no earlier one before it, so the mail under it counts as unread", "slice", w.c.cfg.Slice, "copy", seq, "before", header.MailboxBefore)
			return true, nil
		}
		seq = header.MailboxBefore
	}
	return false, nil
}

func isDaemonInput(body []byte) (bool, error) {
	var mail struct {
		OriginSubject string `json:"origin_subject"`
	}
	err := json.Unmarshal(body, &mail)
	return native.ParseAgentInputSubject(mail.OriginSubject).Class == native.AgentInputInFamily, err
}

func (w *wakes) Project(ctx context.Context, session string) (project string, err error) {
	return w.d.Project(ctx, session)
}

func (w *wakes) PrivateProjects() (names []string, err error) { return w.d.PrivateProjects() }

func (w *wakes) WakeOwed(cause notice.Copy) {
	w.c.r.queue.put(func() {
		if work := w.holds(cause); work != nil && w.held[cause] == nil {
			work.open++
			w.held[cause] = work
		}
	})
}

func (w *wakes) WakeDone(cause notice.Copy) {
	w.c.r.queue.put(func() {
		if work := w.held[cause]; work != nil {
			delete(w.held, cause)
			w.c.front.complete(work)
		}
	})
}

// letGo ends the hold of each wake for a message up to seq. The wake is still tried, but only by this owner.
func (w *wakes) letGo(seq uint64) {
	if w == nil {
		return
	}
	for cause, work := range w.held {
		if cause.LogSeq <= seq {
			delete(w.held, cause)
			w.c.front.complete(work)
		}
	}
}

func (w *wakes) holds(cause notice.Copy) *logWork {
	if cause.LogID != w.c.logID {
		return nil
	}
	return w.c.front.at(cause.LogSeq)
}

func (w *wakes) ReadyAccepted(session string, list native.FanoutListID) {
	w.c.r.queue.put(func() {
		if s := w.c.sessions[session]; s.row.ReadyOwed != nil && s.row.ReadyOwed.WriteID == list.WriteID {
			s.row.ReadyOwed = nil
			w.c.rowOwed(s, due{})
		}
	})
}

func (w *wakes) Failed(err error) {
	slog.WarnContext(w.c.ctx, "fanout: a wake or a notice to a daemon did not go out", "slice", w.c.cfg.Slice, "error", err)
}
