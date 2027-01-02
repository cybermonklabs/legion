package slice

import (
	"context"

	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Owing is what a slice has read and still owes, each message by its number under LogID and by its stored
// time. A time of zero is not known, and a number of zero in Owed or Late means that there is none.
//
// Read is the last message that the slice has read. Before the first one it is the place at which the slice
// begins, and Begins is true. Owed is the oldest message that the slice still owes to a session, by its place or
// by a mark. Late is the oldest one of which a required copy waits for fan-out itself: in the queue, or for the
// private list. Partial says that a takeover has not read each mark under the log's present identity yet, so
// that an older message can be owed. Stopped is the cause for which the slice stands still, one of those of
// native.FanoutStop, and empty while it goes on.
type Owing struct {
	LogID      string
	Read       look.Known
	Begins     bool
	Owed, Late look.Known
	Partial    bool
	Stopped    string
}

// Owing gives what the slice owes now. The slice's own goroutine answers, so a slice that hangs or has ended
// gives no answer before ctx ends.
func (r *Runner) Owing(ctx context.Context) (Owing, error) {
	return asked(ctx, r, r.core.owing)
}

func (c *core) owing() Owing {
	o := Owing{LogID: c.logID, Read: c.placedAt().Known, Begins: true, Stopped: c.stopCause}
	switch {
	case c.lastRead.Seq > 0 && c.lastRead.Seq >= max(c.read, c.placed.LogSeq):
		o.Read, o.Begins = c.lastRead.Known, false
	case c.read > c.placed.LogSeq:
		o.Read = look.Known{LogID: c.logID, Seq: c.read}
	}
	above := func(oldest *look.Known, seq uint64, at int64) {
		if seq > c.placed.LogSeq {
			older(oldest, look.Known{LogID: c.logID, Seq: seq, StoredAt: at})
		}
	}
	for _, w := range c.front.logs {
		if w.open > 0 {
			above(&o.Owed, w.seq, w.at)
		}
	}
	if len(c.arrived) > 0 {
		above(&o.Owed, c.arrived[0].Seq, c.arrived[0].StoredAt)
		above(&o.Late, c.arrived[0].Seq, c.arrived[0].StoredAt)
	}
	for _, s := range c.sessions {
		if s.behind != nil {
			o.takeMark(s.behind.mark, s.behind.compared)
			continue
		}
		if s.starting() != nil {
			continue
		}
		for _, w := range s.open {
			if w.work != nil && w.copy.Kind != native.SessionLiveGap {
				above(&o.Late, w.m.Seq, w.m.StoredAt)
			}
		}
	}
	return o
}

// takeMark counts a new session's mark from its list until the search for the mail that waited has ended. What the mark
// names before that is the lowest place where such mail can stand, which is as old as the log.
func (o *Owing) takeMark(mark native.FanoutBehind, searched bool) {
	from := look.Known{LogID: mark.LogID, Seq: mark.LogSeq, StoredAt: mark.LogAt}
	if mark.NewSession != nil && !searched {
		from.Seq, from.StoredAt = mark.ListLogSeq, 0
	}
	older(&o.Owed, from)
	if mark.Reason == native.FanoutBehindCopiesInLine || mark.Reason == native.FanoutBehindRightsNotReadable {
		older(&o.Late, from)
	}
}

func older(oldest *look.Known, m look.Known) {
	if oldest.Seq == 0 || m.Seq < oldest.Seq {
		*oldest = m
	}
}

func (s *Start) tell(d Takeover, cause string) {
	if d.Waits == nil {
		return
	}
	o := Owing{Begins: true, Partial: s.Behind == nil, Stopped: cause}
	if s.placed {
		o.LogID, o.Read = s.Place.LogID, placeOf(s.Place).Known
	}
	for _, mark := range s.Behind {
		if mark.LogID == o.LogID {
			o.takeMark(mark, false)
		} else {
			o.Partial = true
		}
	}
	d.Waits(o)
}
