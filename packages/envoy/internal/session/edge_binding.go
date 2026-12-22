package session

// The binding of a session to the Dispatch agent token that registered it through an edge
// listener: an agent token names a person, not a session, so the session's record is the one
// place that says which token's session it is (SessionEntry.Edge). The first edge-forwarded
// registration creates the record bound to its token before it changes anything else of the
// session (BindEdgeWithin). Registration and claim refresh write over a binding only on behalf of
// the bound token (write, PutClaimRefresh), so another credential cannot move the session onto
// unbound delivery. Deleting the record removes the binding; a conditional delete for an edge
// token can remove only its own binding (DeleteConditions.EdgeToken).

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// ErrEdgeNotBound is a write for an edge-forwarded request of an agent token on a session whose
// record is not bound to that token: the record names another token, or none, so the session is
// another token's or another credential's. Nothing was written.
var ErrEdgeNotBound = errors.New("the session's record is not bound to the agent token of the request")

// EdgeBinding is what a record carries of the agent token that registered its session: the
// token's Dispatch id, its person's login, and when Dispatch was asked the answer that last held
// the record, in Unix milliseconds. A binding always names its token: NewEdgeBinding makes none
// without one, and DecodeEntry refuses a record that names a person or an answer's time beside no
// token, so no entry holds a person of no token. A record no agent token registered holds no
// binding at all (SessionEntry.Edge is nil).
type EdgeBinding struct {
	token     string
	owner     string
	checkedAt int64
}

// NewEdgeBinding is the binding of the agent token whose Dispatch id is token, acting for the
// person owner, by an answer Dispatch was asked at checkedAt (Unix milliseconds), and nil for an
// empty token, since a binding names its token.
func NewEdgeBinding(token, owner string, checkedAt int64) *EdgeBinding {
	if token == "" {
		return nil
	}
	return &EdgeBinding{token: token, owner: owner, checkedAt: checkedAt}
}

// Token is the Dispatch id of b's agent token, "" for no binding.
func (b *EdgeBinding) Token() string {
	if b == nil {
		return ""
	}
	return b.token
}

// Owner is the login of the person b's token acts for, "" for no binding.
func (b *EdgeBinding) Owner() string {
	if b == nil {
		return ""
	}
	return b.owner
}

// CheckedAt is when Dispatch was asked the answer that last held b's record, in Unix
// milliseconds, 0 for no binding.
func (b *EdgeBinding) CheckedAt() int64 {
	if b == nil {
		return 0
	}
	return b.checkedAt
}

// BoundTo reports whether e is bound to the agent token whose Dispatch id is token. No record is
// bound to the empty token.
func (e SessionEntry) BoundTo(token string) bool {
	return e.Edge != nil && e.Edge.token == token
}

// edgeKeys are the keys a record stores its binding under (SessionEntry.Edge), flat beside the
// entry's own keys, as every build that knows the binding stores it: encodeSessionEntry writes
// them, none for an entry with no binding, and DecodeEntry reads them (binding).
type edgeKeys struct {
	EdgeToken     string `json:"edge_token,omitempty"`
	EdgeOwner     string `json:"edge_owner,omitempty"`
	EdgeCheckedAt int64  `json:"edge_checked_at,omitempty"`
}

// edgeKeysOf is the keys b is stored under, none for no binding.
func edgeKeysOf(b *EdgeBinding) edgeKeys {
	if b == nil {
		return edgeKeys{}
	}
	return edgeKeys{EdgeToken: b.token, EdgeOwner: b.owner, EdgeCheckedAt: b.checkedAt}
}

// binding is the binding k stores in the record held under key, nil for a record that names no
// token and nothing else of a binding. A record that names a person or an answer's time beside no
// token is refused, wrapping ErrEntryUnbound, as DecodeEntry refuses every other record that no
// registration writes: each build that knows these keys writes all three from one binding, or
// none, and a build that does not know them carries all three as it read them (stampClaim), so no
// listener stored such a record. Read as an unbound record, it would be an in-house session's
// registration made of a binding broken or forged in the bucket; refused, every reader takes it
// for no record, and the next registration of the key writes over it.
func (k edgeKeys) binding(key string) (*EdgeBinding, error) {
	switch {
	case k.EdgeToken != "":
		return &EdgeBinding{token: k.EdgeToken, owner: k.EdgeOwner, checkedAt: k.EdgeCheckedAt}, nil
	case k.EdgeOwner != "" || k.EdgeCheckedAt != 0:
		return nil, fmt.Errorf("%w: stored under %s, it names an agent token's person or answer and no token", ErrEntryUnbound, key)
	}
	return nil, nil
}

