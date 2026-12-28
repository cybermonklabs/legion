package cievents

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
)

const statusCompleted = "completed"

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
