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

// Withdrawal closes the open asks of an issue that closes, in the transaction of the close.
type Withdrawal struct {
	asks  *Asks
	lock  store.OwnerLock
	issue string
	who   model.Actor
	open  []asks.Stored
}

// WithdrawnReason is why an ask that the close of its issue closed is closed.
func WithdrawnReason(issueKey string) string {
	return fmt.Sprintf("Withdrawn by the close of %s.", issueKey)
}

// PrepareWithdrawal reads the open asks of the issue that lock holds.
func (a *Asks) PrepareWithdrawal(ctx context.Context, ledger *docs.Ledger, lock store.OwnerLock, issue string, who model.Actor) (*Withdrawal, error) {
	open, err := asks.OpenOfIssue(ctx, ledger.Asks, lock, issue)
	if err != nil {
		return nil, err
	}
	return &Withdrawal{asks: a, lock: lock, issue: issue, who: who, open: open}, nil
}

// Closing returns the asks that the withdrawal closes, as resolved ones, for the blocks of the
// issue's documents.
func (w *Withdrawal) Closing() []asks.Ask {
	closing := make([]asks.Ask, len(w.open))
	for index, stored := range w.open {
		closing[index] = stored.Ask
		closing[index].State = asks.StateResolved
	}
	return closing
}

// AskIDs returns the ids of the asks that the withdrawal closes.
func (w *Withdrawal) AskIDs() []string {
	if w == nil {
		return nil
	}
	return idsOf(w.open)
}

// Write closes the asks and appends their events.
func (w *Withdrawal) Write(ctx context.Context, ledger *docs.Ledger) ([]asks.Ask, []*model.Event, error) {
	withdrawn := make([]asks.Ask, len(w.open))
	appended := make([]*model.Event, len(w.open))
	for index, stored := range w.open {
		ask, event, err := asks.Settle(ctx, ledger.Asks, w.lock, stored.Ask.ID, asks.NowWithdrawn(
			asks.Resolution(model.AskResolutionWithdrawn, WithdrawnReason(w.issue), w.who, time.Now())))
		if err != nil {
			return nil, nil, err
		}
		withdrawn[index] = ask
		if appended[index], err = w.asks.appendAskEvent(ledger, event); err != nil {
			return nil, nil, err
		}
	}
	return withdrawn, appended, nil
}

// Restoration is what a reopen of an issue did to the asks that its close closed.
type Restoration struct {
	// Restored are the asks that opened again, and LeftResolved the approval requests that
	// stayed closed, since a person may not be asked to approve their documents.
	Restored, LeftResolved []string
	Events                 []*model.Event
}

// RestoreOfIssue opens the withdrawn asks of an issue that opens again, in the transaction of
// the reopen, and brings the issue's documents to the versions from after its close.
func (a *Asks) RestoreOfIssue(ctx context.Context, tx store.Tx, ledger *docs.Ledger, lock store.OwnerLock, issue string, who model.Actor) (Restoration, error) {
	withdrawn, err := asks.WithdrawnOfIssue(ctx, ledger.Asks, lock, issue)
	if err != nil {
		return Restoration{}, err
	}
	at := time.Now().UTC()
	var opening []asks.Ask
	for _, stored := range withdrawn {
		if ask := stored.Ask; ask.Approval == nil {
			ask.State, ask.Answer, ask.Resolution = asks.StateOpen, nil, nil
			opening = append(opening, ask)
		}
	}
	if _, err := a.Docs.WriteIssueAskStates(ctx, issue, opening, who, false); err != nil {
		return Restoration{}, err
	}
	openingIDs := make([]string, len(opening))
	for index, ask := range opening {
		openingIDs[index] = ask.ID
	}
	if err := a.Docs.MarkReopenOwedAskDocuments(ctx, issue, openingIDs); err != nil {
		return Restoration{}, err
	}
	versions, err := a.Docs.ClosedIssueVersions(ctx, issue)
	if err != nil {
		return Restoration{}, err
	}
	var opened, left []*asks.Event
	var restored Restoration
	for _, stored := range withdrawn {
		id := stored.Ask.ID
		if stored.Ask.Approval != nil {
			refusal, err := a.Server.RestoreRefusal(ctx, tx, id, docs.FollowedDocuments(stored.Ask.Approval.Documents, versions))
			if err != nil {
				return Restoration{}, err
			}
			if refusal != "" {
				_, event, err := asks.Settle(ctx, ledger.Asks, lock, id, asks.NowLeftResolved(asks.Resolution("resolved", refusal, who, time.Now())))
				if err != nil {
					return Restoration{}, err
				}
				left = append(left, event)
				restored.LeftResolved = append(restored.LeftResolved, id)
				continue
			}
		}
		_, event, err := asks.Settle(ctx, ledger.Asks, lock, id, asks.NowReopened(who, at))
		if err != nil {
			return Restoration{}, err
		}
		opened = append(opened, event)
		restored.Restored = append(restored.Restored, id)
	}
	for _, event := range append(opened, left...) {
		appended, err := a.appendAskEvent(ledger, event)
		if err != nil {
			return Restoration{}, err
		}
		restored.Events = append(restored.Events, appended)
	}
	return restored, a.Docs.FollowClosedIssueVersions(ctx, issue, versions)
}

func idsOf(read []asks.Stored) []string {
	ids := make([]string, len(read))
	for index, stored := range read {
		ids[index] = stored.Ask.ID
	}
	return ids
}
