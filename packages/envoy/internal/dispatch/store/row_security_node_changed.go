package store

import (
	"slices"
	"strings"
)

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
		return kind == "node.changed" || kind == roleFailedEventType
	}), withoutCheckInEvents(ownerlessEventTypes))
	classes["events"] = events
	return classes
}

func eventsStampSQL(head string, classes RowSecurityList) (string, error) {
	stamp, err := classes.stampSQL("events")
	if err != nil {
		return "", err
	}
	function, _, _ := strings.Cut(stamp, "\ncreate or replace trigger ")
	return head + strings.TrimRight(function, "\n") + "\n", nil
}
