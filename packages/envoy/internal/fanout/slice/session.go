package slice

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrRowContradicts ends Run where a row that this claim did not write holds other state than the claim
// stored, and not only a former owner's later copy. The slice then has to be taken over anew, by the rules of a new owner.
var ErrRowContradicts = errors.New("slice: a row holds state that this claim did not store")

type session struct {
	name     string
	row      native.FanoutRow
	source   string
	revision uint64
	rowCopy  uint64
	waiting  []due
	writing  bool
	queued   bool

	open      []*openCopy
	sent      *openCopy
	unsettled []*copyWork
	settling  bool
	tell      bool
	seen      []seenCopy
	late      []lateCopy
	heldBack  bool

	judged, judging bool
	wanted          bool
	gapFirst        bool
	named           *native.FanoutListEntry
	passed, entry   *StoredList
	missing         *missingList

	lists  []StoredList
	behind *behind
	again  string
	starts []*starting
}

type missingList struct{ at, last uint64 }

type openCopy struct {
	copy     route.Copy
	m        route.Message
	earlier  []string
	last     bool
	own      bool
	rowLost  bool
	from     uint64
	unjudged bool
	work     *logWork
	flight   *copyWork
	owed     *owing
}

type due struct {
	work *logWork
	copy *copyWork
	owed *owing
	then func()
}

func bySession(m route.Message, copies []route.Copy) map[string][]*openCopy {
	if len(copies) == 0 {
		return nil
	}
	of := make(map[string][]*openCopy, len(copies))
	for _, c := range copies {
		o := &openCopy{copy: c, m: m, last: true}
		if before := of[c.Session]; len(before) > 0 {
			previous := before[len(before)-1]
			previous.last = false
			o.earlier = append(slices.Clone(previous.earlier), previous.copy.MessageID)
		}
		of[c.Session] = append(of[c.Session], o)
	}
	return of
}

func (l StoredList) firstSeq() uint64 {
	if l.Entry.FirstSeq != 0 {
		return l.Entry.FirstSeq
	}
	return l.Entry.Seq
}

func (l StoredList) counts() uint64 { return cmp.Or(l.from, l.firstSeq()) }

func (s *session) addList(list StoredList) {
	at, stands := slices.BinarySearchFunc(s.lists, list, func(a, b StoredList) int { return cmp.Compare(a.Entry.Seq, b.Entry.Seq) })
	if !stands {
		s.lists = slices.Insert(s.lists, at, list)
	}
}

func (s *session) keepList(list StoredList) {
	s.addList(list)
	oldest := list.Entry.Seq
	if len(s.open) > 0 {
		oldest = min(oldest, s.open[0].m.Seq)
	}
	for len(s.lists) > 1 && s.lists[1].counts() <= oldest {
		s.lists = slices.Delete(s.lists, 0, 1)
	}
}

func (s *session) listAt(seq uint64) (StoredList, bool) {
	for _, list := range slices.Backward(s.lists) {
		if list.counts() <= seq {
			return list, true
		}
	}
	return StoredList{}, false
}

func (s *session) holdsUpTo(seq uint64) bool {
	for _, o := range s.open {
		if o.work != nil {
			return o.m.Seq <= seq
		}
	}
	return false
}

func (s *session) take(r copywrite.Result) (raised bool) {
	if r.Answer.Seq <= s.row.Copy {
		if raised = raiseSource(&s.row, r); raised {
			s.source = r.Header.MessageID
		}
		return raised
	}
	before := s.row.LogSeq
	applyCopy(&s.row, r)
	if r.Gap.LastLostLogSeq > before || r.Header.LogSeq != 0 && r.Header.LogSeq == s.row.LogSeq {
		s.source = r.Header.MessageID
	}
	return false
}

func (s *session) reachedBy(below copywrite.Result) {
	s.take(below)
	if sameStay(&s.row, below) && s.row.LogSeq == max(below.Header.LogSeq, below.Gap.LastLostLogSeq) {
		s.source = below.Header.MessageID
	}
}

func (s *session) takeRow(stored native.FanoutRow) {
	own := s.row
	s.row = cloneRow(stored)
	s.row.List, s.row.PreviousList = own.List, own.PreviousList
	s.row.FromChange, s.row.FromListLogSeq = own.FromChange, own.FromListLogSeq
	s.row.SubagentBeforeList, s.row.ReadyOwed = own.SubagentBeforeList, own.ReadyOwed
	s.row.RemovalSeq = max(own.RemovalSeq, stored.RemovalSeq)
	s.source, s.tell = "", true
	if !stored.Gap {
		s.source = stored.MessageID
	}
}

