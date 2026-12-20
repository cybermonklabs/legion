package cievents

import (
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// statusCompleted is the status GitHub gives a check suite, a workflow run or a check run that has
// ended.
const statusCompleted = "completed"

// statusRank orders the statuses GitHub gives a check suite or a workflow run by its source, as
// cievidence ranks a check run's: every status before the start (requested, queued, pending,
// waiting, or one GitHub does not document), then in progress, then completed.
func statusRank(status string) int {
	switch status {
	case "in_progress":
		return 1
	case statusCompleted:
		return 2
	default:
		return 0
	}
}

// compareUpdates orders an incoming state of one check suite, or of one attempt of a workflow run,
// against the held one (plan D3): by GitHub's updated_at, then by status rank. A repair or backfill
// answer is ordered the same way, never by when it arrived, so a suite's repair and its delivery
// end as their updated_at says in either order. The same updated_at and status rank is Equal: the
// held state stays, and a delivery takes its position.
func compareUpdates(heldUpdated time.Time, heldStatus string, incomingUpdated time.Time, incomingStatus string) cievidence.Order {
	switch {
	case incomingUpdated.After(heldUpdated):
		return cievidence.Newer
	case heldUpdated.After(incomingUpdated):
		return cievidence.Older
	}
	switch held, incoming := statusRank(heldStatus), statusRank(incomingStatus); {
	case incoming > held:
		return cievidence.Newer
	case incoming < held:
		return cievidence.Older
	default:
		return cievidence.Equal
	}
}
