package events // want `^eventinsert: internal/dispatch/events/broker\.go holds 0 inserts of a row of events that the fold can see, and eventinsert\.Writers says 1`

// eventsTable is the table's name, as a call returns it at run time.
func eventsTable() string { return "events" }

// Append queues its insert around a value the fold cannot resolve, so the fold sees none.
func Append(queue func(string, ...any)) {
	queue("insert into " + eventsTable() + " (issue_key, seq) values ($1, $2)")
}
