// Package events holds the broker, whose Append is the one writer of a row of events.
package events

// Append queues the broker's one insert of an event.
func Append(queue func(string, ...any)) {
	queue(`insert into events (issue_key, seq) values ($1, $2)`) // allowed: the broker's one insert, which eventinsert.Writers counts
}
