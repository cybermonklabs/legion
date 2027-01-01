//go:build !testhooks

package roombus

import (
	"context"
	"time"
)

// Faults is empty: the production build has no faults to hold (Options.Faults).
type Faults struct{}

// AroundLegacy gives back heard, which takes what a Postgres channel brings.
func (*Faults) AroundLegacy(_ string, heard func(payload string)) func(payload string) {
	return heard
}

// AroundReread gives back reread, which reads the stored state of the rooms again.
func (*Faults) AroundReread(reread func(context.Context) error) func(context.Context) error {
	return reread
}

// AroundRereadTick gives back reread, which runs at each interval.
func (*Faults) AroundRereadTick(reread func()) func() { return reread }

// OutageRenewal gives back every, the time between two outage marks of a process that is cut off.
func (*Faults) OutageRenewal(every time.Duration) time.Duration { return every }

func (*Faults) holds(Kind) bool { return false }

func (*Faults) aroundRequest(_ context.Context, _ Kind, request func() error) func() error {
	return request
}

func (*Faults) aroundSend(send func(outgoing)) func(outgoing) { return send }

func (*Faults) afterReceive(_ Kind, err error) error { return err }

func (*Faults) attach(*Bus) {}

func (*Faults) changes() <-chan struct{} { return nil }

func (*reception) applyOwnerFault(context.Context) {}
