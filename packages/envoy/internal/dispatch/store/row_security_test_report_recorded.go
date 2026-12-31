package store

import "maps"

const testReportRecordedKeysHead = `-- 20261231083500_test_report_recorded_event_keys.up.sql: the event that a stored CI test report changed an issue's evidence takes the keys of its issue.
-- test_report.recorded stands on an issue of the report's own project, and names that report and its run alone, so it joins the event
-- types that events_row_security_stamp judges. An event of a type outside that list is for readers of every project. This replaces the
-- function's body and locks no table.
`

const testReportRecordedKeysDownHead = `-- Puts back events_row_security_stamp as 20261230165500 made it and 20261231060000 set it: a test_report.recorded written after this
-- is for readers of every project alone. Run it only once no process serves a build that writes test_report.recorded.
`

// beforeTestReportRecorded is the registry as it judged events before test_report.recorded joined judgedEventTypes.
func beforeTestReportRecorded() RowSecurityList {
	return judgingEventsWithout(maps.Clone(RowSecurityClasses), "test_report.recorded")
}

// RowSecurityTestReportRecordedSQL replaces the stamp of events by one that judges test_report.recorded.
func RowSecurityTestReportRecordedSQL() (string, error) {
	return eventsStampSQL(testReportRecordedKeysHead, RowSecurityClasses)
}

// RowSecurityTestReportRecordedDownSQL puts back the stamp of events that stood before.
func RowSecurityTestReportRecordedDownSQL() (string, error) {
	return eventsStampSQL(testReportRecordedKeysDownHead, beforeTestReportRecorded())
}
