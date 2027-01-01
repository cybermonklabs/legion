package slice

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	everyEntry = math.MaxUint64
	provedKept = 1000
)

// finding is what a session's mailbox says of a copy that the session is due.
type finding int

const (
	// absent is a copy that goes out: nothing later of its stay stands.
	absent finding = iota
	// given is one that the session has, itself or by a gap that covers its message.
	given
	// hidden is one that never came to stand, although a later one of its stay does.
	hidden
	// contradicted is one at whose log number the mailbox names another message.
	contradicted
	// unproved is one below everything that was read of the mailbox.
	unproved
)

type namedMessage struct {
	at, change   uint64
	gap, earlier bool
}

type coveringGap struct {
	through uint64
	at      int64
}

type standingGap struct {
	gap    native.FanoutGap
	at     int64
	change uint64
	id     string
}

func gapOf(r copywrite.Result) standingGap {
	return standingGap{gap: r.Gap, at: r.At, change: r.Header.Change, id: r.Header.MessageID}
}

// proof is what a session's mailbox proves of each message of the log above one number. Its stored times are in
// milliseconds, but for those of the gaps, which a message's own stored time is compared with.
type proof struct {
	above   uint64
	newest  uint64
	ids     map[string]bool
	named   map[uint64][]namedMessage
	highest map[uint64]uint64
	covers  []coveringGap
	gaps    []standingGap
	before  uint64
	served  struct{ through, change uint64 }
	stay    uint64
	// older are the gaps below the entries that prove something, down to those stored at gapsFrom.
	older    []standingGap
	gapsFrom uint64
}

func ofMessage(kind string) bool {
	return kind != native.SessionLiveGap && kind != native.SessionMailCopyKindProjectRemoved
}

func newProof(above uint64) *proof {
	return &proof{above: above, gapsFrom: everyEntry, ids: make(map[string]bool), named: make(map[uint64][]namedMessage), highest: make(map[uint64]uint64)}
}

// take adds an entry of the mailbox. bound is the highest number under the entry's log identity that means the
// same message now, and everyEntry where that identity is the present one.
func (p *proof) take(r copywrite.Result, bound uint64) {
	p.newest, p.stay = max(p.newest, r.Answer.Seq), max(p.stay, r.Header.Change)
	message := ofMessage(r.Header.Kind)
	if !message {
		if p.ids[r.Header.MessageID] {
			return
		}
		p.ids[r.Header.MessageID] = true
	}
	switch earlier := bound != everyEntry; {
	case r.Header.Kind == native.SessionLiveGap:
		p.gaps = append(p.gaps, gapOf(r))
		if r.Gap.LastLostLogSeq != 0 {
			p.covers = append(p.covers, coveringGap{through: min(r.Gap.LastLostLogSeq, bound), at: r.At})
		}
		if seq := r.Gap.LogSeq; seq != 0 && seq <= bound {
			p.named[seq] = append(p.named[seq], namedMessage{at: millis(r.Gap.LogTime), change: r.Header.Change, gap: true, earlier: earlier})
		}
	case !message:
	case r.Header.LogSeq > bound:
		p.before = max(p.before, millis(r.Header.LogTime))
	default:
		p.named[r.Header.LogSeq] = append(p.named[r.Header.LogSeq], namedMessage{at: millis(r.Header.LogTime), change: r.Header.Change, earlier: earlier})
		p.highest[r.Header.Change] = max(p.highest[r.Header.Change], r.Header.LogSeq)
	}
}

// takeServed adds the copy at which a takeover stops to read: what the session was due up to it was settled
// before the mailbox place passed it.
func (p *proof) takeServed(r copywrite.Result, bound uint64) {
	switch {
	case r.Header.Kind == native.SessionLiveGap:
	case bound != everyEntry:
		p.before = max(p.before, millis(r.Header.LogTime))
	default:
		p.served.through, p.served.change = r.Header.LogSeq, r.Header.Change
	}
}

