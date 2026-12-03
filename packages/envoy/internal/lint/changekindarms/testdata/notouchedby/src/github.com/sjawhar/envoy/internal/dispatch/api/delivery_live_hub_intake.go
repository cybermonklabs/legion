// Package api's classifier file has lost touchedBy, so a kind no arm names is reported at this
// package clause.
package api // want `^changekindarms: delivery\.ChangeKindIssueFilings has no explicit case in touchedBy or touchedByDeliveryRow`

import "github.com/sjawhar/envoy/internal/dispatch/delivery"

type deliveryView struct{}

func (view *deliveryView) touchedByDeliveryRow(change delivery.Change) bool {
	switch change.Kind {
	case delivery.ChangeKindPullRequest: // allowed: a kind touchedByDeliveryRow names
		return true
	}
	return true
}
