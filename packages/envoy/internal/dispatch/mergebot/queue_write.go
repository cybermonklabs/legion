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
	RecordLandingDeparture(context.Context, StagingLeft) error
	JournalledQueueEntries(ctx context.Context, repo string, entries []QueueEntry) (map[int]string, error)
	IntendForeignDequeue(ctx context.Context, repo string, number int, head, issue string) (int64, error)
	ConfirmForeignDequeue(ctx context.Context, id int64, response string) error
	RefuseForeignDequeue(ctx context.Context, id int64, reason string) error
	UnsettledForeignDequeues(ctx context.Context, repo string) ([]ForeignDequeue, error)
	UntoldForeignDequeues(ctx context.Context, repo string, limit int) ([]ForeignDequeue, error)
}

type QueueReads interface {
	QueueSnapshot(context.Context, string) ([]QueueEntry, error)
	QueuePull(context.Context, string, int) (node, head, base string, closed, merged bool, err error)
	QueueHistory(context.Context, string, int, time.Time) (string, time.Time, error)
	QueueRemovalObservation(context.Context, string, int, time.Time) (RemovalEvent, bool, error)
	QueueRemovalHistory(context.Context, string, int, time.Time) (string, time.Time, error)
}

// QueueWrites enters and removes the bot's entries in GitHub's merge queue. Enqueue's workflows
// says the entry changes a workflow file, whose entry GitHub takes only with workflows write.
type QueueWrites interface {
	Enqueue(ctx context.Context, repo, node, head, intent string, workflows bool) (int, error)
	Dequeue(context.Context, string, string, string, string) (int, error)
}
