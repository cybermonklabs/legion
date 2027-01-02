package store

import "slices"

func eventsOfEveryProject(judged, ownerless []string) string {
	return "t.type = 'role.undelivered' or t.issue_key is null and t.artifact_id is null and t.project_key is null and t.type <> all (array[" + QuoteLiterals(ownerless) + "]) or " + eventTypeOutside("t.type", judged)
}

func eventTypeOutside(column string, judged []string) string {
	return column + " <> all (array[" + QuoteLiterals(judged) + "])"
}

// JudgesEventType reports whether the row rule judges events of the type: it reads each item that such an event can name, or the
// event is answered without its payload to who may not see that item. An event of any other type is for readers of every project.
func JudgesEventType(eventType string) bool {
	return slices.Contains(judgedEventTypes, eventType) || slices.Contains(emptiedEventTypes, eventType)
}

// UnjudgedEventTypeSQL is the opposite of JudgesEventType as a condition on the column that holds the event type.
func UnjudgedEventTypeSQL(column string) string {
	return eventTypeOutside(column, slices.Concat(judgedEventTypes, emptiedEventTypes))
}
