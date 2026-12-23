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

// WriteCheck verifies authority that depends on a record in another bucket. No revision
// check in this bucket can detect a change to that other record between its read and the write.
// The check runs after the write lands, including when the acknowledgement was lost and the
// bucket leader confirms the write by its grant or message ID. It keeps the caller's deadline
// but not its cancellation. If the check returns an error, the registry restores the prior
// value (or deletes the new key) only while the checked revision still stands.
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

// landedRow confirms that the leader holds the head of this write by its Nats-Msg-Id.
// A direct get may still answer a copy that has not applied the write. Joining chunks may
// read a newer head if a replacement removed some of them, so verify the revision as well as
// the joined bytes before returning the write's revision and layout.
func (r *Registry) landedRow(ctx context.Context, sessionID string, record []byte, msgID string) (kvchunk.Written, uint64, bool) {
	kv, epoch := r.watcher.Handle()
	leader, answered, err := bus.BoundedOn(ctx, kv, func() (bus.LeaderEntry, error) {
		return kv.ReadFromLeader(ctx, sessionID)
	})
	if !answered || err != nil || leader.Kind != bus.LeaderPut || leader.Header.Get(nats.MsgIdHdr) != msgID {
		return kvchunk.Written{}, 0, false
	}
	stored, layout, revision, err := kvchunk.Read(ctx, kv, sessionID, leader.Value, leader.Revision)
	if err != nil || revision != leader.Revision || !bytes.Equal(stored, record) {
		return kvchunk.Written{}, 0, false
	}
	return kvchunk.Written{Revision: revision, Layout: layout, Stored: true}, epoch, true
}
