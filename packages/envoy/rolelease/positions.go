package rolelease

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrUndecided refuses a decision about a role that an undecided mark closes, also on an Active lease. Its
// caller answers unavailable.
var ErrUndecided = errors.New("rolelease: an undecided mark closes the role")

// SettledThrough returns the project's settled bound, the greater of its handled position and
// its expiry floor: a data copy of the project at or below it has its receipt, its expiry
// decision or its recipient refusal's position move committed.
func (s ProjectState) SettledThrough() uint64 { return max(s.Handled, s.Floor) }

// Covers reports whether the descriptor covers seq, inside its interval (From, Through]. A nil
// descriptor covers nothing.
func (d *RetentionDescriptor) Covers(seq uint64) bool {
	return d != nil && d.From < seq && seq <= d.Through
}

// CopyDecided reports whether the project's data copy at seq is decided: at or below the settled
// bound, inside the retention descriptor, or named by the pending slot. No read path delivers a
// decided copy as data, and no input claim gains authority for it. own is the copy's own record, nil for a
// copy without one. Where it stands it alone decides, and only once it says told: a floor or a position can
// have passed a copy whose sender still waits.
func CopyDecided(state ProjectState, seq uint64, own *CopyRecord) bool {
	if own != nil {
		return own.State == CopyTold
	}
	return seq <= state.SettledThrough() || state.Retention.Covers(seq) || state.Pending.names(seq)
}

func copyUndecided(state ProjectState, seq uint64, record *SendRecord, own *CopyRecord) bool {
	return !CopyDecided(state, seq, own) && (own != nil || !record.owed(seq))
}

func (p *PendingSlot) names(seq uint64) bool {
	switch {
	case p == nil:
		return false
	case p.Notice != nil:
		return p.Notice.Sequence == seq
	case p.Refusal != nil:
		return p.Refusal.movesTo() == seq
	}
	return false
}

// CopyDelivery is how a read path delivers one leader-stored copy of a role mailbox: as data or
// not, and Gap, the retention descriptor whose gap the path reports before it, where the copy's
// predecessor lies inside that descriptor.
type CopyDelivery struct {
	Data bool
	Gap  *RetentionDescriptor
}

// DeliverCopy decides how live push and catch-up deliver a leader-stored copy of the lease's role
// mailbox, with record, the copy's admission record, nil for a marker. A marker, a decided copy
// (CopyDecided), a copy whose record holds an owed decision, and every copy of the descriptor's
// interval, a restored original and the predecessor anchor among them, are no data. Nor is an
// imported copy whose import is not complete: its record is still staged or holds a stage's debt, or
// it has none, and until then its original can be delivered on the old path; nor one whose record
// names another copy of the message. A copy that this build cannot read is no data, nor is one with a
// record of its own in copies, whatever the record says, and no copy of a role that an undecided mark
// closes. A data copy whose Envoy-Role-Predecessor lies inside the project's descriptor comes after
// that descriptor's gap, so the first live copy after compaction reports the retention gap before
// later mail.
func DeliverCopy(lease Lease, c MailboxCopy, record *SendRecord, copies CopyRecords) (CopyDelivery, error) {
	switch {
	case lease.Undecided != nil:
		return CopyDelivery{}, nil
	case lease.Active == nil:
		return CopyDelivery{}, fmt.Errorf("%w: only an Active lease delivers role mail", ErrInvalidRequest)
	}
	project, ok := copyProjectOf(lease.Role, c)
	if !ok {
		return CopyDelivery{}, nil
	}
	if err := copies.since(lease.Generation, lease.Role, 0); err != nil {
		return CopyDelivery{}, err
	}
	own, err := copies.Of(c)
	if err != nil {
		return CopyDelivery{}, err
	}
	state := lease.Active.Projects[project]
	if own != nil || !copyUndecided(state, c.Sequence, record, nil) {
		return CopyDelivery{}, nil
	}
	_, read, unread := readRoleCopy(lease.Generation, lease.Role, project, c)
	if unread != nil || importIncomplete(read, c, record) {
		return CopyDelivery{}, nil
	}
	delivery := CopyDelivery{Data: true}
	if predecessor, err := strconv.ParseUint(headerValue(c.Headers, native.HeaderRolePredecessor), 10, 64); err == nil && state.Retention.Covers(predecessor) {
		delivery.Gap = state.Retention
	}
	return delivery, nil
}

func importIncomplete(read SendRecord, c MailboxCopy, record *SendRecord) bool {
	if record == nil {
		return read.Anchor != nil
	}
	return record.StagedBy != "" || record.StageDebt || record.Anchor != nil && !record.ownsCopy(c)
}

// ClampPositions clamps a project's handled position and its expiry floor, each on its own, to
// the captured tail of a move whose stream ends below them. A copy above the clamped bounds is
// unread again whatever its stored time, and every other piece of the project's evidence stays.
func ClampPositions(state ProjectState, tail uint64) ProjectState {
	state.Handled = min(state.Handled, tail)
	state.Floor = min(state.Floor, tail)
	return state
}

func roleMailbox(role, project string) (string, error) {
	claim, err := contracts.RoleClaimOf(role)
	if err != nil {
		return "", fmt.Errorf("%w: %q is no role key: %w", ErrInvalidRequest, role, err)
	}
	return native.RoleMailboxSubject(project, claim.Role)
}

func isMarker(c MailboxCopy) bool {
	return slices.ContainsFunc(c.Headers, func(h native.HeaderField) bool { return h.Name == native.HeaderMarker })
}

func copyProjectOf(role string, c MailboxCopy) (string, bool) {
	project, ok := CopyProject(c)
	if !ok || isMarker(c) {
		return "", false
	}
	subject, err := roleMailbox(role, project)
	return project, err == nil && subject == c.Subject
}

// activeRecord is the Active lease for a decision of its own about the role, which an undecided mark
// refuses. A write that finishes a decision committed before the mark takes markedRecord.
func (read LeaseRead) activeRecord() (RoleRecord, error) {
	r, err := read.markedRecord()
	if err == nil && r.Lease.Undecided != nil {
		return RoleRecord{}, fmt.Errorf("%w: %s", ErrUndecided, read.Key)
	}
	return r, err
}

func (read LeaseRead) markedRecord() (RoleRecord, error) {
	r, err := read.Record()
	if err != nil {
		return RoleRecord{}, err
	}
	if r.State != RecordActive {
		return RoleRecord{}, fmt.Errorf("%w: the lease is not Active", ErrRecordState)
	}
	return r, nil
}

func newNonce() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
