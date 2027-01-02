//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

var contentMadeLater = []string{"text_editions"}

func beforeMadeLater(classes RowSecurityList, name string) RowSecurityList {
	earlier := maps.Clone(classes)
	for _, later := range contentMadeLater[max(slices.Index(contentMadeLater, name), 0):] {
		delete(earlier, later)
	}
	return earlier
}

func contentBeforeMadeLater() RowSecurityList {
	return beforeMadeLater(contentNewestRegistry(), "")
}

// RowSecurityMadeLaterSQL gives the new table name its keys, their stamp and its policies, and has its
// parents pass their keys on to it. The key fill takes the table as a step of its own behind those of its
// parents, since a row that is copied before them has no keys to take. That step is new to a fill that has
// begun, and the migration pauses such a fill (FillKeysInBackground).
func RowSecurityMadeLaterSQL(name, head string) (string, error) {
	index := slices.Index(contentMadeLater, name)
	if index < 0 {
		return "", fmt.Errorf("row security: %s has no stamp of its own file", name)
	}
	classes := RowSecurityClasses
	if index+1 < len(contentMadeLater) {
		classes = beforeMadeLater(classes, contentMadeLater[index+1])
	}
	keys, err := rowSecuritySQL(classes, []string{name})
	if err != nil {
		return "", err
	}
	stamp, err := classes.stampSQL(name)
	if err != nil {
		return "", err
	}
	passes, err := passesToMadeLater(name, classes)
	if err != nil {
		return "", err
	}
	policies, err := rowSecurityPolicySQL(classes, name)
	if err != nil {
		return "", err
	}
	return head + "insert into public.key_fills (table_name) values (" + QuoteLiteral(name) + ") on conflict (table_name) do nothing;\n" +
		keys.Columns[name] + keys.Grants + passes + stamp + policies + pauseABegunKeyFill, nil
}

const pauseABegunKeyFill = `update public.key_fill_control set paused = true
where exists (select from public.key_fills where started_at is not null and done_at is distinct from started_at);
`

// RowSecurityMadeLaterDownSQL takes the keys of the table name, their stamp and its policies away, and
// has its parents pass their keys on as before.
func RowSecurityMadeLaterDownSQL(name, head string) (string, error) {
	passes, err := passesToMadeLater(name, beforeMadeLater(RowSecurityClasses, name))
	if err != nil {
		return "", err
	}
	policies, err := rowSecurityPolicies(RowSecurityClasses, name)
	if err != nil {
		return "", err
	}
	relation := pgx.Identifier{"public", name}.Sanitize()
	var sql strings.Builder
	sql.WriteString(head + passes + dropStampSQL(name))
	for _, policy := range policies {
		fmt.Fprintf(&sql, "drop policy %s on %s;\n", policy.Name, relation)
	}
	fmt.Fprintf(&sql, "alter table %s disable row level security;\n", relation)
	for _, column := range rowSecurityStoredColumns(RowSecurityClasses, name) {
		fmt.Fprintf(&sql, "alter table %s drop column %s;\n", relation, pgx.Identifier{column.Name}.Sanitize())
	}
	return sql.String(), nil
}

func passesToMadeLater(name string, classes RowSecurityList) (string, error) {
	const trigger = "\ncreate or replace trigger "
	active := activePropagationTables(classes)
	var sql strings.Builder
	for _, parent := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		if len(RowSecurityClasses.passesTo(parent, name)) == 0 {
			continue
		}
		propagation, err := classes.propagateSQL(parent, active)
		if err != nil {
			return "", err
		}
		function, _, found := strings.Cut(propagation, trigger)
		if !found {
			return "", fmt.Errorf("row security: %s passed no keys on before %s", parent, name)
		}
		sql.WriteString(function + "\n")
	}
	return sql.String(), nil
}

const textEditionsKeysHead = `-- 20270101220101_text_editions_keys.up.sql: a row of text_editions takes every key of its comment or its question. A
-- comment of a conversation with an agent has no project, and its owner and its parties say who may read its old words.
-- Each of the two has one function that passes its keys on, and this replaces both by ones that also pass them to
-- text_editions. It locks no table that stood before.
--
-- The key fill gives the rows their keys that are copied before their comment or their question has any. That is a step of
-- its own, and its row in key_fills is unfinished, so that no build takes the key fill for done before the step has run. A
-- key fill that has begun waits after this file until somebody lets it go on, because nobody watches over a new step of a
-- fill that has ended. A row of key_fills with one time for its start and its end is no begun fill: the migration that made
-- its table stored it.
set local lock_timeout = '500ms';
`

const textEditionsKeysDownHead = `-- Puts back the functions that pass the keys of comments and asks on, as they stood before, and drops the keys of
-- text_editions with their stamp and its policies. An operator runs it by hand before the down file of the table. No
-- release asks for it.
`

const textEditionsKeysDownTail = "delete from public.key_fills where table_name = 'text_editions';\ndelete from public.schema_migrations where version = 20270101220101;\n"

// RowSecurityTextEditionsSQL gives text_editions its stamp, and has comments and asks pass their keys on to it.
func RowSecurityTextEditionsSQL() (string, error) {
	return RowSecurityMadeLaterSQL("text_editions", textEditionsKeysHead)
}

// RowSecurityTextEditionsDownSQL takes them away again.
func RowSecurityTextEditionsDownSQL() (string, error) {
	sql, err := RowSecurityMadeLaterDownSQL("text_editions", textEditionsKeysDownHead)
	return sql + textEditionsKeysDownTail, err
}
