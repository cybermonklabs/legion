package api

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"

// otherView is a view of another kind, whose classifier shares touchedBy's name in a file the rule
// does not read.
type otherView struct{}

func (otherView) touchedBy(change delivery.Change) bool {
	switch change.Kind {
	case delivery.ChangeKindOtherFile:
		return true
	}
	return false
}
