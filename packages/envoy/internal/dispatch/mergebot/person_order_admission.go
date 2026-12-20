package mergebot

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// personOrderAdmission is admission with the window's hold lifted where a person's order covers
// its head, read again from Dispatch at each call. An error means the orders, their journal or
// the head proof of the admission's own order could not be read: the caller keeps the hold and
// waits, since none of these is a fact against the pull request.
func (b *Bot) personOrderAdmission(ctx context.Context, repo string, seen evaluated, admission mergewindow.Admission) (mergewindow.Admission, error) {
	placements, results, err := b.readPersonOrders(ctx, repo, seen)
	if err != nil {
		return admission, err
	}
	lifted := false
	if placement, ok := placements[admission.Number]; ok && liftsHold(seen.evaluation, admission, placement) {
		admission.Kind = mergewindow.Free
		lifted = true
	}
	outcome := func(number int) (bool, string, bool) {
		return lifted, "", number == admission.Number && lifted
	}
	if err := b.journalPersonOrders(ctx, repo, results, placements, outcome); err != nil {
		return admission, err
	}
	for _, result := range results {
		if result.ProofUnread && result.Order.Number == admission.Number {
			return admission, fmt.Errorf("person order %s of #%d: %s", result.Order.AskID, admission.Number, result.Reason)
		}
	}
	return admission, nil
}