// of finds a copy of m. missing says that it is a gap in the place of a copy of m.
func (p *proof) of(c route.Copy, m route.Message, missing bool) finding {
	at := millis(m.StoredAt)
	switch {
	case !ofMessage(c.Kind) && p.has(c):
		return given
	case !missing && !ofMessage(c.Kind):
		return p.below(c, m)
	}
	for _, n := range p.named[m.Seq] {
		switch {
		case n.at == at && (n.gap || n.change == c.Change):
			return given
		case n.at != at && !n.earlier:
			return contradicted
		}
	}
	switch {
	case slices.ContainsFunc(p.covers, func(g coveringGap) bool { return g.through >= m.Seq && g.at >= m.StoredAt }),
		p.before >= at && p.before != 0:
		return given
	}
	if found := p.below(c, m); found != absent || missing || p.highest[c.Change] <= m.Seq {
		return found
	}
	return hidden
}

func (p *proof) below(c route.Copy, m route.Message) finding {
	switch {
	case p.served.through >= m.Seq && p.served.change >= c.Change, p.stay > c.Change:
		return given
	case m.Seq <= p.above:
		return unproved
	}
	return absent
}

func (p *proof) forget(through uint64) *proof {
	kept := newProof(max(p.above, through))
	kept.newest, kept.stay, kept.highest, kept.gaps, kept.before, kept.served = p.newest, p.stay, p.highest, p.gaps, p.before, p.served
	kept.older, kept.gapsFrom = p.older, p.gapsFrom
	kept.covers = slices.DeleteFunc(p.covers, func(g coveringGap) bool { return g.through <= through })
	return kept
}

func (p *proof) standing() []standingGap { return slices.Concat(p.older, p.gaps) }

func (p *proof) has(c route.Copy) bool {
	if p.ids[c.MessageID] || c.Kind != native.SessionLiveGap {
		return p.ids[c.MessageID]
	}
	gap, err := native.DecodeFanoutGap(c.Body)
	return err == nil && gap.LastLostLogSeq != 0 && p.tells(gap, c.Change)
}

func (p *proof) tells(gap native.FanoutGap, change uint64) bool {
	return slices.ContainsFunc(p.gaps, func(g standingGap) bool {
		return g.gap.Reason == gap.Reason && g.change == change && g.gap.LastLostLogSeq >= gap.LastLostLogSeq
	})
}

// reach says how far down a session's mailbox is read: to the first copy of a message at or below above, to
// known, the newest entry whose own predecessors are known, or at a takeover to the first copy or numbered gap
// at or below place. Where gapsFrom is not 0, the gaps below that are read too, down to the first entry stored no
// later than that time.
type reach struct{ above, known, place, gapsFrom uint64 }

type walk struct {
	entries map[uint64]*nats.RawStreamMsg
	read    []copywrite.Result
	served  bool
	older   []standingGap
	damaged bool
}

// tellsOfDamage says whether a gap that was read above the damaged entry tells of it: one that begins as long
// before its own writing as the mailboxes keep an entry. The session reads it behind that entry's place.
func (w walk) tellsOfDamage() bool {
	tells := func(g standingGap) bool {
		return (g.gap.Reason == native.FanoutGapRowLost || g.gap.Reason == native.FanoutGapStoodStill) &&
			g.gap.Since <= look.NewJudge().RowLostSince(time.Unix(0, g.at).Add(look.LossMargin))
	}
	return slices.ContainsFunc(w.older, tells) || slices.ContainsFunc(w.read, func(r copywrite.Result) bool {
		return r.Header.Kind == native.SessionLiveGap && tells(gapOf(r))
	})
}

func (c *core) bound(logID string) uint64 {
	if logID == c.logID {
		return everyEntry
	}
	of, _ := look.ParseIdentity(logID)
	through, _ := c.stores.Log.Bound(of)
	return through
}

func (c *core) down(ctx context.Context, newest *nats.RawStreamMsg, to reach) (walk, error) {
	s, err := c.downToProof(ctx, newest, to)
	if err != nil || to.gapsFrom == 0 || len(s.read) == 0 {
		return s, err
	}
	for above := s.read[len(s.read)-1]; above.Before != 0 && above.Before < above.Answer.Seq; {
		raw, err := c.entries.at(ctx, above.Before)
		if errors.Is(err, nats.ErrMsgNotFound) {
			s.damaged = errors.Is(err, errDamaged)
			return s, nil
		}
		if err != nil {
			return s, err
		}
		if above, err = resultOf(raw); err != nil || millis(above.At) <= to.gapsFrom {
			return s, nil
		}
		if above.Header.Kind == native.SessionLiveGap {
			s.older = append(s.older, gapOf(above))
		}
	}
	return s, nil
}

