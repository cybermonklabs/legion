package store

import (
	"context"

	"github.com/sjawhar/envoy/internal/kvchunk"
)

// WriteCheck is a caller's check of a write this registry makes for it whose standing rests on a
// record in another bucket, which another writer can change between the caller's read of that
// record and the write: no revision of this registry's buckets fences such a change. It runs once
// the write has landed, on a context that keeps the caller's deadline and not its cancel
// (claimCleanupContext), and answers nil for a write that stands. Any error it answers makes the
// registry undo exactly that write and return the error as it is: the value the write replaced is
// written back, or the key deleted where it replaced none, with a compare-and-swap at the revision
// the write landed at, so a write another writer made since keeps its own and the undo writes
// nothing.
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
