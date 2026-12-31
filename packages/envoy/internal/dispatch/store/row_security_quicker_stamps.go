package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// issueKeyStamps are the tables whose rows name their issue under a foreign key. An issue's key begins with its project's
// key and a hyphen (issues_key_has_project_prefix), and a project's key holds no hyphen (projects_key_check), so the stamp of
// such a row takes the project out of the issue's key: there is nothing to read, and no change of the issue to wait for.
var issueKeyStamps = []string{
	"asks", "check_state_serials", "comments", "design_gate_changes", "design_gate_publications", "design_gates", "handoffs",
	"issue_components", "issue_external_links", "issue_role_holder_revisions", "issue_role_holders", "issue_role_session_holders",
	"user_issue_state", "workflow_run_launch_seals", "workflow_run_launches",
}

const quickerStampsHead = `-- 20261231030000_quicker_stamps.up.sql: the stamps store the same keys and read less for them.
-- A row that names its issue takes its project out of the issue's key, which begins with its project's key and a hyphen
-- (issues_key_has_project_prefix). A project's key holds no hyphen (projects_key_check), and a foreign key of each of these tables
-- holds the issue, so there is nothing to read and nothing to lock. A question or a comment without an issue takes its keys from
-- its document as before.
--
-- The stamp of events calls a function for the kind of event. Each looks only for the sources that such an event can name, so
-- the first save of a connection loads and plans less.
--
-- This replaces and adds functions and locks no table.
`

const quickerStampsDownHead = `-- Puts back the stamps that read every source themselves. They store the same keys.
`

func markQuickerStamps(classes RowSecurityList, marked bool) {
	for _, name := range issueKeyStamps {
		table := classes[name]
		table.issueKeyStamp = marked
		classes[name] = table
	}
	events := classes["events"]
	events.stampedByKind = marked
	classes["events"] = events
}

func beforeQuickerStamps(source RowSecurityList) RowSecurityList {
	classes := maps.Clone(source)
	markQuickerStamps(classes, false)
	return classes
}

// RowSecurityQuickerStampsSQL replaces the stamps of issueKeyStamps by those that read no issue, and the one of events by one
// function for each kind of event.
func RowSecurityQuickerStampsSQL() (string, error) {
	return quickerStampFunctions(quickerStampsHead, RowSecurityClasses)
}

// RowSecurityQuickerStampsDownSQL puts back the stamps that stood before.
func RowSecurityQuickerStampsDownSQL() (string, error) {
	sql, err := quickerStampFunctions(quickerStampsDownHead, beforeQuickerStamps(RowSecurityClasses))
	if err != nil {
		return "", err
	}
	for _, kind := range append([]eventKind{{name: eventsOfEveryKind}, {name: eventsOfNoKind}}, eventKinds...) {
		sql += "drop function public.events_row_security_keys_" + kind.name + "(public.events, public.events, text);\n"
	}
	return sql, nil
}

func quickerStampFunctions(head string, classes RowSecurityList) (string, error) {
	var sql strings.Builder
	sql.WriteString(head)
	for _, name := range append(slices.Clone(issueKeyStamps), "events") {
		stamp, err := classes.stampSQL(name)
		if err != nil {
			return "", err
		}
		function, _, _ := strings.Cut(stamp, "\ncreate or replace trigger ")
		sql.WriteString(strings.TrimRight(function, "\n") + "\n")
	}
	return sql.String(), nil
}

// issueKeyStampSQL renders the stamp that takes the project out of the issue's key. Its triggers are those of the stamp that
// reads the issue, so that a function alone has to be replaced.
func (l RowSecurityList) issueKeyStampSQL(name string) (string, error) {
	classes := maps.Clone(l)
	table := classes[name]
	table.issueKeyStamp = false
	classes[name] = table
	reading, err := classes.stampSQL(name)
	if err != nil {
		return "", err
	}
	const trigger = "\ncreate or replace trigger "
	_, triggers, found := strings.Cut(reading, trigger)
	column, named := strings.CutPrefix(table.Parents[0].On, "p.key = t.")
	if !found || !named || table.Parents[0].Table != "issues" || len(table.Parents) > 2 || table.HasTargets() || table.Writer || l.HoldsOwner(name) {
		return "", fmt.Errorf("row security: %s takes more than its project from more than its issue and one other row", name)
	}
	const begin = "\nbegin\n"
	taken := fmt.Sprintf("new.%s := split_part(new.%s, '-', 1);\n", table.KeyColumn(), column)
	if len(table.Parents) == 1 {
		return fmt.Sprintf("create or replace function public.%[1]s_row_security_stamp() returns trigger\n"+
			"language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$"+begin+taken+"return new;\nend\n$$;\n"+
			"revoke all on function public.%[1]s_row_security_stamp() from public;", name) + trigger + triggers, nil
	}
	table.Parents = table.Parents[1:]
	classes[name] = table
	other, err := classes.stampSQL(name)
	if err != nil {
		return "", err
	}
	function, _, _ := strings.Cut(other, trigger)
	return strings.Replace(function, begin, begin+"if new."+column+" is not null then\n  "+taken+"  return new;\nend if;\n", 1) + trigger + triggers, nil
}
