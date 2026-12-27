package scan

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The removals of the ends step. An end key goes EndKeyKeep after fan-out's answer to it: the
// partition walks its answered keys, never the end keys, at its start or takeover before it answers
// any end and once each re-wake interval, and between walks deletes each end key its own answers
// and the walk's reads scheduled, each only where a fresh leader read of its answered key still
// holds the scheduled values; it then purges the answered key. A record an end (a) or (b) ended
// goes at the later of EndKeyKeep after the write that ended it and fan-out's delete of that end's
// key, where the key still reads present; one ended by (c) or (m) a stream's age after the end's
// write; each delete turns the copy into a tombstone of the record's own case and N first. A
// tombstone goes TombstoneKeep after its record's deletion, purged at the revision the partition
// read. An end key the step withheld goes EndKeyKeep after its stored time, deleted by its
// sequence only where that sequence still holds it. The ends step's goroutine runs the removals;
// scheduled and withheld, which an end's application adds to, are kept under the ends step's mutex.

// removals is the ends step's removal state.
type removals struct {
	walked bool
	walkAt time.Time
	// scheduled are the answered keys whose end key's delete is due at answered_at + EndKeyKeep,
	// with the values scheduled; withheld the end keys the step withheld, by key and sequence.
	scheduled map[string]native.EndAnswered
	withheld  map[string]store.EndDelivery
	// sweepAt is when the ended records and the tombstones are read again.
	sweepAt time.Time
}

func (r *removals) init() {
	r.scheduled, r.withheld = map[string]native.EndAnswered{}, map[string]store.EndDelivery{}
}

// walkedOnce reports whether the start's or takeover's answered walk has run.
func (r *removals) walkedOnce() bool { return r.walked }

func (l *marksLoop) endKeyKeep() time.Duration {
	return cmp.Or(l.cfg.EndKeyKeep, DefaultEndKeyKeep)
}

func (l *marksLoop) endedStreamAge() time.Duration {
	return cmp.Or(l.cfg.EndedStreamAge, DefaultEndedStreamAge)
}

func (l *marksLoop) tombstoneKeep() time.Duration {
	return cmp.Or(l.cfg.TombstoneKeep, DefaultTombstoneKeep)
}

func (l *marksLoop) rewakeEvery() time.Duration {
	return cmp.Or(l.cfg.RewakeInterval, protocol.RewakeInterval)
}

// sweepEvery is how often the ended records and the tombstones are read again: each minute, or
// an eighth of the shortest keep a test sets.
func (l *marksLoop) sweepEvery() time.Duration {
	return max(min(time.Minute, l.endKeyKeep()/8, l.endedStreamAge()/8, l.tombstoneKeep()/8), 100*time.Millisecond)
}

// schedule schedules the delete of akey's end key at a's answered_at + EndKeyKeep.
func (l *marksLoop) schedule(akey string, a native.EndAnswered) {
	e := &l.ends
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.scheduled != nil {
		e.scheduled[akey] = a
	}
}

// withhold keeps d, an end key the step withheld, for its delete at its stored time + EndKeyKeep.
func (l *marksLoop) withhold(d store.EndDelivery) {
	e := &l.ends
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.withheld != nil {
		e.withheld[d.Key+"@"+d.StreamID+"@"+strconv.FormatUint(d.Seq, 10)] = d
	}
}

// dropGoneEntries is rec, a record about to be written, without each prior_ends entry that has
// gone: an end (a) or (b) whose end key, the owner's or the operator's, no longer reads present
// naming that end, since fan-out deleted it at its keep or a later end replaced it; and an end (c)
// or (m) EndedStreamAge after it applied. A key read that decides nothing keeps its entry.
func (l *marksLoop) dropGoneEntries(ctx context.Context, s MarkStore, sid string, rec native.MarkRecord) native.MarkRecord {
	if len(rec.PriorEnds) == 0 {
		return rec
	}
	now := l.p.clock.Now()
	var kept []native.MarkPriorEnd
	for _, e := range rec.PriorEnds {
		switch e.Case {
		case native.MarkEndCaseC, native.MarkEndCaseM:
			if now.Before(e.At.Add(l.endedStreamAge())) {
				kept = append(kept, e)
			}
		default:
			if l.endKeyNames(ctx, s, sid, e.Owner, e.Case, e.BindingGeneration, e.N) {
				kept = append(kept, e)
			}
		}
	}
	rec.PriorEnds = kept
	return rec
}

