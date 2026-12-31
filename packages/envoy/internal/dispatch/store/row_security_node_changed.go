package store

import (
	"maps"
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

func eventsOfEveryProject(judged []string) string {
	return "t.type = 'role.undelivered' or t.issue_key is null and t.artifact_id is null and t.project_key is null and t.type <> all (array[" + QuoteLiterals(ownerlessEventTypes) + "]) or " + eventTypeOutside("t.type", judged)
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
	events := classes["events"]
	events.EveryProjectWhen = eventsOfEveryProject(slices.DeleteFunc(slices.Clone(judgedEventTypes), func(kind string) bool {
		return kind == "node.changed" || kind == "issue.github_review_submitted"
	}))
	classes["events"] = events
	return classes
}

func beforeGitHubReview(classes RowSecurityList) RowSecurityList {
	events := classes["events"]
	events.EveryProjectWhen = eventsOfEveryProject(slices.DeleteFunc(slices.Clone(judgedEventTypes), func(kind string) bool {
		return kind == "issue.github_review_submitted"
	}))
	classes["events"] = events
	return classes
}

func rowSecurityGitHubReviewSQL() (string, error) {
	return eventsStampSQL("", RowSecurityClasses)
}

func rowSecurityGitHubReviewDownSQL() (string, error) {
	return eventsStampSQL("", beforeGitHubReview(maps.Clone(RowSecurityClasses)))
}

// RowSecurityNodeChangedSQL replaces the stamp of events by one that judges node.changed.
func RowSecurityNodeChangedSQL() (string, error) {
	return eventsStampSQL(nodeChangedKeysHead, beforeGitHubReview(maps.Clone(RowSecurityClasses)))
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
