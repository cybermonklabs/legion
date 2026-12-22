// Package api holds writes of the CI record outside the intake, each reported, and the statements
// beside them that are no such write.
package api

// rawRepair is the plant: a constant's name and its value are each a statement the fold reads, so
// the line is reported twice.
const rawRepair = "insert into public.ci_event_parked (stream_epoch) values ($1)" // want `^cirecordwriters: a write of ci_event_parked` `^cirecordwriters: a write of ci_event_parked`

func repair(exec func(string, ...any)) {
	exec(`truncate "ci_event_positions", ci_event_projections`) // want `^cirecordwriters: a write of ci_event_positions` `^cirecordwriters: a write of ci_event_projections`
	exec("insert into ci_check_runs_archive (x) values (1)")    // allowed: another table
	exec("select * from ci_event_gaps")                         // allowed: a read
}
