// Package asking holds what touches an ask and another subject at once. A use case opens the
// transaction and takes the owner's lock, or runs under its caller's where the change is a part of a
// larger one. It calls each subject, and names no table.
package asking

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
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

// Asks are the use cases on asks. Each returns the events that its caller publishes.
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

	// HoldOwner takes the owner's lock and returns the status of an issue. It refuses a closed
	// issue, a deleted document and an owner that the caller may not see.
	HoldOwner(ctx context.Context, tx store.Tx, owner Owner) (store.OwnerLock, *string, error)

	// HoldAsk takes the lock of the ask's owner. It refuses an ask that the caller may not see,
	// and otherwise what the write is refused for.
	HoldAsk(ctx context.Context, tx store.Tx, askID string, write AskWrite) (store.OwnerLock, error)

	// RefuseDeleted refuses a write to an ask whose document was deleted. document may be nil.
	RefuseDeleted(document *asks.Document) error

	// RefuseDeletedScope refuses a write to an ask that belongs to a deleted document or quotes one.
	RefuseDeletedScope(ctx context.Context, tx store.Tx, ask asks.Ask) error

	// PlaceUnder reads, under the owner's lock that the transaction holds, the node of the issue's
	// conversation tree that a new ask names as the node it is written under, or else the node that
	// the row its responds_to names stands right under, with that row; and with after, or else with
	// responds_to, the place key of the new ask askID, made at at, among the nodes right under that
	// node. It refuses an address that names no node of the issue that the reader may read, an after
	// that names no node right under it, and a responds_to that names no ask or comment right under
	// it, each in the same words whatever the cause.
	PlaceUnder(ctx context.Context, tx store.Tx, issue string, under Under, askID string, at time.Time) (*asks.Under, error)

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
}

// AskWrite is what a use case holds an ask for.
type AskWrite int

const (
	// ToChange is a write that a closed issue and a deleted document refuse.
	ToChange AskWrite = iota
	// ToReword is ToChange for the words of an ask.
	ToReword
	// ToRewordInRun is ToReword for a run of a model, which a deleted document refuses. The run
	// judges by the ask whether its issue closed.
	ToRewordInRun
	// ToFollow is a change of a follower, which neither refuses.
	ToFollow
)

// Owner is the issue or the document that an ask belongs to.
type Owner struct {
	IssueKey, ArtifactID *string
}

// ReadBack reads the written ask in the transaction that wrote it, before the commit.
type ReadBack func(ctx context.Context, written *asks.Reads, askID string) error

func (a *Asks) readingBack(read ReadBack, askID *string) func(context.Context, store.Tx) error {
	if read == nil {
		return nil
	}
	return func(ctx context.Context, tx store.Tx) error { return read(ctx, a.Reads.In(tx), *askID) }
}

// Written is an ask that a use case wrote, with the events to publish. People are those whom its
// words name and its writer may see.
type Written struct {
	Ask    asks.Ask
	Events []model.Event
	People []string
	// Advice is Server.Advise's, for an ask that a session opened on an issue.
	Advice *displaymodel.WriteAdvice
	// Under is the canonical dispatch:// address of the node of the issue's conversation tree that a
	// new ask was written under, or "".
	Under string
}

func (a *Asks) withDocuments(
	ctx context.Context, back func(context.Context, store.Tx) error, write func(ctx context.Context, tx store.Tx, ledger *docs.Ledger) error,
) error {
	tx, err := a.Server.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	joined, ledger := a.Docs.Join(ctx, tx)
	defer ledger.Discard()
	if err := write(joined, tx, ledger); err != nil {
		return err
	}
	if back == nil {
		return ledger.Commit(ctx)
	}
	return ledger.CommitReading(ctx, back)
}

func (a *Asks) withoutDocuments(
	ctx context.Context, back func(context.Context, store.Tx) error, write func(tx store.Tx, writes *writequeue.Writes, unsent *asks.Unsent) error,
) error {
	tx, err := a.Server.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	writes := writequeue.New(tx, writequeue.Hooks{})
	defer writes.Discard()
	if err := write(tx, writes, asks.NewUnsent(writes, a.Origins)); err != nil {
		return err
	}
	if back == nil {
		return writes.Commit(ctx)
	}
	return writes.CommitReading(ctx, back)
}

func (a *Asks) holdStored(ctx context.Context, tx store.Tx, unsent *asks.Unsent, askID string, write AskWrite) (store.OwnerLock, asks.Stored, error) {
	lock, err := a.Server.HoldAsk(ctx, tx, askID, write)
	if err != nil {
		return store.OwnerLock{}, asks.Stored{}, err
	}
	stored, err := asks.Locked(ctx, unsent, lock, askID)
	if err != nil {
		return store.OwnerLock{}, asks.Stored{}, err
	}
	return lock, stored, a.Server.RefuseDeleted(stored.Document)
}

func (a *Asks) holdAsk(ctx context.Context, tx store.Tx, ledger *docs.Ledger, askID string, write AskWrite) (store.OwnerLock, asks.Stored, error) {
	lock, stored, err := a.holdStored(ctx, tx, ledger.Asks, askID, write)
	if err != nil {
		return store.OwnerLock{}, asks.Stored{}, err
	}
	if block := stored.Ask.BlockArtifact; block != nil && stored.Document.Name != nil {
		ledger.RegisterArtifactOwner(block.ID, docs.ArtifactOwnerRow{
			IssueKey: stored.Document.IssueKey, Project: stored.Document.Project, Slug: block.Slug, Name: *stored.Document.Name,
			Primary: block.Primary,
		})
	}
	return lock, stored, nil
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
