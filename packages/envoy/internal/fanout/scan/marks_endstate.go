package scan

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// What each state allows an end. One function reads the state of wake-key, the marks-on object and
// the mark stores (endsState), and the ends step, retire's end (m) and the hold predicate each ask
// it: whether an end applies, whether retire is done with no end, and whether the wait of an end
// counts in the partition's lag on ends. ENVOY_FANOUT_MARKS and the start guard change none of it,
// since they decide only a new mark's answer.

// endsRow is a row of the copy rules' table "What each state allows an end", by its number there,
// or endsUnread before the partition has read its state.
type endsRow uint32

const (
	endsUnread endsRow = iota
	// endsApply is wake-key fan-out's own with both mark stores, the end durable and both
	// ends-identity records read, each record naming envoy_session_ends' identity.
	endsApply
	// endsStoreUnread is wake-key fan-out's own with one of those missing, unreadable or naming
	// another identity.
	endsStoreUnread
	// endsObjectAbsent is the marks-on object absent, or the setting none, with no mark record that
	// holds the gate.
	endsObjectAbsent
	// endsNeverOn is the object present before the first turn-on: no wake-key listed, and no mark,
	// copy or held key.
	endsNeverOn
	// endsStateUnknown is every other state.
	endsStateUnknown
)

// noMark reports whether no mark can stand: retire is done with no end, and an end's wait is no hold.
func (r endsRow) noMark() bool { return r == endsObjectAbsent || r == endsNeverOn }

// holds reports whether the state itself holds every end of the partition.
func (r endsRow) holds() bool { return r != endsApply && !r.noMark() }

// endsReading is the partition's last reading of its state: the row, what a row that holds waits on,
// how wake-key read, and when.
type endsReading struct {
	row     endsRow
	waitsOn string
	wake    wakeKeyState
	own     bool
	at      time.Time
}

// endsState reads the state of the partition's ends now and keeps it for the hold predicate.
func (l *marksLoop) endsState(ctx context.Context) endsRow {
	w, err := l.readWakeKey(ctx)
	if err != nil {
		return l.keepEndsReading(endsReading{row: endsStateUnknown, waitsOn: "wake-key"})
	}
	row, waitsOn := l.endsRowOf(ctx, w)
	return l.keepEndsReading(endsReading{row: row, waitsOn: waitsOn, wake: w.state, own: l.ownWake(w)})
}

// endsStateDue is endsState for the ends step, which runs at least once a second and at each end's
// outcome: a row that waits for no repair stands for gateCheckEvery while wake-key reads as it did.
func (l *marksLoop) endsStateDue(ctx context.Context) endsRow {
	last := l.frontier.state.Load()
	if last == nil || last.row.holds() || time.Since(last.at) >= gateCheckEvery {
		return l.endsState(ctx)
	}
	if w, err := l.readWakeKey(ctx); err != nil || w.state != last.wake || l.ownWake(w) != last.own {
		return l.endsState(ctx)
	}
	return last.row
}

// stateLost reports, before each key of a removal's loop, whether the partition's state no longer lets
// an end apply, read again once its last reading is gateCheckEvery old. The ends step reads that state,
// and so counts its hold in the lag, only between two passes, and a loop over many keys of a store that
// does not answer waits for each read's bound.
func (l *marksLoop) stateLost(ctx context.Context) bool {
	if last := l.frontier.state.Load(); last != nil && time.Since(last.at) < gateCheckEvery {
		return last.row != endsApply
	}
	return l.endsState(ctx) != endsApply
}

// lastEndsRow is the row of the partition's last reading of its state, from any goroutine.
func (l *marksLoop) lastEndsRow() endsRow {
	if last := l.frontier.state.Load(); last != nil {
		return last.row
	}
	return endsUnread
}

// keepEndsReading keeps r as the partition's last reading, and logs a state that begins to hold every
// end, with what it waits on, and one that no longer does, but at a stop, whose reads fail with it.
func (l *marksLoop) keepEndsReading(r endsReading) endsRow {
	r.at = time.Now()
	last := l.frontier.state.Swap(&r)
	held := last != nil && last.row.holds()
	switch {
	case l.p.running.Err() != nil:
	case r.row.holds() && (!held || last.waitsOn != r.waitsOn):
		l.p.log.Warn("the partition's state holds every end", "waits_on", r.waitsOn)
	case held && !r.row.holds():
		l.p.log.Info("the partition's state no longer holds its ends")
	}
	return r.row
}

// endsRowOf is the first row of the table that the state fits, w being wake-key's read, and, where
// that row holds every end, what it waits on.
func (l *marksLoop) endsRowOf(ctx context.Context, w wakeKeyRead) (endsRow, string) {
	if l.ownWake(w) {
		if waitsOn := l.endStoresUnread(ctx); waitsOn != "" {
			return endsStoreUnread, waitsOn
		}
		return endsApply, ""
	}
	state, err := l.objectState(ctx)
	switch {
	case err != nil:
		return endsStateUnknown, "the marks-on object"
	case state != marksobject.Present:
		planted, err := l.plantedRecords(ctx, w, false)
		if err != nil {
			return endsStateUnknown, "marks-identity"
		}
		if planted.holdGate && w.state == wakeAbsent {
			// The branch before the buckets exist comes before the planted keys' gate.
			missing, err := l.bucketsMissing(ctx)
			planted.holdGate = err != nil || !missing
		}
		if planted.holdGate {
			return endsStateUnknown, "mark records that stand, or that do not read, while the marks-on object reads absent"
		}
		return endsObjectAbsent, ""
	case w.state != wakeAbsent:
		return endsStateUnknown, "wake-key"
	}
	switch found, err := l.markKeys(ctx); {
	case err != nil:
		return endsStateUnknown, "the mark stores"
	case found:
		return endsStateUnknown, "wake-key, which is missing beside mark keys"
	}
	return endsNeverOn, ""
}