func (c *core) downToProof(ctx context.Context, newest *nats.RawStreamMsg, to reach) (walk, error) {
	s := walk{entries: make(map[uint64]*nats.RawStreamMsg)}
	mailbox := newest.Subject[:strings.LastIndex(newest.Subject, ".")+1]
	for raw := newest; ; {
		r, err := resultOf(raw)
		if err == nil && !strings.HasPrefix(raw.Subject, mailbox) {
			err = errors.New("the entry is of another session")
		}
		if err != nil {
			slog.ErrorContext(ctx, "fanout: an entry of a mailbox cannot be read, so nothing under it counts as served", "slice", c.cfg.Slice, "copy", raw.Sequence, "error", err)
			return s, nil
		}
		s.entries[raw.Sequence], s.read = raw, append(s.read, r)
		bound := c.bound(r.Header.LogID)
		message := ofMessage(r.Header.Kind)
		switch {
		case r.Answer.Seq <= to.place && (message || r.Gap.LastLostLogSeq != 0):
			s.served = true
			return s, nil
		case message && (r.Header.LogSeq <= to.above || r.Header.LogSeq > bound), r.Before <= to.known:
			return s, nil
		case r.Before >= r.Answer.Seq:
			slog.ErrorContext(ctx, "fanout: an entry of a mailbox names no earlier one before it, so nothing under it counts as served", "slice", c.cfg.Slice, "copy", r.Answer.Seq, "before", r.Before)
			return s, nil
		}
		raw, err = c.entries.at(ctx, r.Before)
		if errors.Is(err, nats.ErrMsgNotFound) {
			s.damaged = errors.Is(err, errDamaged)
			return s, nil
		}
		if err != nil {
			return s, err
		}
	}
}

func (c *core) reachOf(s *session) reach {
	if s.proof != nil {
		return reach{above: s.proof.above, known: max(s.proof.newest, s.row.Copy)}
	}
	to := reach{above: c.stretch.start.Seq, place: c.mailServed}
	if s.behind != nil {
		to = reach{above: min(c.stretch.start.Seq, max(s.behind.mark.LogSeq, 1)-1)}
	}
	if s.stood != nil {
		to.gapsFrom = s.stood.asked.Since
	}
	return to
}

func (c *core) prove(s *session, entry storedEntry) {
	fresh := s.proof == nil
	switch {
	case fresh && entry.to == nil:
		return
	case fresh:
		s.proof = newProof(entry.to.above)
		s.proof.older, s.proof.gapsFrom = entry.found.older, cmp.Or(entry.to.gapsFrom, everyEntry)
	}
	known := s.proof.newest
	for i, r := range entry.found.read {
		if !fresh && r.Answer.Seq <= known {
			continue
		}
		bound := c.bound(r.Header.LogID)
		s.proof.take(r, bound)
		if entry.found.served && i == len(entry.found.read)-1 {
			s.proof.takeServed(r, bound)
		}
	}
	if entry.found.damaged && !entry.found.tellsOfDamage() {
		c.tellDamaged(s)
	}
}

func (c *core) finds(s *session, o *openCopy) finding {
	switch {
	case s.proof == nil:
		return unproved
	case o.byID:
		if s.proof.has(o.copy) {
			return given
		}
		return absent
	}
	if found := s.proof.of(o.copy, o.m, o.missing); found != absent || !o.refused {
		return found
	}
	return hidden
}

// settleCopy says whether a copy that a session is due goes out. A copy that the mailbox hides becomes the gap
// that tells of it, and one that the mailbox says nothing certain of waits for a look at the log or for a
// longer way down the mailbox.
func (c *core) settleCopy(s *session, o *openCopy) finding {
	found := c.finds(s, o)
	switch found {
	case hidden:
		if !c.tellMissing(s, o) {
			return given
		}
		return c.finds(s, o)
	case contradicted:
		c.compareSources(s, o)
	case unproved:
		c.proveDeeper(s, max(o.m.Seq, 1)-1)
	}
	return found
}

type contextOf struct {
	route.Rights
	context string
}

func (c contextOf) Context() string { return c.context }

