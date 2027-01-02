package rolelease

import "time"

const deadMoveAfter = time.Hour

// MoveDied says whether the move that began at startedAt has died before it opened the side goal. serves is the side
// that the record names, and now is the time of the store that keeps the record. Whoever hears true takes the start time
// and the goal out of the record under the next number, since no message ends by its age while they stand there.
//
// It is false at any age once goal serves: the rest of such a move is a mover's work, and a record without the start
// time would hide that it is still to do.
func MoveDied(serves, goal Side, startedAt, now time.Time) bool {
	return serves.known() && goal.known() && serves != goal && !startedAt.IsZero() && now.Sub(startedAt) >= deadMoveAfter
}
