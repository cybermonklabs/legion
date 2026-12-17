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

// QueueAction is one row of the bot's queue journal. For an enqueue, Entry and EnqueuedAt are the
// identity of the queue entry GitHub's answer named (or the read that adopted it, adoptQueueEntry),
// empty while the enqueue is unanswered.
type QueueAction struct {
	ID                      int64
	Number                  int
	Head, Action            string
	IntendedAt, ConfirmedAt time.Time
	Failure                 string
	Entry                   string
	EnqueuedAt              time.Time
}

// QueueClaim is one entry of a pull request that an enqueue of a staging in flight holds: the
// entry its answer named (Entry and EnqueuedAt), or, while the enqueue is unanswered, any entry of
// Number at Head.
type QueueClaim struct {
	Number     int
	Head       string
	Entry      string
	EnqueuedAt time.Time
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
	RecordObservedRemoval(ctx context.Context, repo string, staging uuid.UUID, number int, head, reason, actor string, at time.Time) (bool, error)
	AdoptQueueEntry(ctx context.Context, id int64, receipt string, enqueuedAt time.Time) error
	HeadChecksState(context.Context, string, uuid.UUID) (ready, retired bool, err error)
	LandingFailure(context.Context, string, uuid.UUID) (string, error)
	FailLanding(context.Context, string, uuid.UUID, string) error
	FinishLanding(context.Context, string, uuid.UUID) (bool, error)
	DiscardStaging(context.Context, string, uuid.UUID, string) (bool, error)
	RecordLandingDeparture(context.Context, StagingLeft) error
	JournalledQueueEntries(ctx context.Context, repo string, numbers []int) ([]QueueClaim, error)
	IntendForeignDequeue(ctx context.Context, repo string, number int, head, issue string) (int64, error)
	ConfirmForeignDequeue(ctx context.Context, id int64, response string) error
	RefuseForeignDequeue(ctx context.Context, id int64, reason string) error
	UnsettledForeignDequeues(ctx context.Context, repo string) ([]ForeignDequeue, error)
	UntoldForeignDequeues(ctx context.Context, repo string, limit int) ([]ForeignDequeue, error)
}

type QueueReads interface {
	QueueSnapshot(context.Context, string) ([]QueueEntry, error)
	QueuePull(context.Context, string, int) (node, head, base string, closed, merged bool, err error)
	// EntryRemoval names who removed the entry of pull request number GitHub enqueued at
	// enqueuedAt (EntryRemovalOf over its whole queue timeline).
	EntryRemoval(ctx context.Context, repo string, number int, enqueuedAt time.Time) (EntryRemoval, error)
}

// QueueWrites enter and remove queue entries. Each answers the entry GitHub's answer names: the
// entry entered, or the entry the removal took out, which is whatever entry the pull request had.
// Enqueue's workflows says the entry changes a workflow file, whose entry GitHub takes only with
// workflows write.
type QueueWrites interface {
	Enqueue(ctx context.Context, repo, node, head, intent string, workflows bool) (QueueEntry, error)
	Dequeue(ctx context.Context, repo, node, head, intent string) (QueueEntry, error)
}
