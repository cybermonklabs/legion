package rolelease

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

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
// decided copy as data, and no input claim gains authority for it.
func CopyDecided(state ProjectState, seq uint64) bool {
	return seq <= state.SettledThrough() || state.Retention.Covers(seq) || state.Pending.names(seq)
}

func copyUndecided(state ProjectState, seq uint64, record *SendRecord) bool {
	return !CopyDecided(state, seq) && !record.owed(seq)
}

func (p *PendingSlot) needs(c MailboxCopy) bool {
	digest := ""
	switch {
	case p == nil:
		return false
	case p.names(c.Sequence):
		return true
	case p.Notice != nil:
		digest = p.Notice.Digest
	default:
		if p.Refusal.Sequence == c.Sequence && p.Refusal.StreamID == storedStreamID(c) {
			return true
		}
		digest = p.Refusal.Digest
	}
	_, marks := gapOf(c, digest)
	return marks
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
// it has none, and until then its original can be delivered on the old path. A data copy
// whose Envoy-Role-Predecessor lies inside the project's descriptor comes after that descriptor's
// gap, so the first live copy after compaction reports the retention gap before later mail.
func DeliverCopy(lease Lease, c MailboxCopy, record *SendRecord) (CopyDelivery, error) {
	if lease.Active == nil {
		return CopyDelivery{}, fmt.Errorf("%w: only an Active lease delivers role mail", ErrInvalidRequest)
	}
	project, ok := copyProjectOf(lease.Role, c)
	if !ok {
		return CopyDelivery{}, nil
	}
	state := lease.Active.Projects[project]
	if !copyUndecided(state, c.Sequence, record) || importIncomplete(c, record) {
		return CopyDelivery{}, nil
	}
	delivery := CopyDelivery{Data: true}
	if predecessor, err := strconv.ParseUint(headerValue(c.Headers, native.HeaderRolePredecessor), 10, 64); err == nil && state.Retention.Covers(predecessor) {
		delivery.Gap = state.Retention
	}
	return delivery, nil
}

func importIncomplete(c MailboxCopy, record *SendRecord) bool {
	if record != nil {
		return record.StagedBy != "" || record.StageDebt
	}
	_, wrapper, err := DecodeStoredRoleCopy(c.Body)
	return err == nil && wrapper.Anchor != nil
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

func (read LeaseRead) activeRecord() (RoleRecord, error) {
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
