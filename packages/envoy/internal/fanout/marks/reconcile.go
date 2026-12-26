package marks

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// ReconcileInput is one session as a reconcile reads it.
type ReconcileInput struct {
	// Record is mark.<sid> and Copy is markcopy.<sid>, each nil where no key stands.
	Record *native.MarkRecord
	Copy   *native.MarkCopy
	// Changed is which stores' identities changed, a native.MarkHeldChange word, empty at a plain
	// start or takeover. FanoutRecord is, for a held session settled under a union of changes, what
	// the earlier change of envoy_fanout alone found of the record, empty where it holds none.
	Changed      string
	FanoutRecord string
	// Term is this owner's activation term; its StreamID is envoy_fanout's current identity.
	Term native.MarkTerm
	// At is the reconcile's time, the deleted_at of a tombstone it writes.
	At time.Time
	// Heads and Unattributed are the session's stored heads as EndCDue reads them.
	Heads        []HeadState
	Unattributed bool
}

// ReconcileAction is what a reconcile does for one session, in the copy rules' order: the record's
// delete, then its forward write or its end (c), then the copy. A zero action settles the session
// as it stands.
type ReconcileAction struct {
	// DeleteRecord deletes mark.<sid>.
	DeleteRecord bool
	// Forward writes this record into envoy_session_marks.
	Forward *native.MarkRecord
	// EndC ends the restored standing record by (c), as ApplyEnd applies the session's own
	// retirement, copy first.
	EndC bool
	// Copy writes markcopy.<sid>.
	Copy *native.MarkCopy
	// Pending is the written-back mark the session's view is pending on, nil where it is not.
	Pending *native.MarkPending
	// Landed is the end Forward lands where the record it writes over lacked it, answered on its
	// owner's lane once the write lands; nil where Forward lands none.
	Landed *LandedEnd
}

// LandedEnd is an end that a forward write lands: its owner, binding, case and N, and At, where it
// applied, for an end (a) or (b) its key's sequence under envoy_session_ends' identity.
type LandedEnd struct {
	Owner             string
	BindingGeneration uint64
	Case              string
	N                 uint64
	At                native.MarkPosition
}

// Keys are the end keys at one of which an end (a) or (b) of e's owner on session sid stood, the
// owner's then the operator's; none for an end (c) or (m).
func (e LandedEnd) Keys(sid string) []string {
	if !keyedEnd(e.Case) {
		return nil
	}
	return []string{endKeyName(e.Owner, sid, false), endKeyName(e.Owner, sid, true)}
}

// Answer is e's answer on its owner's lane, as the partition's own write of e answers it, and the end
// its id is built from (EndAnswerID): key is the end key that stood at At, "" for an end (c) or (m).
func (e LandedEnd) Answer(sid, key string) (native.EndAnswer, AnswerEnd) {
	a := endAnswer(sid, key, e.Case, e.BindingGeneration, e.N)
	a.Ended = &native.MarkEndReport{Case: e.Case, N: e.N}
	if keyedEnd(e.Case) {
		return a, KeyedEnd{Case: KeyedCase(e.Case), Place: EndKeyPlace{Subject: "$KV." + native.EndsBucket + "." + key, Seq: e.At.Seq, StreamID: e.At.StreamID}}
	}
	return a, UnkeyedEnd{Case: UnkeyedCase(e.Case), BindingGeneration: e.BindingGeneration}
}

func keyedEnd(endCase string) bool {
	return endCase == native.MarkEndCaseA || endCase == native.MarkEndCaseB
}

// landing is act with the end its forward write lands where rec, the record it writes over, lacked
// that end: an end written forward is answered as the partition's own write of it is.
func landing(rec *native.MarkRecord, act ReconcileAction) ReconcileAction {
	fwd := act.Forward
	if fwd == nil || fwd.Ended == nil || (rec != nil && rec.Ended != nil && sameEnd(*rec, *fwd)) {
		return act
	}
	e := fwd.Ended
	act.Landed = &LandedEnd{Owner: fwd.Owner, BindingGeneration: fwd.BindingGeneration, Case: e.Case, N: e.N, At: e.Applied}
	return act
}

// sameEnd is whether a and b, both ended, hold one end: of one owner and binding, of one case at one
// N, applied at one position.
func sameEnd(a, b native.MarkRecord) bool {
	return a.Owner == b.Owner && a.BindingGeneration == b.BindingGeneration && a.Ended.Case == b.Ended.Case && a.Ended.N == b.Ended.N && a.Ended.Applied == b.Ended.Applied
}

