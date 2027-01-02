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
// line, because a log holds each line by itself. It is one quoted literal and not in $$, because a row's condition can hold
// what anybody wrote, such as a block's id, and $$ in there would end the block and run the rest as a statement.
//
// The release that installs the checks of RowSecurityKeyCheck has to change this: they refuse a row without keys.
func KeyRepair(name string, rows []string) string {
	table, known := RowSecurityClasses[name]
	if !known || len(rows) == 0 {
		return ""
	}
	relation, which := pgx.Identifier{"public", name}.Sanitize(), "("+strings.Join(rows, ") or (")+")"
	key, home := table.KeyColumn(), "null"
	if item, named := keyCountItems[name]; named {
		home = item.projectSQL(relation)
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
		return "update " + relation + " set " + key + " = coalesce(" + home + ", " + key + ") where " + which + ";"
	}
	empty := []string{key + " = " + home}
	for _, column := range RowSecurityColumns(RowSecurityClasses, name) {
		switch column.Name {
		case table.OwnerColumn(), table.PartiesColumn(), table.TargetColumn():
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
	return "do " + QuoteLiteral("declare places tid[]; begin "+
		"perform set_config('lock_timeout', '2s', true), set_config('"+keyFillTable+"', "+QuoteLiteral(name)+", true); "+off+
		"with emptied as (update "+relation+" set "+strings.Join(empty, ", ")+" where "+which+" returning ctid) select array_agg(ctid) into places from emptied; "+
		"set constraints all immediate; "+on+
		"update "+relation+" set "+key+" = "+key+" where ctid = any(places); end") + ";"
}
