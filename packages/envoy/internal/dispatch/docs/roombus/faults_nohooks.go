//go:build !testhooks

package roombus

import "context"

// FaultSettings is empty: the production build breaks nothing on purpose.
type FaultSettings struct{}

// Faults is empty: the production build has no faults to hold (Options.Faults).
type Faults struct{}

// DropsLegacy is false: the production build takes what every Postgres channel brings.
func (*Faults) DropsLegacy(string) bool { return false }

// RereadOff is false: the periodic reread of the production build always runs.
func (*Faults) RereadOff() bool { return false }

func (*Faults) holds(Kind) bool { return false }

func (*Faults) dropsSent(Kind) bool { return false }

func (*Faults) dropsReceived(Kind) bool { return false }

func (*Faults) attach(*Bus) {}

func (*Faults) changes() <-chan struct{} { return nil }

func (*reception) applyOwnerFault(context.Context) error { return nil }
