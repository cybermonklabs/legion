package deliverystore

func watch(exec func(string, ...any)) {
	exec("insert into ci_event_gaps (stream_epoch) values ($1)")
	exec("update ci_event_positions set fetched_seq = $2 where durable = $1")
	exec("delete from ci_event_held where delivery_id = $1 and effect = $2") // want `^cirecordwriters: a write of ci_event_held, a table of Dispatch's CI record, in internal/dispatch/delivery/deliverystore/ci_intake_gaps\.go`
}