func (s *session) has(o *openCopy) bool {
	if o.rowLost {
		return s.row.MessageID == o.copy.MessageID
	}
	return covered(&s.row, s.source, o.copy, o.m, o.earlier)
}

func (c *core) maySend(s *session) bool {
	return !s.heldBack && !s.settling && (s.behind == nil || s.behind.stored) && len(c.short) == 0 && !c.signed
}

func (c *core) send(s *session) {
	for s.sent == nil && len(s.open) > 0 && c.maySend(s) {
		o := s.open[0]
		if o.unjudged || s.starting() != nil && !o.own || !c.ready(s) {
			return
		}
		if s.has(o) {
			s.open = s.open[1:]
			s.gapFirst = s.gapFirst && !o.own
			c.r.count.covered.Add(1)
			c.served(s, s.row.Copy, due{work: o.work, owed: o.owed})
			continue
		}
		s.sent, o.flight = o, c.front.beginCopy()
		if s.tell {
			s.tell = !c.d.Writer.Known(s.name, s.row.Copy, s.row.StoredAt)
		}
		c.r.holds.copyDue(s.name, o.m.Seq)
		c.d.Writer.Send(o.copy, o.m, func(r copywrite.Result) {
			c.r.holds.copyAnswered(s.name, o.m.Seq)
			c.r.queue.put(func() { c.copied(s, o, r) })
		})
	}
}

func (c *core) copied(s *session, o *openCopy, r copywrite.Result) {
	s.sent = nil
	if r.Answer.Outcome == copywrite.HeldBack {
		s.heldBack = true
		c.r.count.heldBack.Add(1)
		slog.ErrorContext(c.ctx, "fanout: a message has no copy although a later number of its session stands, so the session and its slice's place wait",
			"slice", c.cfg.Slice, "session", s.name, "log_seq", o.m.Seq, "entry", r.Answer.Seq)
		return
	}
	if r.Answer.Outcome != copywrite.Stored {
		c.takeSeen(s)
		c.writeRow(s)
	}
	switch r.Answer.Outcome {
	case copywrite.Stored:
		if r.Header.LogID != c.logID && r.Header.MessageID == o.copy.MessageID && r.Header.LogSeq == o.m.Seq {
			r.Header.LogID, r.Header.LogTime = c.logID, o.m.StoredAt
		}
		r = c.sourceUnderPresent(r)
		if len(s.open) > 0 && s.open[0] == o {
			s.open = s.open[1:]
		}
		if r.Header.MessageID == o.copy.MessageID {
			c.r.count.copies.Add(1)
		} else {
			c.r.count.covered.Add(1)
		}
		c.front.stored(o.flight, r.Answer.Seq, r.Header.LogID, r.Header.LogSeq, r.Header.LogTime)
		c.noneCanLand(s)
		raised := s.take(r)
		c.takeSeen(s)
		s.gapFirst = s.gapFirst && !o.own
		if o.last && o.copy.Kind == native.SessionMailCopyKindProjectRemoved {
			s.row.RemovalSeq = max(s.row.RemovalSeq, o.m.Seq)
		}
		if d := (due{work: o.work, copy: o.flight, owed: o.owed}); raised {
			c.rowOwed(s, d)
		} else {
			c.served(s, r.Answer.Seq, d)
		}
		c.send(s)
		c.storeChanged()
		return
	case copywrite.NotSent:
		c.front.cannotLand(o.flight)
		if s.behind == nil {
			c.stop(fmt.Errorf("slice: the copy writer took no copy: %w", r.Err))
		}
		return
	}
	s.unsettled = append(s.unsettled, o.flight)
	s.tell = true
	s.settling = true
	reason := native.FanoutBehindCopiesInLine
	switch {
	case r.Cause == copywrite.LowerNumber:
		c.doubt(s)
		return
	case r.Cause == copywrite.RecoveryRequired:
		slog.ErrorContext(c.ctx, "fanout: a session's mailbox contradicts its newest copy, so the session waits",
			"slice", c.cfg.Slice, "session", s.name, "copy", s.row.Copy, "error", r.Err)
		c.later(func() { c.doubt(s) })
	case r.Answer.Outcome == copywrite.Refused:
		reason = native.FanoutBehindMailboxRefuses
		fallthrough
	default:
		c.later(func() { c.settle(s) })
	}
	c.fallBehind(s, reason)
}

func (c *core) noneCanLand(s *session) {
	for _, w := range s.unsettled {
		c.front.cannotLand(w)
	}
	s.unsettled = nil
}