// endKeyOf is the end key an answered key answers.
func endKeyOf(akey string) string {
	return native.EndKeyPrefix + strings.TrimPrefix(akey, native.AnsweredKeyPrefix)
}

// walkAnswered walks the partition's answered keys and reports whether it walked them all, which it
// does not where the listing does not answer or the partition's state is lost meanwhile: a key
// of an identity of envoy_session_ends other than the current one is purged at once once both
// ends-identity records name the current one; for a key of the current identity, where no message
// of its end key stands at end_seq it is purged at once, where EndKeyKeep has passed since
// answered_at the end key is deleted by that sequence and the key then purged, and otherwise the
// delete is scheduled. A delete or purge that fails is tried again at the next walk.
func (l *marksLoop) walkAnswered(ctx context.Context) bool {
	p := l.p
	s, err := l.markStore(ctx)
	if err != nil {
		return false
	}
	listing, err := s.ListOwnAnswered(ctx, p.owner.Revision())
	if err != nil {
		p.log.Warn("the owner could not list its answered keys; it lists them again", "error", err)
		return false
	}
	current := s.Identity().Ends
	named := l.endsIdentityNamed(ctx, s)
	now := p.clock.Now()
	prefix := "$KV." + topology.FanoutStateBucket + "."
	for subject := range listing.Subjects {
		if l.endsStateDue(ctx) != endsApply {
			return false
		}
		akey := strings.TrimPrefix(subject, prefix)
		read, err := s.ReadFanoutKey(ctx, akey)
		if err != nil || !read.Found {
			continue
		}
		a, err := native.DecodeEndAnswered(read.Value)
		if err != nil {
			continue
		}
		if a.EndsStreamID != current {
			if named {
				l.purgeAnswered(ctx, akey, read.Revision)
			}
			continue
		}
		at, err := s.ReadEndKeyAt(ctx, endKeyOf(akey), a.EndSeq, a.EndsStreamID)
		switch {
		case err != nil:
			continue
		case !at.Present:
			l.purgeAnswered(ctx, akey, read.Revision)
		case !now.Before(a.AnsweredAt.Add(l.endKeyKeep())):
			l.deleteAnswered(ctx, s, akey, read.Revision, a, at.StoredAt)
		default:
			l.schedule(akey, a)
		}
	}
	e := &l.ends
	e.walked, e.walkAt = true, now.Add(l.rewakeEvery())
	return true
}

// deleteAnswered deletes akey's end key by a's sequence, where it still holds that key's value at
// storedAt, and then purges akey at revision.
func (l *marksLoop) deleteAnswered(ctx context.Context, s MarkStore, akey string, revision uint64, a native.EndAnswered, storedAt time.Time) {
	err := s.DeleteEndKeyAt(ctx, store.EndKeyDelete{Key: endKeyOf(akey), Seq: a.EndSeq, StreamID: a.EndsStreamID, StoredAt: storedAt})
	if err != nil && !errors.Is(err, store.ErrEndKeyMoved) {
		l.p.log.Warn("the owner could not delete an answered end key; its next walk deletes it", "key", endKeyOf(akey), "seq", a.EndSeq, "error", err)
		return
	}
	l.purgeAnswered(ctx, akey, revision)
}

// purgeAnswered purges akey at revision, the walk's or a fresh read's.
func (l *marksLoop) purgeAnswered(ctx context.Context, akey string, revision uint64) {
	if _, err := l.p.owner.PurgeOwnKey(ctx, akey, revision); err != nil {
		l.p.log.Warn("the owner could not purge an answered key; its next walk purges it", "key", akey, "error", err)
	}
}

