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
// Each of conditions finds one of them, as KeyCount.Some holds them. It is empty where the row alone says which project
// it belongs to, and for an agent's session, whose project comes from its first credential and stands nowhere else.
//
// A stamp reads the sources only for a row without keys, and the check of the table refuses such a row. So the block takes the
// keys away in a copy of the rows, has the table's own stamps read the sources there, and gives the table what has changed.
// It does that with the stamps off, because they would keep the keys from before. The lock of its first statement keeps every
// other writer waiting until they are on again, and lets readers pass. The block is one transaction, so nobody sees a row, or
// one that copies its keys, between the old keys and the right ones.
//
// The block calls itself the key fill, which the guards of the comment marks ask for. It stands in one line, because a log
// holds each line by itself. It is one quoted literal and not in $$, because a row's condition can hold what anybody wrote,
// such as a block's id, and $$ in there would end the block and run the rest as a statement.
func KeyRepair(name string, conditions []string) string {
	table, known := RowSecurityClasses[name]
	if !known || len(conditions) == 0 {
		return ""
	}
	relation, which := pgx.Identifier{"public", name}.Sanitize(), "("+strings.Join(conditions, ") or (")+")"
	key, home, rows := table.KeyColumn(), "null", relation
	stamped := len(table.edges()) != 0 || table.Writer || table.Owner != "" || len(table.CustomKeyColumns) != 0
	if stamped {
		rows = "right_keys"
	}
	if item, named := keyCountItems[name]; named {
		home = item.projectSQL(rows)
	} else if name == "issues" {
		home = "split_part(key, '-', 1)"
	}
	if name == "agent_sessions" {
		return ""
	}
	if !stamped {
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
	return "do " + QuoteLiteral("declare made text; changed text; begin "+
		"perform set_config('lock_timeout', '2s', true), set_config('"+keyFillTable+"', "+QuoteLiteral(name)+", true); "+off+
		"create temp table right_keys on commit drop as select held.*, held.ctid as place from "+relation+" held where "+which+"; "+
		"update right_keys set "+strings.Join(empty, ", ")+"; "+
		"for made in select pg_get_triggerdef(oid) from pg_trigger where tgrelid = "+QuoteLiteral(relation)+"::regclass and tgname in ('"+strings.Join(stamps, "', '")+"') loop "+
		"execute replace(made, ' ON public."+name+" ', ' ON pg_temp.right_keys '); end loop; "+
		"update right_keys set "+key+" = "+key+"; "+
		"select string_agg(distinct format('%1$I = given.%1$I', given.key), ', ') into changed from right_keys join "+relation+" held on held.ctid = right_keys.place, "+
		"jsonb_each(to_jsonb(right_keys)) given where given.key <> 'place' and given.value is distinct from to_jsonb(held) -> given.key; "+
		"if changed is not null then execute 'update "+relation+" held set ' || changed || ' from right_keys given where held.ctid = given.place'; end if; "+
		"set constraints all immediate; "+on+"end") + ";"
}
