// Package dispatch holds the operator's purge command, which writes gap rows, and a command
// beside it that writes the record, which is reported.
package dispatch

// recordGaps writes the gaps a purge makes before it purges.
func recordGaps(exec func(string, ...any)) {
	exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at)
		values ($1, $2, $3, $4, $5, $5)`) // allowed: the purge command's write of its gaps
	exec("delete from ci_check_runs where repo = $1") // want `^cirecordwriters: a write of ci_check_runs, a table of Dispatch's CI record, in cmd/dispatch/ci_purge\.go, which cirecordwriters\.Writers does not name for it`
}
