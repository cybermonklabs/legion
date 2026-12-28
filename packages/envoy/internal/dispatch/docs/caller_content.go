package docs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/safedeletehooks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/webcaps"
)

type callerContentKey struct{}

type callerContent struct {
	deletes  int64
	switches *safedeletehooks.Switches
}

func withCallerContent(ctx context.Context, switches *safedeletehooks.Switches, precondition *model.EditPrecondition) context.Context {
	content := callerContent{switches: switches}
	if precondition != nil && precondition.DeleteCount != nil {
		content.deletes = *precondition.DeleteCount
	}
	return context.WithValue(ctx, callerContentKey{}, content)
}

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
