// Package asking holds what touches an ask and another subject at once. A use case opens the
// transaction and takes the owner's lock, or runs under its caller's where the change is a part of a
// larger one. It calls each subject, and names no table.
package asking

import (
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Asks are the use cases on asks. Each returns the events that its caller publishes and, where it
// commits them itself, the time at which that commit returned (events.Broker.CommitReturned).
type Asks struct {
	Docs      docs.API
	Reads     *asks.Reads
	Questions refs.QuestionSources
	Events    *events.Broker
	Origins   text.Origins
	Server    Server
}

// Server is what the use cases take from the web server: the bound of its transactions, what
// the caller may see, and the rules of subjects that have no package of their own yet.
type Server interface {
	Begin(ctx context.Context) (store.Tx, error)

	// BeginInTurn is Begin for a write that takes the lock of an issue or a document. hold takes
	// it. While another write has it, this one waits without a connection, and hold runs again in
	// a new transaction. So hold changes nothing outside its transaction, and what it hands on
	// belongs to its last run.
	BeginInTurn(ctx context.Context, hold func(ctx context.Context, tx store.Tx) error) (store.Tx, error)

	// HoldOwner takes the owner's lock and returns the status of an issue. It refuses a closed
	// issue, a deleted document and an owner that the caller may not see.
	HoldOwner(ctx context.Context, tx store.Tx, owner Owner) (store.OwnerLock, *string, error)

	// HoldAsk takes the lock of the ask's owner. It refuses an ask that the caller may not see,
	// and otherwise what the write is refused for.
	HoldAsk(ctx context.Context, tx store.Tx, askID string, write AskWrite) (store.OwnerLock, error)

	Comparisons(id string) *compare.Comparisons

	// RefuseDeleted refuses a write to an ask whose document was deleted. document may be nil.
	RefuseDeleted(document *asks.Document) error

	// RefuseDeletedScope refuses a write to an ask that belongs to a deleted document or quotes one.
	RefuseDeletedScope(ctx context.Context, tx store.Tx, ask asks.Ask) error

	PlaceUnder(ctx context.Context, tx store.Tx, issue string, under Under, askID string, at time.Time) (*asks.Under, error)

	// ClaimQuoted claims the document that a new ask quotes, in the hold of the ask's write. It leaves
	// a quote that Quote refuses to Quote.
	ClaimQuoted(ctx context.Context, tx store.Tx, owner Owner, quote *model.AnchorInput) error

	// Quote anchors a new ask on the text that it quotes.
	Quote(ctx context.Context, tx store.Tx, ledger *docs.Ledger, owner Owner, quote *model.AnchorInput, askID string, who model.Actor) (Quoted, error)

	// Mention records the people whom the words of an ask name, of those that the caller may
	// see. After the commit, named holds them.
	Mention(ctx context.Context, tx store.Tx, ledger *docs.Ledger, write threads.Write, people []string, named *[]string) error

	// ReviewRequested records the answer to an approval request as a review of each document
	// that the request names.
	ReviewRequested(ctx context.Context, tx store.Tx, ledger *docs.Ledger, request asks.Ask, answer model.AskAnswer, who model.Actor) ([]*model.Event, error)

	// RestoreRefusal returns why a request to approve the documents may not open again with its
	// issue, or "".
	RestoreRefusal(ctx context.Context, tx store.Tx, askID string, documents []model.AskApprovalDocument) (string, error)

	// Advise is what the session who should know before it opens an ask on an issue in a status, or
	// nil where that could not be read.
	Advise(ctx context.Context, tx store.Tx, issue string, who model.Actor, askID, status string) *displaymodel.WriteAdvice

	// QueueReplies adds to a batch the read of the replies to asks, without what CompleteReplies gives
	// them. They are there once the batch has closed.
	QueueReplies(b *store.ReadBatch, ids []string) *Replies

	// CompleteReplies gives the replies what a reader may see of them beside their own rows, in one
	// round trip, and looks up the routes with it where the read asks for them. tx may be nil. Where
	// the look-up alone fails as it runs, the routes returned say so and the read goes on; tx has ended
	// then. Where PostgreSQL does not prepare it, CompleteReplies fails with RoutesRefused.
	CompleteReplies(ctx context.Context, tx store.Tx, replies *Replies, completing Completing) (Routes, error)

	LeaveOutHiddenFollowers(ctx context.Context, tx store.Tx, viewer *model.Viewer, lists ...*[]model.AskFollower) error
}

// AskWrite is what a use case holds an ask for.
type AskWrite int

const (
	// ToChange is a write that a closed issue and a deleted document refuse.
	ToChange AskWrite = iota
	// ToHandOn is ToChange for the person whom an ask asks, which leaves the ask's document alone.
	ToHandOn
	// ToReword is ToChange for the words of an ask.
	ToReword
	// ToRewordInRun is ToReword for a run of a model, which a deleted document refuses. The run
	// judges by the ask whether its issue closed.
	ToRewordInRun
	// ToStartRun is ToRewordInRun for the start of the run, which leaves the ask's document alone.
	ToStartRun
	// ToFollow is a change of a follower, which neither refuses.
	ToFollow
)

// Owner is the issue or the document that an ask belongs to.
type Owner struct {
	IssueKey, ArtifactID *string
}

// LastStep is the last step of a write of an ask, in its transaction. reads show the ask as the transaction
// leaves it and stand for that transaction, and written is what the write returns, without the time of its
// commit, and with the events of the documents that it changed before its own.
type LastStep func(ctx context.Context, reads *asks.Reads, written Written) error

type lastRead func(ctx context.Context, tx store.Tx, ofDocuments []model.Event) error

func (a *Asks) ending(last LastStep, written func() Written) lastRead {
	if last == nil {
		return nil
	}
	return func(ctx context.Context, tx store.Tx, ofDocuments []model.Event) error {
		written := written()
		written.Events = slices.Concat(ofDocuments, written.Events)
		return last(ctx, a.Reads.OfWrite(tx), written)
	}
}

// Written is an ask that a use case wrote, with the events to publish and their commit's time.
// People are those whom its words name and its writer may see.
type Written struct {
	Ask         asks.Ask
	Events      []model.Event
	CommittedAt time.Time
	People      []string
	// Advice is Server.Advise's, for an ask that a session opened on an issue.
	Advice     *displaymodel.WriteAdvice
	Under      string
	Comparison *compare.Tied
	// Sent is the actor that the request named, or nil.
	Sent     *model.Actor
	Position model.AnchorPosition
}

func (a *Asks) withDocuments(
	ctx context.Context, hold func(context.Context, store.Tx) error, back lastRead, write func(ctx context.Context, tx store.Tx, ledger *docs.Ledger) error,
) (committed time.Time, err error) {
	tx, err := a.Server.BeginInTurn(ctx, hold)
	if err != nil {
		return time.Time{}, err
	}
	defer tx.Rollback(ctx)
	joined, ledger := a.Docs.Join(ctx, tx)
	defer ledger.Discard()
	if err := write(joined, tx, ledger); err != nil {
		return time.Time{}, err
	}
	if err := ledger.CommitReading(ctx, back); err != nil {
		return time.Time{}, err
	}
	return ledger.CommittedAt(), nil
}

func (a *Asks) withoutDocuments(
	ctx context.Context, hold func(context.Context, store.Tx) error, back lastRead, write func(tx store.Tx, writes *writequeue.Writes, unsent *asks.Unsent) error,
) (committed time.Time, err error) {
	tx, err := a.Server.BeginInTurn(ctx, hold)
	if err != nil {
		return time.Time{}, err
	}
	defer tx.Rollback(ctx)
	writes := writequeue.New(tx, writequeue.Hooks{})
	defer writes.Discard()
	if err := write(tx, writes, asks.NewUnsent(writes, a.Origins)); err != nil {
		return time.Time{}, err
	}
	if err := writes.CommitReading(ctx, func(ctx context.Context, tx store.Tx) error {
		if back == nil {
			return nil
		}
		return back(ctx, tx, nil)
	}); err != nil {
		return time.Time{}, err
	}
	return a.Events.CommitReturned(), nil
}

func (a *Asks) holding(askID string, write AskWrite, lock *store.OwnerLock) func(context.Context, store.Tx) error {
	return func(ctx context.Context, tx store.Tx) (err error) {
		*lock, err = a.Server.HoldAsk(ctx, tx, askID, write)
		return err
	}
}

func (a *Asks) heldStored(ctx context.Context, unsent *asks.Unsent, lock store.OwnerLock, askID string) (asks.Stored, error) {
	stored, err := asks.Locked(ctx, unsent, lock, askID)
	if err != nil {
		return asks.Stored{}, err
	}
	return stored, a.Server.RefuseDeleted(stored.Document)
}

func (a *Asks) heldAsk(ctx context.Context, ledger *docs.Ledger, lock store.OwnerLock, askID string) (asks.Stored, error) {
	stored, err := a.heldStored(ctx, ledger.Asks, lock, askID)
	if err != nil {
		return asks.Stored{}, err
	}
	if block := stored.Ask.BlockArtifact; block != nil && stored.Document.Name != nil {
		ledger.RegisterArtifactOwner(block.ID, docs.ArtifactOwnerRow{
			IssueKey: stored.Document.IssueKey, Project: stored.Document.Project, Slug: block.Slug, Name: *stored.Document.Name,
			Primary: block.Primary,
		})
	}
	return stored, nil
}

type queue interface {
	Queue(step writequeue.Step) error
}

func (a *Asks) appendAskEvent(to queue, event *asks.Event) (*model.Event, error) {
	stored := new(model.Event)
	return stored, to.Queue(func(b *store.WriteBatch) error {
		return event.Append(b, a.Events, func(written model.Event) { *stored = written })
	})
}

func stored(appended []*model.Event) []model.Event {
	events := make([]model.Event, len(appended))
	for index, event := range appended {
		events[index] = *event
	}
	return events
}
