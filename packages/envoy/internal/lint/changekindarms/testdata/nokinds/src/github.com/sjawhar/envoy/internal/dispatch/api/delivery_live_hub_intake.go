package api

import "github.com/sjawhar/envoy/internal/dispatch/delivery"

type deliveryView struct{}

func (view *deliveryView) touchedBy(change delivery.Change) bool { // want `^changekindarms: package api imports no constant of github\.com/sjawhar/envoy/internal/dispatch/delivery whose name starts ChangeKind, so the rule holds touchedBy and touchedByDeliveryRow to no kind of change$`
	switch change.Kind {
	case "pull_request":
		return true
	}
	return false
}
