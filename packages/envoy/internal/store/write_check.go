package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"log/slog"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
)

// WriteCheck is a caller's check of a write this registry makes for it whose standing rests on a
// record in another bucket, which another writer can change between the caller's read of that
// record and the write: no revision of this registry's buckets fences such a change. It runs once
// the write has landed, a write whose answer did not come among them where a read of the bucket
// stream's leader after it finds that very write standing as its writer's own (landedOwnWrite), on
// a context that keeps the caller's deadline and not its cancel (claimCleanupContext), and answers
// nil for a write that stands. Any error it answers makes the registry undo exactly that write and
// return the error as it is: the value the write replaced is written back, or the key deleted where
// it replaced none, with a compare-and-swap at the revision the write landed at, so a write another
// writer made since keeps its own and the undo writes nothing.
// A check that cannot tell, such as a read that did not answer, answers an error too, so a write
// it cannot vouch for does not stand.
//
// RoleClaimRequest.AfterWrite and RemoveChecked take one, and a nil check is none. The listener's
// edge-forwarded role claim and unsubscribe check that the session they act on is still bound to
// the request's agent token (cmd/listener's requestChangeCheck).
type WriteCheck func(ctx context.Context) error

// RowWrite is one write of a session's interest row this registry made, which its caller or the
// registry can take back (TakeBack): the row it replaced, as read at the revision the write was
// fenced on, whether that revision held a row of the session's at all, and what the write stored.
// The zero RowWrite is no write. UpsertPlannedWrite answers one, and an unsubscribe's checked
// removal makes one (RemoveChecked).
type RowWrite struct {
	sessionID     string
	prior         storedRow
	priorRevision uint64
	priorHeld     bool
	written       kvchunk.Written
	sent          kvchunk.Sent
}

// TakeBack writes back the row w replaced over the row w stored, conditional on the revision w
// landed at (putInterestAt), or, where w replaced no row of the session's (no entry, a marker, or a
// record this build cannot decode, which no write can put back as it was), deletes the row there
// (deleteInterestAt). Either is refused where another writer wrote the row since, whose write then
// keeps its own and nothing is written. A zero w takes nothing back. A write back that did not land for another reason is logged at WARN naming
// the session, since the write then stands until the session's next write of its row, and one a
// later write refused at INFO.
func (r *Registry) TakeBack(ctx context.Context, w RowWrite) {
	if w.written.Revision == 0 {
		return
	}
	if !w.priorHeld {
		deleted, err := r.deleteInterestAt(ctx, w.sessionID, w.written.Revision, w.written.Layout, w.sent)
		r.tookBack(w, deleted, err)
		return
	}
	buf, err := encodeInterest(w.prior.Interest)
	if err != nil {
		r.tookBack(w, false, err)
		return
	}
	restored, epoch, err := r.putInterestAt(ctx, w.sessionID, w.prior.Interest, buf, w.written.Revision, w.written.Layout, w.sent)
	if err == nil && restored.Stored {
		r.mu.Lock()
		r.cache.Put(r.watcher, epoch, w.sessionID, storedRow{Interest: w.prior.Interest, layout: restored.Layout}, restored.Revision)
		r.mu.Unlock()
	}
	r.tookBack(w, restored.Stored, err)
}

// tookBack logs the end of TakeBack's write back of w that landed as landed, or failed with err.
func (r *Registry) tookBack(w RowWrite, landed bool, err error) {
	switch {
	case err != nil:
		r.logger().Warn("registry could not take back a write of an interest row; the write stands",
			slog.String("session_id", w.sessionID), slog.Uint64("revision", w.written.Revision), slog.String("error", err.Error()))
	case !landed:
		r.logger().Info("registry left a write of an interest row it took back to the write that landed over it since",
			slog.String("session_id", w.sessionID), slog.Uint64("revision", w.written.Revision))
	}
}

// Over is w, a write of a row, made over earlier, an earlier write of the same caller's, as the
// one write their caller takes back: where w replaced the very row earlier stored (the revision w
// was fenced on is the one earlier landed at), taking w back puts back what earlier replaced, the
// row from before both; otherwise another writer's row stands between the two, which took the
// place of earlier's, and w alone is taken back. A zero w is no write and answers earlier.
func (w RowWrite) Over(earlier RowWrite) RowWrite {
	switch {
	case w.written.Revision == 0:
		return earlier
	case earlier.written.Revision != 0 && w.priorRevision == earlier.written.Revision:
		w.prior, w.priorRevision, w.priorHeld = earlier.prior, earlier.priorRevision, earlier.priorHeld
	}
	return w
}

// run runs check once its write landed and, where check refuses, undo, and answers check's error.
// Both run on a context that keeps ctx's deadline and not its cancel (claimCleanupContext), so a
// write the caller's request made is taken back whether or not the caller still waits.
func (check WriteCheck) run(r *Registry, ctx context.Context, undo func(context.Context)) error {
	checked, cancel := r.claimCleanupContext(ctx)
	defer cancel()
	refused := check(checked)
	if refused != nil {
		undo(checked)
	}
	return refused
}

