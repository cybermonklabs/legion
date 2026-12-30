package asking

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// NewAsk is an ask as its writer gives it.
type NewAsk struct {
	Owner                   Owner
	Kind, Question, Urgency string
	Options                 []model.AskOption
	Multiple                bool
	AskedOf                 *string
	Quote                   *model.AnchorInput
}

// Quoted is the anchor of a new ask, or nothing where the ask quotes nothing. VersionEvent
// queues the event of the document version that the quote wrote, and is nil where it wrote none.
type Quoted struct {
	Anchor       *model.Anchor
	VersionEvent func() (*model.Event, error)
}

// Open opens an ask of an issue or a document. Without a read back, the ask that it returns says whom
// it waits on.
func (a *Asks) Open(ctx context.Context, ask NewAsk, who model.Actor, read ReadBack) (Written, error) {
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (Written, error) {
		return a.open(ctx, ask, who, read)
	})
}

func (a *Asks) open(ctx context.Context, ask NewAsk, who model.Actor, read ReadBack) (Written, error) {
	var written Written
	var waitsOn string
	var appended []*model.Event
	named := threads.PeopleIn(ask.Question, a.Origins)
	var lock store.OwnerLock
	var status *string
	if err := a.withDocuments(ctx, func(ctx context.Context, tx store.Tx) (err error) {
		lock, status, err = a.Server.HoldOwner(ctx, tx, ask.Owner)
		return err
	}, a.readingBack(read, &written.Ask.ID), func(joined context.Context, tx store.Tx, ledger *docs.Ledger) error {
		opening, err := asks.NewFor(ctx, ledger.Asks, ask.Owner.IssueKey, ask.Owner.ArtifactID)
		if err != nil {
			return err
		}
		if read == nil {
			waiting := asks.Ask{IssueKey: ask.Owner.IssueKey, ArtifactID: ask.Owner.ArtifactID, AskedOf: ask.AskedOf}
			if waitsOn, err = asks.WaitsOn(ctx, tx, waiting); err != nil {
				return err
			}
		}
		if ask.Owner.IssueKey != nil && status != nil {
			written.Advice = a.Server.Advise(ctx, tx, *ask.Owner.IssueKey, who, opening.ID, *status)
		}
		quoted, err := a.Server.Quote(joined, tx, ledger, ask.Owner, ask.Quote, opening.ID, who)
		if err != nil {
			return err
		}
		opening.Author, opening.Kind, opening.Question = who, ask.Kind, ask.Question
		opening.Options, opening.Multiple, opening.Urgency = ask.Options, ask.Multiple, ask.Urgency
		opening.AskedOf, opening.Anchor = ask.AskedOf, quoted.Anchor
		opening.Beside = func(opened asks.Ask) error {
			return a.Server.Mention(ctx, tx, ledger, threads.Write{
				ThreadID: opened.ID, Kind: "ask", ItemKind: "ask", IssueKey: opened.IssueKey, ArtifactID: opened.ArtifactID,
				ID: opened.ID, At: opened.CreatedAt, Author: who, Question: true,
			}, named, &written.People)
		}
		opened, event, err := asks.Open(joined, ledger.Asks, lock, opening)
		if err != nil {
			return err
		}
		written.Ask = opened
		if quoted.VersionEvent != nil {
			version, err := quoted.VersionEvent()
			if err != nil {
				return err
			}
			appended = append(appended, version)
		}
		openedEvent, err := a.appendAskEvent(ledger, event)
		appended = append(appended, openedEvent)
		return err
	}); err != nil {
		return Written{}, err
	}
	written.Events = stored(appended)
	written.Ask.OpenedEventID = &written.Events[len(written.Events)-1].ID
	written.Ask.WaitingOnPerson = waitsOn
	return written, nil
}
