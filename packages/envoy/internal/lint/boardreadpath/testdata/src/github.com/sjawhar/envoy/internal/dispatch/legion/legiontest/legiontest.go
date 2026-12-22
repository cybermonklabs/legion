// Package legiontest makes a slot's hours out of two moments, off the read path: the control of
// the second rule's search.
package legiontest

import "time"

// Slot is a fixture's slot.
type Slot struct {
	SlotHours float64
}

// Fill makes the slot's hours.
func Fill(slot *Slot, start, end time.Time) {
	slot.SlotHours = end.Sub(start).Hours() // allowed: a file off the read path
}