// Reconcile decides one session of a reconcile by the copy rules' branches. At a plain start or
// takeover a copy of this owner's term is skipped. A key that holds pending is settled where the
// record holds its N or a later N of its owner, and otherwise sets the view pending again, a key
// that holds pending alone read as no copy. Where a copy and its record both stand, the higher
// version wins, and at one version the later term's write. A copy newer than its record is written
// back with pending at a plain start, unless it holds an end, written forward, or is a tombstone,
// which deletes the record; it is written forward after a new identity of envoy_session_marks; and
// after one of envoy_fanout alone it is rebuilt from the record, forward writing only an end the
// record lacks and deleting no record. A copy or a record standing alone is decided by which store
// changed; after a change of both, a restored standing record with no copy whose end (c) is due
// ends by (c), and nothing more. An end that a forward write lands where the record lacked it is
// answered once it lands, as the partition's own write of that end answers it (Landed).
func Reconcile(in ReconcileInput) ReconcileAction {
	rec, c, changed := in.Record, in.Copy, in.Changed
	keepRecord := false
	if changed == native.MarkHeldChangeBoth {
		switch in.FanoutRecord {
		case native.MarkFanoutRecordAbsent:
			changed, rec = native.MarkHeldChangeFanout, nil
		case native.MarkFanoutRecordFound:
			keepRecord = true
		}
	}
	if changed == "" && c != nil && copyTerm(*c) == in.Term {
		return ReconcileAction{}
	}
	if c == nil || c.Pending == nil {
		return landing(in.Record, decide(rec, c, changed, keepRecord, in))
	}
	p := c.Pending
	if rec != nil && landed(Record{MarkRecord: *rec}, *p) {
		return ReconcileAction{Copy: copyOfRecord(*rec)}
	}
	if c.Record == nil && c.Tombstone == nil {
		// A key that holds pending alone is no copy to write forward or tombstone, and a record beside it
		// is settled by its N whichever store changed, never deleted or ended as one with no copy.
		act := ReconcileAction{Pending: p}
		if rec != nil {
			act.Copy = &native.MarkCopy{Record: rec, Pending: p}
		}
		return act
	}
	act := decide(rec, c, changed, keepRecord, in)
	if act.Copy != nil {
		act.Copy.Pending = p
	}
	act.Pending = p
	return landing(in.Record, act)
}

func decide(rec *native.MarkRecord, c *native.MarkCopy, changed string, keepRecord bool, in ReconcileInput) ReconcileAction {
	switch {
	case rec == nil && c == nil:
		return ReconcileAction{}
	case c == nil:
		return recordAlone(*rec, changed, in)
	case rec == nil:
		return copyAlone(*c, changed, in)
	}
	switch v := copyVersion(*c); {
	case v < rec.Version:
		return ReconcileAction{Copy: copyOfRecord(*rec)}
	case v > rec.Version:
		return copyNewer(*rec, *c, changed, keepRecord, in)
	case c.Record != nil && c.Record.Term == rec.Term:
		return ReconcileAction{}
	case !later(copyTerm(*c), rec.Term, in.Term.StreamID):
		return ReconcileAction{Copy: copyOfRecord(*rec)}
	case c.Tombstone != nil:
		return deletedBy(*rec, changed, keepRecord)
	}
	return ReconcileAction{Forward: c.Record}
}

func copyNewer(rec native.MarkRecord, c native.MarkCopy, changed string, keepRecord bool, in ReconcileInput) ReconcileAction {
	switch changed {
	case native.MarkHeldChangeFanout:
		if c.Record != nil && holdsEndOf(*c.Record, rec) {
			e := c.Record.Ended
			fwd := ended(rec, e.Case, e.N, e.Applied, e.At, e.Snapshot)
			fwd.Version, fwd.Term = c.Record.Version+1, in.Term
			return ReconcileAction{Forward: &fwd, Copy: copyOfRecord(fwd)}
		}
		return ReconcileAction{Copy: copyOfRecord(rec)}
	case "":
		switch {
		case c.Tombstone != nil:
			return ReconcileAction{DeleteRecord: true}
		case c.Record.Ended != nil:
			return ReconcileAction{Forward: c.Record}
		}
		return writtenBack(&rec, c, in)
	}
	if c.Tombstone != nil {
		return deletedBy(rec, changed, keepRecord)
	}
	return ReconcileAction{Forward: c.Record}
}

// holdsEndOf is whether the copy's record holds an end of rec's owner and binding at or above its N
// that rec, standing, lacks.
func holdsEndOf(copied, rec native.MarkRecord) bool {
	return copied.Ended != nil && rec.Ended == nil && copied.Owner == rec.Owner && copied.BindingGeneration == rec.BindingGeneration && copied.Ended.N >= rec.N
}

// deletedBy is a tombstone's win over rec: the delete, but where no tombstone deletes the record,
// after a new identity of envoy_fanout alone or where a held session's earlier read found it, the
// copy rewritten from it.
func deletedBy(rec native.MarkRecord, changed string, keepRecord bool) ReconcileAction {
	if changed == native.MarkHeldChangeFanout || keepRecord {
		return ReconcileAction{Copy: copyOfRecord(rec)}
	}
	return ReconcileAction{DeleteRecord: true}
}

