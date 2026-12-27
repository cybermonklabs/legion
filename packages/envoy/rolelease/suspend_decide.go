package rolelease

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// SuspendRecordRetention is how long a suspend record stays after its mark first read absent with no end
// ever read.
const SuspendRecordRetention = 72 * time.Hour

// SuspendRead is a session's suspend record as a take or a pass reads it, after the leases: the leader's
// answer for suspended.<sid>, and the session's state by the presence of all its processes alone, "" where
// that was not read. A suspend mark, which keeps a holder from reading gone, has no part in Presence.
type SuspendRead struct {
	Record   LeaseRead
	Presence HolderState
}

func (read SuspendRead) expired() bool {
	return read.Presence == HolderGone || read.Presence == HolderStopped
}

func (read SuspendRead) of(session string) (*HeldSuspendRecord, error) {
	key, err := FormatKey(KeyInfo{Kind: KindSuspended, Session: session})
	if err != nil {
		return nil, err
	}
	value, stands, err := read.Record.held(key)
	if err != nil || !stands {
		return nil, err
	}
	record, err := DecodeSuspendRecord(key, value)
	if err != nil {
		return nil, err
	}
	return &HeldSuspendRecord{SuspendRecord: record, Key: key, Revision: read.Record.Entry.Revision}, nil
}

func (r HeldSuspendRecord) write(kind WriteKind, next SuspendRecord) (*Batch, error) {
	value, err := EncodeSuspendRecord(r.Key, next)
	if err != nil {
		return nil, err
	}
	op := UpdateOp(r.Key, value, r.Revision)
	if r.Revision == 0 {
		op = CreateOp(r.Key, value)
	}
	batch := NewBatch(SuccessionBucket, []WriteKind{kind}, op)
	return &batch, nil
}

func (f *SuspendForm) role(role string) *SuspendedRole {
	if f == nil {
		return nil
	}
	n, found := slices.BinarySearchFunc(f.Roles, role, func(r SuspendedRole, role string) int { return cmp.Compare(r.Role, role) })
	if !found {
		return nil
	}
	return &f.Roles[n]
}

func (f *SuspendForm) answers(mark SuspendForm) bool {
	return f != nil && f.Owner == mark.Owner && f.BindingGeneration == mark.BindingGeneration && f.N == mark.N
}

func (f *SuspendForm) equal(other SuspendForm) bool {
	// The context's id covers its scope, so the scope is no part of the comparison.
	return f.answers(other) && slices.EqualFunc(f.Roles, other.Roles, func(a, b SuspendedRole) bool {
		return a.Role == b.Role && a.ClientInstanceID == b.ClientInstanceID && a.Pair == b.Pair && a.ClaimedAt.Equal(b.ClaimedAt) &&
			a.LivePushContext == b.LivePushContext && a.Leaving == b.Leaving
	})
}

func suspendedRoleOf(role string, pair Pair, h Holder) SuspendedRole {
	return SuspendedRole{Role: role, ClientInstanceID: h.ClientInstanceID, Pair: pair, ClaimedAt: time.Time(h.ClaimedAt), LivePushContext: h.LivePushContext, Context: h.Context}
}

// suspendTake marks the roles that one decision takes from a session in that session's record, all in one
// write.
type suspendTake struct {
	record *HeldSuspendRecord
	unread bool
	asIs   bool
	marked bool
}

func (read SuspendRead) take(session string) *suspendTake {
	record, err := read.of(session)
	t := &suspendTake{record: record, unread: err != nil}
	if record != nil && record.State == SuspendLost {
		t.asIs = read.expired() || read.Presence == HolderUnresponsive
	}
	return t
}