// EdgePlaceholder reports whether e is the record a first edge-forwarded registration holds its
// session's binding with (BindEdgeWithin) until that registration's own entry write lands: bound
// to an agent token and naming no consumer delivery, which no registration this build answers
// leaves, since an edge registration is refused where it can give no consumer. It holds the
// binding and nothing else, so no reader of a session takes it for one: Get, Refresh and
// RefreshFromLeader answer it as no record, Lookup as gone, and List and LiveCount leave it out.
// The writes of the record read it as the bucket holds it (write, PutClaimRefresh,
// rewriteStoredEntry, StoredByWriter). Its own registration can settle it, but a write from
// another credential is refused. A recheck cannot rewrite it and only its original registration
// can settle it while it stands. That keeps the creation revision stable for EdgeSessionsAheadOf.
func (e SessionEntry) EdgePlaceholder() bool {
	return e.Edge != nil && e.Delivery != DeliveryConsumer
}

func (e SessionEntry) registrationPlaceholder() bool {
	return e.RegistrationPending || e.EdgePlaceholder()
}

// EdgeBound reports whether this registry's copy holds sessionID's record bound to an agent
// token, the placeholder of a first registration in flight included (EdgePlaceholder): the one
// read of a binding every writer of the session's consumer makes (cmd/listener's
// sessionDelivery.maxAckPendingOf), so an edge-bound session's consumer is created with its
// window from the first registration's own call, which follows its placeholder's write. A record
// past its deadline is no record, as Get reads it. It takes only the shared lock.
func (r *SessionRegistry) EdgeBound(sessionID string) bool {
	now := r.now()
	r.mu.RLock()
	cs, ok := r.cache.Get(sessionID)
	r.mu.RUnlock()
	return ok && !cs.expired(now) && cs.entry.Edge != nil
}

// First registrations finish or release their slots within the request budget. A slot that
// survives this long can be reclaimed without a live request still using it.
const registrationPlaceholderAbandoned = 30 * time.Second

// ErrSharedRegistrationPending means a first shared registration holds the session ID but has
// not settled its record. A competing request must retry rather than change that session.
var ErrSharedRegistrationPending = errors.New("the session's first shared registration is pending")

// ReserveSharedRegistration reserves a missing session ID before the first shared registration can
// change interests, filters, or the known-session record. The compare-and-swap fences against
// BindEdgeWithin on every listener. A settled shared record needs no reservation and returns zero.
// A pending shared record can be replaced after its request budget and cleanup have expired.
func (r *SessionRegistry) ReserveSharedRegistration(ctx context.Context, sessionID, machineID, admissionToken string, sent bus.Sent) (uint64, error) {
	if machineID == "" || admissionToken == "" {
		return 0, fmt.Errorf("reserve session %s: %w: the registration must name a machine and admission token", sessionID, ErrEntryUnbound)
	}
	kv, epoch := r.watcher.Handle()
	for range entryWriteLosses {
		stored, revision, found, err := readEntryFromLeader(ctx, kv, sessionID)
		if err != nil {
			return 0, fmt.Errorf("read session %s from the bucket's stream leader to reserve it: %w", sessionID, err)
		}
		now := r.now()
		if found {
			switch {
			case stored.Edge != nil:
				return 0, ErrEdgeNotBound
			case !stored.RegistrationPending:
				return 0, nil
			case now.Sub(time.UnixMilli(stored.UpdatedAt)) < registrationPlaceholderAbandoned:
				return 0, ErrSharedRegistrationPending
			}
		}
		entry := SessionEntry{
			SessionID: sessionID, MachineID: machineID, UpdatedAt: now.UnixMilli(),
			AdmissionToken: admissionToken, RegistrationPending: true,
		}
		written, lost, err := r.writeEntryAt(ctx, kv, epoch, sessionID, entry, stored.UpdatedAt, stored.WrittenAt, revision, sent)
		if err != nil {
			return 0, fmt.Errorf("reserve session %s for shared registration: %w", sessionID, err)
		}
		if !lost {
			return written, nil
		}
	}
	return 0, fmt.Errorf("%w: reserve session %s for shared registration", ErrWriteConflict, sessionID)
}