func recordAlone(rec native.MarkRecord, changed string, in ReconcileInput) ReconcileAction {
	switch changed {
	case native.MarkHeldChangeMarks:
		// envoy_fanout is current and writes the copy first, so a repair brought back a deleted record.
		return ReconcileAction{DeleteRecord: true}
	case native.MarkHeldChangeBoth:
		if rec.Ended == nil && EndCDue(rec.Owner, rec.BindingGeneration, in.Heads, in.Unattributed) {
			return ReconcileAction{EndC: true}
		}
	}
	return ReconcileAction{Copy: copyOfRecord(rec)}
}

func copyAlone(c native.MarkCopy, changed string, in ReconcileInput) ReconcileAction {
	if c.Tombstone != nil {
		return ReconcileAction{}
	}
	switch changed {
	case native.MarkHeldChangeMarks, native.MarkHeldChangeBoth:
		return ReconcileAction{Forward: c.Record}
	case native.MarkHeldChangeFanout:
		// The records are current, so the record was deleted after the copy's point.
		if c.Prior != nil {
			return ReconcileAction{Copy: &native.MarkCopy{Tombstone: c.Prior}}
		}
		return ReconcileAction{Copy: &native.MarkCopy{Tombstone: new(deletedAs(*c.Record, in))}}
	}
	if c.Record.Ended != nil {
		return ReconcileAction{Forward: c.Record}
	}
	return writtenBack(nil, c, in)
}

// writtenBack writes back an earlier term's mark copy newer than its record: a raise, retake or
// take from the record, a create to its prior, or, where it has none, to a key that holds pending
// alone; each keeps the mark as pending, on which the view waits.
func writtenBack(rec *native.MarkRecord, c native.MarkCopy, in ReconcileInput) ReconcileAction {
	p := pendingFrom(*c.Record)
	switch {
	case rec != nil:
		return ReconcileAction{Copy: &native.MarkCopy{Record: rec, Pending: &p}, Pending: &p}
	case c.Prior != nil:
		return ReconcileAction{Copy: &native.MarkCopy{Tombstone: c.Prior, Pending: &p}, Pending: &p}
	}
	return ReconcileAction{Copy: &native.MarkCopy{Pending: &p, Version: c.Record.Version, Term: in.Term}, Pending: &p}
}

// deletedAs is the tombstone of rec, deleted at the reconcile's time: of rec's end case, or of the
// case fan-out reports where it keeps none.
func deletedAs(rec native.MarkRecord, in ReconcileInput) native.MarkTombstone {
	endCase := unkeptEndCase
	if rec.Ended != nil {
		endCase = rec.Ended.Case
	}
	return native.MarkTombstone{Owner: rec.Owner, Actor: rec.Actor, BindingGeneration: rec.BindingGeneration, Case: endCase, N: rec.N, DeletedAt: in.At, Version: rec.Version + 1, Term: in.Term}
}

func pendingFrom(rec native.MarkRecord) native.MarkPending {
	return native.MarkPending{Owner: rec.Owner, Actor: rec.Actor, BindingGeneration: rec.BindingGeneration, N: rec.N, PublicationID: rec.PublicationID, Lane: rec.Lane, Source: rec.Source, MarkedAt: rec.MarkedAt}
}

func copyOfRecord(rec native.MarkRecord) *native.MarkCopy {
	return &native.MarkCopy{Record: &rec}
}

func copyVersion(c native.MarkCopy) uint64 {
	if c.Tombstone != nil {
		return c.Tombstone.Version
	}
	return c.Record.Version
}

func copyTerm(c native.MarkCopy) native.MarkTerm {
	switch {
	case c.Record != nil:
		return c.Record.Term
	case c.Tombstone != nil:
		return c.Tombstone.Term
	}
	return c.Term
}

// later is whether term a is later than b: a term of envoy_fanout's current identity is later than
// one of an earlier identity, and within one identity the higher counter is later.
func later(a, b native.MarkTerm, current string) bool {
	if a.StreamID == b.StreamID {
		return a.Counter > b.Counter
	}
	return a.StreamID == current
}

// UnionHeldChange is the stored change of a held session that a further change of identities
// finds: each store whose identity changed in either, the earlier change's identities before and
// the current ones after, and the earlier change's fanout_record where it holds one.
func UnionHeldChange(earlier, now native.MarkHeld) native.MarkHeld {
	u := native.MarkHeld{FanoutRecord: earlier.FanoutRecord, Before: earlier.Before, After: now.After}
	if u.FanoutRecord == "" {
		u.FanoutRecord = now.FanoutRecord
	}
	inMarks := changes(earlier.Changed, native.MarkHeldChangeMarks) || changes(now.Changed, native.MarkHeldChangeMarks)
	inFanout := changes(earlier.Changed, native.MarkHeldChangeFanout) || changes(now.Changed, native.MarkHeldChangeFanout)
	switch {
	case inMarks && inFanout:
		u.Changed = native.MarkHeldChangeBoth
	case inMarks:
		u.Changed = native.MarkHeldChangeMarks
	default:
		u.Changed = native.MarkHeldChangeFanout
	}
	return u
}

func changes(changed, store string) bool {
	return changed == store || changed == native.MarkHeldChangeBoth
}
