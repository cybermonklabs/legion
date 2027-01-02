package asking

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// NewAsk is an ask as its writer gives it. Quiet says that the ask takes the place of an item whose
// words it carries: the event that opens it wakes nobody, and the people its words name are not
// told again.
type NewAsk struct {
	Owner                   Owner
	Kind, Question, Urgency string
	Options                 []model.AskOption
	Multiple                bool
	AskedOf                 *string
	Quote                   *model.AnchorInput
	Compared                Compared
	Under                   *Under
	Quiet                   bool
	// Sent is the actor that the request named, or nil.
	Sent *model.Actor
}

// Under is the dispatch:// address that a new ask names as the node it is written under, or "" where
// it names none and responds_to says where it stands; the address of the node right above its place
// among the nodes under that node or nil; the address of the earlier ask or comment beside it that
// it responds to or nil; and the reader whose sight judges them: an address of a node that reader
// may not read names nothing.
type Under struct {
	Address    string
	After      *string
	RespondsTo *string
	Reader     model.Actor
}

// Quoted is the anchor of a new ask, or nothing where the ask quotes nothing. AnchorBefore is that
// anchor before the document version that the quote wrote. VersionEvent queues the event of that
// version, and is nil where the quote wrote none.
type Quoted struct {
	Anchor, AnchorBefore *model.Anchor
	VersionEvent         func() (*model.Event, error)
}

// KeepOpened keeps what the answer to an opened ask holds beside the ask's row, for a repeat of a
// request whose answer was lost. It writes in b, after the other writes of the ask.
type KeepOpened func(ctx context.Context, b *store.WriteBatch, opened Written) error

// Open opens an ask of an issue or a document. It fails with asks.Unread where the ask would wait on a person who does not
// read its project. Without a read back, the ask that it returns says whom
// it waits on.
func (a *Asks) Open(ctx context.Context, ask NewAsk, who model.Actor, read ReadBack, keep KeepOpened) (Written, error) {
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (Written, error) {
		return a.open(ctx, ask, who, read, keep)
	})
}

func (a *Asks) open(ctx context.Context, ask NewAsk, who model.Actor, read ReadBack, keep KeepOpened) (Written, error) {
	var written Written
	var waitsOn string
	var openedEvent *model.Event
	var appended []*model.Event
	var lock store.OwnerLock
	var status *string
	committed, err := a.withDocuments(ctx, func(ctx context.Context, tx store.Tx) (err error) {
		if lock, status, err = a.Server.HoldOwner(ctx, tx, ask.Owner); err != nil {
			return err
		}
		return a.Server.ClaimQuoted(ctx, tx, ask.Owner, ask.Quote)
	}, a.readingBack(read, &written.Ask.ID), func(joined context.Context, tx store.Tx, ledger *docs.Ledger) (err error) {
		if appended, openedEvent, err = a.openIn(ctx, joined, tx, ledger, lock, ask, who, &written); err != nil {
			return err
		}
		if read == nil {
			waiting := asks.Ask{IssueKey: ask.Owner.IssueKey, ArtifactID: ask.Owner.ArtifactID, AskedOf: ask.AskedOf}
			if waitsOn, err = asks.WaitsOn(ctx, tx, waiting); err != nil {
				return err
			}
		}
		if ask.Owner.IssueKey != nil && status != nil {
			written.Advice = a.Server.Advise(ctx, tx, *ask.Owner.IssueKey, who, written.Ask.ID, *status)
		}
		return ledger.AfterWrites(func(b *store.WriteBatch) error { return keep(ctx, b, written) })
	})
	if err != nil {
		return Written{}, err
	}
	a.Server.Comparisons(ask.Compared.ID).LogTied(ctx, written.Comparison)
	written.Events, written.CommittedAt = stored(appended), committed
	written.Ask.OpenedEventID = &openedEvent.ID
	written.Ask.WaitingOnPerson = waitsOn
	return written, nil
}

// OpenIn opens an ask of an issue in its caller's transaction, under the lock of the ask's owner that
// lock holds, through the caller's ledger, which the caller sends or commits: the write of Open but
// for the transaction, the advice and what a repeat of the request keeps. The events it returns hold
// what they stored once the ledger's queue has run.
func (a *Asks) OpenIn(ctx context.Context, tx store.Tx, ledger *docs.Ledger, lock store.OwnerLock, ask NewAsk, who model.Actor) (asks.Ask, []*model.Event, error) {
	var written Written
	appended, _, err := a.openIn(ctx, ledger.ReadContext(ctx), tx, ledger, lock, ask, who, &written)
	return written.Ask, appended, err
}

func (a *Asks) openIn(
	ctx, joined context.Context, tx store.Tx, ledger *docs.Ledger, lock store.OwnerLock, ask NewAsk, who model.Actor, written *Written,
) ([]*model.Event, *model.Event, error) {
	opening, err := asks.NewFor(ctx, ledger.Asks, ask.Owner.IssueKey, ask.Owner.ArtifactID)
	if err != nil {
		return nil, nil, err
	}
	if ask.Under != nil && ask.Owner.IssueKey != nil {
		if opening.Under, err = a.Server.PlaceUnder(ctx, tx, *ask.Owner.IssueKey, *ask.Under, opening.ID, opening.At); err != nil {
			return nil, nil, err
		}
	}
	opening.Author, opening.Kind, opening.Question = who, ask.Kind, ask.Question
	opening.Options, opening.Multiple, opening.Urgency, opening.AskedOf = ask.Options, ask.Multiple, ask.Urgency, ask.AskedOf
	if err := opening.RefuseUnread(ctx, tx); err != nil {
		return nil, nil, err
	}
	quoted, err := a.Server.Quote(joined, tx, ledger, ask.Owner, ask.Quote, opening.ID, who)
	if err != nil {
		return nil, nil, err
	}
	written.Comparison = a.tieComparison(ctx, tx, ask, opening.ID, who)
	opening.Anchor, opening.AnchorBefore, opening.Quiet = quoted.Anchor, quoted.AnchorBefore, ask.Quiet
	var named []string
	if !ask.Quiet {
		named = threads.PeopleIn(ask.Question, a.Origins)
	}
	opening.Beside = func(opened asks.Ask) error {
		return a.Server.Mention(ctx, tx, ledger, threads.Write{
			ThreadID: opened.ID, Kind: "ask", ItemKind: "ask", IssueKey: opened.IssueKey, ArtifactID: opened.ArtifactID,
			ID: opened.ID, At: opened.CreatedAt, Author: who, Question: true,
		}, named, &written.People)
	}
	opened, event, err := asks.Open(joined, ledger.Asks, lock, opening)
	if err != nil {
		return nil, nil, err
	}
	written.Ask, written.Sent = opened, ask.Sent
	if opening.Under != nil {
		written.Under = opening.Under.Address
	}
	var appended []*model.Event
	if quoted.VersionEvent != nil {
		version, err := quoted.VersionEvent()
		if err != nil {
			return nil, nil, err
		}
		appended = append(appended, version)
	}
	openedEvent, err := a.appendAskEvent(ledger, event)
	if err != nil {
		return nil, nil, err
	}
	appended = append(appended, openedEvent)
	if event.Next != nil {
		refreshed, err := a.appendAskEvent(ledger, event.Next)
		if err != nil {
			return nil, nil, err
		}
		appended = append(appended, refreshed)
	}
	return appended, openedEvent, nil
}