// leave marks role, which the lease holds at pair, and answers what the take waits for instead. The older
// form of a record that is being made again can hold a lower pair: it would still prove the role after a
// loss, so it is marked too.
func (t *suspendTake) leave(role string, pair Pair) Withheld {
	if t.unread {
		return WithheldSuspendRecord
	}
	if t.record == nil {
		return ""
	}
	form, last := t.record.Form.role(role), t.record.Last.role(role)
	newest := form
	if newest == nil {
		newest = last
	}
	switch {
	case newest == nil:
		return ""
	case pair.Less(newest.Pair):
		return WithheldLeaseBehind
	case form != nil && form.Pair.Less(pair) && !t.asIs:
		return WithheldSuspendRemake
	}
	for _, entry := range []*SuspendedRole{form, last} {
		if entry != nil && !entry.Leaving {
			entry.Leaving, t.marked = true, true
		}
	}
	return ""
}

func (t *suspendTake) batch() (*Batch, error) {
	if !t.marked {
		return nil, nil
	}
	return t.record.write(WriteSuspendLeaving, t.record.SuspendRecord)
}

// SessionMark is a session's suspend mark as the marks' leader answered for it: the record that stands at
// its key, or a confirmed absence. With neither it is unknown.
type SessionMark struct {
	Session string
	Record  *native.MarkRecord
	Absent  bool
}

func (m SessionMark) standing() *native.MarkRecord {
	if m.Record == nil || m.Record.Ended != nil {
		return nil
	}
	return m.Record
}

// ended reports an end for the mark of form or a later one. N need not rise from one binding to the next,
// so the binding compares first.
func (m SessionMark) ended(form SuspendForm) bool {
	if m.Record == nil {
		return false
	}
	covers := func(owner string, binding, n uint64) bool {
		return owner == form.Owner && (binding > form.BindingGeneration || binding == form.BindingGeneration && n >= form.N)
	}
	if end := m.Record.Ended; end != nil && covers(m.Record.Owner, m.Record.BindingGeneration, end.N) {
		return true
	}
	return slices.ContainsFunc(m.Record.PriorEnds, func(end native.MarkPriorEnd) bool { return covers(end.Owner, end.BindingGeneration, end.N) })
}

// absent reports that no mark stands and that the mark of form has no end here. The record of a mark that
// ended before form's says so too, as a restore of the marks can leave it.
func (m SessionMark) absent(form SuspendForm) bool {
	return m.Record == nil && m.Absent || m.Record != nil && m.Record.Ended != nil && !m.ended(form)
}

// SessionLeaseFilter is the filter of a listing that holds every lease of generation.
func SessionLeaseFilter(generation uint64) string {
	return "lease." + strconv.FormatUint(generation, 10) + ".>"
}

type heldLease struct {
	entry  Entry
	role   string
	active *Active
}

// SessionLeases are the leases of one generation by the session that holds them. The zero value was never
// read.
type SessionLeases struct {
	Generation uint64
	leased     map[string]bool
	held       map[string][]heldLease
}

// ReadSessionLeases reads the leases of generation from a whole listing that was asked for
// SessionLeaseFilter. A lease that does not decode refuses the read, since nobody could tell whose it is. A
// role that is moving, or that an undecided mark alone stands for, has no lease.
func ReadSessionLeases(generation uint64, listing Listing) (SessionLeases, error) {
	if err := listing.whole(SessionLeaseFilter(generation)); err != nil {
		return SessionLeases{}, err
	}
	leases := SessionLeases{Generation: generation, leased: map[string]bool{}, held: map[string][]heldLease{}}
	for _, e := range listing.Entries {
		info, err := ParseKey(e.Key)
		switch {
		case err != nil:
			return SessionLeases{}, err
		case e.Deleted || info.Kind != KindLease || info.Generation != generation:
			continue
		}
		lease, err := DecodeLease(e.Key, e.Value)
		if err != nil {
			return SessionLeases{}, err
		}
		if lease.Active == nil {
			continue
		}
		leases.leased[lease.Role] = true
		if h := lease.Active.Holder; h != nil {
			leases.held[h.Session] = append(leases.held[h.Session], heldLease{entry: e, role: lease.Role, active: lease.Active})
		}
	}
	return leases, nil
}

