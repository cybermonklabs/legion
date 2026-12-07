package session

// The binding of a session to the Dispatch agent token that registered it through an edge listener
// (dispatch://INFRA-8301): an agent token names a person, not a session, so the session's record
// is the one place that says which token's session it is (SessionEntry.EdgeToken, EdgeOwner,
// EdgeCheckedAt). The first edge-forwarded registration creates the record bound to its token
// before it changes anything else of the session (BindEdgeWithin), and every later write of the
// record either keeps the binding, for that token's own request, or ends it, for any other
// credential's (write, PutClearingGap, RecheckEdgeWithin). The deletes remove the record and the
// binding with it (Delete, DeleteIf, ReapSessions).

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// ErrEdgeNotBound is a write for an edge-forwarded request of an agent token on a session whose
// record is not bound to that token: the record names another token, or none, so the session is
// another token's or another credential's. Nothing was written.
var ErrEdgeNotBound = errors.New("the session's record is not bound to the agent token of the request")

// EdgeBinding is what a record carries of the agent token that registered its session: the
// token's Dispatch id, its person's login, and when Dispatch was asked the answer that last held
// the record, in Unix milliseconds. The zero EdgeBinding is a record no agent token registered.
type EdgeBinding struct {
	Token     string
	Owner     string
	CheckedAt int64
}

// Bound reports whether b names an agent token.
func (b EdgeBinding) Bound() bool { return b.Token != "" }

// Edge is the binding e carries, the zero EdgeBinding for a record no agent token registered.
func (e SessionEntry) Edge() EdgeBinding {
	return EdgeBinding{Token: e.EdgeToken, Owner: e.EdgeOwner, CheckedAt: e.EdgeCheckedAt}
}

// SetEdge writes b as e's binding: the zero EdgeBinding clears it.
func (e *SessionEntry) SetEdge(b EdgeBinding) {
	e.EdgeToken, e.EdgeOwner, e.EdgeCheckedAt = b.Token, b.Owner, b.CheckedAt
}

// edgePlaceholder reports whether e is the record a first edge-forwarded registration holds its
// session's binding with (BindEdgeWithin) until that registration's own entry write lands: bound
// to an agent token and naming no consumer delivery, which no registration this build answers
// leaves, since an edge registration is refused where it can give no consumer. It holds the
// binding and nothing else, so no reader of a session takes it for one: Get, Refresh and
// RefreshFromLeader answer it as no record, Lookup as gone, and List and LiveCount leave it out.
// The writes of the record read it as the bucket holds it (write, PutClearingGap,
// rewriteStoredEntry, StoredByWriter), so the registration's own write lands over it, another
// credential's write ends the binding, and the token's next request reads its binding.
func (e SessionEntry) edgePlaceholder() bool {
	return e.Edge().Bound() && e.Delivery != DeliveryConsumer
}