// BindEdgeWithin is the first step of an edge-forwarded registration of sessionID, taken before
// the registration changes anything of the session (its known-session record, its role claims, its
// interest row, its consumer): it acquires the binding. It reads the record from the bucket
// stream's leader. It returns any settled record or another active edge placeholder with
// revision zero and refuses a fresh shared reservation. Where no record stands, or a shared
// reservation or an edge placeholder of this token has been abandoned, it asks admit once.
// If admit passes, it writes the placeholder at the revision it read, so only one competing
// first registration can hold the session ID. The caller receives the new revision for cleanup.
//
// The record it writes names no delivery, so no relay starts for it and the topic fan-out
// delivers it nothing (SessionEntry.Delivery) until the registration's own write: it exists to
// hold the binding. A read the leader did not answer is the error, and so is admit's. After
// entryWriteLosses writes another writer beat, each followed by a read that found no writer's
// record, it answers ErrWriteConflict. sent counts each placeholder write attempt.
func (r *SessionRegistry) BindEdgeWithin(ctx context.Context, sessionID string, entry SessionEntry, admit func() error, sent bus.Sent) (stored SessionEntry, created uint64, err error) {
	if entry.Edge == nil {
		return SessionEntry{}, 0, fmt.Errorf("bind session %s to an agent token: the entry names no token", sessionID)
	}
	if entry.MachineID == "" {
		return SessionEntry{}, 0, fmt.Errorf("bind session %s to an agent token: %w: the entry names no machine", sessionID, ErrEntryUnbound)
	}
	kv, epoch := r.watcher.Handle()
	admitted := false
	for range entryWriteLosses {
		stored, revision, found, err := readEntryFromLeader(ctx, kv, sessionID)
		if err != nil {
			return SessionEntry{}, 0, fmt.Errorf("read session %s from the bucket's stream leader to bind it: %w", sessionID, err)
		}
		now := r.now()
		if found {
			abandoned := now.Sub(time.UnixMilli(stored.UpdatedAt)) >= registrationPlaceholderAbandoned
			switch {
			case stored.RegistrationPending:
				if !abandoned {
					return SessionEntry{}, 0, ErrSharedRegistrationPending
				}
			case abandoned && stored.EdgePlaceholder() && stored.BoundTo(entry.Edge.token):
			default:
				return stored, 0, nil
			}
		}
		if !admitted {
			if err := admit(); err != nil {
				return SessionEntry{}, 0, err
			}
			admitted = true
		}
		entry.SessionID = sessionID
		entry.UpdatedAt = now.UnixMilli()
		written, lost, err := r.writeEntryAt(ctx, kv, epoch, sessionID, entry, stored.UpdatedAt, stored.WrittenAt, revision, sent)
		if err != nil {
			return SessionEntry{}, 0, fmt.Errorf("bind session %s to an agent token: %w", sessionID, err)
		}
		if !lost {
			return entry, written, nil
		}
	}
	return SessionEntry{}, 0, fmt.Errorf("%w: bind session %s to an agent token", ErrWriteConflict, sessionID)
}

// EdgeSessionsAheadOf is how many live sessions bound to an agent token of owner stand ahead of
// sessionID's first edge-forwarded registration, whose record BindEdgeWithin created at revision,
// in the order of the bucket's stream: the count that registration is admitted or refused on
// (cmd/listener's bindEdgeRegistration). It first waits until this registry's copy follows the
// bucket and has applied a record at or past revision (kvwatch.Watcher.WaitApplied), so every
// record the bucket stored up through revision, on any listener, is in the copy, or a later record
// of its key. It then counts, under the shared lock and live as LiveEdgeSessionsOf judges it, each
// record of owner's but sessionID's own: every settled one (no placeholder, EdgePlaceholder),
// whatever its revision, and every placeholder the copy holds at a revision below revision. A
// placeholder past revision is a later first registration, which counts this one in its turn.
//
// The order of the stream's revisions is the fence: no lock of one listener's fences shared
// listeners that run as several replicas, but every replica's copy reads the one stream in the
// one order. So of first registrations racing for one person, the ones whose records landed first
// are admitted, up to the bound, and each later one counts them all; a placeholder settles only
// once its registration was admitted, which it was only after counting every earlier one, so no
// two admissions miss each other. That holds because a placeholder keeps the revision it was
// created at until its own registration settles or releases it: a recheck writes nothing over it
// (RecheckEdgeWithin), and a second registration of its id by its token is refused while it
// stands. Every error is toward refusal: a placeholder whose revision the copy cannot give
// (Copy.FenceFor answers 0 while a read begun in another epoch is under way) is counted, and so is
// an earlier placeholder whose registration then failed, until its release lands
// (ReleaseEdgeBinding); the client's retry after its refusal's Retry-After repairs either. The
// wait's error is the error: a watcher that ended or stopped, or ctx's end, which a copy that does
// not follow its bucket, or does not apply the record, meets once the caller's bound passes.
func (r *SessionRegistry) EdgeSessionsAheadOf(ctx context.Context, owner, sessionID string, revision uint64) (int, error) {
	if err := r.watcher.WaitApplied(ctx, revision); err != nil {
		return 0, fmt.Errorf("wait for the copy of the session bucket to apply session %s's record at revision %d: %w", sessionID, revision, err)
	}
	epoch := r.watcher.Epoch()
	now := r.now()
	r.mu.RLock()
	defer r.mu.RUnlock()
	ahead := 0
	for id, cs := range r.cache.All() {
		if id == sessionID || cs.entry.Edge == nil || cs.entry.Edge.owner != owner || r.stateOf(cs.entry, now) != Live {
			continue
		}
		if cs.entry.EdgePlaceholder() && r.cache.FenceFor(epoch, id) > revision {
			continue
		}
		ahead++
	}
	return ahead, nil
}

