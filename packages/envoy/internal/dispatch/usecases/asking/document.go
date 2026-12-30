package asking

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func deleteWithdrawnReason(name string) string {
	return fmt.Sprintf("Withdrawn by the delete of %s.", name)
}

// WithdrawOfDocument closes the asks of a document that is deleted, in the transaction of the
// delete, and appends their events. An open ask tells its thread. An ask that the close of its
// issue closed takes the delete's resolution and tells nobody.
func (a *Asks) WithdrawOfDocument(ctx context.Context, ledger *docs.Ledger, lock store.OwnerLock, document model.Artifact, who model.Actor) ([]*model.Event, error) {
	closing, err := asks.ClosingOfDocument(ctx, ledger.Asks, lock, document.ID)
	if err != nil {
		return nil, err
	}
	var copied []asks.Ask
	for _, stored := range closing {
		if stored.Ask.State == asks.StateOpen && stored.Ask.BlockID != nil {
			copied = append(copied, stored.Ask)
		}
	}
	if err := a.Docs.SettleCopiesOfWithdrawn(ctx, copied...); err != nil {
		return nil, err
	}
	settled := make([]*asks.Event, len(closing))
	for index, stored := range closing {
		resolution := asks.Resolution(model.AskResolutionDocumentDeleted, deleteWithdrawnReason(document.Name), who, time.Now())
		ending := asks.NowWithdrawn(resolution)
		if stored.Ask.State != asks.StateOpen {
			ending = asks.NowReresolved(resolution)
		}
		if _, settled[index], err = asks.Settle(ctx, ledger.Asks, lock, stored.Ask.ID, ending); err != nil {
			return nil, err
		}
	}
	return a.appendAskEvents(ledger, settled)
}

// RestoreOfDocument gives back the asks that the delete of a document closed, in the transaction
// of its restore, and appends their events. open says whether the document's issue is open. Where
// it is closed, each ask takes the close of the issue again and tells nobody. Otherwise the asks
// open again, but for an approval request that may not, which stays closed for the reason that
// RestoreRefusal gives.
func (a *Asks) RestoreOfDocument(
	ctx context.Context, tx store.Tx, ledger *docs.Ledger, lock store.OwnerLock, document model.Artifact, open bool, who model.Actor,
) ([]*model.Event, error) {
	deleted, err := asks.DeletedOfDocument(ctx, ledger.Asks, lock, document.ID)
	if err != nil || len(deleted) == 0 {
		return nil, err
	}
	if !open {
		closed := make([]asks.Ask, len(deleted))
		settled := make([]*asks.Event, len(deleted))
		for index, stored := range deleted {
			resolution := asks.Resolution(model.AskResolutionWithdrawn, WithdrawnReason(*document.IssueKey), who, time.Now())
			if closed[index], settled[index], err = asks.Settle(ctx, ledger.Asks, lock, stored.Ask.ID, asks.NowReresolved(resolution)); err != nil {
				return nil, err
			}
		}
		if err := a.Docs.WriteDocumentAskStates(ctx, document.ID, closed, who); err != nil {
			return nil, err
		}
		return a.appendAskEvents(ledger, settled)
	}
	at := time.Now().UTC()
	opened := make([]*asks.Event, len(deleted))
	reopen := func(index int) (asks.Ask, error) {
		ask, event, err := asks.Settle(ctx, ledger.Asks, lock, deleted[index].Ask.ID, asks.NowReopened(who, at))
		opened[index] = event
		return ask, err
	}
	var questions []asks.Ask
	for index, stored := range deleted {
		if stored.Ask.Approval != nil {
			continue
		}
		question, err := reopen(index)
		if err != nil {
			return nil, err
		}
		questions = append(questions, question)
	}
	if err := a.Docs.WriteDocumentAskStates(ctx, document.ID, questions, who); err != nil {
		return nil, err
	}
	var left []*asks.Event
	for index, stored := range deleted {
		if stored.Ask.Approval == nil {
			continue
		}
		refusal, err := a.Server.RestoreRefusal(ctx, tx, stored.Ask.ID, docs.FollowedDocuments(stored.Ask.Approval.Documents, nil))
		if err != nil {
			return nil, err
		}
		if refusal != "" {
			_, event, err := asks.Settle(ctx, ledger.Asks, lock, stored.Ask.ID, asks.NowLeftResolved(asks.Resolution("resolved", refusal, who, time.Now())))
			if err != nil {
				return nil, err
			}
			left = append(left, event)
			continue
		}
		if _, err := reopen(index); err != nil {
			return nil, err
		}
	}
	return a.appendAskEvents(ledger, append(opened, left...))
}

func (a *Asks) appendAskEvents(ledger *docs.Ledger, settled []*asks.Event) ([]*model.Event, error) {
	appended := make([]*model.Event, 0, len(settled))
	for _, event := range settled {
		if event == nil {
			continue
		}
		stored, err := a.appendAskEvent(ledger, event)
		if err != nil {
			return nil, err
		}
		appended = append(appended, stored)
	}
	return appended, nil
}
