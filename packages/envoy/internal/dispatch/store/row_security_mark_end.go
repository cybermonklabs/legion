package store

import "strings"

// undeliveredMarkEnd lets an update write the empty source that a mark leaves when it ends. An insert may not write it.
const undeliveredMarkEnd = " and not (new.undelivered_role = '' and new.undelivered_event_ids = '{}')"

// beforeMarkEnd is the SQL of a stage that stands from before a mark had an end.
func beforeMarkEnd(sql string) string { return strings.ReplaceAll(sql, undeliveredMarkEnd, "") }

// RowSecurityMarkEndMigration installs the message stamp that accepts the end of a mark. The trigger that calls it
// stands already, so the migration locks no row and no table.
func RowSecurityMarkEndMigration() (RowSecurityMigration, error) {
	stamp, err := beforeSessionUseRegistry.stampSQL("messages")
	if err != nil {
		return RowSecurityMigration{}, err
	}
	function, _, _ := strings.Cut(stamp, "\ncreate or replace trigger ")
	return RowSecurityMigration{
		Name: "20261228043001_undelivered_mark_end_stamp",
		Up:   "-- The end of a mark in live_undelivered_marks_owed gives its message an empty source and every project's protection.\n" + function + "\n",
	}, nil
}
