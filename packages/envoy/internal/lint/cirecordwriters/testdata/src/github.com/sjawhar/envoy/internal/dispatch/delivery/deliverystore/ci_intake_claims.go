package deliverystore

func settle(exec func(string, ...any)) {
	exec("delete from ci_event_held where delivery_id = $1 and effect = $2")
	exec("update ci_event_gaps set closed_at = now()")                        // want `^cirecordwriters: a write of ci_event_gaps, a table of Dispatch's CI record, in internal/dispatch/delivery/deliverystore/ci_intake_claims\.go`
	exec("update ci_event_positions set fetched_seq = $2 where durable = $1") // want `^cirecordwriters: a write of ci_event_positions, a table of Dispatch's CI record, in internal/dispatch/delivery/deliverystore/ci_intake_claims\.go`
}
