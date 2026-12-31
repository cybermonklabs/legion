package store

import (
	"maps"
	"strings"
)

// preparedPassOns are the tables whose rows pass their keys on through an ordinary function that the trigger calls. A select
// with a row that nobody has loads and plans such a function, so a connection can do that before its first save. Each is
// planned once for every row: PostgreSQL would otherwise plan the first five calls anew, and the select prepare only itself.
var preparedPassOns = []string{"agent_sessions", "artifacts", "comments", "messages"}

const preparedPassOnsHead = `-- 20261231040000_prepared_pass_ons.up.sql: a connection can prepare how four kinds of row pass their keys on.
-- The trigger of artifacts, comments, messages and agent_sessions calls an ordinary function, which takes the row as an argument.
-- A select that calls it with a row that nobody has loads and plans it before the first save. Such a call finds no row, so it
-- locks and writes none. It holds weak locks on the tables that it searches, so it needs a transaction that can write.
--
-- A message looks for its broadcast only where it names one. The rest of what each function reads, locks and writes stays.
--
-- No role but the owner may call the functions. This replaces and adds functions and locks no table.
`

const preparedPassOnsDownHead = `-- Puts back the trigger functions that pass the keys on themselves.
`

func markPreparedPassOns(classes RowSecurityList, marked bool) {
	for _, name := range preparedPassOns {
		table := classes[name]
		table.preparedPassOn = marked
		classes[name] = table
	}
}

func beforePreparedPassOns(source RowSecurityList) RowSecurityList {
	classes := maps.Clone(source)
	markPreparedPassOns(classes, false)
	return classes
}

// RowSecurityPreparedPassOnsSQL gives each table of preparedPassOns the ordinary function that its trigger calls.
func RowSecurityPreparedPassOnsSQL() (string, error) {
	return passOnFunctions(preparedPassOnsHead, RowSecurityClasses)
}

// RowSecurityPreparedPassOnsDownSQL puts back the functions that stood before.
func RowSecurityPreparedPassOnsDownSQL() (string, error) {
	sql, err := passOnFunctions(preparedPassOnsDownHead, beforePreparedPassOns(RowSecurityClasses))
	if err != nil {
		return "", err
	}
	for _, name := range preparedPassOns {
		sql += "drop function public." + name + "_row_security_passed(public." + name + ", public." + name + ", text);\n"
	}
	return sql, nil
}

func passOnFunctions(head string, classes RowSecurityList) (string, error) {
	var sql strings.Builder
	sql.WriteString(head)
	for _, name := range preparedPassOns {
		propagation, err := classes.propagateSQL(name, activePropagationTables(classes))
		if err != nil {
			return "", err
		}
		functions, _, _ := strings.Cut(propagation, "\ncreate or replace trigger ")
		sql.WriteString(functions + "\n")
	}
	return sql.String(), nil
}
