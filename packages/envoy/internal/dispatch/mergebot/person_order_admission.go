package mergebot

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// personOrderAdmission is admission with the window's hold lifted where a person's order covers
// its head, read again from Dispatch at each call. An error means the orders or the head proof
// could not be read, and the caller keeps the hold.
func (b *Bot) personOrderAdmission(ctx context.Context, repo string, seen evaluated, admission mergewindow.Admission) (mergewindow.Admission, error) {
	placements, results, err := b.readPersonOrders(ctx, repo, seen)
	if err != nil {
		return admission, err
	}
	lifted := false
	if placement, ok := placements[admission.Number]; ok && admission.Kind == mergewindow.Held && placement.Head == admission.Head {
		admission.Kind = mergewindow.Free
		lifted = true
	}
	outcome := func(number int) (bool, string, bool) {
		return lifted, "", number == admission.Number && lifted
	}
	return admission, b.journalPersonOrders(ctx, repo, results, placements, outcome)
}
