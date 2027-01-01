//go:build testhooks

package store

import "slices"

// roleFailedEventType is the event an issue's Legion daemon appends when an agent of one of the
// issue's roles fails (model.IssueRoleFailedEventType, which this package does not import).
const roleFailedEventType = "issue.role_failed"

const roleFailedKeysHead = `-- 20261231093547_role_failed_event_keys.up.sql: an agent failure that an issue's Legion daemon records takes the keys of its issue.
-- issue.role_failed names its own issue and a session of that issue's agents alone, so it joins the event types that
-- events_row_security_stamp judges. An event of a type outside that list is for readers of every project. This replaces the
-- function's body and locks no table.
`

const roleFailedKeysDownHead = `-- Puts back events_row_security_stamp as 20261230165500 made it: an issue.role_failed written after this is for readers of
-- every project alone. Run it only once no process serves a build that writes issue.role_failed.
`

// beforeRoleFailed is classes as the migrations before issue.role_failed render them: the stamp of
// events judges neither issue.role_failed nor test_report.recorded, which a later migration adds.
func beforeRoleFailed(classes RowSecurityList) RowSecurityList {
	staged := beforeCheckIns(cloneRowSecurityClasses(classes))
	events := staged["events"]
	events.EveryProjectWhen = eventsOfEveryProject(slices.DeleteFunc(withoutCheckInEvents(judgedEventTypes), func(kind string) bool {
		return kind == roleFailedEventType || kind == testReportRecordedEventType
	}), withoutCheckInEvents(ownerlessEventTypes))
	staged["events"] = events
	return staged
}

// RowSecurityRoleFailedSQL replaces the stamp of events by one that judges issue.role_failed.
func RowSecurityRoleFailedSQL() (string, error) {
	return eventsStampSQL(roleFailedKeysHead, beforeCheckIns(beforeDirectPosts(RowSecurityClasses)))
}

// RowSecurityRoleFailedDownSQL puts back the stamp of events that stood before.
func RowSecurityRoleFailedDownSQL() (string, error) {
	return eventsStampSQL(roleFailedKeysDownHead, beforeRoleFailed(beforeDirectPosts(RowSecurityClasses)))
}
