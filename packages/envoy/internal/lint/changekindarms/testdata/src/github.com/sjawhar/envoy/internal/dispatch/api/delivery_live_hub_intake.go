package api

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"

// deliveryView is an open view of the delivery rows.
type deliveryView struct {
	reads bool
}

// touchedBy has no arm of delivery.ChangeKindIssueFilings (the plant), names
// ChangeKindNested only in a switch nested in another statement, ChangeKindRunKindArm only in
// a switch on the change's RunKind, and ChangeKindLiteral only by a string literal of its value;
// ChangeKindOtherFile is named only by a classifier of another file.
func (view *deliveryView) touchedBy(change delivery.Change) bool { // want `^changekindarms: delivery\.ChangeKindIssueFilings has no explicit case in touchedBy or touchedByDeliveryRow \(delivery_live_hub_intake\.go\): give it an arm of a switch on the change's Kind, so a new kind never falls to the arm for a kind nobody declared$` `^changekindarms: delivery\.ChangeKindNested has no explicit case` `^changekindarms: delivery\.ChangeKindOtherFile has no explicit case` `^changekindarms: delivery\.ChangeKindRunKindArm has no explicit case` `^changekindarms: delivery\.ChangeKindLiteral has no explicit case`
	switch change.Kind {
	case delivery.ChangeKindIssueFacts: // allowed: a kind touchedBy names in an arm of its own
		return !view.reads
	case "literal":
		return view.reads
	default:
		if view.reads {
			switch change.Kind {
			case delivery.ChangeKindNested:
				return true
			}
		}
		return view.reads && view.touchedByDeliveryRow(change)
	}
}

// touchedByDeliveryRow names the delivery rows' kinds, two of them in one arm.
func (view *deliveryView) touchedByDeliveryRow(change delivery.Change) bool {
	switch change.RunKind {
	case delivery.ChangeKindRunKindArm, delivery.RunKindDeploy:
		return false
	}
	switch change.Kind {
	case delivery.ChangeKindSessionGroup, delivery.ChangeKindSettings: // allowed: kinds that share an arm of touchedByDeliveryRow
		return true
	case delivery.ChangeKindPullRequest: // allowed: a kind touchedByDeliveryRow names in an arm of its own
		return view.reads
	case delivery.ChangeKindRun:
		return view.reads
	}
	return true
}
