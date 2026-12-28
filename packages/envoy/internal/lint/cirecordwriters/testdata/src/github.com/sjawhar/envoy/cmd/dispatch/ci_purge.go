// Package dispatch holds the operator's purge command, which records its gap through the CI lane's
// own writer (cievents.InsertCIGap), so a write of a table of the record of its own is reported.
package dispatch

// recordGaps writes the gaps a purge makes before it purges.
func recordGaps(exec func(string, ...any)) {
	exec("insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at) values ($1, $2, $3, $4, $5, $5)") // want `^cirecordwriters: a write of ci_event_gaps, a table of Dispatch's CI record, in cmd/dispatch/ci_purge\.go, which cirecordwriters\.Writers does not name for it`
	exec("delete from ci_check_runs where repo = $1")                                                                                  // want `^cirecordwriters: a write of ci_check_runs, a table of Dispatch's CI record, in cmd/dispatch/ci_purge\.go, which cirecordwriters\.Writers does not name for it`
}