func (c *core) settle(s *session) {
	known := s.row.Copy
	c.work(func(ctx context.Context) func() {
		newest, err := c.newestCopy(ctx, s.name, known)
		if err != nil {
			slog.WarnContext(ctx, "fanout: a session's newest copy is not readable", "slice", c.cfg.Slice, "session", s.name, "error", err)
			return func() { c.later(func() { c.settle(s) }) }
		}
		return func() {
			s.settling = false
			if newest.Answer.Seq > s.row.Copy {
				c.landed(s, newest)
			}
			s.tell = !c.d.Writer.Known(s.name, s.row.Copy, s.row.StoredAt)
			c.send(s)
		}
	})
}

type storedEntry struct {
	copywrite.Result
	below *copywrite.Result
	gaps  []copywrite.Result
	named []readMessage
}

func (c *core) withSource(ctx context.Context, raw *nats.RawStreamMsg, r copywrite.Result) (storedEntry, error) {
	entry := storedEntry{Result: c.sourceUnderPresent(r), named: namedBy(r, raw.Data, c.logID)}
	floor, gaps, err := copywrite.Floor(raw, func(seq uint64) (*nats.RawStreamMsg, error) { return c.entries.at(ctx, seq) })
	entry.gaps = gaps
	if err == nil && floor != nil && floor.Header.Kind == native.SessionLiveGap {
		var below []copywrite.Result
		below, err = c.gapsBelow(ctx, *floor)
		entry.gaps = append(entry.gaps, below...)
	}
	if err != nil || floor == nil || floor.Answer.Seq == r.Answer.Seq {
		return entry, err
	}
	below := c.sourceUnderPresent(*floor)
	entry.below, entry.named = &below, append(entry.named, namedBy(*floor, nil, c.logID)...)
	return entry, nil
}

func (c *core) gapsBelow(ctx context.Context, gap copywrite.Result) ([]copywrite.Result, error) {
	var gaps []copywrite.Result
	stay := native.FanoutRow{LogID: gap.Header.LogID, Change: gap.Header.Change}
	for r := gap; r.Before != 0 && r.Before < r.Answer.Seq; {
		raw, err := c.entries.at(ctx, r.Before)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return gaps, nil
		}
		if err != nil {
			return nil, err
		}
		if r, err = resultOf(raw); err != nil {
			return gaps, nil
		}
		switch own := sameStay(&stay, r); {
		case own && r.Header.Kind == native.SessionLiveGap:
			gaps = append(gaps, r)
		case own && r.Header.Kind != native.SessionMailCopyKindProjectRemoved, r.Header.LogID == stay.LogID && r.Header.Change < stay.Change:
			return gaps, nil
		}
	}
	return gaps, nil
}

func (c *core) newestCopy(ctx context.Context, name string, known uint64) (storedEntry, error) {
	raw, err := c.entries.mail.Newest(ctx, name)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return storedEntry{}, nil
	}
	if err != nil {
		return storedEntry{}, err
	}
	r, err := resultOf(raw)
	if err != nil {
		return storedEntry{}, err
	}
	entry, err := c.withSource(ctx, raw, r)
	if err == nil && r.Answer.Seq > max(known, c.compared) {
		err = c.compareNamed(ctx, entry.named)
	}
	return entry, err
}

func (c *core) served(s *session, copy uint64, d due) {
	if copy <= s.rowCopy {
		c.complete(s, d)
		return
	}
	c.rowOwed(s, d)
}

func (c *core) complete(s *session, d due) {
	if d.copy != nil {
		d.copy.row = true
	}
	if d.work != nil {
		c.front.complete(d.work)
	}
	if d.owed != nil {
		d.owed.left--
		c.gave(s, d.owed)
	}
	if d.then != nil {
		d.then()
	}
}

type rowWrite struct {
	s    *session
	row  native.FanoutRow
	on   uint64
	dues []due
}

func (c *core) rowOwed(s *session, d due) {
	s.waiting = append(s.waiting, d)
	c.writeRow(s)
}

func (c *core) writeRow(s *session) {
	if s.writing || len(s.waiting) == 0 || !c.ready(s) || s.gapFirst {
		return
	}
	if c.rowsOpen >= c.cfg.RowWrites {
		if !s.queued {
			s.queued = true
			c.rowQueue = append(c.rowQueue, s)
		}
		return
	}
	s.writing = true
	c.rowsOpen++
	w := &rowWrite{s: s, row: cloneRow(s.row), on: s.revision, dues: s.waiting}
	s.waiting = nil
	c.storeRow(w)
}

