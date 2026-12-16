package docs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
)

type pageTextKey struct{}

// pageText is what a write of text a page sent carries on its context: the switches a test turns
// the capability check off with, which the service that took the write holds.
type pageText struct {
	switches *safedeletehooks.Switches
}

// withPageText marks ctx as a write of text a page sent, which that page can have held from
// before a delete of the document: an upload, an edit batch, a rebuild from the caller's
// markdown, a decision block's reword and an accepted suggestion. A write of text no page holds -
// a settlement's version, a new document's seed, the close's ask states - is never marked, and
// nothing of this file refuses it.
//
// Only an earlier page's write is marked (webcaps.EarlierPage), so every other write costs no
// context value: such a page sends no capability and its code can no longer change, so its text
// is the only text a delete can make unsafe.
func withPageText(ctx context.Context, switches *safedeletehooks.Switches) context.Context {
	if !webcaps.EarlierPage(ctx) {
		return ctx
	}
	return context.WithValue(ctx, pageTextKey{}, pageText{switches: switches})
}

// refuseEarlierPageTextAt answers ErrEarlierPageRefused for a write of text an earlier page sent
// (withPageText) to a document deleted deletes times. Its callers are the two places such a write
// is judged: every live write's fork (forkLive), by the count its transaction read under the
// document's advisory lock, and the rebuild (refuseEarlierPageText), by the count read under the
// owner's lock. The delete takes both locks before it writes its mark, so the count stands until
// the caller's transaction ends, and no delete lands between this refusal and the write it stops.
func refuseEarlierPageTextAt(ctx context.Context, deletes int64) error {
	text, sent := ctx.Value(pageTextKey{}).(pageText)
	if !sent || deletes <= 0 || !text.switches.CapabilityCheckOn() {
		return nil
	}
	return ErrEarlierPageRefused
}

// refuseEarlierPageText is refuseEarlierPageTextAt for a write that has not read the document's
// count of deletes, the rebuild from a caller's markdown (RebuildDocument): it reads the count in
// tx, which holds the document owner's lock, the lock a delete takes before it raises the count.
// It reads nothing for a write no earlier page's text reached (withPageText).
func refuseEarlierPageText(ctx context.Context, tx pgx.Tx, room string) error {
	if _, sent := ctx.Value(pageTextKey{}).(pageText); !sent {
		return nil
	}
	var deletes int64
	if err := tx.QueryRow(ctx, `
		select coalesce(max(delete_count), 0) from artifact_deletions where artifact_id = $1
	`, room).Scan(&deletes); err != nil {
		return fmt.Errorf("read the document's count of deletes: %w", err)
	}
	return refuseEarlierPageTextAt(ctx, deletes)
}
