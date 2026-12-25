package scan

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// MarkStats is a partition's values of the mark series, true from its start: Standing, the
// standing marks it owns, each with its marked_at, in session order; CopyAges, each marked
// session's oldest unhandled copy, in session order, with OldestCopyAge their maximum and
// AgeReadsPending the age reads still pending after a start or a takeover (protocol.CopyAge);
// GuardFailing, the start guard's series (store.StartGuard.Refusing), with GuardLastAnswer;
// ReconcileHeld, the reconcile's holds that read 1, each by step and key; Held, the held sessions;
// RestoredUntouched, the restored standing records no owner's mark or end has touched since the
// restore wake; EndsLagSeconds, the lag on ends from the ends frontier (marks_frontier.go), which
// EndsLagExported holds false until the activation has read its checkpoint record; and
// Partitions, the configuration's partition count.
type MarkStats struct {
	Standing          []StandingMark
	CopyAges          []protocol.CopyAge
	OldestCopyAge     time.Duration
	AgeReadsPending   int
	GuardFailing      int
	GuardLastAnswer   GuardAnswer
	ReconcileHeld     []ReconcileHold
	Held              int
	RestoredUntouched int
	EndsLagSeconds    float64
	EndsLagExported   bool
	Partitions        uint32
}

// StandingMark is a standing mark a partition owns: its session and its record's marked_at.
type StandingMark struct {
	Session  string
	MarkedAt time.Time
}

// GuardAnswer is the start guard's last answer to its probe.
type GuardAnswer string

const (
	// GuardNone is no answer: the setting is off, or the first probe has no result yet.
	GuardNone GuardAnswer = "none"
	// GuardRefused is a refused last probe.
	GuardRefused GuardAnswer = "refused"
	// GuardAnswered is a probe that answered, which no later probe takes back.
	GuardAnswered GuardAnswer = "answered"
)

// copyAgesReading is the core's reading of its marked sessions' copy ages at at, made on the
// partition's goroutine, which MarkStats reads from any goroutine.
type copyAgesReading struct {
	mu   sync.Mutex
	at   time.Time
	ages []protocol.CopyAge
}

// noteCopyAges takes the core's copy ages now, on the partition's goroutine: at the start, once the
// activation's rebuild has decided its sources, and at each check of absence, once its handled
// positions are given.
func (p *Partition) noteCopyAges() {
	now := p.clock.Now()
	ages := p.core.CopyAges(now)
	r := &p.marks.ages
	r.mu.Lock()
	defer r.mu.Unlock()
	r.at, r.ages = now, ages
}

// MarkStats is the partition's MarkStats now, safe from any goroutine. The standing marks are the
// views it set whose record stands: a standing view's, and a pending view's where the record that
// stands meanwhile does, so no ended record, tombstone or other key of envoy_session_marks counts.
// Each copy age that counts on, a waiting copy's or a pending read's, is the core's last reading
// moved on by the partition's clock since.
func (p *Partition) MarkStats() MarkStats {
	l := p.marks
	stats := MarkStats{GuardFailing: l.guard.Refusing(), GuardLastAnswer: GuardNone}
	switch {
	case l.guard.Answered():
		stats.GuardLastAnswer = GuardAnswered
	case stats.GuardFailing == 1:
		stats.GuardLastAnswer = GuardRefused
	}
	now := p.clock.Now()
	stats.EndsLagSeconds, stats.EndsLagExported = l.endsLag(now)
	stats.Partitions = p.cfg.Partitions
	flagged := l.restoredFlagged()
	l.mu.Lock()
	for sid, v := range l.views {
		if rec, ok := standingRecord(v); ok {
			stats.Standing = append(stats.Standing, StandingMark{Session: sid, MarkedAt: rec.MarkedAt})
		}
	}
	stats.ReconcileHeld, stats.Held = l.reconcileHoldsLocked(), l.heldCountLocked()
	stats.RestoredUntouched = l.untouchedLocked(flagged)
	l.mu.Unlock()
	slices.SortFunc(stats.Standing, func(a, b StandingMark) int { return strings.Compare(a.Session, b.Session) })
	r := &l.ages
	r.mu.Lock()
	defer r.mu.Unlock()
	since := now.Sub(r.at)
	for _, age := range r.ages {
		if age.Pending || age.Waiting {
			age.Age += since
		}
		if age.Pending {
			stats.AgeReadsPending++
		}
		stats.OldestCopyAge = max(stats.OldestCopyAge, age.Age)
		stats.CopyAges = append(stats.CopyAges, age)
	}
	return stats
}

// StandingMarks is the partition's standing marks as its marks loop last published them, at each
// change of one (setView), in session order: read with no lock, safe from any goroutine, so a
// scrape never waits on the loop. The standing marks are MarkStats.Standing's.
func (p *Partition) StandingMarks() []StandingMark {
	if s := p.marks.standing.Load(); s != nil {
		return *s
	}
	return nil
}

// publishStanding publishes the standing marks of the loop's views; l.mu is held.
func (l *marksLoop) publishStanding() {
	standing := make([]StandingMark, 0, len(l.views))
	for sid, v := range l.views {
		if rec, ok := standingRecord(v); ok {
			standing = append(standing, StandingMark{Session: sid, MarkedAt: rec.MarkedAt})
		}
	}
	slices.SortFunc(standing, func(a, b StandingMark) int { return strings.Compare(a.Session, b.Session) })
	l.standing.Store(&standing)
}

// standingRecord is the record that stands in v, false for none.
func standingRecord(v protocol.MarkView) (native.MarkRecord, bool) {
	switch v := v.(type) {
	case protocol.Standing:
		return v.Record, true
	case protocol.PendingView:
		if s, ok := v.Prior.(protocol.Standing); ok {
			return s.Record, true
		}
	}
	return native.MarkRecord{}, false
}