func (r *SessionRegistry) LiveEdgeSessionsOf(owner string) int {
	now := r.now()
	r.mu.RLock()
	defer r.mu.RUnlock()
	live := 0
	for _, cs := range r.cache.All() {
		if !cs.expired(now) && !cs.entry.EdgePlaceholder() && cs.entry.Edge.Owner() == owner &&
			cs.entry.Edge != nil && r.stateOf(cs.entry, now) == Live {
			live++
		}
	}
	return live
}

// ReleaseEdgeBinding deletes the placeholder BindEdgeWithin or ReserveSharedRegistration created
// if that first registration fails. A record written since (the registration's own
// write, another registration's) is kept: the delete is fenced on revision (bus.KeyValue.DeleteAt),
// and its refusal is no error. sent counts each delete sent, including a refusal.
func (r *SessionRegistry) ReleaseEdgeBinding(ctx context.Context, sessionID string, revision uint64, sent bus.Sent) error {
	kv, epoch := r.watcher.Handle()
	deleted, answered, err := bus.BoundedOn(ctx, kv, func() (uint64, error) {
		return kv.CountingSends(sent).DeleteAt(ctx, sessionID, revision)
	})
	switch {
	case !answered:
		return fmt.Errorf("release session %s's binding at revision %d: %w", sessionID, revision, err)
	case bus.IsCASConflict(err):
		return nil
	case err != nil:
		return fmt.Errorf("release session %s's binding at revision %d: %w", sessionID, revision, err)
	}
	r.reconcileDeleted(ctx, kv, epoch, sessionID, max(revision, deleted))
	return nil
}

// RecheckEdgeWithin writes the answer of a later ask of the agent token bound to sessionID on its
// record, as the bucket's stream leader holds it (rewriteStoredEntry): projects, the keys of the
// projects that answer names, and edge, that answer's binding of the same token, whose CheckedAt
// is its time. It writes only over a record bound to edge's token, and only an answer asked after
// the one the record holds, so an answer asked before it never takes its place and two rechecks of
// one answer write once. UpdatedAt is kept as read: an answer says nothing of whether the
// session's process answers. A record bound to another token, or to none, is ErrEdgeNotBound, and
// one the bucket does not hold is the error matching nats.ErrKeyNotFound.
//
// A placeholder (SessionEntry.EdgePlaceholder) is written nothing, and that is no error: its
// revision is the one its first registration created it at, which that registration's count of
// the person's sessions, and each later first registration's, is fenced on (EdgeSessionsAheadOf).
// A rewrite would move it past a later first registration's record, and each of the two would
// then count the other as behind it and be admitted past the bound. Nothing needs the answer
// there: no relay sends a placeholder's session a frame, and the registration's own write, which
// carries an answer of its own, replaces it. sent counts each rewrite attempted.
func (r *SessionRegistry) RecheckEdgeWithin(ctx context.Context, sessionID string, edge *EdgeBinding, projects []string, sent bus.Sent) error {
	if edge == nil {
		return fmt.Errorf("recheck session %s's agent token: the answer names no token", sessionID)
	}
	missing := fmt.Errorf("recheck session %s's agent token: the bucket holds no entry of it: %w", sessionID, nats.ErrKeyNotFound)
	notBound := false
	err := r.rewriteStoredEntry(ctx, sessionID, "recheck its agent token", missing, func(entry *SessionEntry) bool {
		if !entry.BoundTo(edge.token) {
			notBound = true
			return false
		}
		notBound = false
		if entry.EdgePlaceholder() || edge.checkedAt <= entry.Edge.checkedAt {
			return false
		}
		entry.Edge = edge
		entry.Projects = append([]string{}, projects...)
		return true
	}, sent)
	if err == nil && notBound {
		return fmt.Errorf("recheck session %s's agent token: %w", sessionID, ErrEdgeNotBound)
	}
	return err
}
