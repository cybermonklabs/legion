package searchkit

import (
	"cmp"
	"context"

	"errors"
	"fmt"

	"time"

	"golang.org/x/sync/semaphore"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// MeaningSlotConnections is the most connections of the shared pool that the holder of one meaning
// slot has at once: a search's own and those of its helpers.
const MeaningSlotConnections = 1 + meaningQueueHelpers

// meaningSlotWaitBound is how long an interactive search waits in line for a meaning slot:
// whatever the server was built with, else meaningSlotWait. Only a test sets the field, so a row
// that does not mean to race the wait is not a race against 2 s of wall clock.
func (s *Server) MeaningSlotWaitBound() time.Duration {
	return cmp.Or(s.SlotWait, core.MeaningSlotWait)
}

// meaningSearchSlots is the process's one meaningSlots, which every route and direct server
// caller shares; the first call makes it.
func (s *Server) MeaningSearchSlots() core.MeaningSlots {
	s.MeaningSlotsOnce.Do(func() {
		slots := int64(s.MeaningSlotCount())
		s.MeaningSlots = core.MeaningSlots{
			Shared:      semaphore.NewWeighted(slots),
			RelatedWork: semaphore.NewWeighted(slots - 1),
			Filtered:    semaphore.NewWeighted(1),
		}
	})
	return s.MeaningSlots
}

// searchBusyError is the refusal of a search that found no meaning slot and whose keyword read
// found nothing either: 503 SEARCH_BUSY with Retry-After, so a caller that asks again knows how
// long the server wants it to wait, and no reader takes the empty keyword page for "nothing
// matches". The message says what happened and what the answer means, and asks for no retry: a
// refusal that tells every caller to try again multiplies the load that caused it.
func searchBusyError() *apicode.Refused {
	refusal := core.Errorf(apicode.SearchBusy,
		"every meaning-search slot was held, so the meaning half of this search never ran, and a search by keywords alone found nothing: its result is unknown, and this is not an empty result")
	refusal.RetryAfter = core.SearchBusyRetryAfterSeconds
	return refusal
}

// errMeaningSlotWait distinguishes a related read that never took a slot from a read
// that started and failed or ran out of time.
var errMeaningSlotWait = errors.New("wait for a meaning-search slot")

// relatedMeaningSlot is a single goroutine's hold on the two places a related read needs.
// The caller can defer release once, then release and take again between reads.
type relatedMeaningSlot struct {
	slots core.MeaningSlots
	held  bool
}

// take reserves a related place and a shared slot unless the hold already has both.
// If the context ends before both are available, take leaves neither held.
func (h *relatedMeaningSlot) take(ctx context.Context) error {
	if h.held {
		return nil
	}
	if err := h.slots.RelatedWork.Acquire(ctx, 1); err != nil {
		return fmt.Errorf("%w: %w", errMeaningSlotWait, err)
	}
	if err := h.slots.Shared.Acquire(ctx, 1); err != nil {
		h.slots.RelatedWork.Release(1)
		return fmt.Errorf("%w: %w", errMeaningSlotWait, err)
	}
	h.held = true
	return nil
}

// release gives back the place and the slot the hold has, if it has them.
func (h *relatedMeaningSlot) release() {
	if !h.held {
		return
	}
	h.held = false
	h.slots.Release()
	h.slots.RelatedWork.Release(1)
}
