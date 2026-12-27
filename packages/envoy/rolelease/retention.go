package rolelease

import (
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// EvidenceWindow is how long a decided original above handled progress stays after its fixed
// deadline: compaction takes only a copy whose deadline is more than this old.
const EvidenceWindow = 72 * time.Hour

// RetentionDecision is a compaction decision: the descriptor that it installs or widens, nil when
// no eligible prefix extends the project's coverage, and the compare-and-set on the revision that
// supplied the project's evidence, with the record that it commits.
type RetentionDecision struct {
	Descriptor *RetentionDescriptor
	Write      *Batch
	Lease      *Lease
}

// DecideRetention decides one compaction step of project at now, for a role that is held or vacant.
// The caller reads the role's lease (before), then copies, the leader-stored copies and markers of the
// project's role mailbox subject in sequence order, and records, one whole listing of the lease's
// generation's admission keys, and then the lease again (read). Everything is decided on that second
// read and conditioned on its revision, so a role whose lease is written during every listing is
// compacted all the same. A write that loses its condition needs only a new second read, with the
// same copies and records.
//
// Above the descriptor's Through, or the handled position where the project has none, it takes only
// the oldest contiguous eligible prefix, and stops at the
// first ineligible record even where a later copy has an older stored time. A data copy is eligible
// once its expiry is committed (at or below the floor) and its deadline, an imported copy's by its
// anchor, is more than EvidenceWindow old; a marker once the copy it covers lies inside the
// coverage; and a lost marker, which covers its own sequence, once its own stored time is as old as
// a data copy's must be. None is eligible while a decision of the project needs it, the pending one
// or one that a record still owes behind it: the copy that the decision names, a refusal's original,
// and the decision's own marker, by the rule of StoredAs. A descriptor over such a copy would tell a
// later recovery that nothing is owed for it. An imported copy that no import committed has neither
// a record nor a marker, and is eligible as any other data copy once a later copy's expiry took the
// floor past it. One descriptor covers (From, Through]: From is the handled position at the first
// install and stays when the descriptor widens, Through the last eligible sequence, and the range
// identity is the shared GapRangeDigest of the role mailbox subject, the stream identity, From and
// Through. Neither the handled position nor the floor moves.
//
// It decides nothing while either read names a pending import, whose end can make a record owe a
// decision that the listing does not show, or where the project's descriptor changed between the reads.
// The pending decision may change between them: one that was cleared since owes nothing, and a new one
// is in the second read. A listing that ends before its own Tail refuses with ErrReadBehind, and one
// from before the first lease read with ErrIncompleteEvidence: either can miss a debt.
func DecideRetention(before, read LeaseRead, project string, copies []MailboxCopy, records Listing, now time.Time) (RetentionDecision, error) {
	if before.Key != read.Key {
		return RetentionDecision{}, fmt.Errorf("%w: the lease reads are of %s and %s", ErrInvalidRequest, before.Key, read.Key)
	}
	first, err := before.activeRecord()
	if err != nil {
		return RetentionDecision{}, err
	}
	r, err := read.activeRecord()
	if err != nil {
		return RetentionDecision{}, err
	}
	debts, err := retentionDebts(before, r, project, records)
	if err != nil {
		return RetentionDecision{}, err
	}
	subject, err := roleMailbox(r.Lease.Role, project)
	if err != nil {
		return RetentionDecision{}, err
	}
	state, ok := r.Lease.Active.Projects[project]
	if !ok || first.Lease.Active.PendingImport != nil || r.Lease.Active.PendingImport != nil ||
		!sameDescriptor(first.Lease.Active.Projects[project].Retention, state.Retention) {
		return RetentionDecision{}, nil
	}
	from, through := state.Handled, state.Handled
	if d := state.Retention; d != nil {
		if d.StreamID != state.StreamID {
			return RetentionDecision{}, nil
		}
		from, through = d.From, max(d.Through, state.Handled)
	}
	covered := through
	for _, c := range copies {
		if c.Subject != subject || c.Sequence <= covered {
			continue
		}
		if c.StreamID != state.StreamID || !retentionEligible(state, debts, c, covered, now) {
			break
		}
		covered = c.Sequence
	}
	if covered == through {
		return RetentionDecision{}, nil
	}
	rangeID, err := native.GapRangeDigest(subject, state.StreamID, from, covered)
	if err != nil {
		return RetentionDecision{}, err
	}
	descriptor := RetentionDescriptor{From: from, Through: covered, StreamID: state.StreamID, RangeID: rangeID}
	state.Retention = &descriptor
	next := r.Lease.Active.clone()
	next.Projects[project] = state
	lease := r.with(next)
	write, err := r.write(WriteDescriptor, lease)
	if err != nil {
		return RetentionDecision{}, err
	}
	return RetentionDecision{Descriptor: &descriptor, Write: write, Lease: &lease}, nil
}

func sameDescriptor(a, b *RetentionDescriptor) bool {
	return a == b || a != nil && b != nil && *a == *b
}

type retentionDebt struct {
	slot PendingSlot
	send *SendRecord
}

func (d retentionDebt) needs(c MailboxCopy) bool {
	switch n := d.slot.Notice; {
	case d.slot.names(c.Sequence):
		return true
	case n != nil:
		gap, ok := gapOf(c, n.Digest)
		return ok && gap.marks(*n, d.send)
	}
	return d.slot.Refusal.Sequence == c.Sequence && d.slot.Refusal.StreamID == storedStreamID(c)
}

func retentionDebts(before LeaseRead, r RoleRecord, project string, records Listing) ([]retentionDebt, error) {
	if err := records.whole("adm." + generationToken(r.Lease.Generation) + ".*"); err != nil {
		return nil, err
	}
	if records.LastSequence < before.reflects() {
		return nil, fmt.Errorf("%w: the admission records were listed at %d, before the lease read at %d", ErrIncompleteEvidence, records.LastSequence, before.reflects())
	}
	state := r.Lease.Active.Projects[project]
	var debts []retentionDebt
	var pending *SendRecord
	for _, entry := range records.Entries {
		info, err := ParseKey(entry.Key)
		if err != nil {
			return nil, err
		}
		if entry.Deleted || info.Kind != KindAdmission || info.Generation != r.Lease.Generation {
			continue
		}
		record, err := DecodeAdmissionRecord(entry.Key, entry.Value)
		if err != nil {
			return nil, err
		}
		s := record.Send
		switch {
		case s == nil || s.Role != r.Lease.Role || s.Project != project:
		case slotNames(state.Pending, *s):
			pending = s
		case s.Decision != nil && s.Decision.Owed:
			slot, err := owedSlot(*s, state.StreamID)
			if err != nil {
				return nil, err
			}
			debts = append(debts, retentionDebt{slot: slot, send: s})
		}
	}
	if state.Pending != nil {
		debts = append(debts, retentionDebt{slot: *state.Pending, send: pending})
	}
	return debts, nil
}

func retentionEligible(state ProjectState, debts []retentionDebt, c MailboxCopy, covered uint64, now time.Time) bool {
	if slices.ContainsFunc(debts, func(d retentionDebt) bool { return d.needs(c) }) {
		return false
	}
	old := now.Sub(copyDeadline(c)) > EvidenceWindow
	switch {
	case isMarker(c) && headerValue(c.Headers, native.HeaderGapKind) == native.GapKindLost:
		return old
	case isMarker(c):
		seq, err := strconv.ParseUint(headerValue(c.Headers, native.HeaderGapSeq), 10, 64)
		return err == nil && seq <= covered && !slices.ContainsFunc(debts, func(d retentionDebt) bool { return d.slot.names(seq) })
	}
	return c.Sequence <= state.Floor && old
}

func copyDeadline(c MailboxCopy) time.Time {
	if !isMarker(c) {
		if _, wrapper, err := DecodeStoredRoleCopy(c.Body); err == nil {
			return ExpiryDeadline(c, &SendRecord{Anchor: wrapper.Anchor})
		}
	}
	return ExpiryDeadline(c, nil)
}

// RetentionDeletes returns the sequences that the service may delete under project's committed
// descriptor in read: every leader-stored copy and marker of copies, the project's role mailbox
// subject in sequence order, inside (From, Through], apart from the predecessor anchor, the last
// record of the subject that the current stream history stores, while no later one exists, and apart
// from the copy, the original and the marker that a decision of the project still needs, the pending
// one or one that records, listed whole after the lease read, still owe, whatever
// descriptor covers them. A descriptor of another stream history than the project's covers nothing
// until it is rebased. The deletes need no fresh mailbox write, so a partial run resumes from the
// descriptor and the debts alone.
func RetentionDeletes(read LeaseRead, project string, copies []MailboxCopy, records Listing) ([]uint64, error) {
	r, err := read.activeRecord()
	if err != nil {
		return nil, err
	}
	debts, err := retentionDebts(read, r, project, records)
	if err != nil {
		return nil, err
	}
	subject, err := roleMailbox(r.Lease.Role, project)
	if err != nil {
		return nil, err
	}
	state := r.Lease.Active.Projects[project]
	d := state.Retention
	if d == nil || d.StreamID != state.StreamID {
		return nil, nil
	}
	var last uint64
	for _, c := range copies {
		if c.Subject == subject && c.StreamID == d.StreamID {
			last = max(last, c.Sequence)
		}
	}
	var deletes []uint64
	for _, c := range copies {
		if c.Subject == subject && c.StreamID == d.StreamID && d.Covers(c.Sequence) && c.Sequence != last &&
			!slices.ContainsFunc(debts, func(d retentionDebt) bool { return d.needs(c) }) {
			deletes = append(deletes, c.Sequence)
		}
	}
	return deletes, nil
}
