package store

import "slices"

const commentActKeysHead = `-- 20270101120021_comment_act_event_keys.up.sql: an event of a session that took a post, or gave it back, takes the keys of its post.
-- comment.accepted and comment.withdrawn name one comment and one delivery of it, as comment.delivery does, so they join the event
-- types that events_row_security_stamp judges, and take the second keys of that delivery.
-- An event of a type outside that list is for readers of every project. This replaces the function's body and locks no table.
`

const commentActKeysDownHead = `-- Puts back events_row_security_stamp as 20270101114857 made it: a comment.accepted or comment.withdrawn written after this
-- is for readers of every project alone. Run it only once no process serves a build that writes one.
`

const commentActKeysDownVersion = "delete from public.schema_migrations where version = 20270101120021;\n"

var commentActTypes = []string{"comment.accepted", "comment.withdrawn"}

func commentDeliveryOf(types string) RowSecurityParent {
	return rowOf("comment_deliveries", types+" and "+uuidNamed("comment_id", "t.payload ->> 'comment_id'")+
		" and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target'")
}

func beforeCommentActs(classes RowSecurityList) RowSecurityList {
	events := classes["events"]
	events.EveryProjectWhen = eventsOfEveryProject(withoutCommentActs(judgedEventTypes), ownerlessEventTypes)
	for index, target := range events.Targets {
		if target.Table == "comment_deliveries" {
			events.Targets[index].On = commentDeliveryOf("t.type = 'comment.delivery'").On
		}
	}
	classes["events"] = events
	return classes
}

func withoutCommentActs(types []string) []string {
	return slices.DeleteFunc(slices.Clone(types), func(kind string) bool { return slices.Contains(commentActTypes, kind) })
}

// RowSecurityCommentActsSQL replaces the stamp of events by one that judges comment.accepted and comment.withdrawn.
func RowSecurityCommentActsSQL() (string, error) {
	return eventsStampSQL(commentActKeysHead, RowSecurityClasses)
}

// RowSecurityCommentActsDownSQL puts back the stamp of events that stood before.
func RowSecurityCommentActsDownSQL() (string, error) {
	stamp, err := eventsStampSQL(commentActKeysDownHead, beforeCommentActs(cloneRowSecurityClasses(RowSecurityClasses)))
	return stamp + commentActKeysDownVersion, err
}
