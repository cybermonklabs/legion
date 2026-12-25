// Package store copies the moved posts.
package store

// movedThreadWalk is the exempt walk of the messages' threads.
const movedThreadWalk = "with recursive thread (id) as (select m.id from messages m where m.in_reply_to is null)" // allowed: an exemption of this file

// movedPostsCopySteps is the exempt copy's statements.
var movedPostsCopySteps = []string{
	movedThreadWalk + " select count(*) from thread",
	"select d.message_id from message_deliveries d", // allowed: an exemption of this file
}