// BindEdgeWithin is the first step of an edge-forwarded registration of sessionID, taken before
// the registration changes anything of the session (its known-session record, its role claims, its
// interest row, its consumer): it acquires the binding. It reads the record from the bucket
// stream's leader (readEntryFromLeader). Where a writer's record stands it answers that record,
// with created 0, and writes nothing: the caller judges whether it is bound to the request's token
// (SessionEntry.EdgeToken). Where none does (no record, a delete marker, a record the server
// wrote, one that does not bind to the key) it asks admit once, the caller's own checks of a first
// registration, and where admit answers nil it writes entry, which must name an agent token and a
// machine, as the record at the revision read: a create-if-absent, an Update at that revision, so
// of two first registrations of one id on any listeners exactly one lands, and the other reads the
// winner's record on its next pass. It answers entry as written, with the revision it landed at,
// which the caller releases at if the registration is then refused (ReleaseEdgeBinding).
//
// The record it writes names no delivery, so no relay starts for it and the topic fan-out
// delivers it nothing (SessionEntry.Delivery) until the registration's own write: it exists to
// hold the binding. A read the leader did not answer is the error, and so is admit's. After
// entryWriteLosses writes another writer beat, each followed by a read that found no writer's
// record, it answers ErrWriteConflict.
func (r *SessionRegistry) BindEdgeWithin(ctx context.Context, sessionID string, entry SessionEntry, admit func() error) (stored SessionEntry, created uint64, err error) {
	if !entry.Edge().Bound() {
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
		if found {
			return stored, 0, nil
		}
		if !admitted {
			if err := admit(); err != nil {
				return SessionEntry{}, 0, err
			}
			admitted = true
		}
		entry.SessionID = sessionID
		entry.UpdatedAt = r.now().UnixMilli()
		entry.RepositoryGap = ""
		written, lost, err := r.writeEntryAt(ctx, kv, epoch, sessionID, entry, revision)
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
// record of owner's but sessionID's own: every settled one (no placeholder, edgePlaceholder),
// whatever its revision, and every placeholder the copy holds at a revision below revision. A
// placeholder past revision is a later first registration, which counts this one in its turn.
//
// The order of the stream's revisions is the fence: no lock of one listener's fences shared
// listeners that run as several replicas, but every replica's copy reads the one stream in the
// one order. So of first registrations racing for one person, the ones whose records landed first
// are admitted, up to the bound, and each later one counts them all; a placeholder settles only
// once its registration was admitted, which it was only after counting every earlier one, so no
// two admissions miss each other. Every error is toward refusal: a placeholder whose revision the
// copy cannot give (Copy.FenceFor answers 0 while a read begun in another epoch is under way) is
// counted, and so is an earlier placeholder whose registration then failed, until its release
// lands (ReleaseEdgeBinding); the client's retry after its refusal's Retry-After repairs either.
// The wait's error is the error: a watcher that ended or stopped, or ctx's end, which a copy that
// does not follow its bucket, or does not apply the record, meets once the caller's bound passes.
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
		if id == sessionID || cs.entry.EdgeOwner != owner || !cs.entry.Edge().Bound() || r.stateOf(cs.entry, now) != Live {
			continue
		}
		if cs.entry.edgePlaceholder() && r.cache.FenceFor(epoch, id) > revision {
			continue
		}
		ahead++
	}
	return ahead, nil
}

// ReleaseEdgeBinding deletes the record BindEdgeWithin created for sessionID at revision, the
// revision it landed at, so an edge-forwarded registration the listener then refused leaves no
// record behind, as no refused registration does. A record written since (the registration's own
// write, another registration's) is kept: the delete is fenced on revision (bus.KeyValue.DeleteAt),
// and its refusal is no error.
func (r *SessionRegistry) ReleaseEdgeBinding(ctx context.Context, sessionID string, revision uint64) error {
	kv, epoch := r.watcher.Handle()
	deleted, answered, err := bus.BoundedOn(ctx, kv, func() (uint64, error) { return kv.DeleteAt(ctx, sessionID, revision) })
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
// projects that answer names, and edge's CheckedAt, its time, with the token and its person kept.
// It writes only over a record bound to edge's token, and only an answer asked after the one the
// record holds, so an answer asked before it never takes its place and two rechecks of one answer
// write once. UpdatedAt is kept as read: an answer says nothing of whether the session's
// process answers. A record bound to another token, or to none, is ErrEdgeNotBound, and one the
// bucket does not hold is the error matching nats.ErrKeyNotFound.
func (r *SessionRegistry) RecheckEdgeWithin(ctx context.Context, sessionID string, edge EdgeBinding, projects []string) error {
	missing := fmt.Errorf("recheck session %s's agent token: the bucket holds no entry of it: %w", sessionID, nats.ErrKeyNotFound)
	notBound := false
	err := r.rewriteStoredEntry(ctx, sessionID, "recheck its agent token", missing, func(entry *SessionEntry) bool {
		if entry.EdgeToken != edge.Token {
			notBound = true
			return false
		}
		notBound = false
		if edge.CheckedAt <= entry.EdgeCheckedAt {
			return false
		}
		entry.EdgeCheckedAt = edge.CheckedAt
		entry.Projects = append([]string{}, projects...)
		return true
	})
	if err == nil && notBound {
		return fmt.Errorf("recheck session %s's agent token: %w", sessionID, ErrEdgeNotBound)
	}
	return err
}
