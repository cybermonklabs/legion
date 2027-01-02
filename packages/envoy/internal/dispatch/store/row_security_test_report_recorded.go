//go:build testhooks

package store

import "slices"

const testReportRecordedEventType = "test_report.recorded"

const testReportRecordedEventsMigration = "20270102012223_test_report_recorded_event_keys"

const testReportRecordedKeysHead = `-- ` + testReportRecordedEventsMigration + `.up.sql: the event that a stored CI test report changed an issue's evidence takes the keys of its issue.
-- test_report.recorded stands on an issue of the report's own project, and names that report and its run alone, so it joins the event
-- types that events_row_security_stamp judges. An event of a type outside that list is for readers of every project. This replaces the
-- function's body and locks no table.
`

const testReportRecordedKeysDownHead = `-- Puts back events_row_security_stamp as 20270102002800_comment_act_tables made it: a test_report.recorded written after this is for
-- readers of every project alone. Run it only once no process serves a build that writes test_report.recorded.
`

// beforeTestReports leaves test_report.recorded out of the event types that the stamp of classes judges, for a stage
// before 20270102002800_comment_act_tables. This migration is the newest that writes the stamp, so each earlier stage
// that beforeEventTypes renders names test_report.recorded among the types it leaves out.
func beforeTestReports(classes RowSecurityList) RowSecurityList {
	return beforeEventTypes(classes, testReportRecordedEventType)
}

// contentBeforeTestReports is what every file before this migration installs: the registry that
// 20270102002800_comment_act_tables renders, each table that leaves the key fill later still in it, whose stamp of
// events judges the comment acts and not test_report.recorded.
func contentBeforeTestReports() RowSecurityList {
	classes := contentLeftThrough(RowSecurityClasses, "20270102002800_comment_act_tables")
	events := classes["events"]
	events.EveryProjectWhen = commentActsEveryProject(slices.DeleteFunc(slices.Clone(judgedEventTypes), func(kind string) bool {
		return kind == testReportRecordedEventType
	}))
	classes["events"] = events
	return classes
}

// RowSecurityTestReportRecordedSQL replaces the stamp of events by one that judges test_report.recorded.
func RowSecurityTestReportRecordedSQL() (string, error) {
	return eventsStampSQL(testReportRecordedKeysHead, contentLeftThrough(RowSecurityClasses, testReportRecordedEventsMigration))
}

// RowSecurityTestReportRecordedDownSQL puts back the stamp of events that the comment act migration made.
func RowSecurityTestReportRecordedDownSQL() (string, error) {
	return eventsStampSQL(testReportRecordedKeysDownHead, contentBeforeTestReports())
}