// SuspendInput is what a minute pass, or a request for the answer that none waits, read of one session.
// Object is read after Leases. ProjectsRead is false where Dispatch did not say whether a project is public,
// which a pass finds only at its end.
type SuspendInput struct {
	Mark         SessionMark
	Leases       SessionLeases
	Suspended    SuspendRead
	Object       GenerationCopy
	ProjectsRead bool
	Now          time.Time
}

// SuspendStep is what a pass does next for one session. Writes land in their order, each only once the one
// before it did; then, or where one was refused, the session is read again. Stands reports that the record
// stands complete for the mark and names what the leases name, without which nobody answers that none
// waits. Wake is the wake that the session is owed, nil for none.
type SuspendStep struct {
	Writes []Batch
	Stands bool
	Wake   *UnmatchedWake
}

// UnmatchedWake is the held wake of a suspended session that no complete record matches with a mark: the
// session, its owner's lane and the N that the wake's id covers, and the time that it carries.
type UnmatchedWake struct {
	Session string
	Lane    string
	N       uint64
	At      time.Time
}

// DecideSuspendStep decides the next step of one session's suspend record. An object that does not serve
// the generation of the leases decides nothing.
//
// A record is made in three steps, so that a claim that was decided before the record stood cannot land
// beside it: it is stored incomplete with the roles that the leases name, each of those leases is written
// again unchanged at the revision read, and the record is set to complete. Where the leases differ from the
// record it is made again, and keeps its last complete form until then. A role leaves it only for a lease
// that names another holder or none. A role whose lease is missing stays, and holds the record back from
// complete.
//
// The first record for an N is made, and first completed, only while the session is live: its leases can be
// those of an old backup, and a complete record of them would leave the session unwoken. A lost record is
// made again only then too. Any other correction needs no presence and no mark, since a take can wait for it.
func DecideSuspendStep(in SuspendInput) (SuspendStep, error) {
	if in.Leases.held == nil {
		return SuspendStep{}, fmt.Errorf("%w: the leases were not read", ErrIncompleteEvidence)
	}
	record, err := in.Suspended.of(in.Mark.Session)
	if err != nil {
		return SuspendStep{}, err
	}
	if in.Object.Body.State != GenerationServing || in.Object.Body.Generation != in.Leases.Generation {
		return SuspendStep{}, nil
	}
	standing, live := in.Mark.standing(), in.Suspended.Presence == HolderLive
	step := SuspendStep{Wake: in.wake(record)}
	if record != nil {
		noted := in.Mark.absent(record.Form) && !record.AbsentSince.IsZero() && in.Now.Sub(record.AbsentSince) >= SuspendRecordRetention
		if noted {
			step.Wake = nil
		}
		if noted || in.Mark.ended(record.Form) && (standing == nil || !live) {
			step.Writes = []Batch{NewBatch(SuccessionBucket, []WriteKind{WriteSuspendDelete}, DeleteOp(record.Key, record.Revision))}
			return step, nil
		}
	}
	next, missing, due := in.next(record)
	switch {
	case due:
		batch, err := next.write(WriteSuspendRecord, next.SuspendRecord)
		if err != nil {
			return SuspendStep{}, err
		}
		step.Writes = []Batch{*batch}
		return step, nil
	case record == nil || missing || !record.Form.equal(next.Form):
		return step, nil
	case record.State == SuspendIncomplete && (live || record.Last.answers(record.Form)):
		step.Writes, err = in.complete(*record)
		return step, err
	}
	step.Stands = record.State == SuspendComplete && standing != nil && in.matches() && record.Form.answers(markForm(*standing))
	return step, nil
}

func markForm(mark native.MarkRecord) SuspendForm {
	return SuspendForm{Owner: mark.Owner, BindingGeneration: mark.BindingGeneration, N: mark.N}
}

