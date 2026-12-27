package rolelease

import (
	"fmt"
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

// DecideRetention decides one compaction step of project on a read of the role's lease, held or
// vacant, at now, with copies, the leader-stored copies and markers of the project's role mailbox
// subject, in sequence order. Above the descriptor's Through, or the handled position where the
// project has none, it takes only the oldest contiguous eligible prefix, and stops at the first
// ineligible record even where a later copy has an older stored time. A data copy is eligible
// once its expiry is committed (at or below the floor) and its deadline, an imported copy's by its
// anchor, is more than EvidenceWindow old; a marker once the copy it covers lies inside the
// coverage; and a lost marker, which covers its own sequence, once its own stored time is as old as
// a data copy's must be. None is eligible while the project's pending decision needs it: the copy
// that the decision names, a refusal's original, and every marker of its publication, whatever the
// reason that the sender is told. One descriptor covers
// (From, Through]: From is the handled position at the first install and stays when the
// descriptor widens, Through the last eligible sequence, and the range identity is the shared
// GapRangeDigest of the role mailbox subject, the stream identity, From and Through. Neither the
// handled position nor the floor moves. A pending change or a receipt makes the revision stale,
// and the caller decides again.
func DecideRetention(read LeaseRead, project string, copies []MailboxCopy, now time.Time) (RetentionDecision, error) {
	r, err := read.activeRecord()
	if err != nil {
		return RetentionDecision{}, err
	}
	subject, err := roleMailbox(r.Lease.Role, project)
	if err != nil {
		return RetentionDecision{}, err
	}
	state, ok := r.Lease.Active.Projects[project]
	if !ok {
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
		if c.StreamID != state.StreamID || !retentionEligible(state, c, covered, now) {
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

func retentionEligible(state ProjectState, c MailboxCopy, covered uint64, now time.Time) bool {
	if state.Pending.needs(c) {
		return false
	}
	old := now.Sub(copyDeadline(c)) > EvidenceWindow
	switch {
	case isMarker(c) && headerValue(c.Headers, native.HeaderGapKind) == native.GapKindLost:
		return old
	case isMarker(c):
		seq, err := strconv.ParseUint(headerValue(c.Headers, native.HeaderGapSeq), 10, 64)
		return err == nil && seq <= covered && !state.Pending.names(seq)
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
// descriptor: every leader-stored copy and marker of copies, the project's role mailbox subject in
// sequence order, inside (From, Through], apart from the predecessor anchor, the subject's last
// stored record, while no later record of the subject exists, and apart from the copy, the original
// and the marker that the project's pending decision still needs, whatever descriptor covers them.
// A descriptor of another stream history than the project's covers nothing until it is rebased. The
// deletes need no fresh mailbox write, so a partial run resumes from the descriptor alone.
func RetentionDeletes(lease Lease, project string, copies []MailboxCopy) ([]uint64, error) {
	if lease.Active == nil {
		return nil, fmt.Errorf("%w: only an Active lease holds descriptors", ErrInvalidRequest)
	}
	subject, err := roleMailbox(lease.Role, project)
	if err != nil {
		return nil, err
	}
	state := lease.Active.Projects[project]
	d := state.Retention
	if d == nil || d.StreamID != state.StreamID {
		return nil, nil
	}
	var last uint64
	for _, c := range copies {
		if c.Subject == subject {
			last = max(last, c.Sequence)
		}
	}
	var deletes []uint64
	for _, c := range copies {
		if c.Subject == subject && c.StreamID == d.StreamID && d.Covers(c.Sequence) && c.Sequence != last && !state.Pending.needs(c) {
			deletes = append(deletes, c.Sequence)
		}
	}
	return deletes, nil
}
