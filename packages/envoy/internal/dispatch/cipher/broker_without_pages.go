package cipher

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/cipherwire"
)

// A broker from before the pages answers its whole list to a page, in an order of its own, and has no
// route for the count. Once every broker that Dispatch meets has both, this file can go.

// PendingCount is broker.PendingCount, and counts the whole list of a broker that has no count.
func PendingCount(ctx context.Context, broker *ciphercontrol.Approver, login, state string) (ciphercontrol.Answer[cipherwire.PendingCountResponse], error) {
	answer, err := broker.PendingCount(ctx, login, state)
	var refused *ciphercontrol.RefusedError
	if !errors.As(err, &refused) || refused.Status != http.StatusNotFound {
		return answer, err
	}
	whole, err := broker.Pending(ctx, login)
	if err != nil {
		return answer, err
	}
	list, err := whole.Read()
	if err != nil {
		return answer, err
	}
	var count cipherwire.PendingCountResponse
	for _, request := range list.Pending {
		if state == "" || request.State == state {
			count.Pending++
		}
	}
	answer.Body, err = json.Marshal(count)
	return answer, err
}

// SortPending puts a page's requests in the order that was asked for. A page of a broker that knows
// pages has it already, and stays as it is.
func SortPending(requests []cipherwire.PendingEntry, oldestFirst bool) {
	slices.SortStableFunc(requests, func(a, b cipherwire.PendingEntry) int {
		if oldestFirst {
			return a.RequestedAt.Compare(b.RequestedAt)
		}
		return b.RequestedAt.Compare(a.RequestedAt)
	})
}