// next is the record as this pass wants it stored, whether a role in it has no lease, and whether it differs
// from the one read so that a write is due. Its Form is what the leases say even where no write is allowed.
func (in SuspendInput) next(record *HeldSuspendRecord) (next HeldSuspendRecord, missing, due bool) {
	standing, live := in.Mark.standing(), in.Suspended.Presence == HolderLive
	var form SuspendForm
	switch {
	case standing != nil && live:
		form = markForm(*standing)
	case record != nil:
		form = SuspendForm{Owner: record.Form.Owner, BindingGeneration: record.Form.BindingGeneration, N: record.Form.N}
	default:
		return HeldSuspendRecord{}, false, false
	}
	for _, lease := range in.Leases.held[in.Mark.Session] {
		form.Roles = append(form.Roles, suspendedRoleOf(lease.role, lease.active.Pair, *lease.active.Holder))
	}
	if record != nil {
		for _, role := range record.Form.Roles {
			if !in.Leases.leased[role.Role] {
				form.Roles, missing = append(form.Roles, role), true
			}
		}
	}
	slices.SortFunc(form.Roles, func(a, b SuspendedRole) int { return cmp.Compare(a.Role, b.Role) })
	made := SuspendRecord{Session: in.Mark.Session, State: SuspendIncomplete, Form: form, MadeAt: in.Now}
	fits := len(form.Roles) <= MaxSuspendedRoles
	if record == nil {
		return HeldSuspendRecord{SuspendRecord: made, Key: in.Suspended.Record.Key}, missing, fits
	}
	next = *record
	if standing != nil {
		next.AbsentSince = time.Time{}
	} else if in.Mark.absent(record.Form) && record.AbsentSince.IsZero() {
		next.AbsentSince = in.Now
	}
	due = !next.AbsentSince.Equal(record.AbsentSince)
	if lost := record.State == SuspendLost; fits && (lost && live || !lost && !record.Form.equal(form)) {
		made.Last, made.AbsentSince = record.LastComplete(), next.AbsentSince
		next.SuspendRecord, due = made, true
	}
	if !due {
		next.Form = form
	}
	return next, missing, due
}

func (in SuspendInput) complete(record HeldSuspendRecord) ([]Batch, error) {
	var writes []Batch
	var ops []KeyOp
	for _, lease := range in.Leases.held[in.Mark.Session] {
		ops = append(ops, UpdateOp(lease.entry.Key, lease.entry.Value, lease.entry.Revision))
	}
	if len(ops) > 0 {
		writes = append(writes, NewBatch(LeaseBucket, []WriteKind{WriteSuspendRecord}, ops...))
	}
	next := record.SuspendRecord
	next.State, next.Last = SuspendComplete, nil
	batch, err := record.write(WriteSuspendRecord, next)
	if err != nil {
		return nil, err
	}
	return append(writes, *batch), nil
}

// matches reports whether what the mark and the leases say of the session is enough to match any record:
// otherwise nobody knows all that the session sees.
func (in SuspendInput) matches() bool {
	return in.ProjectsRead && in.Mark.standing().Visibility().Known &&
		!slices.ContainsFunc(in.Leases.held[in.Mark.Session], func(lease heldLease) bool { return lease.active.Holder.Context == nil })
}

func (in SuspendInput) wake(record *HeldSuspendRecord) *UnmatchedWake {
	if !in.Suspended.expired() {
		return nil
	}
	// A record that is being made again for one N still counts by its last complete form.
	stood := record != nil && (record.State == SuspendComplete || record.State == SuspendIncomplete && record.Last.answers(record.Form))
	if standing := in.Mark.standing(); standing != nil {
		if stood && in.matches() && record.Form.answers(markForm(*standing)) {
			return nil
		}
		return &UnmatchedWake{Session: in.Mark.Session, Lane: native.OwnerWakePrefix + standing.Owner, N: standing.N, At: standing.MarkedAt}
	}
	if record == nil || !in.Mark.absent(record.Form) || !stood && record.State != SuspendLost {
		return nil
	}
	return &UnmatchedWake{Session: in.Mark.Session, Lane: native.OwnerWakePrefix + record.Form.Owner, N: record.Form.N, At: record.MadeAt}
}

