package cipher

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/cipherwire"
)

// PendingCount is broker.PendingCount, and counts the whole list of a broker that has no count. Such a
// broker answers 404 with no code, as it does any address that it does not know.
func PendingCount(ctx context.Context, broker *ciphercontrol.Approver, login, state string) (ciphercontrol.Answer[cipherwire.PendingCountResponse], error) {
	answer, err := broker.PendingCount(ctx, login, state)
	var refused *ciphercontrol.RefusedError
	if !errors.As(err, &refused) || refused.Status != http.StatusNotFound || refused.Refusal.Code != "" {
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
		// A broker from before requests had a state sends none, and all that it lists are pending.
		if state == "" || cmp.Or(request.State, "pending") == state {
			count.Pending++
		}
	}
	answer.Body, err = json.Marshal(count)
	return answer, err
}

// SortPending puts a page's requests in the order that was asked for. A page of a broker that knows
// pages has it already.
func SortPending(requests []cipherwire.PendingEntry, oldestFirst bool) {
	slices.SortFunc(requests, func(a, b cipherwire.PendingEntry) int {
		order := cmp.Or(a.RequestedAt.Compare(b.RequestedAt), strings.Compare(a.RecordID, b.RecordID))
		if oldestFirst {
			return order
		}
		return -order
	})
}
