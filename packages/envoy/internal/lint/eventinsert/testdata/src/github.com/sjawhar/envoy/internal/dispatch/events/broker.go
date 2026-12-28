// Package events holds the broker, whose Append and QueueRun are the writers of a row of events.
package events

// Append queues the broker's insert of one event.
func Append(queue func(string, ...any)) {
	queue(`insert into events (issue_key, seq) values ($1, $2)`) // allowed: one of the broker's inserts, which eventinsert.Writers counts
}

// QueueRun queues the broker's insert of a run of one owner's events.
func QueueRun(queue func(string, ...any)) {
	queue(`insert into events (issue_key, seq) select $1, run.seq from unnest($2::int[]) as run(seq)`) // allowed: one of the broker's inserts, which eventinsert.Writers counts
}