// removalsDue runs each removal that is due and answers when the next is due, zero where the
// partition's state is lost meanwhile.
func (l *marksLoop) removalsDue(ctx context.Context) time.Time {
	p := l.p
	e := &l.ends
	s, err := l.markStore(ctx)
	if err != nil {
		return time.Time{}
	}
	now := p.clock.Now()
	if !now.Before(e.walkAt) {
		if hook := p.cfg.MarksHooks.BeforeAnsweredWalk; hook != nil {
			hook(p.partition, false)
		}
		l.walkAnswered(ctx)
		now = p.clock.Now()
	}
	next := e.walkAt
	e.mu.Lock()
	scheduled, withheld := maps.Clone(e.scheduled), maps.Clone(e.withheld)
	e.mu.Unlock()
	for akey, a := range scheduled {
		due := a.AnsweredAt.Add(l.endKeyKeep())
		if now.Before(due) {
			next = earlier(next, due)
			continue
		}
		if l.endsStateDue(ctx) != endsApply {
			return time.Time{}
		}
		e.mu.Lock()
		if e.scheduled[akey] == a {
			delete(e.scheduled, akey)
		}
		e.mu.Unlock()
		l.scheduledDelete(ctx, s, akey, a)
	}
	for k, d := range withheld {
		due := d.StoredAt.Add(l.endKeyKeep())
		if now.Before(due) {
			next = earlier(next, due)
			continue
		}
		if l.endsStateDue(ctx) != endsApply {
			return time.Time{}
		}
		err := s.DeleteEndKeyAt(ctx, store.EndKeyDelete{Key: d.Key, Seq: d.Seq, StreamID: d.StreamID, StoredAt: d.StoredAt})
		if err != nil && !errors.Is(err, store.ErrEndKeyMoved) {
			p.log.Warn("the owner could not delete a withheld end key; it deletes it again", "key", d.Key, "seq", d.Seq, "error", err)
			next = earlier(next, now.Add(endRetryLast))
			continue
		}
		e.mu.Lock()
		delete(e.withheld, k)
		e.mu.Unlock()
	}
	if !now.Before(e.sweepAt) {
		l.sweepRecords(ctx, s, now)
		l.sweepTombstones(ctx, s, now)
		e.sweepAt = p.clock.Now().Add(l.sweepEvery())
	}
	return earlier(next, e.sweepAt)
}

func earlier(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}

// scheduledDelete deletes akey's end key as a scheduled at its keep: only where a fresh leader read
// of akey still holds a's answered_at, end_seq and ends_stream_id, a's identity is the current one
// of envoy_session_ends and both ends-identity records name it, and the message at end_seq is
// still that end key's; then purges akey at the fresh read's revision. A replaced answer or a
// changed identity cancels it.
func (l *marksLoop) scheduledDelete(ctx context.Context, s MarkStore, akey string, a native.EndAnswered) {
	read, err := s.ReadFanoutKey(ctx, akey)
	if err != nil || !read.Found {
		return
	}
	now, err := native.DecodeEndAnswered(read.Value)
	if err != nil || !now.AnsweredAt.Equal(a.AnsweredAt) || now.EndSeq != a.EndSeq || now.EndsStreamID != a.EndsStreamID {
		return
	}
	if s.Identity().Ends != a.EndsStreamID || !l.endsIdentityNamed(ctx, s) {
		return
	}
	at, err := s.ReadEndKeyAt(ctx, endKeyOf(akey), a.EndSeq, a.EndsStreamID)
	switch {
	case err != nil:
		return
	case !at.Present:
		l.purgeAnswered(ctx, akey, read.Revision)
		return
	}
	l.deleteAnswered(ctx, s, akey, read.Revision, a, at.StoredAt)
}

// sweepRecords deletes each ended record of the partition whose keep has passed: one an end (a) or
// (b) ended, EndKeyKeep after the stored time of the write that ended it, once neither of its end
// keys still reads present naming that end; one ended by (c) or (m), EndedStreamAge after it. A
// session whose view is not ended, a pending retake's among them, keeps its record.
func (l *marksLoop) sweepRecords(ctx context.Context, s MarkStore, now time.Time) {
	p := l.p
	l.mu.Lock()
	var ended []string
	for sid, v := range l.views {
		if _, ok := v.(protocol.Ended); ok {
			ended = append(ended, sid)
		}
	}
	l.mu.Unlock()
	term, err := l.term(ctx)
	if err != nil {
		return
	}
	for _, sid := range ended {
		if l.endsStateDue(ctx) != endsApply {
			return
		}
		read, err := l.readMark(ctx, s, sid)
		if err != nil || !read.record.Found {
			continue
		}
		rec, err := native.DecodeMarkRecord(read.record.Value)
		if err != nil || rec.Ended == nil {
			continue
		}
		storedAt, err := s.RecordStoredAt(ctx, read.record.Revision)
		if err != nil {
			continue
		}
		keep := l.endedStreamAge()
		if rec.Ended.Case == native.MarkEndCaseA || rec.Ended.Case == native.MarkEndCaseB {
			keep = l.endKeyKeep()
		}
		if now.Before(storedAt.Add(keep)) {
			continue
		}
		if (rec.Ended.Case == native.MarkEndCaseA || rec.Ended.Case == native.MarkEndCaseB) && l.endKeyNames(ctx, s, sid, rec.Owner, rec.Ended.Case, rec.BindingGeneration, rec.Ended.N) {
			continue
		}
		if _, ok := l.view(sid).(protocol.Ended); !ok {
			continue
		}
		tomb := native.MarkTombstone{Owner: rec.Owner, Actor: rec.Actor, BindingGeneration: rec.BindingGeneration, Case: rec.Ended.Case, N: rec.N, DeletedAt: now, Version: rec.Version + 1, Term: term}
		value, err := native.EncodeMarkCopy(native.MarkCopy{Tombstone: &tomb})
		if err != nil {
			p.log.Error("a deleted record's tombstone does not encode; the record stays", "session", sid, "error", err)
			continue
		}
		if err := s.Delete(ctx, p.owner, store.MarkDelete{Session: sid, Seq: read.record.Revision, Tombstone: value, CopyLast: read.copy.Revision}); err != nil {
			p.log.Warn("the owner could not delete an ended record past its keep; it deletes it at its next sweep", "session", sid, "error", err)
			continue
		}
		l.post(viewChange{sid: sid, set: true})
	}
}

