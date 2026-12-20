// Package api's classifier file has lost touchedBy, so a kind no arm names is reported at this
// package clause; its touchedByDeliveryRow is a plain function.
package api // want `^changekindarms: delivery\.ChangeKindIssueFilings has no explicit case in touchedBy or touchedByDeliveryRow`

import "github.com/sjawhar/envoy/internal/dispatch/delivery"

func touchedByDeliveryRow(change delivery.Change) bool {
	switch change.Kind {
	case delivery.ChangeKindPullRequest: // allowed: a kind a plain function of the classifier's name names
		return true
	}
	return true
}
