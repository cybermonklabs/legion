//go:build testhooks

package store

import (
	"slices"
	"strings"
)

const testReportRecordedEventType = "test_report.recorded"

const testReportRecordedKeysHead = `-- 20270101185153_test_report_recorded_event_keys.up.sql: the event that a stored CI test report changed an issue's evidence takes the keys of its issue.
-- test_report.recorded stands on an issue of the report's own project, and names that report and its run alone, so it joins the event
-- types that events_row_security_stamp judges. An event of a type outside that list is for readers of every project. This replaces the
-- function's body and locks no table.
`

const testReportRecordedKeysDownHead = `-- Puts back events_row_security_stamp as 20270101161000 made it: a test_report.recorded written after this is for readers of every
-- project alone. Run it only once no process serves a build that writes test_report.recorded.
`

// withoutTestReportRecorded is types without test_report.recorded. The stamp of events judges it from this
// migration on, the newest that writes the stamp, so each earlier stage of the stamp leaves it out.
func withoutTestReportRecorded(types []string) []string {
	return slices.DeleteFunc(slices.Clone(types), func(kind string) bool { return kind == testReportRecordedEventType })
}

// beforeTestReports is classes with test_report.recorded left out of the event types that the stamp of events judges,
// as every stage of that stamp before this migration rendered it. It changes that list alone, so each other part of
// the rule, such as the event types of direct posts that no project owns, stays as classes has it.
func beforeTestReports(classes RowSecurityList) RowSecurityList {
	if _, ok := classes["events"]; !ok {
		return classes
	}
	classes = cloneRowSecurityClasses(classes)
	events := classes["events"]
	events.EveryProjectWhen = strings.Replace(events.EveryProjectWhen, eventTypeOutside("t.type", judgedEventTypes),
		eventTypeOutside("t.type", withoutTestReportRecorded(judgedEventTypes)), 1)
	classes["events"] = events
	return classes
}

// beforeTestReportRecorded is the registry as 20270101161000, main's keys of reply events, left the stamp of events.
func beforeTestReportRecorded() RowSecurityList {
	return beforeTestReports(RowSecurityClasses)
}

// RowSecurityTestReportRecordedSQL replaces the stamp of events by one that judges test_report.recorded.
func RowSecurityTestReportRecordedSQL() (string, error) {
	return eventsStampSQL(testReportRecordedKeysHead, RowSecurityClasses)
}

// RowSecurityTestReportRecordedDownSQL puts back the stamp of events that stood before.
func RowSecurityTestReportRecordedDownSQL() (string, error) {
	return eventsStampSQL(testReportRecordedKeysDownHead, beforeTestReportRecorded())
}