func (c *core) storeRow(w *rowWrite) {
	c.work(func(ctx context.Context) func() {
		if _, err := w.row.Encode(); err != nil {
			return func() { c.rowHasNoForm(w, err) }
		}
		answer, err := c.d.State.WriteRow(ctx, c.cfg.Slice, w.s.name, w.row, w.on)
		if err == nil && answer.Outcome == state.Stored {
			return func() { c.rowStored(w, answer.Seq) }
		}
		stands, err := c.standingRow(ctx, w, answer)
		if err != nil {
			slog.WarnContext(ctx, "fanout: a row has no answer and is tried again", "slice", c.cfg.Slice, "session", w.s.name, "error", err)
			return func() { c.later(func() { c.storeRow(w) }) }
		}
		return func() { c.rowStands(w, stands) }
	})
}

func (c *core) rowHasNoForm(w *rowWrite, err error) {
	slog.ErrorContext(c.ctx, "fanout: a row does not fit its stored form, so it waits for the session's next change and holds its slice's place",
		"slice", c.cfg.Slice, "session", w.s.name, "copy", w.row.Copy, "error", err)
	w.s.waiting, w.s.writing = append(w.dues, w.s.waiting...), false
	c.rowsOpen--
	c.writeQueued()
}

type standingRow struct {
	row              *native.FanoutRow
	revision         uint64
	owner            state.Owner
	logID, mailboxID string
}

func (c *core) standingRow(ctx context.Context, w *rowWrite, answer state.Answer) (standingRow, error) {
	row, revision, err := c.d.State.ReadRow(ctx, c.cfg.Slice, w.s.name)
	stands := standingRow{row: &row, revision: revision}
	if errors.Is(err, nats.ErrKeyNotFound) {
		stands.row, stands.revision, err = nil, answer.Seq, nil
	}
	if err != nil && revision == 0 {
		return stands, err
	}
	stands.owner, err = c.d.State.ReadOwner(ctx, c.cfg.Slice)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		return stands, err
	}
	log, err := storeOf(ctx, c.d.Log, bus.Stream)
	if err != nil {
		return stands, err
	}
	mailboxes, err := storeOf(ctx, c.d.Mailboxes, native.MailboxStream)
	stands.logID, stands.mailboxID = log.id, mailboxes.id
	return stands, err
}

func (c *core) rowStands(w *rowWrite, stands standingRow) {
	switch {
	case stands.owner.Process != c.owner.Process:
		c.stop(ErrClaimLost)
		return
	case stands.logID != c.stores.Log.Now.Stream || stands.mailboxID != c.stores.Mailboxes.Now.Stream:
		c.stop(ErrStoreChanged)
		return
	}
	if stands.revision != w.on {
		switch compareRow(stands.row, w.row, c.mailboxID) {
		case standingOlder:
			c.r.count.olderRows.Add(1)
			slog.ErrorContext(c.ctx, "fanout: an older row stood in place of the one the slice stored, and is written back whole",
				"slice", c.cfg.Slice, "session", w.s.name, "revision", stands.revision, "copy", w.row.Copy)
		case standingNewer:
			slog.WarnContext(c.ctx, "fanout: a former owner stored a row with a later copy, and the slice goes on from that copy",
				"slice", c.cfg.Slice, "session", w.s.name, "revision", stands.revision, "copy", stands.row.Copy, "own", w.row.Copy)
			if stands.row.Copy > w.s.row.Copy {
				c.noneCanLand(w.s)
				w.s.takeRow(*stands.row)
			}
			w.row = cloneRow(w.s.row)
		case standingOther:
			c.stop(fmt.Errorf("%w: slice %d, revision %d", ErrRowContradicts, c.cfg.Slice, stands.revision))
			return
		}
	}
	w.on = stands.revision
	c.storeRow(w)
}

func (c *core) rowStored(w *rowWrite, revision uint64) {
	s := w.s
	newer := w.row.Copy > s.rowCopy
	s.revision, s.rowCopy, s.writing = revision, w.row.Copy, false
	c.rowsOpen--
	c.r.count.rows.Add(1)
	for _, d := range w.dues {
		c.complete(s, d)
	}
	if newer && c.d.Stored != nil {
		c.d.Stored(s.name, cloneRow(w.row))
	}
	c.writeRow(s)
	c.writeQueued()
}

func (c *core) writeQueued() {
	for len(c.rowQueue) > 0 && c.rowsOpen < c.cfg.RowWrites {
		next := c.rowQueue[0]
		c.rowQueue = c.rowQueue[1:]
		next.queued = false
		c.writeRow(next)
	}
}
