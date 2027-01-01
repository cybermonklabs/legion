package store

import (
	"maps"
	"slices"
)

// closeInputsChangedEventType is the event that wakes an issue's refused close (OweCloseInputs). It
// names its own issue alone, and the row rule judged it from 20270101025155 on.
const closeInputsChangedEventType = "issue.close_inputs_changed"

const closeInputsChangedKeysHead = `-- 20270101025155_close_inputs_changed_event_keys.up.sql: an event that wakes an issue's refused close takes the keys of its issue.
-- issue.close_inputs_changed names its own issue alone, so it joins the event types that events_row_security_stamp judges.
-- An event of a type outside that list is for readers of every project. This replaces the function's body and locks no table.
`

const closeInputsChangedKeysDownHead = `-- Puts back events_row_security_stamp as 20261231060000_one_plan left it: an issue.close_inputs_changed written after this is
-- for readers of every project alone. Run it only once no process serves a build that writes issue.close_inputs_changed.
`

// beforeCloseInputsChanged is the registry that renders the stamp of events in the files older than
// 20270101025155_close_inputs_changed_event_keys: the row rule did not judge issue.close_inputs_changed.
func beforeCloseInputsChanged(source RowSecurityList) RowSecurityList {
	classes := maps.Clone(source)
	events := classes["events"]
	events.EveryProjectWhen = eventsOfEveryProject(slices.DeleteFunc(slices.Clone(judgedEventTypes), func(kind string) bool {
		return kind == closeInputsChangedEventType
	}))
	classes["events"] = events
	return classes
}

// RowSecurityCloseInputsChangedSQL replaces the stamp of events by one that judges issue.close_inputs_changed.
func RowSecurityCloseInputsChangedSQL() (string, error) {
	return eventsStampSQL(closeInputsChangedKeysHead, RowSecurityClasses)
}

// RowSecurityCloseInputsChangedDownSQL puts back the stamp of events that stood before.
func RowSecurityCloseInputsChangedDownSQL() (string, error) {
	return eventsStampSQL(closeInputsChangedKeysDownHead, beforeCloseInputsChanged(RowSecurityClasses))
}