func (c *core) tellMissing(s *session, o *openCopy) bool {
	told, ok := c.gapInPlaceOf(s, o.m, route.ListEntry{Rights: contextOf{context: o.copy.Context}, FirstSeq: o.copy.ListSeq, Change: o.copy.Change})
	if !ok {
		return false
	}
	slog.ErrorContext(c.ctx, "fanout: a session's mailbox holds a later message and no copy of this one, so the session is told of it",
		"slice", c.cfg.Slice, "session", s.name, "log_seq", o.m.Seq)
	o.copy, o.missing, o.refused = told, true, false
	return true
}

func (c *core) gapInPlaceOf(s *session, m route.Message, as route.ListEntry) (route.Copy, bool) {
	gap := native.FanoutGap{Reason: native.FanoutGapCopyMissing, LogSeq: m.Seq, LogTime: m.StoredAt, Since: millis(m.StoredAt)}
	told, err := route.Gap(s.name, as, gap, c.logID)
	if err != nil {
		slog.ErrorContext(c.ctx, "fanout: a gap in the place of a missing copy cannot be written", "slice", c.cfg.Slice, "session", s.name, "log_seq", m.Seq, "error", err)
	}
	return told, err == nil
}

// noCopy is the gap that a session gets for a message of which no copy can be made.
func (c *core) noCopy(s *session, m route.Message) []*openCopy {
	list, ok := s.listAt(m.Seq)
	if !ok && len(s.lists) > 0 {
		list = s.lists[0]
	}
	if list.Entry.Rights == nil {
		slog.ErrorContext(c.ctx, "fanout: a session has no entry by whose rights it can be told of a message without a copy", "slice", c.cfg.Slice, "session", s.name, "log_seq", m.Seq)
		return nil
	}
	told, ok := c.gapInPlaceOf(s, m, list.Entry)
	if !ok {
		return nil
	}
	return []*openCopy{{copy: told, m: m, last: true, missing: true, impossible: true}}
}

func (c *core) compareSources(s *session, o *openCopy) {
	named := []readMessage{{Known: look.Known{LogID: c.logID, Seq: o.m.Seq, StoredAt: o.m.StoredAt}, m: &o.m}}
	for _, n := range s.proof.named[o.m.Seq] {
		if n.at != millis(o.m.StoredAt) && !n.earlier {
			named = append(named, readMessage{Known: look.Known{LogID: c.logID, Seq: o.m.Seq, StoredAt: int64(n.at) * 1e6}})
		}
	}
	s.settling = true
	c.workFor(lookTimeout, func(ctx context.Context) func() {
		err := c.compareNamed(ctx, named)
		return func() {
			slog.ErrorContext(c.ctx, "fanout: a session's mailbox names another message at a number of the log, so the session waits",
				"slice", c.cfg.Slice, "session", s.name, "log_seq", o.m.Seq, "error", err)
			c.later(func() {
				s.settling = false
				c.send(s)
			})
		}
	})
}

func (c *core) proveAgain(s *session) {
	if s.settling {
		c.later(func() { c.proveAgain(s) })
		return
	}
	c.proveDeeper(s, c.stretch.start.Seq)
}

func (c *core) proveDeeper(s *session, above uint64) {
	s.settling, s.proof = true, nil
	to := c.reachOf(s)
	to.above = min(to.above, above)
	row := s.row
	c.walk(func(ctx context.Context) func() {
		newest, err := c.newestCopy(ctx, s.name, row, to)
		if err != nil {
			slog.WarnContext(ctx, "fanout: a session's mailbox is not readable down to a message that it is due", "slice", c.cfg.Slice, "session", s.name, "log_seq", above+1, "error", err)
			return func() { c.later(func() { c.proveDeeper(s, above) }) }
		}
		return func() {
			if newest.Answer.Seq < s.row.Copy {
				c.doubt(s)
				return
			}
			s.settling = false
			if newest.damaged {
				c.tellDamaged(s)
			}
			c.landed(s, newest)
			c.send(s)
		}
	})
}

func (c *core) forgetProof(s *session) {
	if s.sent == nil && len(s.open) == 0 && s.behind == nil && s.proof != nil && len(s.proof.ids)+len(s.proof.named) > provedKept {
		s.proof = s.proof.forget(c.applied)
	}
}
