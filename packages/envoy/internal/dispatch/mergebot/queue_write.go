package mergebot

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// QueueRefusal is a definite GitHub refusal or an answer that does not match the requested entry.
// A transport error instead leaves the write's outcome unknown and needs timeline reconciliation.
type QueueRefusal struct{ Reason string }

func (e *QueueRefusal) Error() string { return e.Reason }

type QueueAction struct {
	ID                      int64
	Number                  int
	Head, Action            string
	IntendedAt, ConfirmedAt time.Time
	Failure                 string
}

type QueueJournalEntry struct {
	Number               int
	Head, Action, Reason string
	At                   time.Time
	ConfirmedAt          *time.Time
}

type QueueStore interface {
	QueueActions(context.Context, string, uuid.UUID) ([]QueueAction, error)
	IntendQueueAction(context.Context, string, uuid.UUID, int, string, string) (int64, error)
	// IntendDrainDequeue records drain's removal of an entry a landing in flight entered, without
	// failing the landing.
	IntendDrainDequeue(ctx context.Context, repo string, staging uuid.UUID, number int, head string) (int64, error)
	ConfirmQueueAction(context.Context, int64, string) error
	ConfirmQueueActionAt(context.Context, int64, string, time.Time) error
	RefuseQueueAction(context.Context, int64, string) error
	RecordQueueRemoval(context.Context, string, int, string, string, time.Time) (bool, error)
	RecordObservedRemoval(ctx context.Context, repo string, staging uuid.UUID, number int, head, reason, actor string, at time.Time) (bool, error)
	HeadChecksState(context.Context, string, uuid.UUID) (ready, retired bool, err error)
	LandingFailure(context.Context, string, uuid.UUID) (string, error)
	FailLanding(context.Context, string, uuid.UUID, string) error
	FinishLanding(context.Context, string, uuid.UUID) (bool, error)
	DiscardStaging(context.Context, string, uuid.UUID, string) (bool, error)
	// RecordLandingDeparture records the departure of the member whose own change ends a landing,
	// once, for its issue's comment.
	RecordLandingDeparture(context.Context, StagingLeft) error
	// JournalledQueueEntries is the head of each of entries' pull requests the journal wrote, by
	// number: an enqueue intent at that head GitHub did not refuse, of a staging still in flight,
	// with no confirmed removal of it after.
	JournalledQueueEntries(ctx context.Context, repo string, entries []QueueEntry) (map[int]string, error)
	// IntendForeignDequeue journals the removal of an entry the journal did not write before it is
	// sent, and answers the one unsettled intent of that entry, a new one or one a lost answer left.
	IntendForeignDequeue(ctx context.Context, repo string, number int, head, issue string) (int64, error)
	ConfirmForeignDequeue(ctx context.Context, id int64, response string) error
	RefuseForeignDequeue(ctx context.Context, id int64, reason string) error
	UnsettledForeignDequeues(ctx context.Context, repo string) ([]ForeignDequeue, error)
	UntoldForeignDequeues(ctx context.Context, repo string, limit int) ([]ForeignDequeue, error)
}

type QueueReads interface {
	QueueSnapshot(context.Context, string) ([]QueueEntry, error)
	QueuePull(context.Context, string, int) (node, head, base string, closed, merged bool, err error)
	// QueueHistory returns none, added, removed or ambiguous after the intent.
	QueueHistory(context.Context, string, int, time.Time) (string, time.Time, error)
	QueueRemovalObservation(context.Context, string, int, time.Time) (RemovalEvent, bool, error)
	QueueRemovalHistory(context.Context, string, int, time.Time) (string, time.Time, error)
}

type QueueWrites interface {
	Enqueue(context.Context, string, string, string, string) (int, error)
	Dequeue(context.Context, string, string, string, string) (int, error)
}