// endStoresUnread is what of row 1's stores does not read, "" where all do: a mark store, the
// partition's end durable, or an ends-identity record that names envoy_session_ends' identity.
func (l *marksLoop) endStoresUnread(ctx context.Context) string {
	s, err := l.markStore(ctx)
	if err != nil {
		return "a mark store"
	}
	if durable, err := l.endDurable(ctx); err != nil || !durable {
		return "the partition's end durable"
	}
	if !l.readEndsIdentities(ctx, s) {
		return "an ends-identity record"
	}
	return ""
}

// listMarkRecords lists every partition's mark.* of envoy_session_marks at its leader, and keeps
// that one such listing has answered since the activation.
func (l *marksLoop) listMarkRecords(ctx context.Context) (bus.SubjectListing, error) {
	listing, err := l.p.client.ListSubjects(ctx, marksKVStream, marksKeySubject(native.MarkRecordKeyPrefix+">"))
	if err == nil {
		l.recordsListed.Store(true)
	}
	return listing, err
}

// plantedRecords is what mark.* shows while wake-key is not fan-out's own and the marks-on object
// reads absent: the records with their revisions, whether the listing did not answer (unlisted), and
// whether a rule of the planted keys holds the gate.
type plantedRecords struct {
	records            map[string]uint64
	unlisted, holdGate bool
}

// plantedRecords judges mark.* while wake-key, read as w, is not fan-out's own and the marks-on
// object reads absent. A record that decodes, or that does not read, holds the gate, since a mark
// then stands, or may, on a stack whose setting or object says none can; without every it reads no
// record past the first such one. So does a listing that does not answer, but for a stack with no
// wake-key listed on which none has answered since the activation, as before the grants carry the
// mark rows. A missing envoy_session_marks holds it where a wake-key is listed while marks-identity
// shows that the bucket once stood.
func (l *marksLoop) plantedRecords(ctx context.Context, w wakeKeyRead, every bool) (plantedRecords, error) {
	listing, err := l.listMarkRecords(ctx)
	switch {
	case errors.Is(err, bus.ErrNoStream):
		if w.state == wakeAbsent {
			return plantedRecords{}, nil
		}
		k, err := l.readFanoutKey(ctx, native.MarksIdentityKey)
		return plantedRecords{holdGate: k.found || k.unreadable}, err
	case err != nil:
		return plantedRecords{unlisted: true, holdGate: w.state != wakeAbsent || l.recordsListed.Load()}, nil
	}
	p := plantedRecords{records: map[string]uint64{}}
	for _, subject := range slices.Sorted(maps.Keys(listing.Subjects)) {
		key := strings.TrimPrefix(subject, marksKeySubject(""))
		decodes, revision := l.recordDecodes(ctx, key)
		p.records[key] = revision
		p.holdGate = p.holdGate || decodes
		if p.holdGate && !every {
			break
		}
	}
	return p, nil
}

// markKeys reports whether any partition has a mark.* or held.* key in envoy_session_marks or a
// markcopy.* in envoy_fanout; a missing envoy_session_marks is an error, since a held restore can
// bring marks back.
func (l *marksLoop) markKeys(ctx context.Context) (bool, error) {
	records, err := l.listMarkRecords(ctx)
	if err != nil || len(records.Subjects) > 0 {
		return true, err
	}
	if held, err := l.lists(ctx, marksKVStream, marksKeySubject(native.HeldKeyPrefix+">")); err != nil || held {
		return true, err
	}
	return l.listsCopy(ctx)
}

// listFanout lists envoy_fanout's keys under prefix at its leader. Every partition commits to that
// stream about once a second, so the listing takes no fence on the stream's last sequence, which
// would refuse it on a busy stack. It misses no key that stood throughout; one put during it may be
// missed, as one put just after a fenced listing is.
func (l *marksLoop) listFanout(ctx context.Context, prefix string) (bus.SubjectListing, error) {
	return l.p.client.ListOwnKeys(ctx, fanoutStateStream, fanoutSubject(prefix+">"), l.p.owner.Revision())
}

// listsCopy reports whether any partition has a markcopy.* key in envoy_fanout.
func (l *marksLoop) listsCopy(ctx context.Context) (bool, error) {
	listing, err := l.listFanout(ctx, native.MarkCopyKeyPrefix)
	return len(listing.Subjects) > 0, err
}

// lists reports whether stream's leader lists a key under filter.
func (l *marksLoop) lists(ctx context.Context, stream, filter string) (bool, error) {
	listing, err := l.p.client.ListSubjects(ctx, stream, filter)
	return len(listing.Subjects) > 0, err
}
