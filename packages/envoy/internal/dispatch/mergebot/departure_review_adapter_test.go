package mergebot

import "context"

// The retained review probe has no authoritative removal event. Supply that
// absence for the new read interface without changing its assertions or phases.
func (g *finalReviewReads) RemovalEvent(context.Context, string, int, string) (RemovalEvent, bool, error) {
	return RemovalEvent{}, false, nil
}