// HolderAfterLossInput is one role after a loss of the leases. Restored is its lease in the source
// generation, with the pair that it had there: the move gives each lease a pair of the new generation, which
// is above every record's. It is nil for a role with none.
type HolderAfterLossInput struct {
	Role     string
	Restored *Active
	Records  SuspendRecords
}

// HolderAfterLoss is who holds the role after the loss. Proved reports that a last complete form names the
// role, so that it had a lease. Holder is nil for a lease that is vacant, or for no lease at all where
// nothing else proves one. Pair is that of the evidence that counted, as the stores held it. Lost are the
// sessions whose record becomes lost.
type HolderAfterLoss struct {
	Proved bool
	Holder *Holder
	Pair   Pair
	Lost   []string
}

// DecideHolderAfterLoss decides who holds the role by the highest pair among the last complete form of each
// record and the restored lease, which counts only above every record. A role that its newest record says
// is leaving, and a restored lease that names a session whose complete or lost record does not name the
// role, leave it unknown whether another session took it: the role gets a vacant lease, and the record
// becomes lost. A lost record counts as it did while it was complete, so that each helper of one recovery
// decides the same.
func DecideHolderAfterLoss(in HolderAfterLossInput) (HolderAfterLoss, error) {
	records, err := in.Records.All()
	if err != nil {
		return HolderAfterLoss{}, err
	}
	var after HolderAfterLoss
	var session string
	var newest *SuspendedRole
	disowned := false
	for _, record := range records {
		form := record.LastComplete()
		role := form.role(in.Role)
		if role == nil {
			disowned = disowned || record.State != SuspendIncomplete && in.Restored != nil && in.Restored.Holder != nil && in.Restored.Holder.Session == record.Session
			continue
		}
		after.Proved = true
		if newest == nil || newest.Pair.Less(role.Pair) {
			session, newest = record.Session, role
		}
	}
	switch {
	case in.Restored != nil && (newest == nil || newest.Pair.Less(in.Restored.Pair)):
		after.Pair = in.Restored.Pair
		if disowned {
			after.Lost = []string{in.Restored.Holder.Session}
		} else {
			after.Holder = in.Restored.Holder
		}
	case newest != nil:
		after.Pair = newest.Pair
		if newest.Leaving {
			after.Lost = []string{session}
		} else {
			after.Holder = &Holder{Session: session, ClientInstanceID: newest.ClientInstanceID, LivePushContext: newest.LivePushContext, Context: newest.Context, ClaimedAt: RecordTime(newest.ClaimedAt)}
		}
	}
	return after, nil
}

// DecideSuspendAfterLoss describes what a recovery writes into the records that it decided after from, one
// batch for each record: the holder's names the role as the lease that the recovery gave it at the pair
// given, and each lost one says so. An entry at given or above is another helper's or a later write, and
// stays.
func DecideSuspendAfterLoss(records SuspendRecords, role string, after HolderAfterLoss, given Pair) ([]Batch, error) {
	held, err := records.All()
	if err != nil {
		return nil, err
	}
	var writes []Batch
	for _, record := range held {
		next, changed := record.SuspendRecord, false
		if slices.Contains(after.Lost, record.Session) && record.State != SuspendLost {
			next.State, changed = SuspendLost, true
		}
		if after.Holder != nil && after.Holder.Session == record.Session {
			next.Form.Roles = slices.Clone(next.Form.Roles)
			if next.Last != nil {
				last := *next.Last
				last.Roles = slices.Clone(last.Roles)
				next.Last = &last
			}
			for _, entry := range []*SuspendedRole{next.Form.role(role), next.Last.role(role)} {
				if entry != nil && entry.Pair.Less(given) {
					*entry, changed = suspendedRoleOf(role, given, *after.Holder), true
				}
			}
		}
		if !changed {
			continue
		}
		batch, err := record.write(WriteSuspendRecord, next)
		if err != nil {
			return nil, err
		}
		writes = append(writes, *batch)
	}
	return writes, nil
}