// endKeyNames reports whether either end key of owner on sid, the owner's or the operator's, still
// reads present naming the end of endCase, binding and n; a read that decides nothing counts as
// present.
func (l *marksLoop) endKeyNames(ctx context.Context, s MarkStore, sid, owner, endCase string, binding, n uint64) bool {
	for _, operator := range []bool{false, true} {
		key, err := native.MarkEndKey(owner, sid, operator)
		if err != nil {
			continue
		}
		switch r := s.ReadEndKey(ctx, key).(type) {
		case store.EndKeyUnknown:
			return true
		case store.EndKey:
			if r.End.Kind == endCase && r.End.BindingGeneration == binding && r.End.N == n {
				return true
			}
		}
	}
	return false
}

// sweepTombstones removes each of the partition's tombstones past its keep, at the revision read, so
// a tombstone a newer copy replaced since refuses it: a tombstone that holds pending becomes the key
// that holds that pending alone, and any other is purged.
func (l *marksLoop) sweepTombstones(ctx context.Context, s MarkStore, now time.Time) {
	p := l.p
	prefix := "$KV." + topology.FanoutStateBucket + "." + native.MarkCopyKeyPrefix
	listing, err := p.client.ListOwnKeys(ctx, fanoutStateStream, prefix+">", p.owner.Revision())
	if err != nil {
		return
	}
	for subject := range listing.Subjects {
		sid := strings.TrimPrefix(subject, prefix)
		if native.FanoutPartition(sid, p.cfg.Partitions) != p.partition {
			continue
		}
		if l.endsStateDue(ctx) != endsApply {
			return
		}
		read, err := s.ReadFanoutKey(ctx, native.MarkCopyKeyPrefix+sid)
		if err != nil || !read.Found {
			continue
		}
		c, err := native.DecodeMarkCopy(read.Value)
		if err != nil || c.Tombstone == nil || now.Before(c.Tombstone.DeletedAt.Add(l.tombstoneKeep())) {
			continue
		}
		if hook := p.cfg.MarksHooks.BeforeTombstonePurge; hook != nil {
			hook(sid)
		}
		if c.Pending != nil {
			l.pendingAlone(ctx, s, sid, c, read.Revision)
			continue
		}
		if _, err := p.owner.PurgeOwnKey(ctx, native.MarkCopyKeyPrefix+sid, read.Revision); err != nil {
			p.log.Info("a tombstone's purge was refused; it stays, or a newer copy replaced it", "session", sid, "error", err)
		}
	}
}

// pendingAlone writes over c, sid's tombstone past its keep that holds pending, at revision, the
// key that holds that pending alone, with the tombstone's version and this owner's term.
func (l *marksLoop) pendingAlone(ctx context.Context, s MarkStore, sid string, c native.MarkCopy, revision uint64) {
	p := l.p
	term, err := l.term(ctx)
	if err != nil {
		return
	}
	value, err := native.EncodeMarkCopy(native.MarkCopy{Pending: c.Pending, Version: c.Tombstone.Version, Term: term})
	if err != nil {
		p.log.Error("a pending tombstone's key of pending alone does not encode; the tombstone stays", "session", sid, "error", err)
		return
	}
	if _, err := s.WriteBack(ctx, p.owner, sid, value, revision); err != nil {
		p.log.Info("a pending tombstone's write of pending alone was refused; it stays, or a newer copy replaced it", "session", sid, "error", err)
	}
}
