package docs

import (
	"context"
	"errors"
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
	if content.deletes > deletes {
		return &DeleteCountNotReadError{Sent: content.deletes, Document: deletes}
	}
	return ErrDocumentDeletedSinceRead
}

// ErrDeleteCountNotRead refuses a write of caller content, from any caller but an earlier page,
// that names a count of deletes above the document's own. A document's count only grows (a
// restore keeps it), so no read of this document printed that count: the caller sent some other
// number, most often how many deletes its own change makes. That number says nothing of when the
// caller read the document, so the refusal does not say the document was deleted since the read
// (ErrDocumentDeletedSinceRead). Nothing is written. The refusal is a DeleteCountNotReadError,
// whose Message names both counts.
var ErrDeleteCountNotRead = errors.New("the write was refused: it names a count of deletes above the document's, which no read of it printed")

// DeleteCountNotReadError is ErrDeleteCountNotRead with the count the write named (Sent) and the
// document's own (Document).
type DeleteCountNotReadError struct {
	Sent, Document int64
}

func (e *DeleteCountNotReadError) Error() string {
	return fmt.Sprintf("the write was refused: it names %d deletes of the document, which has %d, and no read of it printed that count", e.Sent, e.Document)
}

func (e *DeleteCountNotReadError) Unwrap() error { return ErrDeleteCountNotRead }

// Message is what the caller reads beside DELETE_COUNT_NOT_READ.
func (e *DeleteCountNotReadError) Message() string {
	return fmt.Sprintf("This change names delete_count %d, but the document's count of deletes is %d, "+
		"and no read of a document gives a count above its own: nothing was written. "+
		"delete_count (--delete-count on the command line) is the count a read of the document prints as `Delete count:`, "+
		"not the number of deletes in this change. Read the document again, make the change on that read, and send the count it prints.", e.Sent, e.Document)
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
