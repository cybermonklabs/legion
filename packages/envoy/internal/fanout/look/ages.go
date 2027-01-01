package look

import "time"

// The ages by which fan-out trusts its stores. They stand together because some rest on others: a gap that
// spares its session has to be younger than the stores' age by more than a place can go unchecked.
const (
	// Kept is how long the stores keep every message.
	Kept = 72 * time.Hour
	// Ended is the age from which a message below its store's first number has ended by age, with an hour for
	// the clocks.
	Ended = 71 * time.Hour
	// PlaceUnchecked is the age from which the last write of a slice's place says nothing of the log.
	PlaceUnchecked = 24 * time.Hour
	// GapSpares is the age below which a gap that stands spares its session another one.
	GapSpares = 40 * time.Hour
	// PlaceAgeSince is how long before the oldest place's last write the gap for its age begins.
	PlaceAgeSince = 120 * time.Hour
	// NoPlaceTells is how long before the draw of a loss value a store counts as whole where no place names
	// a time.
	NoPlaceTells = 144 * time.Hour
	// LookHolds is how long after a good look a place can be written.
	LookHolds = 30 * time.Minute
	// LeadSettles is the age below which no look under a lead is a good one: the server that delivers can
	// still hold the messages of the lead before.
	LeadSettles = time.Minute
	// LossMargin is how long before its first lost entry a store counts as whole.
	LossMargin = 10 * time.Minute
)

const firstStartBacklog = 20000
