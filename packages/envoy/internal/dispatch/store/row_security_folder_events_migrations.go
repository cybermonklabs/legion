//go:build testhooks

package store

import "slices"

func beforeFolderEvents(classes RowSecurityList) RowSecurityList {
	earlier := cloneRowSecurityClasses(classes)
	events := earlier["events"]
	events.EveryProjectWhen = eventsOfEveryProject(judgedBeforeFolderEvents(), slices.Concat(ownerlessEventTypes, directPostEventTypes, commentActTypes))
	earlier["events"] = events
	return earlier
}

// RowSecurityFolderEventsSQL renders the stamp of events that judges folderEventTypes: each is its issue's alone.
func RowSecurityFolderEventsSQL() (string, error) {
	const head = "-- " + folderEventsMigration + ".up.sql: an event of a write of an issue's folders takes the project of its issue.\n" +
		"-- This replaces the stamp function and takes no locks on tables.\n"
	return eventsStampSQL(head, contentNewestRegistry())
}

// RowSecurityFolderEventsDownSQL renders the stamp of events as 20270102002800_comment_act_tables made it.
func RowSecurityFolderEventsDownSQL() (string, error) {
	const head = "-- Restores events_row_security_stamp as 20270102002800_comment_act_tables.up.sql made it.\n" +
		"-- Run it only once no process serves a build that writes a folder event.\n"
	return eventsStampSQL(head, beforeFolderEvents(contentNewestRegistry()))
}