// putInterestLanded is putInterestAt for a write of sessionID's row whose caller checks it once it
// landed or may take it back (RemoveChecked's check, UpsertPlannedWrite's RowWrite), which must not
// stand unchecked for want of its answer. Its head is stored under a fresh id of its own, its
// Nats-Msg-Id (putInterestWithMsgID), and the write runs under the tries' part of ctx's budget
// (claimTriesContext). Where its answer did not come, or came as a failure that may still have
// stored it, the row the bucket stream's leader holds is read in the reserve that leaves
// (claimCleanupContext, landedRow): a head stored under that id is this write's, landed at the
// revision the leader holds it at, and it is answered as a write the bucket took, so its caller
// checks it and takes it back as it does one whose answer came. Any other row - none, another
// writer's, or one a read that did not answer leaves unknown - answers the write's own failure, as
// putInterestAt does. Another writer's row is that writer's however its bytes read: a removal of a
// topic already gone stores the very row this write stored, stamped in the same millisecond
// (Interest.UpdatedAt), whether it landed over this write or beat it, and this write taken back over
// it would undo a later writer. A failure that stored nothing (storedNothing) is answered at once.
func (r *Registry) putInterestLanded(ctx context.Context, sessionID string, row Interest, record []byte, revision uint64, replaced kvchunk.Layout, sent kvchunk.Sent) (kvchunk.Written, uint64, error) {
	msgID := rand.Text()
	tries, cancelTries := r.claimTriesContext(ctx)
	written, epoch, err := r.putInterestWithMsgID(tries, sessionID, row, record, revision, replaced, sent, msgID)
	cancelTries()
	if err == nil {
		return written, epoch, nil
	}
	if storedNothing(err) {
		return written, epoch, err
	}
	cleanup, cancel := r.claimCleanupContext(ctx)
	defer cancel()
	if landed, landedEpoch, found := r.landedRow(cleanup, sessionID, record, msgID); found {
		return landed, landedEpoch, nil
	}
	return written, epoch, err
}

// storedNothing reports whether err, the failure of a write to a bucket, says the write stored
// nothing: a refusal the server answered (*nats.APIError), a conflict at the revision the write
// named among them, or one this client made before sending (bus.ErrRefused), as kvchunk.Write reads
// them. Any other failure, a wait whose answer did not come among them, may have stored the write.
func storedNothing(err error) bool {
	var refused *nats.APIError
	return errors.As(err, &refused) || errors.Is(err, bus.ErrRefused)
}

// landedOwnWrite answers whether a write of key whose answer did not come, or came as a failure
// that may still have stored it, landed and is its caller's own. It reads key from the bucket
// stream's leader within ctx (bus.KeyValue.ReadFromLeader), bounded by kv's connection
// (bus.BoundedOn), and hands a writer's put the leader holds to own, the caller's test of whether
// that put is its write, which answers what the caller makes of the put where it is. It answers
// false for anything else: no entry, a delete or purge marker, a record the server wrote, a put own
// refuses, and a read that did not answer, so no write the leader did not show is taken as landed.
//
// The leader answers the read, not a direct get. On a replicated bucket any copy near enough to
// current answers a direct get (bus.KeyValue.Get), and a copy behind the leader can still hold the
// record the write replaced: the write would read as not landed, and stand unchecked. Its callers
// are a checked write of an interest row (landedRow) and a role claim's write (landedClaim).
func landedOwnWrite[T any](ctx context.Context, kv bus.KeyValue, key string, own func(bus.LeaderEntry) (T, bool)) (T, bool) {
	leader, answered, err := bus.BoundedOn(ctx, kv, func() (bus.LeaderEntry, error) { return kv.ReadFromLeader(ctx, key) })
	if answered && err == nil && leader.Kind == bus.LeaderPut {
		if mine, ok := own(leader); ok {
			return mine, true
		}
	}
	var none T
	return none, false
}

// landedRow is landedOwnWrite for sessionID's row, its chunks joined (kvchunk.Read): it answers
// what the write of record under msgID stored there where the head the leader holds is that write's:
// a writer's put stored under msgID as its Nats-Msg-Id (bus.LeaderEntry.MsgID), whose chunks join
// into record, byte for byte, at the revision that head was read at. It answers that revision and
// the layout, with the epoch of the handle it was read through. The id is read off the head the
// revision is read off, and a join that met a chunk a rewrite deleted reads the newer head in its
// place (kvchunk.Read), which is another write's, so a join answering another revision than the
// head's answers false. The match of record checks the join and says nothing of whose write it is.
// It answers false for anything else: no row, a delete or purge marker, a record the server wrote, a
// head stored under no id or another, and a read that did not answer.
func (r *Registry) landedRow(ctx context.Context, sessionID string, record []byte, msgID string) (kvchunk.Written, uint64, bool) {
	kv, epoch := r.watcher.Handle()
	written, landed := landedOwnWrite(ctx, kv, sessionID, func(leader bus.LeaderEntry) (kvchunk.Written, bool) {
		if leader.MsgID != msgID {
			return kvchunk.Written{}, false
		}
		stored, layout, revision, err := kvchunk.Read(ctx, kv, sessionID, leader.Value, leader.Revision)
		if err != nil || revision != leader.Revision || !bytes.Equal(stored, record) {
			return kvchunk.Written{}, false
		}
		return kvchunk.Written{Revision: revision, Layout: layout, Stored: true}, true
	})
	if !landed {
		return kvchunk.Written{}, 0, false
	}
	return written, epoch, true
}
