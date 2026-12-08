package store

import (
	"bytes"
	"context"
	"errors"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
)

// WriteCheck is a caller's check of a write this registry makes for it whose standing rests on a
// record in another bucket, which another writer can change between the caller's read of that
// record and the write: no revision of this registry's buckets fences such a change. It runs once
// the write has landed, a write whose answer did not come among them where a read after it finds
// the value it wrote (SetRoleWithPrevious, putInterestLanded), on a context that keeps the caller's
// deadline and not its cancel (claimCleanupContext), and answers nil for a write that stands. Any
// error it answers makes the registry undo exactly that write and return the error as it is: the
// value the write replaced is written back, or the key deleted where it replaced none, with a
// compare-and-swap at the revision the write landed at, so a write another writer made since keeps
// its own and the undo writes nothing.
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
func (check WriteCheck) run(ctx context.Context, undo func(context.Context)) error {
	checked, cancel := claimCleanupContext(ctx)
	defer cancel()
	refused := check(checked)
	if refused != nil {
		undo(checked)
	}
	return refused
}

// putInterestLanded is putInterestAt for a write of sessionID's row whose caller checks it once it
// landed or may take it back (RemoveChecked's check, UpsertPlannedWrite's RowWrite), which must not
// stand unchecked for want of its answer. The write runs under the tries' part of ctx's budget
// (claimTriesContext), and where its answer did not come, or came as a failure that may still have
// stored it, the row the bucket stream's leader holds is read in the reserve that leaves
// (claimCleanupContext, landedRow): a row that is record, byte for byte, is this write's, landed at
// the revision the leader holds it at, and it is answered as a write the bucket took, so its caller
// checks it and takes it back as it does one whose answer came. Any other row - none, another
// writer's, or one a read that did not answer leaves unknown - answers the write's own failure, as
// putInterestAt does. A failure that stored nothing is answered at once: a refusal the server
// answered (*nats.APIError) or one this client made before sending (bus.ErrRefused), as
// kvchunk.Write reads them. Only another writer that stored the very bytes of record, the same row
// stamped in the same millisecond (Interest.UpdatedAt), has its row read as this write's.
func (r *Registry) putInterestLanded(ctx context.Context, sessionID string, row Interest, record []byte, revision uint64, replaced kvchunk.Layout) (kvchunk.Written, uint64, error) {
	tries, cancelTries := r.claimTriesContext(ctx)
	written, epoch, err := r.putInterestAt(tries, sessionID, row, record, revision, replaced)
	cancelTries()
	var refused *nats.APIError
	if err == nil || errors.As(err, &refused) || errors.Is(err, bus.ErrRefused) {
		return written, epoch, err
	}
	cleanup, cancel := claimCleanupContext(ctx)
	defer cancel()
	if landed, landedEpoch, found := r.landedRow(cleanup, sessionID, record); found {
		return landed, landedEpoch, nil
	}
	return written, epoch, err
}

// landedRow reads sessionID's row from the bucket stream's leader within ctx (bus.KeyValue.
// ReadFromLeader), its chunks joined (kvchunk.Read), and answers what a write of record stored there
// where the row the leader holds is record, byte for byte: the revision it is stored at and its
// layout, with the epoch of the handle it was read through. It answers false for anything else: no
// row, a delete or purge marker, a record the server wrote, another record, and a read that did not
// answer.
func (r *Registry) landedRow(ctx context.Context, sessionID string, record []byte) (kvchunk.Written, uint64, bool) {
	kv, epoch := r.watcher.Handle()
	leader, answered, err := bus.BoundedOn(ctx, kv, func() (bus.LeaderEntry, error) { return kv.ReadFromLeader(ctx, sessionID) })
	if !answered || err != nil || leader.Kind != bus.LeaderPut {
		return kvchunk.Written{}, 0, false
	}
	stored, layout, revision, err := kvchunk.Read(ctx, kv, sessionID, leader.Value, leader.Revision)
	if err != nil || !bytes.Equal(stored, record) {
		return kvchunk.Written{}, 0, false
	}
	return kvchunk.Written{Revision: revision, Layout: layout, Stored: true}, epoch, true
}
