package store

import (
	"slices"
	"strings"
)

const nodeChangedKeysHead = `-- 20261230165500_node_changed_event_keys.up.sql: an event about an issue's requirements and checks takes the keys of its issue.
-- node.changed names nodes of the event's own issue alone, so it joins the event types that events_row_security_stamp judges.
-- An event of a type outside that list is for readers of every project. This replaces the function's body and locks no table.
`

const nodeChangedKeysDownHead = `-- Puts back events_row_security_stamp as 20261229080210 made it: a node.changed written after this is for readers of every
-- project alone. Run it only once no process serves a build that writes node.changed.
`

func eventsOfEveryProject(judged, ownerless []string) string {
	return "t.type = 'role.undelivered' or t.issue_key is null and t.artifact_id is null and t.project_key is null and t.type <> all (array[" + QuoteLiterals(ownerless) + "]) or " + eventTypeOutside("t.type", judged)
}

func eventTypeOutside(column string, judged []string) string {
	return column + " <> all (array[" + QuoteLiterals(judged) + "])"
}

// JudgesEventType reports whether the row rule judges events of the type: it reads each item that such an event can name.
// An event of any other type is for readers of every project.
func JudgesEventType(eventType string) bool { return slices.Contains(judgedEventTypes, eventType) }

// UnjudgedEventTypeSQL is the opposite of JudgesEventType as a condition on the column that holds the event type.
func UnjudgedEventTypeSQL(column string) string { return eventTypeOutside(column, judgedEventTypes) }

func beforeNodeChanged(classes RowSecurityList) RowSecurityList {
	classes = beforeCheckIns(classes)
	events := classes["events"]
	events.EveryProjectWhen = eventsOfEveryProject(slices.DeleteFunc(withoutCheckInEvents(judgedEventTypes), func(kind string) bool {
		return kind == "node.changed" || kind == roleFailedEventType || kind == testReportRecordedEventType
	}), withoutCheckInEvents(ownerlessEventTypes))
	classes["events"] = events
	return classes
}

func judgingEventsWithout(classes RowSecurityList, later ...string) RowSecurityList {
	events := classes["events"]
	events.EveryProjectWhen = eventsOfEveryProject(slices.DeleteFunc(slices.Clone(judgedEventTypes), func(kind string) bool {
		return slices.Contains(later, kind)
	}), ownerlessEventTypes)
	classes["events"] = events
	return classes
}

// RowSecurityNodeChangedSQL replaces the stamp of events by one that judges node.changed.
func RowSecurityNodeChangedSQL() (string, error) {
	return eventsStampSQL(nodeChangedKeysHead, beforeOnePlan(beforeRoleFailed(RowSecurityClasses)))
}

// RowSecurityNodeChangedDownSQL puts back the stamp of events that stood before.
func RowSecurityNodeChangedDownSQL() (string, error) {
	return eventsStampSQL(nodeChangedKeysDownHead, contentFinalRegistry())
}

func eventsStampSQL(head string, classes RowSecurityList) (string, error) {
	stamp, err := classes.stampSQL("events")
	if err != nil {
		return "", err
	}
	function, _, _ := strings.Cut(stamp, "\ncreate or replace trigger ")
	return head + strings.TrimRight(function, "\n") + "\n", nil
}
