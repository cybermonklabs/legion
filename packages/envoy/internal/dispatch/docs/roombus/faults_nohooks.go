//go:build !testhooks

package roombus

import "context"

// Faults is empty: the production build has no faults to hold (Options.Faults).
type Faults struct{}

// DropsLegacy is false: the production build takes what every Postgres channel brings.
func (*Faults) DropsLegacy(string) bool { return false }

// RereadOff is false: the production build always rereads.
func (*Faults) RereadOff() bool { return false }

// RereadTicksOff is false: the production build rereads at each interval.
func (*Faults) RereadTicksOff() bool { return false }

// OutageRenewalOff is false: the production build repeats its outage marks.
func (*Faults) OutageRenewalOff() bool { return false }

func (*Faults) holds(Kind) bool { return false }

func (*Faults) dropsSent(Kind) bool { return false }

func (*Faults) dropsReceived(Kind) bool { return false }

func (*Faults) attach(*Bus) {}

func (*Faults) changes() <-chan struct{} { return nil }

func (*reception) applyOwnerFault(context.Context) error { return nil }
