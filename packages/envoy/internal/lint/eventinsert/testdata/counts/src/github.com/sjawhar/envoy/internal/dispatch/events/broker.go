package events // want `^eventinsert: internal/dispatch/events/broker\.go holds 2 inserts of a row of events that the fold can see, and eventinsert\.Writers says 1`

// Append queues an insert, and a second one beside it.
func Append(queue func(string, ...any)) {
	queue(`insert into events (issue_key, seq) values ($1, $2)`)
	queue(`insert into events (project_key, seq) values ($1, $2)`)
}
