package store

import (
	"strings"

	"github.com/jackc/pgx/v5"
)

// keyRepairStamps names the triggers that give a row its keys, where it is not zz_row_security_stamp alone.
var keyRepairStamps = map[string][]string{
	"comments":           {"zz_row_security_stamp", "zz_row_security_stamp_direct"},
	"search_opened_hits": {"dispatch_stamp_search_opened_hit"},
	"search_records":     {"dispatch_stamp_search_record"},
}

// KeyRepair is the statement that gives rows of a table the keys of their sources again, for the tables' owner to run by hand.
// Each of rows is a condition that finds one, as KeyCount.Some holds them. It is empty where the row alone says which project
// it belongs to, and for an agent's session, whose project comes from its first credential and stands nowhere else.
//
// A stamp keeps the keys that a row has, so the first update takes them away with the stamp off, and the second has the stamp
// read the sources. Both stand in one block, because the lock of its first statement keeps every other writer waiting until
// the stamp is on again. The block calls itself the key fill, which the guards of the comment marks ask for. It stands in one
// line, because a log holds each line by itself.
//
// The check of the table's keys refuses the first update, so the block takes it off and has it stand again at its end. It is
// not validated then.
func KeyRepair(name string, rows []string) string {
	table, known := RowSecurityClasses[name]
	if !known || len(rows) == 0 {
		return ""
	}
	relation, which := pgx.Identifier{"public", name}.Sanitize(), "("+strings.Join(rows, ") or (")+")"
	key, home := table.KeyColumn(), "null"
	if column := keyCountIssues[name]; column != "" {
		home = "(select p.project_key from public.issues p where p.key = " + relation + "." + column + ")"
	} else if name == "issues" {
		home = "split_part(key, '-', 1)"
	}
	if name == "agent_sessions" {
		return ""
	}
	if len(table.edges()) == 0 && !table.Writer && table.Owner == "" && len(table.CustomKeyColumns) == 0 {
		if home == "null" {
			return ""
		}
		return "update " + relation + " set " + key + " = " + home + " where " + which + ";"
	}
	empty := []string{key + " = " + home}
	for _, column := range RowSecurityColumns(RowSecurityClasses, name) {
		switch column.Name {
		case table.OwnerColumn(), table.PartiesColumn(), table.TargetColumn(), "copied_project_keys", "copied_owner_required", "copied_parties":
			empty = append(empty, column.Name+" = null")
		}
	}
	if len(table.CustomKeyColumns) != 0 {
		key, empty = table.CustomKeyColumns[0].Name, nil
		for _, column := range table.CustomKeyColumns {
			empty = append(empty, column.Name+" = null")
		}
	}
	off, on := "", ""
	stamps, others := keyRepairStamps[name]
	if !others {
		stamps = []string{"zz_row_security_stamp"}
	}
	for _, stamp := range stamps {
		off += "alter table " + relation + " disable trigger " + stamp + "; "
		on += "alter table " + relation + " enable trigger " + stamp + "; "
	}
	rule, err := RowSecurityClasses.keyCheckRule(name)
	if err != nil {
		return ""
	}
	check := KeyCheck{Table: name, rule: rule}
	return "do $$ declare places tid[]; checked boolean := exists (select from pg_constraint where conrelid = " + QuoteLiteral(relation) + "::regclass and conname = " + QuoteLiteral(name+keyCheckSuffix) + "); begin " +
		"perform set_config('lock_timeout', '2s', true), set_config('" + keyFillTable + "', " + QuoteLiteral(name) + ", true); " +
		"if checked then alter table " + relation + " drop constraint " + check.name() + "; end if; " + off +
		"with emptied as (update " + relation + " set " + strings.Join(empty, ", ") + " where " + which + " returning ctid) select array_agg(ctid) into places from emptied; " +
		"set constraints all immediate; " + on +
		"update " + relation + " set " + key + " = " + key + " where ctid = any(places); " +
		"if checked then " + check.addSQL() + "; end if; end $$;"
}
