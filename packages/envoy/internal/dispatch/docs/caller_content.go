package docs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
)

type callerContentKey struct{}

// callerContent is what a write of content its caller sent carries on its context: the count of
// deletes the caller made it at, and the switches a test turns the count's check off with, which
// the service that took the write holds.
type callerContent struct {
	deletes  int64
	switches *safedeletehooks.Switches
}

// withCallerContent marks ctx as a write of content its caller sent, made at the count of deletes
// precondition names (model.EditPrecondition.DeleteCount), 0 where it names none: an upload, an
// edit batch, a rebuild from the caller's markdown and a decision block's reword. A caller can
// hold that content from before a delete and a restore, whatever page or client it is. A write of
// text the server already holds - an accepted suggestion, a settlement's version, a new
// document's seed, the close's ask states - is never marked, and nothing of this file refuses it.
func withCallerContent(ctx context.Context, switches *safedeletehooks.Switches, precondition *model.EditPrecondition) context.Context {
	content := callerContent{switches: switches}
	if precondition != nil && precondition.DeleteCount != nil {
		content.deletes = *precondition.DeleteCount
	}
	return context.WithValue(ctx, callerContentKey{}, content)
}

// refuseStaleContentAt refuses a write of content its caller sent (withCallerContent) made at a
// count of deletes other than deletes, the document's: ErrEarlierPageRefused for an earlier page
// (webcaps.EarlierPage), whose code cannot name a count, and ErrDocumentDeletedSinceRead for any
// other caller. Its callers are the two places such a write is judged: every live write's fork
// (forkLive), by the count its transaction read under the document's advisory lock, and the
// rebuild (refuseStaleContent), by the count read under the owner's lock. The delete takes both
// locks before it raises the count, so the count stands until the caller's transaction ends, and
// no delete lands between this check and the write it lets through.
func refuseStaleContentAt(ctx context.Context, deletes int64) error {
	content, sent := ctx.Value(callerContentKey{}).(callerContent)
	if !sent || content.deletes == deletes || !content.switches.GenerationCheckOn() {
		return nil
	}
	if webcaps.EarlierPage(ctx) {
		return ErrEarlierPageRefused
	}
	return ErrDocumentDeletedSinceRead
}

// refuseStaleContent is refuseStaleContentAt for a write that has not read the document's count
// of deletes, the rebuild from a caller's markdown (RebuildDocument): it reads the count in tx,
// which holds the document owner's lock, the lock a delete takes before it raises the count. It
// reads nothing for a write of no caller's content (withCallerContent).
func refuseStaleContent(ctx context.Context, tx pgx.Tx, room string) error {
	if _, sent := ctx.Value(callerContentKey{}).(callerContent); !sent {
		return nil
	}
	deletes, err := DocumentDeletes(ctx, tx, room)
	if err != nil {
		return err
	}
	return refuseStaleContentAt(ctx, deletes)
}

// DocumentDeletes is the document artifactID's count of deletes as q reads it
// (artifact_deletions.delete_count), 0 for a document never deleted: the count a write Dispatch
// makes itself from the document as it stands is made at, and the count a rebuild from a caller's
// markdown is judged by (refuseStaleContent).
func DocumentDeletes(ctx context.Context, q store.Queryer, artifactID string) (int64, error) {
	var deletes int64
	if err := q.QueryRow(ctx, `
		select coalesce(max(delete_count), 0) from artifact_deletions where artifact_id = $1
	`, artifactID).Scan(&deletes); err != nil {
		return 0, fmt.Errorf("read the document's count of deletes: %w", err)
	}
	return deletes, nil
}
