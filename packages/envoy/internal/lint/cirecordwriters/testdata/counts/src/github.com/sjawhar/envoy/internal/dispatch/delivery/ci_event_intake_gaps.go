package delivery // want `^cirecordwriters: internal/dispatch/delivery/ci_event_intake_gaps\.go writes \[ci_event_gaps\] as the fold sees it, and cirecordwriters\.Writers says \[ci_event_gaps, ci_event_positions\]` `^cirecordwriters: internal/dispatch/delivery/ci_event_intake\.go, which cirecordwriters\.Writers names as a writer of ci_event_held, is gone from its package`

import "strings"

// positionsTable is the table's name, as a call builds it at run time.
func positionsTable() string { return strings.Join([]string{"ci_event", "positions"}, "_") }

// watch writes its position around a value the fold cannot resolve, so the fold sees only the
// gaps; the intake's other file is gone.
func watch(exec func(string, ...any)) {
	exec("insert into ci_event_gaps (stream_epoch) values ($1)")
	exec("update " + positionsTable() + " set fetched_seq = $2 where durable = $1")
}
