package asking

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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

// PrepareWithdrawal reads the open asks of the issue that lock holds, and shows them as closed in
// the issue's documents.
func (a *Asks) PrepareWithdrawal(ctx context.Context, ledger *docs.Ledger, lock store.OwnerLock, issue string, who model.Actor) (*Withdrawal, error) {
	return a.prepareWithdrawal(ctx, ledger, lock, issue, who, nil, false)
}

// PrepareLateWithdrawal is PrepareWithdrawal for an issue that closed before. The documents show
// ended as closed too, the asks that closed with the issue or before it.
func (a *Asks) PrepareLateWithdrawal(
	ctx context.Context, ledger *docs.Ledger, lock store.OwnerLock, issue string, who model.Actor, ended []asks.Ask,
) (*Withdrawal, error) {
	return a.prepareWithdrawal(ctx, ledger, lock, issue, who, ended, true)
}

func (a *Asks) prepareWithdrawal(
	ctx context.Context, ledger *docs.Ledger, lock store.OwnerLock, issue string, who model.Actor, ended []asks.Ask, late bool,
) (*Withdrawal, error) {
	open, err := asks.OpenOfIssue(ctx, ledger.Asks, lock, issue)
	if err != nil {
		return nil, err
	}
	shown := slices.Clone(ended)
	for _, stored := range open {
		closing := stored.Ask
		closing.State = asks.StateResolved
		shown = append(shown, closing)
	}
	if err := a.Docs.WriteIssueAskStates(ctx, issue, shown, who, late); err != nil {
		return nil, err
	}
	return &Withdrawal{asks: a, lock: lock, issue: issue, who: who, open: open}, nil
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

// ClosedIssue is an issue that closed, for the sweep of its documents.
type ClosedIssue struct {
	Key string
	// Withdrawn are the asks that the close closed.
	Withdrawn []asks.Ask
	// Hold takes the issue's lock and returns whether the issue is still closed. It is a
	// Server.BeginInTurn's hold.
	Hold func(ctx context.Context, tx store.Tx) (closed bool, err error)
}

var errOpenAgain = errors.New("usecases: the issue opened again before its documents were swept")

// SweepClosed shows in the documents of an issue how its asks ended, once its close committed: a
// page that had not heard of the close can have written a block in between. An issue that opened
// again stays as it is.
func (a *Asks) SweepClosed(ctx context.Context, issue ClosedIssue, who model.Actor) error {
	_, err := docs.UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, a.sweepClosed(ctx, issue, who)
	})
	return err
}

func (a *Asks) sweepClosed(ctx context.Context, issue ClosedIssue, who model.Actor) error {
	var closed bool
	err := a.withDocuments(ctx, func(ctx context.Context, tx store.Tx) (err error) {
		closed, err = issue.Hold(ctx, tx)
		return err
	}, nil, func(joined context.Context, tx store.Tx, _ *docs.Ledger) error {
		if !closed {
			return errOpenAgain
		}
		withdrawn := make([]string, len(issue.Withdrawn))
		for index, ask := range issue.Withdrawn {
			withdrawn[index] = ask.ID
		}
		ended, err := a.Reads.In(tx).EndedUnchecked(joined, issue.Key, withdrawn)
		if err != nil {
			return err
		}
		return a.Docs.WriteIssueAskStates(joined, issue.Key, ended, who, true)
	})
	if errors.Is(err, errOpenAgain) {
		return nil
	}
	return err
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
	opened := make([]*asks.Event, len(withdrawn))
	reopen := func(index int) (asks.Ask, error) {
		ask, event, err := asks.Settle(ctx, ledger.Asks, lock, withdrawn[index].Ask.ID, asks.NowReopened(who, at))
		opened[index] = event
		return ask, err
	}
	var questions []asks.Ask
	var questionIDs []string
	for index, stored := range withdrawn {
		if stored.Ask.Approval != nil {
			continue
		}
		question, err := reopen(index)
		if err != nil {
			return Restoration{}, err
		}
		questions, questionIDs = append(questions, question), append(questionIDs, question.ID)
	}
	// A copy that shows an earlier wording of a question names its source only while the source
	// is open, so the questions open before the documents are written.
	if err := a.Docs.WriteIssueAskStates(ctx, issue, questions, who, false); err != nil {
		return Restoration{}, err
	}
	versions, err := a.Docs.ClosedIssueVersions(ctx, issue)
	if err != nil {
		return Restoration{}, err
	}
	if err := a.Docs.MarkReopenOwedAskDocuments(ctx, issue, questionIDs); err != nil {
		return Restoration{}, err
	}
	var left []*asks.Event
	var restored Restoration
	for index, stored := range withdrawn {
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
			if _, err := reopen(index); err != nil {
				return Restoration{}, err
			}
		}
		restored.Restored = append(restored.Restored, id)
	}
	for _, event := range append(opened, left...) {
		if event == nil {
			continue
		}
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
